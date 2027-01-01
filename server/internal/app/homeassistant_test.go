package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/neey"
)

func TestHomeAssistant(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	soh := 99.0
	pack := PackState{Pack: bms.Pack{Address: 1, Cells: []float64{3.2, 3.21}, SOH: &soh, Temps: []bms.Temp{{Name: "Fühler 1", Value: 18}}}, Updated: now}
	s := State{Version: "1.2.3", Config: Config{Driver: "rn", Addresses: []int{1, 2}, BMSSeconds: 5, NeeySeconds: 30,
		Balancers: []BalancerRef{{MAC: "aa:bb:cc:dd:ee:ff", Name: "Links"}}, MQTT: MQTTConfig{Enabled: true, Topic: "haus/bms", Seconds: 10}},
		Packs:       []PackState{pack},
		BalancerSet: []BalancerState{{MAC: "aa:bb:cc:dd:ee:ff", Updated: &now, Cells: &neey.Cells{Voltages: []float64{3.2, 0}, Temps: []float64{17.7}}}}}
	h := haDevices{}
	if m := h.messages(s); len(m) != 0 {
		t.Fatal("ohne Haken angemeldet", m)
	}
	s.Config.MQTT.HomeAssistant = true
	m := h.messages(s)
	// Akku 2 hat noch nie geantwortet.
	if len(m) != 2 || m[0].Topic != "homeassistant/device/haus_bms_pack_1/config" || m[1].Topic != "homeassistant/device/haus_bms_neey_aabbccddeeff/config" || !m[0].Retain {
		t.Fatalf("%+v", m)
	}
	var d struct {
		State      string                    `json:"state_topic"`
		Available  string                    `json:"availability_topic"`
		Components map[string]map[string]any `json:"components"`
	}
	if err := json.Unmarshal(m[0].Payload, &d); err != nil {
		t.Fatal(err)
	}
	if d.State != "haus/bms/pack/1" || d.Available != "haus/bms/status" || d.Components["soh"] == nil || d.Components["cell_02"] == nil ||
		d.Components["temp_fuehler_1"]["unique_id"] != "haus_bms_pack_1_temp_fuehler_1" || d.Components["soc"]["expire_after"] != 120.0 {
		t.Errorf("%s", m[0].Payload)
	}
	for key, c := range d.Components {
		if p := c["platform"]; p != "sensor" && p != "binary_sensor" {
			t.Errorf("%s ist mehr als eine Anzeige: %v", key, p)
		}
	}
	if strings.Contains(string(m[1].Payload), "cell_02") {
		t.Error("nicht belegte Zelle angemeldet")
	}
	// Ein fehlender Wert oder ein leerer Stand nach dem Speichern aendert nichts.
	s.Packs[0].SOH = nil
	if m := h.messages(s); len(m) != 0 {
		t.Errorf("%+v", m)
	}
	s.Packs = nil
	if m := h.messages(s); len(m) != 0 {
		t.Errorf("%+v", m)
	}
	h.resend()
	s.Packs = []PackState{pack}
	if m := h.messages(s); len(m) != 2 {
		t.Errorf("nach neuer Verbindung: %+v", m)
	}
	// Ein anderes Protokoll hat andere Messwerte: erst loeschen, dann neu.
	s.Config.Driver = "jk"
	if m := h.messages(s); len(m) != 2 || m[0].Payload != nil || m[1].Payload == nil || m[0].Topic != m[1].Topic {
		t.Errorf("%+v", m)
	}
	s.Config.Balancers, s.BalancerSet = nil, nil
	if m := h.messages(s); len(m) != 1 || m[0].Payload != nil || !m[0].Retain || !strings.Contains(m[0].Topic, "neey") {
		t.Errorf("%+v", m)
	}
	s.Config.MQTT.HomeAssistant = false
	if m := h.messages(s); len(m) != 1 || m[0].Payload != nil || len(h) != 0 {
		t.Errorf("%+v", m)
	}
}
