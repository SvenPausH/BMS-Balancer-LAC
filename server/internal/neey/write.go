package neey

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"
)

// cmdWrite schreibt ein Register. Aufbau und Register nach einem Mitschnitt der
// Hersteller-App und github.com/syssi/esphome-jk-bms (Apache-2.0).
const cmdWrite = 0x05

var (
	batteryTypes = []string{"Unbekannt", "NCM", "LFP", "LTO", "PbAc"}
	buzzerModes  = []string{"Unbekannt", "Aus", "Einmal", "Regelmäßig"}
)

// Field beschreibt eine aenderbare Einstellung.
type Field struct {
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Unit    string   `json:"unit"`
	Min     float64  `json:"min"`
	Max     float64  `json:"max"`
	Digits  int      `json:"digits"`
	Options []string `json:"options,omitempty"` // Auswahl, der Wert ist die Stelle in der Liste

	register byte
	integer  bool
}

// Values sind die Einstellungen als Zahlen, je Field.Key.
type Values map[string]float64

// Fields liefert die aenderbaren Einstellungen eines Geraets mit ihren Grenzen.
func Fields(info Info, s Settings, newLayout bool) ([]Field, error) {
	maxCurrent := 0.0
	switch {
	case newLayout:
	case strings.HasSuffix(info.Model, "-24S4EB"):
		maxCurrent = 4
	case strings.HasSuffix(info.Model, "-24S10EB"):
		maxCurrent = 10
	}
	if maxCurrent == 0 {
		return nil, fmt.Errorf("das Modell %q kann dieses Programm bisher nur lesen", info.Model)
	}
	fields := []Field{
		{Key: "enabled", Name: "Ausgleich (Equalizing)", Max: 1, Options: []string{"ausgeschaltet", "eingeschaltet"}, register: 0x0D, integer: true},
		{Key: "cell_count", Name: "Zellen (Qty)", Min: 2, Max: 24, register: 0x01, integer: true},
		{Key: "trigger_v", Name: "Startdifferenz (Startup DifVol)", Unit: "V", Min: .001, Max: 1, Digits: 3, register: 0x02},
		{Key: "stop_diff_v", Name: "Stoppdifferenz (Stop DifVol)", Unit: "V", Min: .001, Max: 1, Digits: 3, register: 0x1A},
		{Key: "max_current_a", Name: "Max. Strom (Max EquCur)", Unit: "A", Min: 1, Max: maxCurrent, Digits: 3, register: 0x03},
		{Key: "sleep_v", Name: "Stopp unter (StopVol)", Unit: "V", Min: 1, Max: 4.5, Digits: 3, register: 0x04},
		{Key: "start_v", Name: "Start ab (RunVol)", Unit: "V", Min: 1, Max: 4.5, Digits: 3, register: 0x17},
		{Key: "capacity_ah", Name: "Kapazität (Soc)", Unit: "Ah", Min: 1, Max: 2000, register: 0x16, integer: true},
		{Key: "battery_type", Name: "Akkutyp (BatType)", Min: 1, Max: 4, Options: batteryTypes, register: 0x15, integer: true},
		{Key: "buzzer", Name: "Summer (Buzzer)", Min: 1, Max: 3, Options: buzzerModes, register: 0x14, integer: true},
	}
	// Aeltere Geraete kennen die Stoppdifferenz nicht und melden dort 0.
	if s.StopDiff == nil || *s.StopDiff <= 0 {
		fields = slices.DeleteFunc(fields, func(f Field) bool { return f.Key == "stop_diff_v" })
	}
	return fields, nil
}

// Values liefert die Einstellungen als Zahlen.
func (s Settings) Values() Values {
	v := Values{
		"enabled": 0, "cell_count": float64(s.CellCount), "trigger_v": s.Trigger, "max_current_a": s.MaxCurrent,
		"sleep_v": s.SleepVoltage, "start_v": s.StartVoltage, "capacity_ah": s.Capacity,
		"battery_type": float64(max(0, slices.Index(batteryTypes, s.BatteryType))),
		"buzzer":       float64(max(0, slices.Index(buzzerModes, s.Buzzer))),
	}
	if s.Enabled {
		v["enabled"] = 1
	}
	if s.StopDiff != nil {
		v["stop_diff_v"] = *s.StopDiff
	}
	return v
}

