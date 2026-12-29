// Package neey liest und konfiguriert Neey-/Heltec-Balancer (GW-24S4EB, EK-24S4EB, EK-24S10EB,
// EK-B24S8E200A). Feldaufbau nach github.com/syssi/esphome-jk-bms (Apache-2.0).
package neey

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
)

// Lesebefehle. Schreiben geht nur ueber WriteRequest.
const (
	CmdDeviceInfo = 0x01
	CmdCellInfo   = 0x02
	CmdSettings   = 0x04
)

// Request baut einen 20 Byte langen Lesebefehl.
func Request(command byte) ([]byte, error) {
	if command != CmdDeviceInfo && command != CmdCellInfo && command != CmdSettings {
		return nil, fmt.Errorf("Befehl %02X ist kein Lesebefehl und gesperrt", command)
	}
	f := make([]byte, 20)
	copy(f, []byte{0xAA, 0x55, 0x11, 0x01, command, 0x00, 0x14, 0x00})
	f[18] = checksum(f[:18])
	f[19] = 0xFF
	return f, nil
}

func checksum(b []byte) byte {
	var s byte
	for _, v := range b {
		s += v
	}
	return s
}

// Assembler setzt die Bluetooth-Teilstuecke zu vollstaendigen Rahmen zusammen.
type Assembler struct{ buf []byte }

// Add nimmt ein Teilstueck auf und liefert alle fertigen, gueltigen Rahmen.
func (a *Assembler) Add(chunk []byte) [][]byte {
	a.buf = append(a.buf, chunk...)
	var frames [][]byte
	for {
		i := bytes.Index(a.buf, []byte{0x55, 0xAA, 0x11})
		if i < 0 {
			if len(a.buf) > 2 {
				a.buf = append([]byte(nil), a.buf[len(a.buf)-2:]...)
			}
			return frames
		}
		a.buf = a.buf[i:]
		if len(a.buf) < 8 {
			return frames
		}
		n := int(binary.LittleEndian.Uint16(a.buf[6:]))
		if n < 20 || n > 300 {
			a.buf = a.buf[2:]
			continue
		}
		if len(a.buf) < n {
			return frames
		}
		if a.buf[n-1] != 0xFF || a.buf[n-2] != checksum(a.buf[:n-2]) {
			a.buf = a.buf[2:]
			continue
		}
		frames = append(frames, append([]byte(nil), a.buf[:n]...))
		a.buf = a.buf[n:]
	}
}

// Info sind die Geraetedaten.
type Info struct {
	Model    string `json:"model"`
	Hardware string `json:"hardware"`
	Software string `json:"software"`
	Protocol string `json:"protocol"`
	Date     string `json:"date"`
	PowerOns uint32 `json:"power_ons"`
	Runtime  uint32 `json:"runtime_s"`
}

// Cells sind die Messwerte.
type Cells struct {
	Voltages    []float64 `json:"voltages"`    // V
	Resistances []float64 `json:"resistances"` // Ohm
	Total       float64   `json:"total"`       // V
	Status      string    `json:"status"`
	Balancing   bool      `json:"balancing"`
	Current     float64   `json:"current"` // A
	Temps       []float64 `json:"temps"`   // Grad C
	Errors      []string  `json:"errors"`
	Uptime      *uint32   `json:"uptime_s"` // seit dem letzten Einschalten, RunTime in der App
}

// Settings sind die am Balancer eingestellten Werte.
type Settings struct {
	Enabled      bool     `json:"enabled"`
	CellCount    int      `json:"cell_count"`
	Trigger      float64  `json:"trigger_v"`
	StopDiff     *float64 `json:"stop_diff_v"`
	MaxCurrent   float64  `json:"max_current_a"`
	StartVoltage float64  `json:"start_v"`
	SleepVoltage float64  `json:"sleep_v"`
	Capacity     float64  `json:"capacity_ah"`
	BatteryType  string   `json:"battery_type"`
	Buzzer       string   `json:"buzzer"`
}

var status = []string{"Unbekannt", "Zellenzahl falsch", "Leitungstest läuft", "Leitungswiderstand zu hoch",
	"Systemtest fertig", "Balanciert", "Balancing fertig", "Spannung zu niedrig", "Übertemperatur",
	"Gerätefehler", "Gestoppt: Akkuspannung niedrig", "Gestoppt: Temperatur zu hoch", "Selbsttest fertig"}

