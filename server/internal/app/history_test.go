package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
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
	if s := a.Snapshot(); s.History.Error != "" || s.Busy != "" || len(got.Entries) != sim.HistorySize || got.Missing != 0 || got.Gap || s.History.Added != sim.HistorySize {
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
	if !got.Gap || len(got.Entries) < 3 || a.Snapshot().History.Error == "" {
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

// Verlauf und Einstellungen ueberstehen einen Neustart und gehoeren zum BMS,
// nicht zur Adresse.
func TestStoredPerPack(t *testing.T) {
	g, err := sim.Start(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"gateway":"127.0.0.1","driver":"rn","addresses":[1,2],"bms_seconds":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	start := func() (*App, http.Handler, func()) {
		a, err := New(path, g.RS485Port, g.BLEPort)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { a.Run(ctx); close(done) }()
		return a, a.Handler(), func() { cancel(); <-done; a.rs485.Shutdown(); a.ble.Shutdown() }
	}
	stored := func(h http.Handler, address, query string) (out History) {
		t.Helper()
		if code := call(t, h, "GET", "/api/history/"+address+query, "", &out); code != 200 {
			t.Fatal(code)
		}
		return out
	}
	read := func(a *App, h http.Handler, address, query string) HistoryState {
		t.Helper()
		if code := call(t, h, "POST", "/api/history/"+address+query, "", nil); code != 200 {
			t.Fatal(code)
		}
		waitFor(t, "Verlauf", func() bool { return !a.Snapshot().History.Running })
		return a.Snapshot().History
	}

	a, h, stop := start()
	if got := stored(h, "2", ""); !got.Waiting || got.Read != nil {
		t.Errorf("vor der ersten Antwort: %+v", got)
	}
	waitFor(t, "Seriennummern", func() bool { return !stored(h, "1", "").Waiting && !stored(h, "2", "").Waiting })
	if got := stored(h, "2", ""); got.Read != nil {
		t.Errorf("nie gelesen: %+v", got)
	}

	// Ein Abbruch laesst eine Luecke, die das naechste Lesen schliesst.
	call(t, h, "POST", "/api/history/2", "", nil)
	waitFor(t, "Fortschritt", func() bool { return a.Snapshot().History.Done > 4 })
	call(t, h, "POST", "/api/history/2/stop", "", nil)
	waitFor(t, "Abbruch", func() bool { return !a.Snapshot().History.Running })
	part := stored(h, "2", "")
	if s := read(a, h, "2", ""); !part.Gap || !s.All || s.Error != "" || s.Added != sim.HistorySize-part.Total {
		t.Errorf("%+v nach %d Eintraegen", s, part.Total)
	}
	var settings, again SettingsRead
	if code := call(t, h, "POST", "/api/settings/2", "", &settings); code != 200 {
		t.Fatal(code)
	}
	stop()

	a, h, stop = start()
	defer func() { stop() }()
	waitFor(t, "Seriennummern", func() bool { return !stored(h, "2", "").Waiting })
	if got := stored(h, "2", "?limit=5"); got.Total != sim.HistorySize || len(got.Entries) != 5 || got.Gap {
		t.Errorf("nach dem Neustart: %+v", got)
	}
	if got := stored(h, "2", "?limit=2&only=1"); got.Matches != 6 || len(got.Entries) != 2 {
		t.Errorf("Filter: %+v", got)
	}
	days := stored(h, "2", "").Entries
	day := days[len(days)-1].Time[:10]
	if got := stored(h, "2", "?limit=1&from="+day+"&to="+day); got.Matches < 1 || len(got.Entries) != 1 || got.Entries[0].Time[:10] != day {
		t.Errorf("Zeitraum: %+v", got)
	}
	if got := stored(h, "2", "?to=2001-01-01"); got.Matches != 0 || got.Total != sim.HistorySize {
		t.Errorf("leerer Zeitraum: %+v", got)
	}
	for _, query := range []string{"?from=gestern", "?from=2027-01-02&to=2027-01-01"} {
		if code := call(t, h, "GET", "/api/history/2"+query, "", nil); code != 400 {
			t.Errorf("%s: %d", query, code)
		}
	}
	call(t, h, "GET", "/api/settings/2", "", &again)
	if !again.Read.Equal(settings.Read) || len(again.List) != len(settings.List) {
		t.Fatalf("Einstellungen nach dem Neustart: %+v", again)
	}
	for i := range again.List {
		x, y := again.List[i], settings.List[i]
		if x.Raw != y.Raw || !reflect.DeepEqual(x.Values, y.Values) || x.Edits != nil || x.Clock {
			t.Errorf("%+v statt %+v", x, y)
		}
	}

	// Nur neue Eintraege lesen, alte behalten.
	g.HistoryNew.Store(2)
	if s := read(a, h, "2", ""); s.Added != 2 || s.Done != 2+historyKnown || s.All {
		t.Errorf("%+v", s)
	}
	got := stored(h, "2", "")
	if got.Total != sim.HistorySize+2 || got.Gap {
		t.Errorf("%d Eintraege", got.Total)
	}
	for i := 1; i < len(got.Entries); i++ {
		if got.Entries[i-1].Time <= got.Entries[i].Time {
			t.Fatalf("Reihenfolge: %s vor %s", got.Entries[i-1].Time, got.Entries[i].Time)
		}
	}
	g.HistoryLost.Store(20) // einzelne Antworten bleiben aus
	if s := read(a, h, "2", "?all=1"); s.Added != 0 || s.Done != sim.HistorySize || stored(h, "2", "").Total != got.Total {
		t.Errorf("%+v", s)
	}

	if got := stored(h, "2", ""); got.Missing != 0 || got.Gap {
		t.Errorf("trotz Wiederholung: %+v", got.Missing)
	}
	g.HistoryLost.Store(0)

	// Von selbst nur, wenn eingeschaltet, und dann einmal am Tag.
	a.autoHistory(time.Now().Add(25 * time.Hour))
	if a.Snapshot().History.Running {
		t.Error("ungefragt gelesen")
	}
	a.mu.Lock()
	a.cfg.HistoryDaily = true
	a.mu.Unlock()
	a.historyAuto[1] = time.Now().Add(25 * time.Hour) // Akku 1 war gerade dran
	a.autoHistory(time.Now())
	if a.Snapshot().History.Running {
		t.Error("zu frueh gelesen")
	}
	a.autoHistory(time.Now().Add(25 * time.Hour))
	if s := a.Snapshot().History; !s.Running || s.Address != 2 {
		t.Errorf("%+v", s)
	}
	waitFor(t, "Verlauf", func() bool { return !a.Snapshot().History.Running })

	// Vertauschte Akkus: Der Verlauf wandert mit.
	g.Swapped.Store(3)
	if s := read(a, h, "1", ""); s.Added != 0 || s.All {
		t.Errorf("nach dem Tausch: %+v", s)
	}
	if got := stored(h, "1", ""); got.Total != sim.HistorySize+2 {
		t.Errorf("nach dem Tausch: %d Eintraege", got.Total)
	}

	a.forgetSettings(1)
	again = SettingsRead{}
	call(t, h, "GET", "/api/settings/1", "", &again)
	if again.List != nil {
		t.Error("nach dem Schreiben nicht verworfen")
	}
}

// fakeHistory liefert Eintrag i als Schluessel "i", ausser answer bestimmt etwas anderes.
type fakeHistory struct {
	total  int
	asked  map[int]int
	answer func(i, try int) (key string, err error)
}

func (f *fakeHistory) HistoryCount(context.Context, bms.Bus, int) (int, error) { return f.total, nil }
func (f *fakeHistory) DecodeHistory(raw string) (bms.HistoryEntry, error) {
	return bms.HistoryEntry{Raw: raw, Key: raw}, nil
}
func (f *fakeHistory) HistoryEntry(_ context.Context, _ bms.Bus, _, i int) (bms.HistoryEntry, error) {
	f.asked[i]++
	key, err := f.answer(i, f.asked[i])
	if key == "" {
		key = fmt.Sprint(i)
	}
	return bms.HistoryEntry{Raw: key, Key: key}, err
}

func TestHistoryRepeats(t *testing.T) {
	defer func(old []time.Duration) { historyPauses = old }(historyPauses)
	historyPauses = []time.Duration{0, 0, 0}
	a, err := New(filepath.Join(t.TempDir(), "config.json"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	a.nextPoll = time.Now().Add(time.Hour)
	read := func(total int, answer func(i, try int) (string, error)) (historyFile, *fakeHistory, error) {
		f := &fakeHistory{total, map[int]int{}, answer}
		h, list, _, err := a.readHistory(context.Background(), f, nil, 2, a.generation, true, nil)
		for _, e := range list {
			h.Raw = append(h.Raw, e.Raw)
		}
		return h, f, err
	}
	all := []string{"1", "2", "3", "4", "5", "6"}

	h, _, err := read(6, func(i, try int) (string, error) {
		if i == 3 && try < 4 || i == 5 && try < 2 {
			return "", gateway.ErrTimeout
		}
		return "", nil
	})
	if err != nil || h.Missing != 0 || !reflect.DeepEqual(h.Raw, all) {
		t.Errorf("ausgebliebene Antworten: %+v, %v", h, err)
	}

	// Die Antwort auf 3 kommt verspaetet und wirkt wie die auf 4.
	h, _, err = read(6, func(i, try int) (string, error) {
		if i == 4 && try == 1 {
			return "3", nil
		}
		return "", nil
	})
	if err != nil || !reflect.DeepEqual(h.Raw, all) {
		t.Errorf("verspaetete Antwort: %+v, %v", h, err)
	}

	// Kommt ein Eintrag hinzu, ist die Wiederholung echt.
	h, _, err = read(6, func(i, _ int) (string, error) {
		if i >= 4 {
			return fmt.Sprint(i - 1), nil
		}
		return "", nil
	})
	if err != nil || !reflect.DeepEqual(h.Raw, all[:5]) {
		t.Errorf("neuer Eintrag: %+v, %v", h, err)
	}

	h, f, err := read(6, func(i, _ int) (string, error) {
		if i == 2 {
			return "", bms.RNInvalidData
		}
		return "", nil
	})
	if err != nil || h.Missing != 0 || h.Refused != 1 || len(h.Raw) != 5 || f.asked[2] != 2 {
		t.Errorf("abgelehnt: %+v, %v, %v", h, f.asked, err)
	}

	h, f, err = read(100, func(i, _ int) (string, error) {
		if i > 2 {
			return "", gateway.ErrTimeout
		}
		return "", nil
	})
	if !errors.Is(err, gateway.ErrTimeout) || h.Missing != historyGiveUp || f.asked[8] != 0 {
		t.Errorf("stumm: %+v, %v", h, err)
	}
}

func TestHistoryFilter(t *testing.T) {
	for _, c := range []struct {
		from, to string
		want     bool
	}{
		{"", "", true}, {"2027-01-02", "2027-01-02", true}, {"2027-01-02", "", true}, {"", "2027-01-02", true},
		{"2027-01-03", "", false}, {"", "2027-01-01", false},
	} {
		if (historyFilter{from: c.from, to: c.to}).match(bms.HistoryEntry{Time: "2027-01-02 23:59:59"}) != c.want {
			t.Errorf("%+v", c)
		}
	}
}

func TestTrimHistory(t *testing.T) {
	now := time.Date(2027, 6, 15, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name          string
		inBMS, months int
		times         string
		want          int
	}{
		{"nach 3 Monaten", 1, 3, "2027-06-15 2027-03-16 2027-03-14 2026-01-01", 2},
		{"nach 1 Jahr", 1, 12, "2027-06-15 2027-03-16 2027-03-14 2026-01-01", 3},
		{"für immer", 1, -1, "2027-06-15 2001-01-01", 2},
		{"noch im BMS", 3, 3, "2027-06-15 2026-01-02 2026-01-01 2025-01-01", 3},
		{"Uhr stand falsch", 1, 3, "2027-06-15 2000-01-01 2027-06-14", 3},
		{"Uhr ging vor", 1, 3, "2027-06-15 2099-01-01 2026-01-01", 1},
	} {
		var list []bms.HistoryEntry
		for _, day := range strings.Fields(c.times) {
			list = append(list, bms.HistoryEntry{Time: day + " 00:00:00"})
		}
		if got := trimHistory(list, c.inBMS, c.months, now); len(got) != c.want {
			t.Errorf("%s: %d statt %d", c.name, len(got), c.want)
		}
	}
}

func TestMergeHistory(t *testing.T) {
	list := func(keys string) (out []bms.HistoryEntry) {
		for _, k := range strings.Fields(keys) {
			out = append(out, bms.HistoryEntry{Key: k})
		}
		return out
	}
	for _, c := range []struct{ read, stored, want string }{
		{"1 2 3", "", "1 2 3"},
		{"1 2 3 4", "3 4 5 6", "1 2 3 4 5 6"},     // neue oben, vom BMS vergessene unten
		{"1 2 4 5", "1 2 3 4 5 6", "1 2 3 4 5 6"}, // 3 diesmal nicht lesbar
		{"1 3 4", "2 3 4", "1 2 3 4"},             // der bisher neueste diesmal nicht lesbar
		{"1 2 3 4", "1 2 5", "1 2 3 4 5"},
		{"1 2", "3 4", "1 2 3 4"},
	} {
		var got []string
		for _, e := range mergeHistory(list(c.read), list(c.stored)) {
			got = append(got, e.Key)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%q + %q: %q", c.read, c.stored, got)
		}
	}
}
