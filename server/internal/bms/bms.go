// Package bms enthaelt die Treiber fuer Batterie-Management-Systeme.
//
// Jedes BMS-Protokoll ist ein eigener Treiber. Ein neues BMS braucht nur eine
// weitere Datei, die Driver erfuellt, und einen Eintrag in Drivers.
package bms

import (
	"context"
	"errors"
)

// Bus fragt ein Geraet am RS485 ab. extract prueft, ob buf bereits eine
// vollstaendige Antwort enthaelt, und liefert sie dann zurueck.
type Bus interface {
	Query(ctx context.Context, request []byte, extract func(buf []byte) []byte) ([]byte, error)
}

// Pack sind die Messwerte eines Akkus.
type Pack struct {
	Address   int       `json:"address"`
	Voltage   float64   `json:"voltage"`      // V
	Current   float64   `json:"current"`      // A, mit Vorzeichen des BMS
	SOC       float64   `json:"soc"`          // %
	SOH       *float64  `json:"soh"`          // %
	Remaining float64   `json:"remaining_ah"` // Ah
	Full      float64   `json:"full_ah"`
	Design    float64   `json:"design_ah"`
	Cycles    int       `json:"cycles"`
	Cells     []float64 `json:"cells"` // V
	Temps     []Temp    `json:"temps"`
	ChargeMOS *bool     `json:"charge_mos"`
	DischMOS  *bool     `json:"discharge_mos"`
	MaxCharge *float64  `json:"max_charge_a"`
	MaxDisch  *float64  `json:"max_discharge_a"`
	Balancing []int     `json:"balancing"` // Zellnummern ab 1
	// Manche BMS melden nur, ob sie gerade ausgleichen, nicht welche Zellen.
	BalancerActive *bool `json:"balancer_active,omitempty"`

	Protections []string `json:"protections"`
	Warnings    []string `json:"warnings"`
}

// Temp ist ein benannter Temperaturfuehler in Grad Celsius.
type Temp struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// Setting ist ein gelesener Einstellungsblock.
type Setting struct {
	Code   string  `json:"code"`
	Name   string  `json:"name"`
	Raw    string  `json:"raw"`
	Error  string  `json:"error,omitempty"`
	Values []Value `json:"values,omitempty"`
	Note   string  `json:"note,omitempty"` // was ueber den Aufbau bekannt ist

	Edits  []Edit `json:"edits,omitempty"`  // was sich jetzt aendern laesst
	Clock  bool   `json:"clock,omitempty"`  // Uhr, die sich stellen laesst
	Locked string `json:"locked,omitempty"` // warum ein aenderbarer Block noch gesperrt ist
}

// Value ist ein entschluesselter Einzelwert einer Einstellung.
type Value struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Identifier ist ein Treiber, der die Seriennummer eines BMS lesen kann. Leer
// heisst: Im BMS steht keine.
type Identifier interface {
	Identify(ctx context.Context, bus Bus, address int) (string, error)
}

// SettingsDecoder entschluesselt gespeicherte Rohdaten der Einstellungen.
type SettingsDecoder interface {
	DecodeSettings(list []Setting)
}

// Driver liest ein BMS-Protokoll. Treiber duerfen nur Lesebefehle senden.
type Driver interface {
	ID() string
	Name() string
	Baud() int    // noetige Einstellung im ESP32
	Tested() bool // an echter Hardware bestaetigt
	Addresses() []int
	Read(ctx context.Context, bus Bus, address int) ([]Pack, error)
	ReadSettings(ctx context.Context, bus Bus, address int) []Setting
}

// Drivers sind alle bekannten Protokolle.
var Drivers = []Driver{RN{}, PACE{}, JBD{}, JK{}, JKInverter{}, Seplos{}, SeplosV3{}, Daly{}, Sylcin{}, Pylontech{}, PylontechConsole{}}

// AutoDrivers probiert die Suche der Reihe nach durch, wenn kein BMS ausgewaehlt
// ist. Die anderen brauchen meist eine andere Baudrate und kosten nur Zeit.
var AutoDrivers = []Driver{RN{}, PACE{}}

// ByID liefert den Treiber mit der Kennung id oder nil.
func ByID(id string) Driver {
	for _, d := range Drivers {
		if d.ID() == id {
			return d
		}
	}
	return nil
}

var errShort = errors.New("Antwort zu kurz")

// reader liest Big-Endian-Werte; nach einem Ueberlauf ist err gesetzt.
type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil || len(r.b) < n {
		r.err = errShort
		return make([]byte, n)
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) u8() int { return int(r.take(1)[0]) }
func (r *reader) u16() int {
	b := r.take(2)
	return int(b[0])<<8 | int(b[1])
}
func (r *reader) i16() int { return int(int16(r.u16())) }
func (r *reader) u32() int {
	hi := r.u16()
	return hi<<16 | r.u16()
}
func (r *reader) temp() float64 { return round(float64(r.u16()-2731)/10, 1) }

func round(v float64, digits int) float64 {
	p := 1.0
	for i := 0; i < digits; i++ {
		p *= 10
	}
	if v < 0 {
		return float64(int64(v*p-0.5)) / p
	}
	return float64(int64(v*p+0.5)) / p
}

func addressRange(first, last int) []int {
	var out []int
	for a := first; a <= last; a++ {
		out = append(out, a)
	}
	return out
}

// bitNumbers liefert die Nummern der gesetzten Bits, ab 1 gezaehlt.
func bitNumbers(bits uint64, count int) []int {
	var out []int
	for i := 0; i < count; i++ {
		if bits&(1<<i) != 0 {
			out = append(out, i+1)
		}
	}
	return out
}

func bitNames(value byte, names [8]string) []string {
	var out []string
	for i, n := range names {
		if value&(1<<i) != 0 && n != "" {
			out = append(out, n)
		}
	}
	return out
}

// warningText uebersetzt die Warncodes, die beide Protokolle gleich nutzen.
func warningText(what string, code int) []string {
	switch code {
	case 0:
		return nil
	case 1:
		return []string{what + " zu niedrig"}
	case 2:
		return []string{what + " zu hoch"}
	}
	return []string{what + ": sonstige Warnung"}
}

func ptr[T any](v T) *T { return &v }
