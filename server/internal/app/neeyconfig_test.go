package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"bmsbalancer/internal/neey"
	"bmsbalancer/internal/sim"
)

func TestWriteNeey(t *testing.T) {
	g, err := sim.Start(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	dir := t.TempDir()
	a, err := New(filepath.Join(dir, "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	mac := sim.MAC(2)
	if err := a.SetConfig(Config{Gateway: "127.0.0.1", Balancers: []BalancerRef{{MAC: mac}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	var c NeeyConfig
	waitFor(t, "Einstellungen", func() bool { c, err = a.NeeyConfig(mac); return err == nil })
	if len(c.Fields) != 10 || len(c.Backups) != 0 {
		t.Fatalf("%+v", c)
	}
	write := func(before, want neey.Values) []NeeyResult {
		t.Helper()
		r, err := a.WriteNeey(ctx, mac, before, want)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Alles Unzulaessige darf den Balancer nie erreichen.
	stale := neey.Values{}
	for k, v := range c.Values {
		stale[k] = v
	}
	stale["trigger_v"] = .01
	for _, bad := range [][2]neey.Values{{stale, {"max_current_a": 2}}, {nil, {"max_current_a": 2}},
		{c.Values, {"max_current_a": 9}}, {c.Values, {}}, {c.Values, {"start_v": 2}}} {
		if r, err := a.WriteNeey(ctx, mac, bad[0], bad[1]); err == nil {
			t.Error(bad, r)
		}
	}
	if _, err := a.WriteNeey(ctx, sim.MAC(1), c.Values, neey.Values{"max_current_a": 2}); err == nil {
		t.Error("fremder Balancer beschrieben")
	}
	if g.Writes.Load() != 0 {
		t.Fatal("trotz Fehler geschrieben")
	}

	r := write(c.Values, neey.Values{"max_current_a": 2.5, "start_v": 3.45, "enabled": 0, "battery_type": 1})
	if len(r) != 4 || r[0].Name != "Ausgleich (Equalizing)" || g.Writes.Load() != 4 {
		t.Fatal(r, g.Writes.Load())
	}
	for _, x := range r {
		if !x.OK {
			t.Error(x)
		}
	}
	now, err := a.NeeyConfig(mac)
	if err != nil || now.Values["max_current_a"] != 2.5 || now.Values["enabled"] != 0 || len(now.Backups) != 1 ||
		now.Backups[0].Values["max_current_a"] != 4 || len(now.Backups[0].Raw) != 200 {
		t.Fatalf("%+v %v", now, err)
	}

	g.NeeyFault.Store(1) // quittiert, speichert aber nicht
	if r := write(now.Values, neey.Values{"max_current_a": 3}); r[0].OK || r[0].Actual != "2,500 A" {
		t.Error(r)
	}
	g.NeeyFault.Store(3) // Abbruch nach dem ersten Wert
	r = write(now.Values, neey.Values{"max_current_a": 3, "trigger_v": .01})
	if len(r) != 2 || !r[0].OK || r[1].OK || r[1].Actual != "2,500 A" {
		t.Error(r)
	}
	g.NeeyFault.Store(0)
	if now, _ = a.NeeyConfig(mac); len(now.Backups) != 3 || now.Values["trigger_v"] != .01 {
		t.Errorf("%+v", now)
	}

	// Ohne Sicherung wird nicht geschrieben.
	n := g.Writes.Load()
	file := filepath.Join(dir, "neey-sicherungen.jsonl")
	os.Remove(file)
	os.Mkdir(file, 0o700)
	if _, err := a.WriteNeey(ctx, mac, now.Values, neey.Values{"max_current_a": 1}); err == nil || g.Writes.Load() != n {
		t.Error("ohne Sicherung geschrieben", err)
	}
}
