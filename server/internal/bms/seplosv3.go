package bms

import (
	"context"
	"errors"
	"fmt"
)

// SeplosV3 ist das Modbus-Protokoll der Seplos-BMS 3.0. Uebernommen aus der
// BSC-Firmware (SeplosBmsV3.cpp), ergaenzt nach der Beschreibung von Seplos
// bei esphome-seplos-bms, siehe LIZENZEN.md.
type SeplosV3 struct{}

func (SeplosV3) ID() string                                       { return "seplos-v3" }
func (SeplosV3) Name() string                                     { return "Seplos V3" }
func (SeplosV3) Baud() int                                        { return 19200 }
func (SeplosV3) Tested() bool                                     { return false }
func (SeplosV3) Addresses() []int                                 { return addressRange(0, 15) }
func (SeplosV3) ReadSettings(context.Context, Bus, int) []Setting { return nil }

func (SeplosV3) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	pack, err := modbusRead(ctx, bus, address, modbusInput, 0x1000, 18)
	if err != nil {
		return nil, err
	}
	cells, err := modbusRead(ctx, bus, address, modbusInput, 0x1100, 26)
	if err != nil {
		return nil, fmt.Errorf("Zellen: %w", err)
	}
	events, err := modbusRead(ctx, bus, address, modbusCoils, 0x1200, 0x90)
	if err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	p, err := seplosV3Decode(pack, cells, events, address)
	return []Pack{p}, err
}

// Meldungen nach Nummer des Bytes in den Schaltern ab 0x1200.
var seplosV3Events = map[int]faultByte{
	9:  voltageFaults,
	10: temperatureFaults,
	11: {0x2A, [8]string{"Umgebung warm", "Umgebung zu warm", "Umgebung kalt", "Umgebung zu kalt",
		"MOSFET warm", "MOSFET Übertemperatur", "", ""}}, // Bit 6: Heizung laeuft
	12: {0x76, [8]string{"Ladestrom hoch", "Ladestrom zu hoch", "Ladestrom zu hoch (Stufe 2)", "Entladestrom hoch",
		"Entladestrom zu hoch", "Entladestrom zu hoch (Stufe 2)", "Kurzschluss", ""}},
	13: {0xFF, [8]string{"Gesperrt nach Kurzschluss", "", "Gesperrt nach Ladestrom", "Gesperrt nach Entladestrom", "", "", "", ""}},
	14: {0x08, [8]string{"", "", "Ladestand niedrig", "Ladestand zu niedrig", "Zellunterschied groß", "", "", ""}},
	17: {0xFF, [8]string{"Temperaturfühler gestört", "Messchip gestört", "Lade-MOSFET gestört", "Entlade-MOSFET gestört",
		"Zelle gestört", "Leitung unterbrochen", "Schalter gestört", "Aerosol-Alarm"}},
}

func seplosV3Decode(pack, cells, events []byte, address int) (Pack, error) {
	p := Pack{Address: address}
	r := &reader{b: pack}
	p.Voltage = float64(r.u16()) / 100
	// Bei Platinen ab 300 A zaehlt der Strom laut Seplos in 0,1 A. Woran man
	// sie erkennt, ist nicht beschrieben.
	p.Current = float64(r.i16()) / 100
	p.Remaining = float64(r.u16()) / 100
	p.Full = float64(r.u16()) / 100
	r.u16() // insgesamt entladen
	p.SOC = float64(r.u16()) / 10
	p.SOH = ptr(float64(r.u16()) / 10)
	p.Cycles = r.u16()
	r.take(14) // Mittel- und Grenzwerte
	p.MaxDisch = ptr(float64(r.u16()))
	p.MaxCharge = ptr(float64(r.u16()))

	c := &reader{b: cells}
	last := 0
	for i := 1; i <= 16; i++ {
		v := c.u16()
		if v > 0 {
			last = i
		}
		p.Cells = append(p.Cells, float64(v)/1000)
	}
	p.Cells = p.Cells[:last]
	for i := 1; i <= 4; i++ {
		p.Temps = append(p.Temps, Temp{fmt.Sprintf("Zellen %d", i), c.temp()})
	}
	c.take(8) // unbenutzt
	p.Temps = append(p.Temps, Temp{"Umgebung", c.temp()}, Temp{"MOSFET", c.temp()})

	if len(events) < 18 {
		return p, errShort
	}
	p.Balancing = bitNumbers(uint64(events[6])|uint64(events[7])<<8, 16)
	for i, v := range events {
		seplosV3Events[i].add(&p, v)
	}
	p.DischMOS, p.ChargeMOS = ptr(events[15]&1 != 0), ptr(events[15]&2 != 0)
	return p, errors.Join(r.err, c.err)
}
