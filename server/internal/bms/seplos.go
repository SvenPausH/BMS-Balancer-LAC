package bms

import (
	"bytes"
	"context"
	"fmt"
)

// Seplos ist das ASCII-Protokoll V2.0 der Seplos-BMS (Kopf "~20"). Es ist mit
// PACE verwandt. Uebernommen aus der BSC-Firmware (SeplosBms.cpp), siehe
// LIZENZEN.md.
type Seplos struct{}

func (Seplos) ID() string                                       { return "seplos" }
func (Seplos) Name() string                                     { return "Seplos (V2)" }
func (Seplos) Baud() int                                        { return 19200 }
func (Seplos) Tested() bool                                     { return false }
func (Seplos) Addresses() []int                                 { return addressRange(0, 15) }
func (Seplos) ReadSettings(context.Context, Bus, int) []Setting { return nil }

// Sylcin spricht fast dasselbe Protokoll in Version 5.2 (Kopf "~52").
// Uebernommen aus der BSC-Firmware (SylcinBms.cpp), siehe LIZENZEN.md.
type Sylcin struct{}

func (Sylcin) ID() string                                       { return "sylcin" }
func (Sylcin) Name() string                                     { return "Sylcin" }
func (Sylcin) Baud() int                                        { return 9600 }
func (Sylcin) Tested() bool                                     { return false }
func (Sylcin) Addresses() []int                                 { return addressRange(1, 15) }
func (Sylcin) ReadSettings(context.Context, Bus, int) []Setting { return nil }

func seplosRequest(version byte, address int, cid2 byte) ([]byte, error) {
	if cid2 != 0x42 && cid2 != 0x44 {
		return nil, fmt.Errorf("Befehl %02X ist kein Lesebefehl und gesperrt", cid2)
	}
	body := fmt.Sprintf("%02X%02X46%02XE002%02X", version, address, cid2, address)
	return []byte(fmt.Sprintf("~%s%04X\r", body, paceChecksum([]byte(body)))), nil
}

// seplosAnswer sucht die Antwort dieses Akkus. Ein Echo der Anfrage oder die
// Antwort eines anderen Akkus zaehlt nicht.
func seplosAnswer(buf []byte, version byte, address int) []byte {
	head := fmt.Sprintf("~%02X%02X46", version, address)
	for {
		f := paceExtract(buf)
		if f == nil {
			return nil
		}
		if code := string(f[7:9]); string(f[:7]) == head && code != "42" && code != "44" {
			return f
		}
		buf = buf[bytes.Index(buf, f)+len(f):]
	}
}

var seplosCodes = map[byte]string{
	1: "falsche Protokollversion", 2: "Prüfsumme falsch", 3: "Längenprüfung falsch",
	4: "Befehl unbekannt", 5: "Format falsch", 6: "Daten ungültig",
}

func seplosQuery(ctx context.Context, bus Bus, version byte, address int, cid2 byte) ([]byte, error) {
	req, err := seplosRequest(version, address, cid2)
	if err != nil {
		return nil, err
	}
	f, err := bus.Query(ctx, req, func(buf []byte) []byte { return seplosAnswer(buf, version, address) })
	if err != nil {
		return nil, err
	}
	data, err := pacePayload(f)
	if err != nil {
		var code byte
		if _, scanErr := fmt.Sscanf(string(f[7:9]), "%02X", &code); scanErr == nil && seplosCodes[code] != "" {
			err = fmt.Errorf("%w: %s", err, seplosCodes[code])
		}
		return nil, err
	}
	return data, nil
}

// seplosRead fragt erst die Messwerte, dann die Warnungen ab.
func seplosRead(ctx context.Context, bus Bus, version byte, address int,
	analog func([]byte, *Pack) error, alarms func([]byte, *Pack) error) ([]Pack, error) {
	p := Pack{Address: address}
	data, err := seplosQuery(ctx, bus, version, address, 0x42)
	if err != nil {
		return nil, err
	}
	if err := analog(data, &p); err != nil {
		return nil, fmt.Errorf("Messwerte: %w", err)
	}
	if data, err = seplosQuery(ctx, bus, version, address, 0x44); err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	if err := alarms(data, &p); err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	return []Pack{p}, nil
}

func (Seplos) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	return seplosRead(ctx, bus, 0x20, address, seplosAnalog, seplosAlarms)
}

