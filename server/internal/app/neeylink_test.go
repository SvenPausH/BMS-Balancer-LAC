package app

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/sim"
)

func startNeey(t *testing.T, packs, links int) (*App, *sim.Gateway) {
	t.Helper()
	g, err := sim.Start(packs, 1)
	if err != nil {
		t.Fatal(err)
	}
	g.SetLinks(links)
	a, err := New(filepath.Join(t.TempDir(), "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Gateway: "127.0.0.1", NeeySeconds: 5}
	for i := 1; i <= packs; i++ {
		cfg.Balancers = append(cfg.Balancers, BalancerRef{MAC: sim.MAC(i)})
	}
	if err := a.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; g.Close() })
	return a, g
}

func allRead(a *App) bool {
	for _, b := range a.Snapshot().BalancerSet {
		if b.Cells == nil || b.Error != "" {
			return false
		}
	}
	return true
}

func TestHoldAndFree(t *testing.T) {
	a, g := startNeey(t, 2, 4)
	both := []string{sim.MAC(1), sim.MAC(2)}
	waitFor(t, "Messwerte", func() bool { return allRead(a) })
	if !slices.Equal(g.Held(), both) {
		t.Fatal(g.Held())
	}
	link := func(i int) string { return a.Snapshot().BalancerSet[i].Link }
	if link(0) != "on" || link(1) != "on" {
		t.Fatal(link(0), link(1))
	}

	g.Lose(sim.MAC(2), true)
	waitFor(t, "Abriss", func() bool { return link(1) == "off" && link(0) == "on" })
	g.Lose(sim.MAC(2), false)
	waitFor(t, "wieder verbunden", func() bool { return link(1) == "on" })
	waitFor(t, "Grund im Protokoll", func() bool {
		return strings.Contains(fmt.Sprint(a.log.snapshot()), "Dauerverbindung abgerissen (Funkkontakt verloren)")
	})

	h := a.Handler()
	if code := call(t, h, "POST", "/api/neey-free", `{"minutes":10}`, nil); code != 200 {
		t.Fatal(code)
	}
	if s := a.Snapshot(); len(g.Held()) != 0 || s.NeeyFree < 590 || s.NeeyFree > 600 {
		t.Fatal(g.Held(), s.NeeyFree)
	}
	c, err := a.NeeyConfig(sim.MAC(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.WriteNeey(context.Background(), sim.MAC(1), c.Values, c.Values); err == nil {
		t.Error("trotz Freigabe geschrieben")
	}
	before := *a.Snapshot().BalancerSet[0].Updated
	time.Sleep(6 * time.Second)
	if b := a.Snapshot().BalancerSet[0]; b.Error != "" || !b.Updated.Equal(before) {
		t.Error("waehrend der Freigabe abgefragt", b.Error)
	}
	if code := call(t, h, "POST", "/api/neey-free", `{"minutes":0}`, nil); code != 200 {
		t.Fatal(code)
	}
	waitFor(t, "neue Messwerte", func() bool { return a.Snapshot().BalancerSet[0].Updated.After(before) })
	if !slices.Equal(g.Held(), both) || a.Snapshot().NeeyFree != 0 {
		t.Error(g.Held())
	}
	if code := call(t, h, "POST", "/api/neey-free", `{"minutes":31}`, nil); code == 200 {
		t.Error("31 Minuten angenommen")
	}

	// Ein anderer ESP32: Der bisherige muss die Balancer loslassen.
	cfg := a.config()
	cfg.Gateway = "localhost"
	cfg.Balancers = nil
	if err := a.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "losgelassen", func() bool { return len(g.Held()) == 0 })
}

// Mehr Balancer als Verbindungen: Der Rest wird abwechselnd gelesen.
func TestHoldMoreThanLinks(t *testing.T) {
	a, g := startNeey(t, 5, 4)
	waitFor(t, "Messwerte", func() bool { return allRead(a) })
	if len(g.Held()) != 3 || a.Snapshot().BalancerSet[3].Link != "" || a.Snapshot().BalancerSet[2].Link != "on" {
		t.Fatal(g.Held(), a.Snapshot().BalancerSet)
	}
}

func TestOldFirmwareWithoutHold(t *testing.T) {
	a, g := startNeey(t, 2, 0)
	waitFor(t, "Messwerte", func() bool { return allRead(a) })
	if len(g.Held()) != 0 || a.Snapshot().BalancerSet[0].Link != "" {
		t.Fatal(g.Held())
	}
	if err := a.FreeNeey(context.Background(), 5); err != nil || !a.NeeyFree() {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if !a.NeeyFree() {
		t.Error("Freigabe vergessen")
	}
	if err := a.FreeNeey(context.Background(), 0); err != nil || a.NeeyFree() {
		t.Fatal(err)
	}
}