// Text zeigt einen Wert so, wie er in der Oberflaeche steht.
func (f Field) Text(v float64) string {
	if f.Options != nil {
		if i := int(v); i >= 0 && i < len(f.Options) {
			return f.Options[i]
		}
		return fmt.Sprintf("Code %v", v)
	}
	return strings.TrimSpace(strings.Replace(fmt.Sprintf("%.*f %s", f.Digits, v, f.Unit), ".", ",", 1))
}

// Same vergleicht mit der Genauigkeit der Anzeige.
func (f Field) Same(a, b float64) bool {
	return math.Abs(a-b) < 0.2*math.Pow10(-f.Digits)
}

func (f Field) check(v float64) error {
	step := math.Pow10(f.Digits)
	if math.IsNaN(v) || v < f.Min-1e-9 || v > f.Max+1e-9 {
		if f.Options != nil {
			return fmt.Errorf("%s: ungültige Auswahl", f.Name)
		}
		return fmt.Errorf("%s: erlaubt sind %s bis %s", f.Name, f.Text(f.Min), f.Text(f.Max))
	}
	if math.Abs(v*step-math.Round(v*step)) > 1e-6 {
		return fmt.Errorf("%s: zu viele Nachkommastellen", f.Name)
	}
	return nil
}

// Changes prueft die gewuenschten Werte und liefert die geaenderten Felder in
// der Reihenfolge, in der sie geschrieben werden sollen.
func Changes(fields []Field, now, want Values) ([]Field, error) {
	var out []Field
	changed := map[string]bool{}
	for k := range want {
		if !slices.ContainsFunc(fields, func(f Field) bool { return f.Key == k }) {
			return nil, fmt.Errorf("unbekannte Einstellung %q", k)
		}
	}
	for _, f := range fields {
		v, ok := want[f.Key]
		if !ok || f.Same(v, now[f.Key]) {
			continue
		}
		if err := f.check(v); err != nil {
			return nil, err
		}
		changed[f.Key] = true
		out = append(out, f)
	}
	next := func(k string) float64 {
		if v, ok := want[k]; ok {
			return v
		}
		return now[k]
	}
	if (changed["start_v"] || changed["sleep_v"]) && next("start_v") < next("sleep_v") {
		return nil, fmt.Errorf("„Start ab“ darf nicht unter „Stopp unter“ liegen")
	}
	if (changed["trigger_v"] || changed["stop_diff_v"]) && next("stop_diff_v") > next("trigger_v") {
		return nil, fmt.Errorf("die Stoppdifferenz darf nicht größer als die Startdifferenz sein")
	}
	// Auch zwischen zwei Schreibvorgaengen soll alles zusammenpassen:
	// Ausschalten zuerst, Einschalten zuletzt, beim Anheben erst die Obergrenze.
	rank := func(f Field) int {
		up := want[f.Key] > now[f.Key]
		switch f.Key {
		case "enabled":
			if up {
				return 9
			}
			return 0
		case "start_v", "trigger_v":
			if up {
				return 1
			}
			return 3
		}
		return 2
	}
	slices.SortStableFunc(out, func(a, b Field) int { return rank(a) - rank(b) })
	return out, nil
}

// WriteRequest baut den Schreibbefehl fuer ein Feld aus Fields.
func WriteRequest(f Field, v float64) ([]byte, error) {
	if f.register == 0 {
		return nil, fmt.Errorf("%s lässt sich nicht schreiben", f.Name)
	}
	if err := f.check(v); err != nil {
		return nil, err
	}
	b := make([]byte, 20)
	copy(b, []byte{0xAA, 0x55, 0x11, 0x00, cmdWrite, f.register, 0x14, 0x00})
	if f.integer {
		binary.LittleEndian.PutUint32(b[8:], uint32(math.Round(v)))
	} else {
		binary.LittleEndian.PutUint32(b[8:], math.Float32bits(float32(v)))
	}
	b[18] = checksum(b[:18])
	b[19] = 0xFF
	return b, nil
}

// Confirms meldet, ob der Rahmen das Schreiben dieses Feldes quittiert.
func (f Field) Confirms(frame []byte) bool { return frame[4] == cmdWrite && frame[5] == f.register }