func (Sylcin) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	return seplosRead(ctx, bus, 0x52, address, sylcinAnalog, sylcinAlarms)
}

func readCells(r *reader, p *Pack) {
	for n := r.u8(); n > 0 && r.err == nil; n-- {
		p.Cells = append(p.Cells, float64(r.u16())/1000)
	}
}

func seplosAnalog(data []byte, p *Pack) error {
	r := &reader{b: data}
	r.take(2) // Datenkennung, Akkugruppe
	readCells(r, p)
	for i, n := 1, r.u8(); i <= n && r.err == nil; i++ {
		name := fmt.Sprintf("Zellen %d", i)
		if n == 6 && i == 5 {
			name = "Umgebung"
		} else if n == 6 && i == 6 {
			name = "MOSFET"
		}
		p.Temps = append(p.Temps, Temp{name, r.temp()})
	}
	p.Current = float64(r.i16()) / 100
	p.Voltage = float64(r.u16()) / 100
	p.Remaining = float64(r.u16()) / 100
	r.u8() // Anzahl eigener Werte
	p.Full = float64(r.u16()) / 100
	p.SOC = float64(r.u16()) / 10
	p.Design = float64(r.u16()) / 100
	if len(r.b) >= 2 { // aeltere Fassungen enden frueher
		p.Cycles = r.u16()
	}
	if len(r.b) >= 2 {
		p.SOH = ptr(float64(r.u16()) / 10)
	}
	return r.err
}

// faultByte beschreibt acht Meldungsbits. Bits in protects sind ausgeloester
// Schutz oder Defekte, die uebrigen nur Warnungen.
type faultByte struct {
	protects byte
	names    [8]string
}

func (f faultByte) add(p *Pack, value byte) {
	p.Protections = append(p.Protections, bitNames(value&f.protects, f.names)...)
	p.Warnings = append(p.Warnings, bitNames(value&^f.protects, f.names)...)
}

var (
	voltageFaults = faultByte{0xAA, [8]string{"Zelle Spannung hoch", "Zelle Überspannung", "Zelle Spannung niedrig", "Zelle Unterspannung",
		"Akku Spannung hoch", "Akku Überspannung", "Akku Spannung niedrig", "Akku Unterspannung"}}
	temperatureFaults = faultByte{0xAA, [8]string{"Laden: Temperatur hoch", "Laden: Übertemperatur", "Laden: Temperatur niedrig", "Laden: Untertemperatur",
		"Entladen: Temperatur hoch", "Entladen: Übertemperatur", "Entladen: Temperatur niedrig", "Entladen: Untertemperatur"}}

	seplosEvents = [6]faultByte{
		{0xFF, [8]string{"Spannungsmessung gestört", "Temperaturmessung gestört", "Strommessung gestört", "Schalter gestört",
			"Zellunterschied zu groß", "Lade-MOSFET gestört", "Entlade-MOSFET gestört", "Strombegrenzung gestört"}},
		voltageFaults,
		temperatureFaults,
		{0x9A, [8]string{"Umgebung warm", "Umgebung zu warm", "Umgebung kalt", "Umgebung zu kalt",
			"MOSFET Übertemperatur", "MOSFET warm", "", "Zweite Schutzstufe ausgelöst"}}, // Bit 6: Heizung laeuft
		{0xFA, [8]string{"Ladestrom hoch", "Ladestrom zu hoch", "Entladestrom hoch", "Entladestrom zu hoch",
			"Stromspitze zu hoch", "Kurzschluss", "Gesperrt nach Stromspitze", "Gesperrt nach Kurzschluss"}},
		{0xF9, [8]string{"Ladespannung zu hoch", "", "Ladestand niedrig", "Ladestand zu niedrig",
			"Laden gesperrt, Zelle zu leer", "Ausgang verpolt", "Ausgang gestört", ""}}, // Bit 1: wartet auf Nachladen
	}
	seplosEvent8 = faultByte{0xFF, [8]string{"Speicher (EEPROM) gestört", "Uhr gestört", "Spannung nicht kalibriert",
		"Strom nicht kalibriert", "Nullpunkt nicht kalibriert", "", "", ""}}
)

