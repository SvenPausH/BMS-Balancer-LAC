package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/gateway"
	"bmsbalancer/internal/sim"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("Zeitüberschreitung: " + what)
}

func call(t *testing.T, h http.Handler, method, path, body string, out any) int {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-BMS", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v: %s", path, err, w.Body)
		}
	}
	return w.Code
}

// Kompletter Weg: einrichten, suchen, lesen, pausieren, fortsetzen.
func TestWholeFlow(t *testing.T) {
	g, err := sim.Start(4, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	g.Noisy.Store(true)
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	a, err := New(path, g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	h := a.Handler()

	if code := call(t, h, "PUT", "/api/config", `{"gateway":"127.0.0.1","rs485_timeout":100}`, nil); code != 200 {
		t.Fatal(code)
	}
	var f Found
	if code := call(t, h, "POST", "/api/find-bms", "", &f); code != 200 || f.Driver != "rn" || len(f.Packs) != 4 {
		t.Fatal(code, f)
	}
	var devices []gateway.Device
	if code := call(t, h, "POST", "/api/find-neey", "", &devices); code != 200 || len(devices) != 5 {
		t.Fatal(code, devices)
	}
	cfg := `{"gateway":"127.0.0.1","rs485_timeout":100,"driver":"rn","addresses":[1,2,3,4,9],"bms_seconds":1,
	  "balancers":[{"mac":"` + sim.MAC(1) + `","pack":1},{"mac":"` + sim.MAC(2) + `","pack":2},{"mac":"aa:aa:aa:aa:aa:aa"}]}`
	if code := call(t, h, "PUT", "/api/config", cfg, nil); code != 200 {
		t.Fatal(code)
	}
	var s State
	waitFor(t, "alle Messwerte", func() bool {
		s = a.Snapshot()
		return len(s.Packs) == 4 && s.BalancerSet[1].Cells != nil && s.BalancerSet[2].Error != "" && s.BMSErrors["9"] != ""
	})
	if len(s.Packs[0].Cells) != 16 || !s.BalancerSet[0].Cells.Balancing || s.BMSErrors["9"] != "keine Antwort" ||
		s.BalancerSet[0].Settings.MaxCurrent != 4 || s.Gateway["fw"] != "Simulation" {
		t.Errorf("%+v", s)
	}

	var list []struct{ Code, Raw, Error string }
	if code := call(t, h, "POST", "/api/settings/2", "", &list); code != 200 || len(list) != 34 || list[3].Raw == "" {
		t.Error(code, list)
	}

	// Pausiert muss der Port fuer ein anderes Programm frei sein.
	call(t, h, "POST", "/api/pause", "", nil)
	other := &gateway.RS485{Host: "127.0.0.1", Port: g.RS485Port, Timeout: time.Second}
	waitFor(t, "freier RS485-Port", func() bool {
		_, err := other.Query(ctx, []byte{0x37, 0x45, 0x11, 1, 0x46, 0xB0, 0, 0, 0xFE, 0xF8, 0x0D}, func(b []byte) []byte {
			if len(b) > 20 {
				return b
			}
			return nil
		})
		return err == nil
	})
	if code := call(t, h, "POST", "/api/find-bms", "", nil); code != 400 {
		t.Error("Suche trotz Pause erlaubt")
	}
	call(t, h, "POST", "/api/resume", "", nil)
	waitFor(t, "Meldung über belegten Port", func() bool { return strings.Contains(a.Snapshot().BMSErrors["1"], "belegt") })
	other.Close()
	waitFor(t, "Erholung", func() bool { return len(a.Snapshot().BMSErrors) == 1 })
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		for address, text := range a.Snapshot().BMSErrors {
			if address != "9" {
				t.Fatalf("Fremdverkehr wird als Fehler gezeigt: %s: %s", address, text)
			}
		}
	}

	// Akku 2 wird vom Hauptakku abgefragt, seine Werte kommen vom Mitlesen.
	waitFor(t, "Mitlesen", func() bool { return a.Snapshot().Packs[1].Overheard })
	if s := a.Snapshot(); s.Packs[0].Overheard || s.Packs[1].ChargeMOS == nil || len(s.Packs[1].Cells) != 16 {
		t.Errorf("mitgelesene Werte falsch: %+v", s.Packs)
	}

	// Das Protokoll muss Stoerungen samt Rohdaten zum Weitergeben enthalten.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/log", nil))
	for _, want := range []string{"fremd: Anfrage E0/01 Adresse 2", "empfangen 37 45 11 02 46 E0", "BMS-Adresse 9: keine Antwort",
		"Neey aa:aa:aa:aa:aa:aa: nicht erreichbar", "ESP32 verbunden"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("im Protokoll fehlt %q", want)
		}
	}
	stats, lines := a.log.snapshot()
	if stats.Clean == 0 || stats.Mixed == 0 || stats.Disturbed == 0 || stats.Silent == 0 || stats.Garbled != 0 || len(lines) == 0 {
		t.Errorf("Zähler unplausibel: %+v", stats)
	}

	if n := g.Writes.Load(); n != 0 {
		t.Errorf("%d Schreibbefehle gesendet", n)
	}
	if b, err := New(path, 1, 1); err != nil || len(b.cfg.Addresses) != 5 {
		t.Error("Konfiguration nicht gespeichert", err)
	}
}

