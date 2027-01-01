package bms

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Pylontech ist das RS485-Protokoll der 48-V-Akkus von Pylontech (US2000,
// US3000, US5000). Nach "PYLON low voltage Protocol RS485 V3.3" und der
// BSC-Firmware (Pylontech.cpp), siehe LIZENZEN.md.
type Pylontech struct{}

func (Pylontech) ID() string                                       { return "pylontech" }
func (Pylontech) Name() string                                     { return "Pylontech über RS485 (US2000, US3000, US5000)" }
func (Pylontech) Baud() int                                        { return 115200 } // Schalter 1 oben: 9600
func (Pylontech) Tested() bool                                     { return false }
func (Pylontech) ReadSettings(context.Context, Bus, int) []Setting { return nil }

// Addresses: Der Hauptakku hat Adresse 2, die weiteren folgen bis 13. Bei
// mehreren Gruppen kommt je Gruppe 16 dazu. Die aeltere Beschreibung V2.8
// zaehlt ab 1.
func (Pylontech) Addresses() []int {
	out := []int{1}
	for group := 0; group <= 7; group++ {
		out = append(out, addressRange(16*group+2, 16*group+13)...)
	}
	return out
}

// pylonRequest baut eine Leseanfrage. Gesperrt bleiben vor allem 94
// (Ladegrenzen setzen) und 95 (Akku ausschalten).
func pylonRequest(address int, cid2 byte) ([]byte, error) { return seplosRequest(0x20, address, cid2) }

// pylonAnswer sucht die Antwort dieses Akkus. Welche Protokollversion er darin
// nennt, ist je nach Modell verschieden.
func pylonAnswer(buf []byte, address int) []byte {
	want := fmt.Sprintf("%02X46", address)
	for {
		f := paceExtract(buf)
		if f == nil {
			return nil
		}
		if code := string(f[7:9]); strings.EqualFold(string(f[3:7]), want) && code != "42" && code != "44" {
			return f
		}
		buf = buf[bytes.Index(buf, f)+len(f):]
	}
}

func pylonQuery(ctx context.Context, bus Bus, address int, cid2 byte) ([]byte, error) {
	req, err := pylonRequest(address, cid2)
	if err != nil {
		return nil, err
	}
	f, err := bus.Query(ctx, req, func(buf []byte) []byte { return pylonAnswer(buf, address) })
	if err != nil {
		return nil, err
	}
	return pacePayload(f)
}

func (Pylontech) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	p := Pack{Address: address}
	data, err := pylonQuery(ctx, bus, address, 0x42)
	if err != nil {
		return nil, err
	}
	if err := pylonAnalog(data, &p); err != nil {
		return nil, fmt.Errorf("Messwerte: %w", err)
	}
	if data, err = pylonQuery(ctx, bus, address, 0x44); err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	if err := pylonAlarms(data, &p); err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	return []Pack{p}, nil
}

func pylonAnalog(data []byte, p *Pack) error {
	r := &reader{b: data}
	r.take(2) // Datenkennung, Akku
	readCells(r, p)
	for i, n := 0, r.u8(); i < n && r.err == nil; i++ {
		name := fmt.Sprintf("Zellen %d", i) // je vier Zellen
		if i == 0 {
			name = "BMS"
		} else if i > 4 {
			name = fmt.Sprintf("Fühler %d", i+1)
		}
		p.Temps = append(p.Temps, Temp{name, r.temp()})
	}
	p.Current = float64(r.i16()) / 10
	p.Voltage = float64(r.u16()) / 1000
	remaining, items, full := r.u16(), r.u8(), r.u16()
	p.Cycles = r.u16()
	if items >= 4 { // ueber 65 Ah passen die Werte nicht in zwei Bytes
		remaining, full = r.u8()<<16|r.u16(), r.u8()<<16|r.u16()
	}
	if r.err != nil {
		return r.err
	}
	if full == 0 {
		return errors.New("BMS nennt keine Kapazität")
	}
	p.Remaining, p.Full = float64(remaining)/1000, float64(full)/1000
	// Den Ladestand sendet das BMS nicht.
	p.SOC = min(100, round(100*p.Remaining/p.Full, 1))
	return nil
}

var pylonStatus = [8]string{"Akku Überspannung", "Zelle Unterspannung", "Ladestrom zu hoch", "",
	"Entladestrom zu hoch", "Entladen: Übertemperatur", "Laden: Übertemperatur", "Akku Unterspannung"}

func pylonAlarms(data []byte, p *Pack) error {
	r := &reader{b: data}
	add := func(text string) {
		if !slices.Contains(p.Protections, text) {
			p.Protections = append(p.Protections, text)
		}
	}
	state := func(what, low, high string) {
		switch r.u8() {
		case 0:
		case 1:
			add(low)
		case 2:
			add(high)
		default:
			add(what + " gestört")
		}
	}
	r.take(2) // Datenkennung, Akku
	for n := r.u8(); n > 0 && r.err == nil; n-- {
		state("Zellmessung", "Zelle Unterspannung", "Zelle Überspannung")
	}
	for n := r.u8(); n > 0 && r.err == nil; n-- {
		state("Temperaturfühler", "Untertemperatur", "Übertemperatur")
	}
	state("Ladestrom", "Ladestrom zu niedrig", "Ladestrom zu hoch")
	state("Akkuspannung", "Akku Unterspannung", "Akku Überspannung")
	// Entladestrom ist negativ, "unter der Grenze" heisst also auch: zu hoch.
	state("Entladestrom", "Entladestrom zu hoch", "Entladestrom zu hoch")
	for _, name := range bitNames(byte(r.u8()), pylonStatus) {
		add(name)
	}
	switches := r.u8()
	r.u8() // Zustaende: laedt, entlaedt, voll, Heizung, Summer
	for _, cell := range bitNumbers(uint64(r.u8())|uint64(r.u8())<<8, 16) {
		add(fmt.Sprintf("Zelle %d gestört", cell))
	}
	p.ChargeMOS, p.DischMOS = ptr(switches&2 != 0), ptr(switches&4 != 0)
	return r.err
}