func seplosAlarms(data []byte, p *Pack) error {
	r := &reader{b: data}
	r.take(2)      // Datenkennung, Akkugruppe
	r.take(r.u8()) // je Zelle, steckt auch in den Ereignissen
	r.take(r.u8()) // je Temperaturfuehler
	r.take(3)      // Strom, Spannung, Anzahl der folgenden Bytes
	events := r.take(6)
	state := r.u8()
	balance := r.take(2)
	r.take(4) // Betriebsart, Leitungsbruch, Ladepause
	event8 := byte(r.u8())
	if r.err != nil {
		return r.err
	}
	for i, f := range seplosEvents {
		f.add(p, events[i])
	}
	seplosEvent8.add(p, event8)
	p.DischMOS, p.ChargeMOS = ptr(state&1 != 0), ptr(state&2 != 0)
	p.Balancing = bitNumbers(uint64(balance[0])|uint64(balance[1])<<8, 16)
	return nil
}

func sylcinAnalog(data []byte, p *Pack) error {
	r := &reader{b: data}
	r.u8() // Akkunummer
	readCells(r, p)
	for i, n := 1, r.u8(); i <= n && r.err == nil; i++ {
		p.Temps = append(p.Temps, Temp{fmt.Sprintf("Fühler %d", i), float64(r.u16() - 40)})
	}
	p.Current = float64(r.i16()) / 100
	p.Voltage = float64(r.u16()) / 100
	p.Remaining = float64(r.u16()) / 100
	r.u8() // Anzahl eigener Werte
	p.Full = float64(r.u16()) / 100
	p.Cycles = r.u16()
	p.SOC = float64(r.u8())
	p.SOH = ptr(float64(r.u8()))
	return r.err
}

// Meldungen nach Nummer des Bytes; die uebrigen sind Zustaende oder unbekannt.
var sylcinEvents = map[int]faultByte{
	0: {0, [8]string{"Zelle Spannung hoch", "Zelle Spannung niedrig", "Akku Spannung hoch", "Akku Spannung niedrig",
		"Ladestrom hoch", "Entladestrom hoch", "Zellunterschied groß", "Zellunterschied groß"}},
	1: {0xFF, [8]string{"Zelle Überspannung", "Zelle Unterspannung", "Akku Überspannung", "Akku Unterspannung",
		"Ladestrom zu hoch", "Entladestrom zu hoch", "Entladestrom zu hoch (Stufe 2)", "Kurzschluss"}},
	2: {0, [8]string{"Laden: Temperatur hoch", "Laden: Temperatur niedrig", "Entladen: Temperatur hoch", "Entladen: Temperatur niedrig",
		"Umgebung warm", "Umgebung kalt", "MOSFET warm", "MOSFET kalt"}},
	3: {0xFF, [8]string{"Laden: Übertemperatur", "Laden: Untertemperatur", "Entladen: Übertemperatur", "Entladen: Untertemperatur",
		"Umgebung zu warm", "Umgebung zu kalt", "MOSFET Übertemperatur", "MOSFET Untertemperatur"}},
	4: {0x0D, [8]string{"Ladegerät verpolt", "Ladestand niedrig", "Lade-MOSFET gestört", "Entlade-MOSFET gestört",
		"Zelle warm", "Zelle kalt", "", ""}},
	13: {0xFF, [8]string{"Entlade-MOSFET gestört", "Lade-MOSFET gestört", "Messchip gestört", "Uhr gestört",
		"Flash-Speicher gestört", "Speicher (EEPROM) gestört", "", ""}},
	14: {0xFF, [8]string{"", "", "Zelle gestört", "Temperaturfühler gestört", "Lagesensor gestört", "", "", ""}},
}

func sylcinAlarms(data []byte, p *Pack) error {
	r := &reader{b: data}
	r.u8()         // Akkunummer
	r.take(r.u8()) // je Zelle
	r.take(r.u8()) // je Temperaturfuehler
	r.take(4)      // Strom, Spannung, Kurzschluss, Anzahl Kurzschluesse
	events := r.take(r.u8())
	if r.err != nil {
		return r.err
	}
	if len(events) < 6 {
		return errShort
	}
	for i, v := range events {
		sylcinEvents[i].add(p, v)
	}
	p.DischMOS, p.ChargeMOS = ptr(events[5]&1 != 0), ptr(events[5]&2 != 0)
	return nil
}
