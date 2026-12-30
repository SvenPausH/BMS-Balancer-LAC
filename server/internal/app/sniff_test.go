package app

import (
	"context"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/sim"
)

func TestSniff(t *testing.T) {
	g, err := sim.Start(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	g.Noisy.Store(true)
	a, err := New(filepath.Join(t.TempDir(), "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	if a.StartSniff() == nil {
		t.Error("ohne Gateway")
	}
	if err := a.SetConfig(Config{Gateway: "127.0.0.1", Driver: "rn", Addresses: []int{1, 2}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "Messwerte", func() bool { return len(a.Snapshot().Packs) == 2 })
	if err := a.StartSniff(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Verkehr der Akkus", func() bool { return a.Snapshot().Sniff.Routine > 0 })
	stats, _ := a.log.snapshot()
	// Leseanfrage, Bestaetigung und ein Schreibbefehl, dieser in Stuecken, dazu Muell.
	read := "37451101 46C0C004 C001C55C FC420D"
	send := func(s string) {
		b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
		if err != nil {
			t.Fatal(err)
		}
		g.Inject(b)
	}
	send(read)
	write := rnFrame(1, 0xC1, "C10EC55C 0101050008 11223344")
	send(write[:20])
	time.Sleep(20 * time.Millisecond)
	send(write[20:] + "FFAA")
	send(rnFrame(1, 0, "C10EC55C"))
	waitFor(t, "Mitschnitt", func() bool { return a.Snapshot().Sniff.Other >= 3 })
	time.Sleep(300 * time.Millisecond)
	text, err := a.sniffText()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Anfrage C0/01 Adresse 1", "SCHREIBBEFEHL Anfrage C1/0E Adresse 1 | 37 45 11 01 46 C1", "01 01 05 00 08 11 22 33 44", "Bestätigung C1/0E Adresse 1"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q fehlt in\n%s", want, text)
		}
	}
	if s := a.Snapshot().Sniff; s.Writes != 1 || !s.Active {
		t.Errorf("%+v", s)
	}
	after, _ := a.log.snapshot()
	if after.Clean+after.Mixed+after.Disturbed+after.Silent != stats.Clean+stats.Mixed+stats.Disturbed+stats.Silent || g.Writes.Load() != 0 {
		t.Error("beim Mithören gesendet", stats, after)
	}
	a.SetPaused(false)
	if s := a.Snapshot(); s.Sniff.Active || s.Paused {
		t.Error("Abfrage läuft nicht wieder")
	}
}

func TestSniffRaw(t *testing.T) {
	var s sniffer
	s.start(true)
	s.feed([]byte{0xDD, 0xA5})
	s.feed([]byte{0x03})
	s.feed(nil) // noch keine Pause
	if n := s.snapshot().Other; n != 0 {
		t.Errorf("%d Nachrichten vor der Pause", n)
	}
	time.Sleep(2 * sniffGap)
	s.feed([]byte{0x77})
	s.stop() // schreibt auch den Rest
	if st := s.snapshot(); st.Other != 2 || !st.Raw || st.Active {
		t.Errorf("%+v", st)
	}
	if text := s.text.String(); !strings.Contains(text, "3 Bytes | DD A5 03\n") || !strings.Contains(text, "1 Bytes | 77\n") {
		t.Error(text)
	}
}

// rnFrame baut einen RN-Rahmen mit gueltiger Pruefsumme.
func rnFrame(address, cid2 byte, info string) string {
	b, err := hex.DecodeString(strings.ReplaceAll(info, " ", ""))
	if err != nil {
		panic(err)
	}
	n := len(b)
	l := (16-(n>>8+n>>4&15+n&15)&15)&15<<4 | n>>8
	f := append([]byte{0x37, 0x45, 0x11, address, 0x46, cid2, byte(l), byte(n)}, b...)
	var sum uint16
	for _, v := range f[2:] {
		sum += uint16(v)
	}
	return strings.ToUpper(hex.EncodeToString(append(f, byte(-sum>>8), byte(-sum), 0x0D)))
}