// Ein einzelner RN150 meldet sich laut Gobel-Software unter Adresse 0.
func TestFindsSinglePackAtAddressZero(t *testing.T) {
	g, err := sim.Start(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	a, err := New(filepath.Join(t.TempDir(), "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetConfig(Config{Gateway: "127.0.0.1", RS485TimeoMS: 100}); err != nil {
		t.Fatal(err)
	}
	f, err := a.FindBMS(context.Background(), "")
	if err != nil || len(f.Addresses) != 1 || f.Addresses[0] != 0 || len(f.Packs) != 1 || f.Packs[0] != 0 {
		t.Fatal(f, err)
	}
}

// Faellt das Gateway aus, muss das ohne Zutun sichtbar werden.
func TestGatewayLossIsNoticed(t *testing.T) {
	g, err := sim.Start(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(filepath.Join(t.TempDir(), "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	if err := a.SetConfig(Config{Gateway: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Verbindung", func() bool { return a.Snapshot().Gateway != nil })
	g.Close()
	waitFor(t, "Meldung über den Ausfall", func() bool { return a.Snapshot().GatewayErr != "" })
}

func TestJournalRotates(t *testing.T) {
	j := newJournal(filepath.Join(t.TempDir(), "p.txt"))
	long := strings.Repeat("x", 100_000)
	for i := 0; i < 50; i++ {
		j.note(false, "%s", long)
	}
	var b bytes.Buffer
	if err := j.export(&b, "test"); err != nil || b.Len() < journalMaxSize || b.Len() > 2*journalMaxSize+300_000 {
		t.Error(b.Len(), err)
	}
}

func TestGuardAndValidation(t *testing.T) {
	a, err := New(filepath.Join(t.TempDir(), "config.json"), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/pause", nil))
	if w.Code != http.StatusForbidden {
		t.Error("fremde Seite darf auslösen", w.Code)
	}
	for _, bad := range []string{`{"gateway":"http://1.2.3.4"}`, `{"driver":"x"}`, `{"addresses":[300]}`,
		`{"balancers":[{"mac":"aa\nTX 00"}]}`, `{"neey_seconds":1}`, `kaputt`} {
		if code := call(t, h, "PUT", "/api/config", bad, nil); code != 400 {
			t.Errorf("%s angenommen (%d)", bad, code)
		}
	}
	if code := call(t, h, "POST", "/api/find-bms", "", nil); code != 400 {
		t.Error("Suche ohne Gateway", code)
	}
}
