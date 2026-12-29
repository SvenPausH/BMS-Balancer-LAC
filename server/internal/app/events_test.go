package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
	"bmsbalancer/internal/sim"
)

func pack(remaining, current, limit float64) bms.Pack {
	return bms.Pack{Address: 1, SOC: remaining / 2.76, Remaining: remaining, Full: 276, Current: current, MaxCharge: &limit, MaxDisch: &limit}
}

func TestPackWatch(t *testing.T) {
	start := time.Date(2026, 12, 29, 19, 45, 0, 0, time.UTC)
	at := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
	timeout := gateway.ErrTimeout

	// Ablauf wie am 29.12.: Pause, Stromgrenzen 0, danach ein anderer SOC.
	w := &packWatch{}
	w.measured(pack(60.8, -11, 140), at(0))
	w.failed(timeout, at(4))
	w.failed(timeout, at(10))
	if started, done := w.measured(pack(60.8, 0, 0), at(14)); !started || done != nil {
		t.Fatal(started, done)
	}
	if _, done := w.measured(pack(167.7, 0, 140), at(19)); done != nil {
		t.Fatal("zu früh", done)
	}
	_, done := w.measured(pack(167.6, -11, 140), at(50))
	if done == nil || done.Kind != eventRestart || !done.Time.Equal(at(0)) || done.Silent != 14 || done.RemainingBefore != 60.8 || done.RemainingAfter != 167.6 {
		t.Fatalf("%+v", done)
	}
	if text := done.Text(); !strings.Contains(text, "14 s") || !strings.Contains(text, "60,8 Ah, danach 167,6 Ah") {
		t.Error(text)
	}
	if started, done := w.measured(pack(167.5, -11, 140), at(55)); started || done != nil {
		t.Error("doppelt gemeldet")
	}

	for name, c := range map[string]struct {
		errs []error
		next bms.Pack
		gap  float64
		want string
	}{
		"Sprung":              {nil, pack(100, -10, 140), 5, eventSOCJump},
		"normale Entladung":   {nil, pack(59, -100, 140), 60, ""},
		"Absacken um 8 %":     {nil, pack(38.8, -10, 140), 5, eventSOCJump},
		"starkes Laden":       {nil, pack(80, 130, 140), 540, ""},
		"lange Pause":         {nil, pack(150, 50, 140), 7200, ""},
		"Kabel ab":            {[]error{timeout, timeout}, pack(60.7, -10, 140), 20, ""},
		"Grenzen 0, kein Aus": {nil, pack(60.8, 0, 0), 5, ""},
		"06 nach Pause":       {[]error{timeout, bms.RNInvalidData}, pack(60.8, 0, 140), 20, eventRestart},
		"anderer Fehler":      {[]error{timeout, bms.ReturnError(4)}, pack(60.8, 0, 140), 20, ""},
	} {
		w := &packWatch{}
		w.measured(pack(60.8, -10, 140), at(0))
		for i, err := range c.errs {
			w.failed(err, at(c.gap*float64(i+1)/4))
		}
		started, done := w.measured(c.next, at(c.gap))
		got := ""
		if started {
			got = eventRestart
		} else if done != nil {
			got = done.Kind
		}
		if got != c.want {
			t.Errorf("%s: %q statt %q", name, got, c.want)
		}
	}
}

func TestRestartEvent(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	g, err := sim.Start(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	a, err := New(path, g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetConfig(Config{Gateway: "127.0.0.1", Driver: "rn", Addresses: []int{1, 2}, BMSSeconds: 2}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "Messwerte", func() bool { return len(a.Snapshot().Packs) == 2 })
	g.Restart(1, 8*time.Second)
	for end := time.Now().Add(70 * time.Second); len(a.Snapshot().Events) == 0 && time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
	}
	events := a.Snapshot().Events
	if len(events) != 1 || events[0].Kind != eventRestart || events[0].Address != 1 || events[0].RemainingBefore != 169 || events[0].RemainingAfter != 229 {
		t.Fatalf("%+v", events)
	}
	var line string
	for _, l := range influxLines(a.snapshot(), fresh{}) {
		if strings.HasPrefix(l, "bms_event,") {
			line = l
		}
	}
	if !strings.Contains(line, "pack=1") || !strings.Contains(line, "kind=restart") || !strings.Contains(line, "soc_after=") {
		t.Error(line)
	}
	// Nach einem Programmstart ist das Ereignis noch da.
	b, err := New(path, g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	if e := b.Snapshot().Events; len(e) != 1 || e[0].Text() != events[0].Text() {
		t.Errorf("%+v", e)
	}
}
