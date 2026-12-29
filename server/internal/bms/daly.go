package bms

import (
	"context"
	"fmt"
)

// Daly ist das serielle Protokoll der DALY-BMS (13 Bytes je Nachricht).
// Uebernommen aus der BSC-Firmware (DalyBms.cpp), siehe LIZENZEN.md. Gelesen
// wird nur das erste BMS (Platine 1).
type Daly struct{}

func (Daly) ID() string                                       { return "daly" }
func (Daly) Name() string                                     { return "DALY" }
func (Daly) Baud() int                                        { return 9600 }
func (Daly) Tested() bool                                     { return false }
func (Daly) Addresses() []int                                 { return []int{1} }
func (Daly) ReadSettings(context.Context, Bus, int) []Setting { return nil }

const (
	dalySize = 13
	dalyHost = 0x40 // Absender der Anfrage
)

func dalyChecksum(b []byte) byte {
	var sum byte
	for _, v := range b {
		sum += v
	}
	return sum
}

func dalyRequest(command byte) ([]byte, error) {
	if command < 0x90 || command > 0x98 {
		return nil, fmt.Errorf("Befehl %02X ist kein Lesebefehl und gesperrt", command)
	}
	f := make([]byte, dalySize)
	copy(f, []byte{0xA5, dalyHost, command, 8})
	f[12] = dalyChecksum(f[:12])
	return f, nil
}

// dalyAnswer liefert die Nutzdaten von count aufeinander folgenden Nachrichten.
// Bei mehreren steht vorn jeweils die laufende Nummer ab 1.
func dalyAnswer(buf []byte, command byte, count int) []byte {
	var out []byte
	for found := 0; len(buf) >= dalySize; {
		if buf[0] != 0xA5 || buf[1] == dalyHost || buf[2] != command || buf[3] != 8 || buf[12] != dalyChecksum(buf[:12]) ||
			count > 1 && int(buf[4]) != found+1 {
			buf = buf[1:]
			continue
		}
		out = append(out, buf[4:12]...)
		buf = buf[dalySize:]
		if found++; found == count {
			return out
		}
	}
	return nil
}

func dalyQuery(ctx context.Context, bus Bus, command byte, count int) ([]byte, error) {
	req, err := dalyRequest(command)
	if err != nil {
		return nil, err
	}
	var data []byte
	_, err = bus.Query(ctx, req, func(buf []byte) []byte {
		if data = dalyAnswer(buf, command, count); data == nil {
			return nil
		}
		return buf
	})
	return data, err
}

func (Daly) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	p := Pack{Address: address}
	cells, temps := 0, 0
	for _, step := range []struct {
		command byte
		what    string
		use     func(r *reader)
	}{
		{0x90, "Messwerte", func(r *reader) {
			p.Voltage = float64(r.u16()) / 10
			r.u16() // zweite Spannungsmessung, meist 0
			p.Current = float64(r.u16()-30000) / 10
			p.SOC = float64(r.u16()) / 10
		}},
		{0x93, "Schalter", func(r *reader) {
			r.u8() // Betriebsart
			p.ChargeMOS, p.DischMOS = ptr(r.u8() == 1), ptr(r.u8() == 1)
			r.u8()
			p.Remaining = float64(r.u32()) / 1000
		}},
		{0x94, "Status", func(r *reader) {
			cells, temps = r.u8(), r.u8()
			r.take(3) // Ladegeraet, Last, Ein- und Ausgaenge
			p.Cycles = r.u16()
		}},
		{0x97, "Ausgleich", func(r *reader) {
			var bits uint64
			for i := 0; i < 6; i++ {
				bits |= uint64(r.u8()) << (8 * i)
			}
			p.Balancing = bitNumbers(bits, 48)
		}},
		{0x98, "Warnungen", func(r *reader) { p.Warnings, p.Protections = dalyFaults(r.take(7)) }},
	} {
		data, err := dalyQuery(ctx, bus, step.command, 1)
		if err != nil {
			if step.command == 0x90 {
				return nil, err // vermutlich gar kein DALY-BMS am Bus
			}
			return nil, fmt.Errorf("%s: %w", step.what, err)
		}
		step.use(&reader{b: data})
	}
	if cells < 1 || cells > 48 || temps > 16 {
		return nil, fmt.Errorf("BMS meldet %d Zellen und %d Temperaturfühler", cells, temps)
	}
	data, err := dalyQuery(ctx, bus, 0x95, (cells+2)/3)
	if err != nil {
		return nil, fmt.Errorf("Zellen: %w", err)
	}
	for i := 0; i < cells; i++ {
		at := i/3*8 + 1 + i%3*2
		p.Cells = append(p.Cells, float64(int(data[at])<<8|int(data[at+1]))/1000)
	}
	if temps > 0 {
		if data, err = dalyQuery(ctx, bus, 0x96, (temps+6)/7); err != nil {
			return nil, fmt.Errorf("Temperaturen: %w", err)
		}
		for i := 0; i < temps; i++ {
			p.Temps = append(p.Temps, Temp{fmt.Sprintf("Fühler %d", i+1), float64(int(data[i/7*8+1+i%7]) - 40)})
		}
	}
	return []Pack{p}, nil
}

// Die ersten vier Bytes haben je Meldung zwei Bits: Stufe 1 warnt nur, bei
// Stufe 2 schaltet das BMS in der Regel ab.
var dalyLevels = [4][4]string{
	{"Zelle Überspannung", "Zelle Unterspannung", "Akku Überspannung", "Akku Unterspannung"},
	{"Laden: Übertemperatur", "Laden: Untertemperatur", "Entladen: Übertemperatur", "Entladen: Untertemperatur"},
	{"Ladestrom zu hoch", "Entladestrom zu hoch", "Ladestand zu hoch", "Ladestand zu niedrig"},
	{"Zellunterschied zu groß", "Temperaturunterschied zu groß", "", ""},
}

var dalyErrors = [3][8]string{
	{"Lade-MOSFET zu warm", "Entlade-MOSFET zu warm", "Fühler am Lade-MOSFET gestört", "Fühler am Entlade-MOSFET gestört",
		"Lade-MOSFET schaltet nicht ab", "Entlade-MOSFET schaltet nicht ab", "Lade-MOSFET schaltet nicht ein", "Entlade-MOSFET schaltet nicht ein"},
	{"Messchip gestört", "Zellmessung ausgefallen", "Temperaturfühler gestört", "Speicher (EEPROM) gestört",
		"Uhr gestört", "Vorladen fehlgeschlagen", "Kommunikation gestört", "Interne Kommunikation gestört"},
	{"Strommessung gestört", "Spannungsmessung gestört", "Kurzschluss", "Laden gesperrt, Spannung zu niedrig", "", "", "", ""},
}

func dalyFaults(b []byte) (warnings, protections []string) {
	for i, names := range dalyLevels {
		for n, name := range names {
			if name == "" {
				continue
			}
			switch level := b[i] >> (2 * n) & 3; {
			case level&2 != 0:
				protections = append(protections, name)
			case level == 1:
				warnings = append(warnings, name)
			}
		}
	}
	for i, names := range dalyErrors {
		protections = append(protections, bitNames(b[4+i], names)...)
	}
	return warnings, protections
}
