package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/sim"
)

func TestWriteBMS(t *testing.T) {
	for _, noisy := range []bool{false, true} {
		t.Run(map[bool]string{false: "ruhig", true: "gestoert"}[noisy], func(t *testing.T) {
			t.Parallel()
			testWriteBMS(t, noisy)
		})
	}
}

func testWriteBMS(t *testing.T, noisy bool) {
	g, err := sim.Start(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	g.Noisy.Store(noisy)
	dir := t.TempDir()
	a, err := New(filepath.Join(dir, "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	a.BMSWrite = true
	if err := a.SetConfig(Config{Gateway: "127.0.0.1", Driver: "rn", Addresses: []int{1, 2}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "Messwerte", func() bool { return a.cellCount(1) == 16 && a.cellCount(2) == 16 })
	for _, n := range []int{1, 2} {
		if err := a.SetBMSWrite(n, true); err != nil {
			t.Fatal(err)
		}
	}

	read := func(address int) map[string]bms.Setting {
		t.Helper()
		read, err := a.ReadSettings(ctx, address)
		if err != nil {
			t.Fatal(err)
		}
		list := read.List
		a.describeBMS(address, list)
		out := map[string]bms.Setting{}
		for _, s := range list {
			out[s.Code] = s
		}
		return out
	}
	write := func(address int, s bms.Setting, want map[string]float64) (BMSResult, error) {
		return a.WriteBMS(ctx, address, s.Code, s.Raw, want, time.Local)
	}
	must := func(address int, s bms.Setting, want map[string]float64) BMSResult {
		t.Helper()
		r, err := write(address, s, want)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	s := read(1)
	if !s["C2/09"].Clock || s["C0/0E"].Locked == "" || s["C0/0E"].Edits != nil || s["C0/01"].Locked == "" || s["C2/40"].Locked != "" || s["C2/40"].Edits != nil {
		t.Fatalf("%+v", s)
	}
	soc := map[string]float64{"Alarm": 6}
	if _, err := write(1, s["C0/0E"], soc); err == nil {
		t.Error("vor der Uhr geschrieben")
	}
	if g.Writes.Load() != 0 {
		t.Fatal("zu frueh geschrieben")
	}
	if r := must(1, s["C2/09"], nil); !r.OK {
		t.Fatal(r)
	}
	s = read(1)
	if len(s["C0/0E"].Edits) != 3 || s["C0/01"].Edits != nil {
		t.Fatalf("%+v", s["C0/0E"])
	}
	for _, code := range []string{"C0/01", "C2/40", "C0/08"} {
		if _, err := write(1, s[code], map[string]float64{"Alarm": 3.5}); err == nil {
			t.Error(code)
		}
	}
	if _, err := write(1, s["C0/0E"], map[string]float64{"Alarm": 8}); err == nil {
		t.Error("Alarm nicht unter der Freigabe")
	}
	old := s["C0/0E"]
	if r := must(1, old, soc); !r.OK || len(r.Items) != 1 || r.Items[0].Old != "5 %" || r.Items[0].Actual != "6 %" {
		t.Fatal(r)
	}
	if _, err := write(1, old, map[string]float64{"Alarm": 7}); err == nil || !strings.Contains(err.Error(), "inzwischen") {
		t.Error("veralteter Stand", err)
	}
	s = read(1)
	if len(s["C0/01"].Edits) != 8 || s["C0/04"].Edits == nil || s["C0/06"].Edits != nil || s["C2/40"].Edits != nil {
		t.Fatalf("%+v", s["C0/01"])
	}
	protect := map[string]float64{"Schutz 1": 3.64}
	if r := must(1, s["C0/01"], protect); !r.OK {
		t.Fatal(r)
	}
	if b, err := a.BMSBackups(1); err != nil || len(b) != 2 || b[0].Values["Schutz 1"] != 3.65 {
		t.Error(b, err)
	}
	// Der zweite Akku hat davon nichts.
	if s := read(2); s["C0/0E"].Locked == "" || s["C0/01"].Values[1].Value != "3,650 V" {
		t.Errorf("%+v", s["C0/01"])
	}

	// Stoerungen
	try := func(fault int32, v float64) (BMSResult, int32) {
		t.Helper()
		s := read(1)
		before := g.Writes.Load()
		g.BMSFault.Store(fault)
		defer g.BMSFault.Store(0)
		return must(1, s["C0/01"], map[string]float64{"Schutz 1": v}), g.Writes.Load() - before
	}
	if r, n := try(sim.BMSNotSaved, 3.63); r.OK || r.Items[0].Actual != "3,640 V" {
		t.Error(r, n)
	}
	if r, n := try(sim.BMSSilent, 3.63); !r.OK {
		t.Error(r, n)
	}
	if r, n := try(sim.BMSLost, 3.62); !noisy && (!r.OK || n != 2) {
		t.Error(r, n)
	}
	if r, _ := try(sim.BMSRefuse, 3.61); r.OK || !strings.Contains(r.Message, "Fehler 06") && !noisy {
		t.Error(r)
	}
	if noisy {
		return
	}
	if r, _ := try(sim.BMSGarbage, 3.6); r.OK || !strings.Contains(r.Message, "gesperrt") {
		t.Error(r)
	}
	s = read(1)
	if s["C0/01"].Edits != nil || !strings.Contains(s["C0/01"].Locked, "gesperrt") || s["C2/09"].Clock {
		t.Errorf("%+v", s["C0/01"])
	}
	if _, err := write(1, s["C0/01"], protect); err == nil {
		t.Error("trotz Sperre geschrieben")
	}
	// Trifft der erste Versuch einen anderen Block, faellt das auf.
	g.BMSFault.Store(sim.BMSOther)
	if r := must(2, read(2)["C2/09"], nil); r.OK || !strings.Contains(r.Message, "Zelle Ausfallspannung") {
		t.Error(r)
	}
	if read(2)["C2/09"].Clock {
		t.Error("nicht gesperrt")
	}
	// Ohne Sicherung kein Schreiben.
	os.Remove(a.bmsBackupPath())
	os.Mkdir(a.bmsBackupPath(), 0o700)
	n := g.Writes.Load()
	if _, err := write(2, read(2)["C2/09"], nil); err == nil || g.Writes.Load() != n {
		t.Error("ohne Sicherung geschrieben")
	}
}

func TestBMSWritesLocked(t *testing.T) {
	g, err := sim.Start(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	a, err := New(filepath.Join(t.TempDir(), "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetConfig(Config{Gateway: "127.0.0.1", Driver: "rn", Addresses: []int{1}}); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{bms.RNClock, bms.RNSOCAlarm, "C0/01"} {
		if _, err := a.WriteBMS(context.Background(), 1, code, "", nil, time.Local); err == nil || !strings.Contains(err.Error(), "gesperrt") {
			t.Error(code, err)
		}
	}
	read, err := a.ReadSettings(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	list := read.List
	a.describeBMS(1, list)
	for _, s := range list {
		if s.Edits != nil || s.Clock {
			t.Error(s)
		}
	}
	if g.Writes.Load() != 0 {
		t.Error("geschrieben")
	}
}

// Geschrieben wird nur mit Hauptschalter und Haken, und der Haken gilt je Akku.
func TestBMSWriteSwitches(t *testing.T) {
	t.Parallel()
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
	cfg := Config{Gateway: "127.0.0.1", Driver: "rn", Addresses: []int{1, 2}, BMSWrite: []int{1}}
	if err := a.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	locked := func(address int) bool { _, err := a.bmsStage(address); return err != nil }
	if a.SetBMSWrite(2, true) == nil || !locked(2) {
		t.Error("Haken ohne Hauptschalter")
	}
	a.BMSWrite = true
	if !locked(1) { // die allgemeine Konfiguration darf den Haken nicht setzen
		t.Error("Haken ueber SetConfig")
	}
	if code := call(t, a.Handler(), "PUT", "/api/bms/2/write", `{"on":true}`, nil); code != 200 || locked(2) || !locked(1) {
		t.Error(code)
	}
	if err := a.SetConfig(cfg); err != nil || locked(2) {
		t.Error("Haken verloren", err)
	}
	if b, err := New(path, g.RS485Port, g.BLEPort); err != nil || len(b.cfg.BMSWrite) != 1 {
		t.Error("nicht gespeichert", err)
	} else if _, err := b.bmsStage(2); err == nil {
		t.Error("Haken ohne Hauptschalter")
	}
	if _, err := a.WriteBMS(context.Background(), 1, bms.RNClock, "", nil, time.Local); err == nil || g.Writes.Load() != 0 {
		t.Error("ohne Haken geschrieben")
	}
	a.BMSWrite = false
	if a.SetBMSWrite(2, false) != nil { // ausschalten geht immer
		t.Error("nicht abschaltbar")
	}
	a.BMSWrite = true
	if !locked(2) {
		t.Error("noch offen")
	}
}

func TestClockOutcome(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) []byte { b, _ := bms.RNClockData(make([]byte, 8), now.Add(d)); return b }
	for _, c := range []struct {
		old, actual time.Duration
		confirmed   bool
		want        string
	}{
		{time.Hour, 0, false, resultOK}, {time.Hour, time.Hour, true, resultUnchanged}, {0, 0, true, resultOK},
		{0, 0, false, resultUnchanged}, {time.Hour, 5 * time.Hour, true, resultUnexpected},
	} {
		if got := clockOutcome(now.Add(c.old), now, at(c.actual), time.Local, c.confirmed); got != c.want {
			t.Error(c, got)
		}
	}
}
