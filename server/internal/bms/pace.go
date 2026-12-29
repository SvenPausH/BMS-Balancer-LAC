package bms

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"strings"
)

// PACE ist das ASCII-Protokoll V2.5 (PACE/Gobel PC200, Kopf "~25").
// Uebernommen aus der BSC-Firmware, siehe LIZENZEN.md.
type PACE struct{}

func (PACE) ID() string   { return "pace" }
func (PACE) Name() string { return "PACE PC200 (V2.5)" }
func (PACE) Baud() int    { return 9600 }
func (PACE) Tested() bool { return false }
func (PACE) Addresses() []int {
	a := make([]int, 17)
	for i := range a {
		a[i] = i
	}
	return a
}

func paceChecksum(ascii []byte) uint16 {
	var sum uint16
	for _, v := range ascii {
		sum += uint16(v)
	}
	return -sum
}

func paceRequest(address int, cid2 byte) ([]byte, error) {
	if cid2 != 0x42 && cid2 != 0x44 {
		return nil, fmt.Errorf("Befehl %02X ist kein Lesebefehl und gesperrt", cid2)
	}
	body := fmt.Sprintf("25%02X46%02XE002FF", address, cid2)
	return []byte(fmt.Sprintf("~%s%04X\r", body, paceChecksum([]byte(body)))), nil
}

func paceExtract(buf []byte) []byte {
	for {
		i := bytes.IndexByte(buf, '~')
		if i < 0 {
			return nil
		}
		buf = buf[i:]
		end := bytes.IndexByte(buf, '\r')
		if end < 0 {
			return nil
		}
		if end >= 17 {
			want := fmt.Sprintf("%04X", paceChecksum(buf[1:end-4]))
			if strings.EqualFold(want, string(buf[end-4:end])) {
				return buf[:end+1]
			}
		}
		buf = buf[1:]
	}
}

func paceQuery(ctx context.Context, bus Bus, address int, cid2 byte) ([]byte, error) {
	req, err := paceRequest(address, cid2)
	if err != nil {
		return nil, err
	}
	resp, err := bus.Query(ctx, req, paceExtract)
	if err != nil {
		return nil, err
	}
	return pacePayload(resp)
}

func pacePayload(resp []byte) ([]byte, error) {
	b, err := hex.DecodeString(string(resp[1 : len(resp)-5]))
	if err != nil {
		return nil, fmt.Errorf("Antwort ist kein gültiges Hex")
	}
	if b[3] != 0 {
		return nil, fmt.Errorf("BMS meldet Fehler %02X", b[3])
	}
	return b[6:], nil
}

func (PACE) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	data, err := paceQuery(ctx, bus, address, 0x42)
	if err != nil {
		return nil, err
	}
	packs, err := paceAnalog(data, address)
	if err != nil {
		return nil, fmt.Errorf("Messwerte: %w", err)
	}
	data, err = paceQuery(ctx, bus, address, 0x44)
	if err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	if err := paceWarnings(data, packs); err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	return packs, nil
}

func (PACE) ReadSettings(context.Context, Bus, int) []Setting { return nil }

func paceAnalog(data []byte, address int) ([]Pack, error) {
	r := &reader{b: data}
	r.u8() // INFOFLAG
	n := r.u8()
	if r.err == nil && n == 0 {
		return nil, fmt.Errorf("keine Akkus in der Antwort")
	}
	var packs []Pack
	for i := 0; i < n && r.err == nil; i++ {
		p := Pack{Address: address + i}
		for c := r.u8(); c > 0 && r.err == nil; c-- {
			p.Cells = append(p.Cells, float64(r.u16())/1000)
		}
		temps := r.u8()
		for t := 1; t <= temps && r.err == nil; t++ {
			name := fmt.Sprintf("Zellen %d", t)
			if temps == 6 && t == 5 {
				name = "MOSFET"
			} else if temps == 6 && t == 6 {
				name = "Umgebung"
			}
			p.Temps = append(p.Temps, Temp{name, r.temp()})
		}
		p.Current = float64(r.i16()) / 100
		p.Voltage = float64(r.u16()) / 1000
		p.Remaining = float64(r.u16()) / 100
		extra := &reader{b: r.take(r.u8() * 2)}
		p.Full = float64(extra.u16()) / 100
		p.Cycles = extra.u16()
		p.Design = float64(extra.u16()) / 100
		if p.Full > 0 {
			p.SOC = round(p.Remaining/p.Full*100, 1)
		}
		packs = append(packs, p)
	}
	return packs, r.err
}

var paceProtection = [2][8]string{
	{"Zelle Überspannung", "Zelle Unterspannung", "Akku Überspannung", "Akku Unterspannung",
		"Ladestrom zu hoch", "Entladestrom zu hoch", "Kurzschluss", ""},
	{"Laden: Übertemperatur", "Entladen: Übertemperatur", "Laden: Untertemperatur", "Entladen: Untertemperatur",
		"MOSFET Übertemperatur", "Umgebung zu warm", "Umgebung zu kalt", ""},
}

func paceWarnings(data []byte, packs []Pack) error {
	r := &reader{b: data}
	r.u8() // INFOFLAG
	n := r.u8()
	for i := 0; i < n && i < len(packs) && r.err == nil; i++ {
		p := &packs[i]
		for _, format := range []string{"Zelle %d Spannung", "Temperatur %d"} {
			count := r.u8()
			for c := 1; c <= count && r.err == nil; c++ {
				p.Warnings = append(p.Warnings, warningText(fmt.Sprintf(format, c), r.u8())...)
			}
		}
		for _, what := range []string{"Ladestrom", "Akkuspannung", "Entladestrom"} {
			p.Warnings = append(p.Warnings, warningText(what, r.u8())...)
		}
		protection := r.take(2)
		state := r.u8()
		r.take(2) // Steuer- und Stoerungsstatus
		balance := r.take(2)
		r.take(2) // Warnstatus
		if r.err != nil {
			break
		}
		for b := range paceProtection {
			p.Protections = append(p.Protections, bitNames(protection[b], paceProtection[b])...)
		}
		p.ChargeMOS = ptr(state&2 != 0)
		p.DischMOS = ptr(state&4 != 0)
		for c := range p.Cells {
			if c < 16 && balance[c/8]&(1<<(c%8)) != 0 {
				p.Balancing = append(p.Balancing, c+1)
			}
		}
	}
	return r.err
}
