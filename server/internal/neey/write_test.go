package neey

import (
	"encoding/hex"
	"math"
	"strings"
	"testing"
)

func fieldsOf(t *testing.T, device string) ([]Field, Values, error) {
	t.Helper()
	info, err := DecodeInfo(frame(t, device+"/DEVICE_INFO_FRAME"))
	if err != nil {
		t.Fatal(err)
	}
	s, newLayout, err := DecodeSettings(frame(t, device+"/SETTINGS_FRAME"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := Fields(info, s, newLayout)
	return f, s.Values(), err
}

func byKey(t *testing.T, fields []Field, key string) Field {
	t.Helper()
	for _, f := range fields {
		if f.Key == key {
			return f
		}
	}
	t.Fatal(key, "fehlt")
	return Field{}
}

// Mitschnitt der Hersteller-App an einem GW-24S4EB. Diese aeltere App bildet die
// Pruefsumme mit XOR, neuere Geraete und unsere Lesebefehle nutzen die Summe.
func TestWriteMatchesApp(t *testing.T) {
	fields, _, err := fieldsOf(t, "gw-24s4eb")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key   string
		value float64
		app   string
	}{
		{"enabled", 1, "aa551100050d140001000000000000000000"},
		{"enabled", 0, "aa551100050d140000000000000000000000"},
		{"trigger_v", .008, "aa551100050214006f12033c000000000000"},
		{"trigger_v", .004, "aa551100050214006f12833b000000000000"},
		{"max_current_a", 4, "aa551100050314000000804000000000000" + "0"},
		{"max_current_a", 1, "aa551100050314000000803f000000000000"},
		{"capacity_ah", 300, "aa551100051614002c010000000000000000"},
	} {
		got, err := WriteRequest(byKey(t, fields, c.key), c.value)
		if err != nil || len(got) != 20 || hex.EncodeToString(got[:18]) != c.app || got[18] != checksum(got[:18]) || got[19] != 0xFF {
			t.Errorf("%s=%v: %x %v", c.key, c.value, got, err)
		}
	}
	ack, _ := hex.DecodeString("55aa110005021400000000000000000000002bff")
	var a Assembler
	if f := a.Add(ack); len(f) != 1 || !byKey(t, fields, "trigger_v").Confirms(f[0]) || byKey(t, fields, "enabled").Confirms(f[0]) {
		t.Error("Quittung nicht erkannt")
	}
}

func TestFieldsPerModel(t *testing.T) {
	gw, _, _ := fieldsOf(t, "gw-24s4eb")
	ek, _, _ := fieldsOf(t, "ek-24s4eb")
	ek10, _, _ := fieldsOf(t, "ek-24s10eb")
	if len(gw) != 9 || len(ek) != 10 {
		t.Error("Stoppdifferenz nur bei Geräten, die sie kennen", len(gw), len(ek))
	}
	if byKey(t, gw, "max_current_a").Max != 4 || byKey(t, ek10, "max_current_a").Max != 10 {
		t.Error("Stromgrenze")
	}
	if _, _, err := fieldsOf(t, "ek-b24s8e200a"); err == nil {
		t.Error("unbekanntes Modell darf nicht beschreibbar sein")
	}
}

func TestChanges(t *testing.T) {
	fields, now, err := fieldsOf(t, "ek-24s4eb") // Start 3.45, Stopp 3.4, 0.005/0.003 V, 4 A, 16 Zellen
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		want Values
		keys string // Reihenfolge, oder Fehler
	}{
		{Values{}, ""},
		{now, ""},
		{Values{"start_v": 3.5, "sleep_v": 3.47}, "start_v sleep_v"},
		{Values{"start_v": 3.35, "sleep_v": 3.3}, "sleep_v start_v"},
		{Values{"enabled": 0, "cell_count": 15}, "enabled cell_count"},
		{Values{"max_current_a": 4.1}, "!erlaubt sind 1,000 A bis 4,000 A"},
		{Values{"max_current_a": math.NaN()}, "!erlaubt"},
		{Values{"start_v": 3.3}, "!Start ab"},
		{Values{"stop_diff_v": .006}, "!Stoppdifferenz"},
		{Values{"trigger_v": .0055}, "!Nachkommastellen"},
		{Values{"cell_count": 25}, "!erlaubt"},
		{Values{"cell_count": 15.5}, "!Nachkommastellen"},
		{Values{"battery_type": 0}, "!Auswahl"},
		{Values{"quatsch": 1}, "!unbekannt"},
	} {
		got, err := Changes(fields, now, c.want)
		var keys []string
		for _, f := range got {
			keys = append(keys, f.Key)
		}
		if msg, bad := strings.CutPrefix(c.keys, "!"); bad {
			if err == nil || !strings.Contains(err.Error(), msg) {
				t.Errorf("%v: %v", c.want, err)
			}
		} else if err != nil || strings.Join(keys, " ") != c.keys {
			t.Errorf("%v: %v %v", c.want, keys, err)
		}
	}
}
