package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/sim"
)

func TestDebugRecording(t *testing.T) {
	g, err := sim.Start(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	a, err := New(filepath.Join(t.TempDir(), "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	cfg := `{"gateway":"127.0.0.1","rs485_timeout":100,"driver":"rn","addresses":[1,7],"bms_seconds":1,"neey_seconds":5,
	  "pack_names":[{"address":1,"name":"Geheimer Name"}],
	  "balancers":[{"mac":"` + sim.MAC(1) + `","pack":1},{"mac":"aa:aa:aa:aa:aa:aa"}]}`
	if code := call(t, h, "PUT", "/api/config", cfg, nil); code != 200 {
		t.Fatal(code)
	}
	if code := call(t, h, "GET", "/api/debug", "", nil); code != 400 {
		t.Error("Datei ohne Aufzeichnung", code)
	}
	if code := call(t, h, "POST", "/api/debug/start?minutes=0", "", nil); code != 400 {
		t.Error("Dauer 0 angenommen", code)
	}
	if code := call(t, h, "POST", "/api/debug/start?minutes=5", "", nil); code != 200 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	var out struct{ Text string }
	wants := []string{"Refinergy RN (RN150) (rn, getestet, nötig 9600 Baud), Adressen [1 7]", "gesendet 37 45 11 01 46 B0",
		`Ergebnis BMS-Adresse 1: [{"address":1,"voltage":`, "Ergebnis BMS-Adresse 7: Fehler: keine Antwort",
		"Bluetooth,", "gesendet AA 55 11 01 04", `Ergebnis Neey <MAC 1>: {"cells":{"voltages":`, "<MAC 2>: Fehler: nicht erreichbar", "ESP32 verbunden"}
	missing := func() (list []string) {
		if code := call(t, h, "GET", "/api/debug", "", &out); code != 200 {
			t.Fatal(code)
		}
		for _, w := range wants {
			if !strings.Contains(out.Text, w) {
				list = append(list, w)
			}
		}
		return list
	}
	for end := time.Now().Add(15 * time.Second); len(missing()) > 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("fehlt: %q in\n%s", missing(), out.Text)
		}
	}
	for _, bad := range []string{sim.MAC(1), "aa:aa:aa", "127.0.0.1", "Geheimer Name"} {
		if strings.Contains(out.Text, bad) {
			t.Errorf("%q steht in der Datei", bad)
		}
	}
	call(t, h, "POST", "/api/debug/stop", "", nil)
	before := a.debug.state()
	time.Sleep(1200 * time.Millisecond)
	if s := a.debug.state(); s.Active || s.Lines != before.Lines {
		t.Error("Aufzeichnung läuft weiter", before, s)
	}
}

func TestScrub(t *testing.T) {
	a, err := New(filepath.Join(t.TempDir(), "config.json"), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	a.cfg = Config{Gateway: "esp-keller.fritz.box", GatewayKey: "schluessel1", Balancers: []BalancerRef{{MAC: "3c:a5:51:00:00:09"}}}
	got := a.scrub("11:22:33:44:55:66 3C-A5-51-00-00-09 10.0.0.5 10.0.0.6 10.0.0.5 esp-keller.fritz.box schluessel1 HW-3.2.0 2026-12-29 14:05:06 53 4E 31 32 33 34 35 36")
	want := "<MAC 2> <MAC 1> <IP 1> <IP 2> <IP 1> <entfernt> <entfernt> HW-3.2.0 2026-12-29 14:05:06 XX XX XX XX XX XX XX XX"
	if got != want {
		t.Errorf("%s", got)
	}
}

func TestRecorderKeepsStartAndEnd(t *testing.T) {
	var r recorder
	r.add("vor dem Start")
	r.start(time.Minute)
	r.add("erste Zeile")
	filler := strings.Repeat("x", 1000)
	for i := 0; i < 6000; i++ {
		r.add("%s", filler)
	}
	r.add("letzte Zeile")
	var b strings.Builder
	r.export(&b)
	s := b.String()
	if strings.Contains(s, "vor dem Start") || !strings.Contains(s, "erste Zeile") || !strings.Contains(s, "letzte Zeile") ||
		!strings.Contains(s, "Zeilen ausgelassen") || len(s) > debugHead+debugTail+1000 {
		t.Error(len(s))
	}
	if n := strings.Count(s, "\n") - 1 + r.state().Dropped; n != 6002 {
		t.Errorf("%d Zeilen", n)
	}
}
