package bms

import (
	"bytes"
	"context"
	"fmt"
)

// JBD ist das Protokoll der BMS von Jiabaida (JBD, oft auch "Xiaoxiang").
// Uebernommen aus der BSC-Firmware (JbdBms.cpp), siehe LIZENZEN.md. Das
// Protokoll kennt keine Adressen, am Bus darf nur ein BMS haengen.
type JBD struct{}

func (JBD) ID() string                                       { return "jbd" }
func (JBD) Name() string                                     { return "JBD (Jiabaida)" }
func (JBD) Baud() int                                        { return 9600 }
func (JBD) Tested() bool                                     { return false }
func (JBD) Addresses() []int                                 { return []int{1} }
func (JBD) ReadSettings(context.Context, Bus, int) []Setting { return nil }

func jbdChecksum(b []byte) uint16 {
	var sum uint16
	for _, v := range b {
		sum += uint16(v)
	}
	return -sum
}

func jbdRequest(register byte) []byte {
	f := []byte{0xDD, 0xA5, register, 0} // A5 = lesen, 5A waere schreiben
	sum := jbdChecksum(f[2:])
	return append(f, byte(sum>>8), byte(sum), 0x77)
}

func jbdAnswer(buf []byte, register byte) []byte {
	for {
		i := bytes.Index(buf, []byte{0xDD, register})
		if i < 0 {
			return nil
		}
		buf = buf[i:]
		if len(buf) >= 7 {
			n := 4 + int(buf[3])
			if len(buf) >= n+3 && buf[n+2] == 0x77 && jbdChecksum(buf[2:n]) == uint16(buf[n])<<8|uint16(buf[n+1]) {
				return buf[:n+3]
			}
		}
		buf = buf[1:]
	}
}

func jbdQuery(ctx context.Context, bus Bus, register byte) ([]byte, error) {
	f, err := bus.Query(ctx, jbdRequest(register), func(buf []byte) []byte { return jbdAnswer(buf, register) })
	if err != nil {
		return nil, err
	}
	if f[2] != 0 {
		return nil, fmt.Errorf("BMS meldet Fehler %02X", f[2])
	}
	return f[4 : len(f)-3], nil
}

func (JBD) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	data, err := jbdQuery(ctx, bus, 0x03)
	if err != nil {
		return nil, err
	}
	p, err := jbdBasic(data, address)
	if err != nil {
		return nil, fmt.Errorf("Messwerte: %w", err)
	}
	if data, err = jbdQuery(ctx, bus, 0x04); err != nil {
		return nil, fmt.Errorf("Zellen: %w", err)
	}
	r := &reader{b: data}
	for len(r.b) >= 2 {
		p.Cells = append(p.Cells, float64(r.u16())/1000)
	}
	return []Pack{p}, nil
}

var jbdProtection = [2][8]string{
	{"Zelle Überspannung", "Zelle Unterspannung", "Akku Überspannung", "Akku Unterspannung",
		"Laden: Übertemperatur", "Laden: Untertemperatur", "Entladen: Übertemperatur", "Entladen: Untertemperatur"},
	{"Ladestrom zu hoch", "Entladestrom zu hoch", "Kurzschluss", "Messchip gestört",
		"MOSFET per Software gesperrt", "", "", ""},
}

func jbdBasic(data []byte, address int) (Pack, error) {
	r := &reader{b: data}
	p := Pack{Address: address}
	p.Voltage = float64(r.u16()) / 100
	current, remaining, full := r.i16(), r.u16(), r.u16()
	p.Cycles = r.u16()
	r.u16() // Herstellungsdatum
	balance := r.u16() | r.u16()<<16
	protection := r.u16()
	r.u8() // Softwareversion
	p.SOC = float64(r.u8())
	state := r.u8()
	r.u8() // Zellenzahl, kommt mit den Zellspannungen
	for i, n := 1, r.u8(); i <= n && r.err == nil; i++ {
		p.Temps = append(p.Temps, Temp{fmt.Sprintf("Fühler %d", i), r.temp()})
	}
	unit := 100.0 // Schritte von 10 mA und 10 mAh
	if state&0x80 != 0 {
		unit = 10 // BMS fuer hohe Stroeme: 100 mA und 100 mAh
	}
	p.Current, p.Remaining, p.Full = float64(current)/unit, float64(remaining)/unit, float64(full)/unit
	p.Balancing = bitNumbers(uint64(balance), 32)
	p.Protections = append(bitNames(byte(protection), jbdProtection[0]), bitNames(byte(protection>>8), jbdProtection[1])...)
	p.ChargeMOS, p.DischMOS = ptr(state&1 != 0), ptr(state&2 != 0)
	return p, r.err
}
