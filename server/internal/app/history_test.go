package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"bmsbalancer/internal/sim"
)

func TestHistory(t *testing.T) {
	g, err := sim.Start(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	a, err := New(filepath.Join(t.TempDir(), "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	if code := call(t, h, "PUT", "/api/config", `{"gateway":"127.0.0.1","driver":"rn","addresses":[1,2],"bms_seconds":1}`, nil); code != 200 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.Run(ctx)
	waitFor(t, "Messwerte", func() bool { return len(a.Snapshot().Packs) == 2 })

	if code := call(t, h, "POST", "/api/history/2", "", nil); code != 200 {
		t.Fatal(code)
	}
	if code := call(t, h, "POST", "/api/history/1", "", nil); code != 400 {
		t.Error("zweiter Vorgang gleichzeitig angenommen")
	}
	waitFor(t, "Fortschritt", func() bool { return a.Snapshot().History.Done > 5 })
	seen := a.Snapshot().Packs[0].Updated
	waitFor(t, "Messwerte waehrend des Lesens", func() bool {
		s := a.Snapshot()
		if !s.History.Running {
			t.Fatal("Lesen war schneller als die naechste Abfrage")
		}
		return s.Packs[0].Updated.After(seen)
	})
	waitFor(t, "Ende", func() bool { return !a.Snapshot().History.Running })
	var got History
	call(t, h, "GET", "/api/history/2", "", &got)
	if s := a.Snapshot(); s.History.Error != "" || s.Busy != "" || len(got.Entries) != sim.HistorySize || got.Missing != 0 || got.Partial {
		t.Fatalf("%+v, %d Eintraege", s.History, len(got.Entries))
	}
	if e := got.Entries[1]; len(e.Protects) != 1 || len(e.Cells) != 16 || e.Remaining != 160.6 {
		t.Errorf("%+v", e)
	}
	if n := g.Writes.Load(); n != 0 {
		t.Errorf("%d unbekannte Befehle gesendet", n)
	}

	// Abbrechen behaelt das bisher Gelesene.
	call(t, h, "POST", "/api/history/1", "", nil)
	waitFor(t, "Fortschritt", func() bool { return a.Snapshot().History.Done > 2 })
	call(t, h, "POST", "/api/history/1/stop", "", nil)
	waitFor(t, "Abbruch", func() bool { return !a.Snapshot().History.Running })
	call(t, h, "GET", "/api/history/1", "", &got)
	if !got.Partial || len(got.Entries) < 3 || a.Snapshot().History.Error == "" {
		t.Errorf("%+v, %d Eintraege", a.Snapshot().History, len(got.Entries))
	}

	// Pausieren beendet das Lesen, statt den Bus weiter zu belegen.
	call(t, h, "POST", "/api/history/1", "", nil)
	waitFor(t, "Fortschritt", func() bool { return a.Snapshot().History.Done > 2 })
	a.SetPaused(true)
	waitFor(t, "Ende nach Pause", func() bool { return !a.Snapshot().History.Running })
	time.Sleep(50 * time.Millisecond)
	if s := a.Snapshot(); s.Busy != "" || s.History.Error == "" {
		t.Errorf("%+v", s.History)
	}
}
