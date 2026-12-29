package app

import (
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/neey"
)

func TestExport(t *testing.T) {
	now := time.UnixMilli(1700000000000)
	pack := 1
	yes := true
	s := State{Config: Config{PackNames: []PackName{{1, "Keller"}}, Balancers: []BalancerRef{{MAC: "aa:bb:cc:dd:ee:ff", Pack: &pack}}, MQTT: MQTTConfig{Topic: "bms"}},
		Packs: []PackState{{Pack: bms.Pack{Address: 1, Voltage: 51.2, Current: -10, SOC: 35, Cycles: 473, Cells: []float64{3.2, 3.21},
			Temps: []bms.Temp{{Name: "Zellen 1", Value: 18}}, ChargeMOS: &yes}, Updated: now}},
		BalancerSet: []BalancerState{{MAC: "aa:bb:cc:dd:ee:ff", Updated: &now, Cells: &neey.Cells{Voltages: []float64{3.2, 0}, Resistances: []float64{.15, 0}, Temps: []float64{17.7}}}}}
	sent := fresh{}
	all := strings.Join(influxLines(s, sent), "")
	for _, want := range []string{
		"bms_pack,pack=1,name=Keller voltage=51.2,current=-10,power=-512,soc=35,", "cycles=473i", "cell_diff=0.01,cell_min_no=1i,cell_max_no=2i", "charge_mos=1i",
		"bms_cell,pack=1,name=Keller,cell=02 voltage=3.21 1700000000000\n", `bms_temp,pack=1,name=Keller,sensor=Zellen\ 1 temperature=18 `,
		`neey_cell,pack=1,name=Neey\ aa:bb:cc:dd:ee:ff,mac=aa:bb:cc:dd:ee:ff,cell=01 voltage=3.2,resistance=0.15 `, "temperature_1=17.7",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("fehlt: %s\n%s", want, all)
		}
	}
	if strings.Count(all, "neey_cell") != 1 || len(influxLines(s, sent)) != 0 {
		t.Error("leere Zellen oder schon gesendete Werte geschrieben")
	}
	m := mqttMessages(s, fresh{})
	if len(m) != 2 || m[0].Topic != "bms/pack/1" || m[1].Topic != "bms/neey/aabbccddeeff" || !strings.Contains(string(m[0].Payload), `"name":"Keller","address":1,"voltage":51.2`) {
		t.Errorf("%+v", m)
	}
}

func TestSecrets(t *testing.T) {
	a, err := New(t.TempDir()+"/config.json", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Influx: InfluxConfig{Enabled: true, URL: "192.168.1.2:8086/", Database: "bms", User: "u", Password: "geheim"},
		MQTT: MQTTConfig{Host: "192.168.1.3", User: "u", Password: "geheim2"}}
	if err := a.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	shown := a.Snapshot().Config
	if shown.Influx.Password != secretMask || shown.MQTT.Password != secretMask || shown.Influx.URL != "http://192.168.1.2:8086" {
		t.Fatalf("%+v", shown)
	}
	if err := a.SetConfig(shown); err != nil || a.cfg.Influx.Password != "geheim" || a.cfg.MQTT.Password != "geheim2" {
		t.Fatal("Passwort ging beim Speichern verloren", err)
	}
	moved := shown
	moved.Influx.URL = "http://192.168.1.66:8086"
	if err := a.SetConfig(moved); err == nil {
		t.Error("Passwort würde an ein anderes Ziel gehen")
	}
	moved = shown
	moved.MQTT.Host = "192.168.1.66"
	if err := a.SetConfig(moved); err == nil {
		t.Error("Passwort würde an einen anderen Broker gehen")
	}
	for _, topic := range []string{"W/abc", "n", "a/#", "$SYS"} {
		bad := shown
		bad.MQTT.Topic = topic
		if err := a.SetConfig(bad); err == nil {
			t.Errorf("Thema %q angenommen", topic)
		}
	}
}
