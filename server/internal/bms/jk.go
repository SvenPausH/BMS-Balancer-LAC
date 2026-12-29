package bms

import (
	"bytes"
	"context"
	"errors"
	"fmt"
)

// JK ist das serielle Protokoll der aelteren JK-BMS (Kopf 4E 57) ueber deren
// RS485- oder GPS-Anschluss. Uebernommen aus der BSC-Firmware (JkBms.cpp),
// ergaenzt nach esphome-jk-bms, siehe LIZENZEN.md. Die Anfrage nennt keine
// Adresse, am Bus darf nur ein BMS haengen.
type JK struct{}

func (JK) ID() string                                       { return "jk" }
func (JK) Name() string                                     { return "JK" }
func (JK) Baud() int                                        { return 115200 }
func (JK) Tested() bool                                     { return false }
func (JK) Addresses() []int                                 { return []int{1} }
func (JK) ReadSettings(context.Context, Bus, int) []Setting { return nil }

// jkRequest liest alles (Befehl 06). Schreiben waere Befehl 02.
var jkRequest = []byte{0x4E, 0x57, 0x00, 0x13, 0, 0, 0, 0, 0x06, 0x03, 0, 0, 0, 0, 0, 0, 0x68, 0, 0, 0x01, 0x29}

func jkExtract(buf []byte) []byte {
	for {
		i := bytes.Index(buf, []byte{0x4E, 0x57})
		if i < 0 {
			return nil
		}
		buf = buf[i:]
		if len(buf) >= 21 {
			n := int(buf[2])<<8 | int(buf[3]) // ohne die beiden Kopfbytes
			// Byte 10: 0 = Anfrage, 1 = Antwort
			if n >= 19 && len(buf) >= n+2 && buf[8] == 0x06 && buf[10] == 1 {
				var sum uint16
				for _, v := range buf[:n-2] {
					sum += uint16(v)
				}
				if buf[n-3] == 0x68 && sum == uint16(buf[n])<<8|uint16(buf[n+1]) {
					return buf[:n+2]
				}
			}
		}
		buf = buf[1:]
	}
}

func (JK) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	f, err := bus.Query(ctx, jkRequest, jkExtract)
	if err != nil {
		return nil, err
	}
	p, err := jkDecode(f[11:len(f)-9], address)
	if err != nil {
		return nil, fmt.Errorf("Messwerte: %w", err)
	}
	return []Pack{p}, nil
}

// jkSizes nennt die Laenge der Werte. Ohne sie faende man den naechsten nicht.
var jkSizes = func() map[int]int {
	m := map[int]int{0xB2: 10, 0xB4: 8, 0xB7: 15, 0xBA: 24}
	for id := 0x80; id <= 0xB0; id++ {
		m[id] = 2
	}
	for _, id := range []int{0x85, 0x86, 0x9D, 0xA9, 0xAB, 0xAC, 0xAE, 0xAF, 0xB1, 0xB3, 0xB8, 0xC0} {
		m[id] = 1
	}
	for _, id := range []int{0x89, 0xAA, 0xB5, 0xB6, 0xB9} {
		m[id] = 4
	}
	return m
}()

// jkFaults nach der Beschreibung des Herstellers. Das BSC deutet einige Bits
// anders; dort stehen beide Bedeutungen, bis es jemand an einem BMS prueft.
var jkFaults = [2][8]string{
	{"", "MOSFET Übertemperatur", "Laden: Überspannung", "Entladen: Unterspannung (oder Zelle Überspannung)",
		"Akku Übertemperatur (oder Zelle Unterspannung)", "Ladestrom zu hoch", "Entladestrom zu hoch",
		"Zellunterschied zu groß (oder Entladestrom zu hoch)"},
	{"Übertemperatur im Akkugehäuse", "Akku Untertemperatur", "Zelle Überspannung (oder Laden: Untertemperatur)",
		"Zelle Unterspannung", "Schutz 309_A", "Schutz 309_B", "", ""},
}

func jkDecode(data []byte, address int) (Pack, error) {
	p := Pack{Address: address}
	r := &reader{b: data}
	values := map[int]int{}
	for len(r.b) > 0 && r.err == nil {
		id := r.u8()
		if id == 0x79 {
			cells := &reader{b: r.take(r.u8())}
			for len(cells.b) >= 3 {
				cells.u8() // Zellnummer
				p.Cells = append(p.Cells, float64(cells.u16())/1000)
			}
			continue
		}
		n, known := jkSizes[id]
		if !known {
			break // Rest unlesbar, die Messwerte stehen weiter vorn
		}
		v := 0
		for _, b := range r.take(n) {
			v = v<<8 | int(b)
		}
		if n <= 4 {
			values[id] = v
		}
	}
	if r.err != nil {
		return p, r.err
	}
	for _, id := range []int{0x83, 0x84, 0x85} {
		if _, ok := values[id]; !ok {
			return p, errors.New("Spannung, Strom oder Ladestand fehlt in der Antwort")
		}
	}
	p.Voltage = float64(values[0x83]) / 100
	current := values[0x84]
	if version, ok := values[0xC0]; ok && version == 0 {
		p.Current = float64(10000-current) / 100
	} else if current&0x8000 != 0 {
		p.Current = float64(current&0x7FFF) / 100 // Laden
	} else {
		p.Current = float64(-current) / 100
	}
	p.SOC = float64(values[0x85])
	p.Cycles = values[0x87]
	// Das BMS nennt nur die eingestellte Kapazitaet in ganzen Ah.
	p.Full = float64(values[0xAA])
	p.Remaining = round(p.Full*p.SOC/100, 2)
	for i, name := range []string{"MOSFET", "Akku 1", "Akku 2"} {
		if v, ok := values[0x80+i]; ok {
			if v > 100 {
				v = 100 - v // 101 bis 140 stehen fuer -1 bis -40
			}
			p.Temps = append(p.Temps, Temp{name, float64(v)})
		}
	}
	faults := values[0x8B]
	if faults&1 != 0 {
		p.Warnings = []string{"Ladestand niedrig"}
	}
	p.Protections = append(bitNames(byte(faults), jkFaults[0]), bitNames(byte(faults>>8), jkFaults[1])...)
	if state, ok := values[0x8C]; ok {
		p.ChargeMOS, p.DischMOS = ptr(state&1 != 0), ptr(state&2 != 0)
	}
	return p, nil
}

