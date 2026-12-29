package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
)

const (
	eventRestart = "restart"
	eventSOCJump = "soc_jump"

	eventsKept     = 50
	restartSignals = time.Minute      // so lange gehoeren Anzeichen eines Neustarts zusammen
	restartSettle  = 30 * time.Second // danach steht der neu geschaetzte SOC fest
	jumpMaxGap     = 10 * time.Minute // ueber laengere Luecken ist ein Sprung nicht zu beurteilen
)

// BMSEvent ist eine Auffaelligkeit: ein Neustart des BMS oder ein SOC-Sprung,
// den der gemessene Strom nicht erklaert.
type BMSEvent struct {
	Time            time.Time `json:"time"`
	Address         int       `json:"address"`
	Kind            string    `json:"kind"`
	Silent          float64   `json:"silent_s,omitempty"` // Sekunden zwischen den Messwerten davor und danach
	SOCBefore       float64   `json:"soc_before"`
	SOCAfter        float64   `json:"soc_after"`
	RemainingBefore float64   `json:"remaining_before_ah"`
	RemainingAfter  float64   `json:"remaining_after_ah"`
}

// Text beschreibt das Ereignis in einem Satz.
func (e BMSEvent) Text() string {
	number := func(v float64) string { return strings.Replace(fmt.Sprintf("%.1f", v), ".", ",", 1) }
	s := "SOC-Sprung ohne passenden Strom"
	if e.Kind == eventRestart {
		s = fmt.Sprintf("BMS neu gestartet, %.0f s ohne Messwerte", e.Silent)
	}
	s += fmt.Sprintf(". SOC vorher %s %%, danach %s %%", number(e.SOCBefore), number(e.SOCAfter))
	if e.RemainingBefore > 0 || e.RemainingAfter > 0 {
		s += fmt.Sprintf(" (%s Ah, danach %s Ah)", number(e.RemainingBefore), number(e.RemainingAfter))
	}
	return s
}

// MarshalJSON gibt den Text gleich mit.
func (e BMSEvent) MarshalJSON() ([]byte, error) {
	type plain BMSEvent
	return json.Marshal(struct {
		plain
		Text string `json:"text"`
	}{plain(e), e.Text()})
}

// packWatch verfolgt einen Akku. Alle Methoden sind frei von Uhr und Dateien.
type packWatch struct {
	last            bms.Pack
	lastAt          time.Time
	silent, invalid time.Time // letztes Anzeichen dieser Art
	restart         *BMSEvent // erkannt, wartet auf den neuen SOC
}

func limitsZero(p bms.Pack) bool {
	return p.MaxCharge != nil && p.MaxDisch != nil && *p.MaxCharge == 0 && *p.MaxDisch == 0
}

// failed merkt sich eine misslungene Abfrage.
func (w *packWatch) failed(err error, at time.Time) {
	var rtn bms.ReturnError
	switch {
	case errors.Is(err, gateway.ErrTimeout):
		w.silent = at
	case errors.As(err, &rtn) && rtn == bms.RNInvalidData:
		w.invalid = at
	}
}

// measured wertet neue Messwerte aus. started meldet einen eben erkannten
// Neustart, done ein fertiges Ereignis.
func (w *packWatch) measured(p bms.Pack, at time.Time) (started bool, done *BMSEvent) {
	before, gap := w.last, at.Sub(w.lastAt)
	first := w.lastAt.IsZero()
	recent := func(t time.Time) bool { return !t.IsZero() && at.Sub(t) < restartSignals }
	defer func() { w.last, w.lastAt = p, at }()
	if w.restart != nil {
		if at.Sub(w.restart.Time) < restartSettle+time.Duration(w.restart.Silent)*time.Second {
			return false, nil
		}
		done, w.restart = w.restart, nil
		done.SOCAfter, done.RemainingAfter = p.SOC, p.Remaining
		return false, done
	}
	if first {
		return false, nil
	}
	signs := 0
	for _, sign := range []bool{recent(w.silent), recent(w.invalid), limitsZero(p) && !limitsZero(before)} {
		if sign {
			signs++
		}
	}
	if signs >= 2 {
		w.silent, w.invalid = time.Time{}, time.Time{}
		w.restart = &BMSEvent{Time: w.lastAt, Address: p.Address, Kind: eventRestart, Silent: math.Round(gap.Seconds()),
			SOCBefore: before.SOC, RemainingBefore: before.Remaining}
		return true, nil
	}
	if gap <= jumpMaxGap && jumped(before, p, gap) {
		return false, &BMSEvent{Time: at, Address: p.Address, Kind: eventSOCJump, SOCBefore: before.SOC, SOCAfter: p.SOC,
			RemainingBefore: before.Remaining, RemainingAfter: p.Remaining}
	}
	return false, nil
}

// jumped vergleicht die Aenderung der Restkapazitaet mit dem, was der Strom in
// der Zeit hoechstens bewegt haben kann. Der Zuschlag deckt Lastspitzen ab.
func jumped(a, b bms.Pack, gap time.Duration) bool {
	if a.Full <= 0 || b.Full <= 0 {
		return math.Abs(b.SOC-a.SOC) > 5
	}
	current := 20 + 1.5*math.Max(math.Abs(a.Current), math.Abs(b.Current))
	return math.Abs(b.Remaining-a.Remaining) > current*gap.Hours()+math.Max(3, 0.02*b.Full)
}

func (a *App) eventsPath() string {
	return filepath.Join(filepath.Dir(a.path), "bms-ereignisse.jsonl")
}

func (a *App) loadEvents() {
	data, err := os.ReadFile(a.eventsPath())
	if err != nil {
		return
	}
	for lines := bufio.NewScanner(bytes.NewReader(data)); lines.Scan(); {
		var e BMSEvent
		if json.Unmarshal(lines.Bytes(), &e) == nil && !e.Time.IsZero() {
			a.keepEvent(e)
		}
	}
}

// keepEvent haelt die neuesten Ereignisse vorn.
func (a *App) keepEvent(e BMSEvent) {
	a.events = append([]BMSEvent{e}, a.events[:min(len(a.events), eventsKept-1)]...)
}

func (a *App) watch(address int) *packWatch {
	w := a.watches[address]
	if w == nil {
		w = &packWatch{}
		a.watches[address] = w
	}
	return w
}

// observe haelt Auffaelligkeiten fest. Der Aufrufer haelt a.mu.
func (a *App) observe(p bms.Pack, at time.Time) {
	started, done := a.watch(p.Address).measured(p, at)
	if started {
		a.log.note(true, "BMS-Adresse %d: Neustart des BMS erkannt", p.Address)
	}
	if done == nil {
		return
	}
	a.keepEvent(*done)
	a.log.note(true, "BMS-Adresse %d: %s", p.Address, done.Text())
	if err := appendLine(a.eventsPath(), done); err != nil {
		a.log.note(true, "Ereignis ließ sich nicht speichern: %v", err)
	}
}