func lookup(names []string, i byte) string {
	if int(i) < len(names) {
		return names[i]
	}
	return fmt.Sprintf("Unbekannt (%d)", i)
}

func f32(b []byte, at int) float64 {
	v := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[at:])))
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10000) / 10000
}

func text(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(bytes.ToValidUTF8(b, []byte("?")))
}

// DecodeInfo entschluesselt einen Rahmen mit CmdDeviceInfo.
func DecodeInfo(f []byte) (Info, error) {
	if len(f) != 100 {
		return Info{}, fmt.Errorf("Geräteinfo hat %d statt 100 Bytes", len(f))
	}
	return Info{
		Model: text(f[8:24]), Hardware: text(f[24:32]), Software: text(f[32:40]),
		Protocol: text(f[40:48]), Date: text(f[48:56]),
		PowerOns: binary.LittleEndian.Uint32(f[56:]), Runtime: binary.LittleEndian.Uint32(f[60:]),
	}, nil
}

// DecodeCells entschluesselt einen Rahmen mit CmdCellInfo. newLayout gilt fuer
// Geraete, deren Einstellungsrahmen 150 Bytes lang ist (Software 2.0).
func DecodeCells(f []byte, newLayout bool) (Cells, error) {
	if len(f) != 300 {
		return Cells{}, fmt.Errorf("Messwerte haben %d statt 300 Bytes", len(f))
	}
	var c Cells
	last := 0
	for i := 0; i < 24; i++ {
		v, r := f32(f, 9+4*i), f32(f, 105+4*i)
		c.Voltages = append(c.Voltages, v)
		c.Resistances = append(c.Resistances, r)
		if v > 0 {
			last = i + 1
		}
	}
	c.Voltages, c.Resistances = c.Voltages[:last], c.Resistances[:last]
	c.Total = f32(f, 201)
	c.Status = lookup(status, f[216])
	c.Balancing = f[216] == 5
	currentAt, temps, faults := 217, []int{221, 225}, 229
	if newLayout {
		currentAt, temps, faults = 218, []int{226, 230, 234, 238}, 266
	}
	if !newLayout {
		uptime := binary.LittleEndian.Uint32(f[254:])
		c.Uptime = &uptime
	}
	c.Current = f32(f, currentAt)
	for _, at := range temps {
		c.Temps = append(c.Temps, f32(f, at))
	}
	for g, name := range []string{"nicht erkannt", "Überspannung", "Unterspannung", "verpolt", "Leitungswiderstand zu hoch"} {
		b := f[faults+3*g:]
		mask := uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
		for i := 0; i < last; i++ {
			if mask&(1<<i) != 0 {
				c.Errors = append(c.Errors, fmt.Sprintf("Zelle %d %s", i+1, name))
			}
		}
	}
	for i, name := range []string{"Übertemperatur", "Ladefehler", "Entladefehler"} {
		if f[faults+15+i] != 0 {
			c.Errors = append(c.Errors, name)
		}
	}
	return c, nil
}

// DecodeSettings entschluesselt einen Rahmen mit CmdSettings.
func DecodeSettings(f []byte) (s Settings, newLayout bool, err error) {
	switch len(f) {
	case 100:
		return Settings{
			CellCount: int(f[8]), Trigger: f32(f, 9), MaxCurrent: f32(f, 13), SleepVoltage: f32(f, 17),
			Enabled: f[21] != 0, Buzzer: lookup(buzzerModes, f[22]), BatteryType: lookup(batteryTypes, f[23]),
			Capacity: float64(binary.LittleEndian.Uint32(f[24:])), StartVoltage: f32(f, 28),
			StopDiff: stopDiff(f32(f, 33)),
		}, false, nil
	case 150:
		return Settings{
			CellCount: int(f[9]), Capacity: f32(f, 10), Trigger: f32(f, 14), SleepVoltage: f32(f, 22),
			StartVoltage: f32(f, 26), MaxCurrent: f32(f, 30), Enabled: f[126] != 0,
			Buzzer: lookup(buzzerModes, f[127]),
			// Die Kodierung des Akkutyps ist bei diesem Modell nicht gesichert.
			BatteryType: fmt.Sprintf("Code %d", f[128]),
		}, true, nil
	}
	return Settings{}, false, fmt.Errorf("Einstellungen haben unerwartete Länge %d", len(f))
}

func stopDiff(v float64) *float64 { return &v }
