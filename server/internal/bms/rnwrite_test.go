package bms

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func TestRNCRC(t *testing.T) {
	// Bekannter Wert des Rechenwerks fuer ein Nullwort (Startwert FFFFFFFF).
	if got := rnCRC(make([]byte, 4)); got != 0xC704DD7B {
		t.Errorf("%08X", got)
	}
}

func block(t *testing.T, s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRNChange(t *testing.T) {
	cell := block(t, "01010DDE0E4203E80D4803E80ED803E80D480032FF3860")
	pack := block(t, "01010000DDE00000E4200BB80000D48003E8FF3860")
	soc := block(t, "0101050008")
	temp := block(t, "01010C9E0CD000640C9E07D00ADC0AAA00640ADC07D0")

	out, err := RNChange("C0/01", cell, 16, map[string]float64{"Schutz 1": 3.64})
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Clone(cell)
	want[4], want[5] = 0x0E, 0x38
	if !bytes.Equal(out, want) {
		t.Errorf("%X", out)
	}
	if out, err = RNChange("C0/09", temp, 16, map[string]float64{"Übertemperatur Alarm": 49.5}); err != nil || out[2] != 0x0C || out[3] != 0x99 {
		t.Errorf("%X %v", out, err)
	}
	if out, err = RNChange(RNSOCAlarm, soc, 16, map[string]float64{"Alarm": 6}); err != nil || !bytes.Equal(out, []byte{1, 1, 6, 0, 8}) {
		t.Errorf("%X %v", out, err)
	}
	if out, err = RNChange("C0/04", pack, 16, map[string]float64{"Schutz": 58}); err != nil || !bytes.Equal(out[6:10], []byte{0, 0, 0xE2, 0x90}) {
		t.Errorf("%X %v", out, err)
	}
	for _, bad := range []struct {
		code  string
		data  []byte
		cells int
		want  map[string]float64
	}{
		{"C0/01", cell, 16, map[string]float64{"Schutz 1": 3.9}},                                         // ueber der Grenze
		{"C0/01", cell, 16, map[string]float64{"Schutz 1": 3.52}},                                        // unter dem Alarm
		{"C0/01", cell, 16, map[string]float64{"Schutz 1 Rückkehr": 3.6, "Alarm": 3.6, "Schutz 1": 3.6}}, // gleich
		{"C0/01", cell, 16, map[string]float64{"Schutz 1": 3.6405}},                                      // Nachkommastellen
		{"C0/01", cell, 16, map[string]float64{"Freigabestrom": 1}},                                      // nicht freigegeben
		{"C0/01", cell, 16, map[string]float64{"Schutz 1": 3.65}},                                        // unveraendert
		{"C0/01", cell[:20], 16, map[string]float64{"Schutz 1": 3.64}},                                   // andere Laenge
		{"C0/04", pack, 0, map[string]float64{"Schutz": 58}},                                             // Zellenzahl unbekannt
		{"C0/04", pack, 8, map[string]float64{"Schutz": 58}},
		{"C2/40", soc, 16, map[string]float64{"Alarm": 6}},
		{"C0/08", soc, 16, map[string]float64{"Alarm": 6}},
	} {
		if out, err := RNChange(bad.code, bad.data, bad.cells, bad.want); err == nil {
			t.Errorf("%s %v: %X", bad.code, bad.want, out)
		}
	}
}

func TestRNWriteRequest(t *testing.T) {
	req, err := rnWriteRequest(1, RNSOCAlarm, []byte{1, 1, 6, 0, 8})
	if err != nil {
		t.Fatal(err)
	}
	if f, skipped, rest := nextFrame(req); f == nil || skipped != 0 || len(rest) != 0 {
		t.Errorf("%X", req)
	}
	if !bytes.Equal(req[:len(req)-3], block(t, "3745110146C1400CC10EC55C01060008C5000001")) {
		t.Errorf("%X", req)
	}
	// Mitschnitte der Gobel-Software an zwei RN150, beide vom BMS bestaetigt.
	for want, at := range map[string]time.Time{
		"3745110246C3100FC309C55C021A0C1D141022C5000001FB870D": time.Date(2026, 12, 29, 20, 16, 34, 0, time.UTC),
		"3745110146C3100FC309C55C011A0C1D141126C5000001FB840D": time.Date(2026, 12, 29, 20, 17, 38, 0, time.UTC),
	} {
		address := want[7] - '0'
		data, _ := RNClockData([]byte{1, address, 0, 0, 0, 0, 0, 0}, at)
		if req, err := rnWriteRequest(int(address), RNClock, data); err != nil || !bytes.Equal(req, block(t, want)) {
			t.Errorf("%X statt %s, %v", req, want, err)
		}
	}
	for _, code := range []string{"C2/40", "C0/08", "C2/01", "C2/02", "C2/05", "C8/01", "B1/00", ""} {
		if r, err := rnWriteRequest(1, code, []byte{1, 1, 6, 0, 8}); err == nil {
			t.Errorf("%s: %X", code, r)
		}
	}
	for _, bad := range [][]byte{{1, 2, 6, 0, 8}, {2, 1, 6, 0, 8}, {1}} {
		if _, err := rnWriteRequest(1, RNSOCAlarm, bad); err == nil {
			t.Error(bad)
		}
	}
}

func TestRNClock(t *testing.T) {
	now := time.Date(2026, 12, 29, 16, 5, 9, 0, time.UTC)
	b, err := RNClockData(make([]byte, 8), now)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := RNClockTime(b, time.UTC); !ok || !got.Equal(now) {
		t.Error(got, ok)
	}
	if _, ok := RNClockTime([]byte{1, 1, 0, 0, 0, 31, 2, 26}, time.UTC); ok {
		t.Error("31. Februar")
	}
}

type replayBus struct{ sent, reply []byte }

func (b *replayBus) Query(_ context.Context, req []byte, extract func([]byte) []byte) ([]byte, error) {
	b.sent = bytes.Clone(req)
	if f := extract(b.reply); f != nil {
		return f, nil
	}
	return nil, errors.New("keine Antwort")
}

// Mitschnitt vom 2027-01-02: Die Gobel-Software stellt den SOC-Alarm eines RN150
// von 6 auf 5 % und zurueck, das BMS bestaetigt beides.
func TestRNWriteSOCAlarm(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		read, write string
		want        float64
	}{
		{"374511024600300DC00EC55C010206000842E18027FBA00D", "3745110246C1400CC10EC55C02050008C5000001FBD50D", 5},
		{"374511024600300DC00EC55C010205000893183814FC740D", "3745110246C1400CC10EC55C02060008C5000001FBD40D", 6},
	} {
		bus := &replayBus{reply: block(t, c.read)}
		old, err := RNReadBlock(ctx, bus, 2, RNSOCAlarm)
		if err != nil || !bytes.Equal(bus.sent, block(t, "3745110246C0C004C00EC55CFC340D")) {
			t.Fatalf("%X %v", bus.sent, err)
		}
		data, err := RNChange(RNSOCAlarm, old, 16, map[string]float64{"Alarm": c.want})
		if err != nil {
			t.Fatal(err)
		}
		bus.reply = block(t, "374511024600C004C10EC55CFCF30D")
		if err := RNWriteBlock(ctx, bus, 2, RNSOCAlarm, data); err != nil {
			t.Error(err)
		}
		if !bytes.Equal(bus.sent, block(t, c.write)) {
			t.Errorf("%X", bus.sent)
		}
	}
}