// JKInverter ist das Modbus-Protokoll der JK-BMS der PB-Reihe ("Inverter
// BMS"). Uebernommen aus der BSC-Firmware (JkInverterBms.cpp), ergaenzt nach
// esphome-jk-bms, siehe LIZENZEN.md.
type JKInverter struct{}

func (JKInverter) ID() string                                       { return "jk-inverter" }
func (JKInverter) Name() string                                     { return "JK Inverter (PB-Reihe)" }
func (JKInverter) Baud() int                                        { return 115200 }
func (JKInverter) Tested() bool                                     { return false }
func (JKInverter) ReadSettings(context.Context, Bus, int) []Setting { return nil }

// Addresses beginnt bei 1. Mit Adresse 0 (alle DIP-Schalter aus) fragt das BMS
// selbst andere ab und antwortet nicht.
func (JKInverter) Addresses() []int { return addressRange(1, 15) }

func (JKInverter) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	// Die Registeradressen zaehlen Bytes, die Anzahl zaehlt Register.
	cells, err := modbusRead(ctx, bus, address, modbusHolding, 0x1200, 37)
	if err != nil {
		return nil, err
	}
	status, err := modbusRead(ctx, bus, address, modbusHolding, 0x128A, 28)
	if err != nil {
		return nil, fmt.Errorf("Messwerte: %w", err)
	}
	temps, err := modbusRead(ctx, bus, address, modbusHolding, 0x12F8, 3)
	if err != nil {
		return nil, fmt.Errorf("Temperaturen: %w", err)
	}
	p, err := jkInverterDecode(cells, status, temps, address)
	return []Pack{p}, err
}

var jkInverterFaults = [3][8]string{
	{"Leitungswiderstand zu hoch", "MOSFET Übertemperatur", "Zellenzahl stimmt nicht", "Strommessung gestört",
		"Zelle Überspannung", "Akku Überspannung", "Ladestrom zu hoch", "Kurzschluss beim Laden"},
	{"Laden: Übertemperatur", "Laden: Untertemperatur", "Interne Kommunikation gestört", "Zelle Unterspannung",
		"Akku Unterspannung", "Entladestrom zu hoch", "Kurzschluss beim Entladen", "Entladen: Übertemperatur"},
	{"Lade-MOSFET gestört", "Entlade-MOSFET gestört", "", "", "Entladen lässt sich nicht einschalten", "Akku zu warm", "", ""},
}

func jkInverterDecode(cells, status, temps []byte, address int) (Pack, error) {
	p := Pack{Address: address}
	c := &reader{b: cells}
	last := 0
	for i := 1; i <= 32; i++ {
		v := c.u16()
		if v > 0 {
			last = i
		}
		p.Cells = append(p.Cells, float64(v)/1000)
	}
	p.Cells = p.Cells[:last]

	r := &reader{b: status}
	tenth := func(name string, r *reader) {
		// Ein nicht angeschlossener Fuehler liefert unsinnige Werte.
		if v := float64(r.i16()) / 10; v > -60 && v < 200 {
			p.Temps = append(p.Temps, Temp{name, v})
		}
	}
	tenth("MOSFET", r)
	r.take(4)
	p.Voltage = round(float64(r.u32())/1000, 3)
	r.u32() // Leistung
	p.Current = round(float64(int32(r.u32()))/1000, 3)
	tenth("Zellen 1", r)
	tenth("Zellen 2", r)
	faults := r.u32()
	r.u16() // Ausgleichsstrom
	p.BalancerActive = ptr(r.u8() != 0)
	p.SOC = float64(r.u8())
	p.Remaining = float64(int32(r.u32())) / 1000
	p.Full = float64(r.u32()) / 1000
	p.Cycles = r.u32()
	r.u32() // insgesamt geladen
	p.SOH = ptr(float64(r.u8()))
	r.take(7)
	p.ChargeMOS, p.DischMOS = ptr(r.u8() > 0), ptr(r.u8() > 0)
	for i, names := range jkInverterFaults {
		p.Protections = append(p.Protections, bitNames(byte(faults>>(8*i)), names)...)
	}
	t := &reader{b: temps}
	for i := 3; i <= 5; i++ {
		tenth(fmt.Sprintf("Zellen %d", i), t)
	}
	return p, errors.Join(c.err, r.err, t.err)
}
