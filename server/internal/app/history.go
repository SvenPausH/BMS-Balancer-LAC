package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"bmsbalancer/internal/bms"
)

// History ist der gespeicherte Verlauf eines BMS, neueste Eintraege zuerst.
type History struct {
	Read    *time.Time         `json:"read"`    // zuletzt gelesen, null = noch nie
	Total   int                `json:"total"`   // gespeicherte Eintraege
	Matches int                `json:"matches"` // davon passend zum Filter
	Entries []bms.HistoryEntry `json:"entries"`
	Missing int                `json:"missing"` // beim letzten Mal nicht lesbar
	Refused int                `json:"refused"` // beim letzten Mal vom BMS abgelehnt
	Gap     bool               `json:"gap"`     // vielleicht fehlen Eintraege dazwischen
	Waiting bool               `json:"waiting"` // der Akku hat sich noch nicht gemeldet
}

// historyFile ist derselbe Verlauf auf der Festplatte. Gespeichert sind nur die
// Rohdaten: Eine neuere Version kann daraus mehr lesen.
type historyFile struct {
	Read    time.Time `json:"read"`
	Missing int       `json:"missing"`
	Refused int       `json:"refused,omitempty"`
	Gap     bool      `json:"gap"`
	Raw     []string  `json:"raw"`     // neueste zuerst, wie im BMS
	Ordered bool      `json:"ordered"` // vor 0.15.1 konnten nachgelesene Eintraege falsch stehen
}

// HistoryState zeigt der Oberflaeche, wie weit das Lesen ist.
type HistoryState struct {
	Running  bool   `json:"running"`
	Address  int    `json:"address"`
	Done     int    `json:"done"`
	Total    int    `json:"total"`
	All      bool   `json:"all"`   // liest alle Eintraege, nicht nur bis zu den bekannten
	Added    int    `json:"added"` // davon neu
	Finished bool   `json:"finished"`
	Error    string `json:"error"`
}

const (
	historyGiveUp = 5  // so viele Eintraege in Folge ohne Antwort beenden das Lesen
	historyRefuse = 20 // ebenso bei Eintraegen, die das BMS ablehnt
	historyKnown  = 3  // so viele bekannte Eintraege in Folge heissen: ab hier ist alles da
	historyDaily  = 24 * time.Hour
	historyRetry  = time.Hour
)

// historyPauses liegen vor den Wiederholungen. Antworten bleiben vor allem aus,
// wenn das WLAN des ESP32 kurz stockt, und kommen dann manchmal verspaetet.
var historyPauses = []time.Duration{300 * time.Millisecond, time.Second, 3 * time.Second}

// StartHistory liest den Verlauf eines Akkus im Hintergrund: mit all alle
// Eintraege, sonst nur die seit dem letzten Mal hinzugekommenen.
func (a *App) StartHistory(address int, all bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ready(); err != nil {
		return err
	}
	driver := bms.ByID(a.cfg.Driver)
	reader, ok := driver.(bms.HistoryReader)
	if !ok {
		return errors.New("für dieses BMS-Protokoll ist noch kein Lesen des Verlaufs eingebaut")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	a.busy, a.historyStop = "Verlauf lesen", cancel
	a.history = HistoryState{Running: true, Address: address, All: all}
	bus, gen := a.rs485, a.generation
	go func() {
		defer cancel()
		err := a.updateHistory(ctx, driver, reader, bus, address, gen, all)
		a.mu.Lock()
		defer a.mu.Unlock()
		a.busy, a.history.Running, a.history.Finished = "", false, true
		if err != nil {
			a.history.Error = err.Error()
			a.log.note(true, "Verlauf von BMS-Adresse %d: %v", address, err)
		}
	}()
	return nil
}

// updateHistory liest und fuehrt das Gelesene mit dem Gespeicherten zusammen.
func (a *App) updateHistory(ctx context.Context, driver bms.Driver, reader bms.HistoryReader, bus bms.Bus, address, gen int, all bool) error {
	// Immer neu fragen, damit die Eintraege sicher beim richtigen Akku landen.
	if err := a.onBus(ctx, gen, func() error { return a.identify(ctx, driver, bus, address, gen) }); err != nil {
		if ctx.Err() != nil {
			err = errHistoryStopped
		}
		return err
	}
	path, err := a.packFile(kindHistory, address)
	if err != nil {
		return err
	}
	var stored historyFile
	if err := loadJSON(path, &stored); err != nil {
		return err
	}
	known := map[string]bool{}
	entries := make([]bms.HistoryEntry, 0, len(stored.Raw))
	for _, raw := range stored.Raw {
		e, err := reader.DecodeHistory(raw)
		if err != nil {
			e.Raw, e.Key = raw, raw // behalten, auch wenn es nicht lesbar ist
		}
		entries = append(entries, e)
		known[e.Key] = true
	}
	if !stored.Ordered {
		slices.SortStableFunc(entries, func(a, b bms.HistoryEntry) int { return strings.Compare(b.Time, a.Time) })
	}
	all = all || stored.Gap || len(known) == 0
	a.mu.Lock()
	a.history.All = all
	a.mu.Unlock()

	next, read, added, err := a.readHistory(ctx, reader, bus, address, gen, all, known)
	if err != nil && added == 0 {
		return err // nichts Neues, der bisherige Stand gilt weiter
	}
	// Bricht das Lesen ab, bevor Bekanntes kam, fehlt dazwischen vielleicht etwas.
	next.Gap = err != nil || next.Missing > 0
	next.Read = time.Now()
	next.Ordered = true
	a.mu.Lock()
	inBMS, months := a.history.Total, a.cfg.HistoryMonths
	a.mu.Unlock()
	merged := mergeHistory(read, entries)
	kept := trimHistory(merged, inBMS, months, next.Read)
	for _, e := range kept {
		next.Raw = append(next.Raw, e.Raw)
	}
	if saveErr := saveJSON(path, next); saveErr != nil {
		return fmt.Errorf("Speichern fehlgeschlagen: %w", saveErr)
	}
	a.mu.Lock()
	a.historyRead[path] = next.Read
	a.mu.Unlock()
	if n := len(merged) - len(kept); n > 0 {
		a.log.note(false, "Verlauf von BMS-Adresse %d: %d Einträge älter als %d Monate gelöscht", address, n, months)
	}
	return err
}

// trimHistory entfernt am Ende die Eintraege, die aelter als months Monate sind.
// Was noch im BMS steht (die ersten inBMS), bleibt immer, sonst gaelte es beim
// naechsten Lesen als neu. Die Uhr im BMS kann falsch gehen: Ein einzelner alter
// Eintrag zwischen neueren bleibt, und einer aus der Zukunft haelt nichts auf.
func trimHistory(list []bms.HistoryEntry, inBMS, months int, now time.Time) []bms.HistoryEntry {
	if months <= 0 {
		return list
	}
	const layout = "2006-01-02 15:04:05"
	oldest, newest := now.AddDate(0, -months, 0).Format(layout), now.AddDate(0, 0, 1).Format(layout)
	n := len(list)
	for n > inBMS && (list[n-1].Time < oldest || list[n-1].Time > newest) {
		n--
	}
	return list[:n]
}

// mergeHistory ergaenzt das Gelesene um gespeicherte Eintraege, die diesmal
// fehlen. Sie bleiben hinter demselben Nachbarn wie bisher, und was das BMS
// nicht mehr hat, steht am Ende.
func mergeHistory(read, stored []bms.HistoryEntry) []bms.HistoryEntry {
	now := map[string]bool{}
	for _, e := range read {
		now[e.Key] = true
	}
	after := map[string][]bms.HistoryEntry{}
	var open []bms.HistoryEntry // seit dem letzten gemeinsamen Eintrag
	first, last := "", ""
	for _, e := range stored {
		switch {
		case !now[e.Key]:
			open = append(open, e)
			continue
		case last == "":
			first = e.Key
			after[""] = open
		default:
			after[last] = append(after[last], open...)
		}
		last, open = e.Key, nil
	}
	var out []bms.HistoryEntry
	for _, e := range read {
		if e.Key == first {
			out = append(out, after[""]...)
		}
		out = append(append(out, e), after[e.Key]...)
	}
	return append(out, open...)
}

// readHistory liest ab dem neuesten Eintrag. read ist das Gelesene, added die Zahl der Eintraege, die nicht in known stehen.
func (a *App) readHistory(ctx context.Context, reader bms.HistoryReader, bus bms.Bus, address, gen int, all bool, known map[string]bool) (h historyFile, read []bms.HistoryEntry, added int, err error) {
	seen := map[string]bool{}
	total := 0
	err = a.onBus(ctx, gen, func() (err error) {
		total, err = reader.HistoryCount(ctx, bus, address)
		return err
	})
	if ctx.Err() != nil {
		err = errHistoryStopped
	}
	if err == nil && total == 0 {
		err = errors.New("im BMS ist kein Verlauf gespeichert")
	}
	if err != nil {
		return h, nil, 0, err
	}
	failed, familiar, repeats, last := 0, 0, historyRepeats{}, ""
	started := time.Now()
	defer func() {
		a.log.note(false, "Verlauf von BMS-Adresse %d: %d Einträge in %.0f s gelesen, %d neu, %d Wiederholungen (%d direkt nach der normalen Abfrage), %d nicht lesbar, %d abgelehnt",
			address, len(read), time.Since(started).Seconds(), added, repeats.all, repeats.afterPoll, h.Missing, h.Refused)
	}()
	for i := 1; i <= total && (all || familiar < historyKnown); i++ {
		e, readErr, err := a.readEntry(ctx, reader, bus, address, gen, i, last, &repeats)
		if err == nil && readErr != nil {
			a.log.note(false, "Verlauf von BMS-Adresse %d: Eintrag %d nicht lesbar: %v", address, i, readErr)
			limit := historyGiveUp
			var refused bms.ReturnError
			if errors.As(readErr, &refused) {
				h.Refused++ // noch einmal alles zu lesen wuerde daran nichts aendern
				limit = historyRefuse
			} else {
				h.Missing++
			}
			if failed++; failed >= limit {
				err = fmt.Errorf("%d Einträge nacheinander nicht lesbar, zuletzt Eintrag %d: %w", failed, i, readErr)
			}
		}
		if err != nil {
			return h, read, added, err
		}
		if readErr == nil {
			failed, last = 0, e.Key
			// Kommt waehrenddessen ein Eintrag hinzu, rueckt der letzte nach.
			if !seen[e.Key] {
				seen[e.Key] = true
				read = append(read, e)
				if known[e.Key] {
					familiar++
				} else {
					familiar = 0
					added++
				}
			}
		}
		a.mu.Lock()
		a.history.Done, a.history.Total, a.history.Added = i, total, added
		a.mu.Unlock()
	}
	return h, read, added, nil
}

// historyRepeats zaehlt Wiederholungen und wie viele davon auf eine Anfrage
// folgten, die als erste nach der normalen Abfrage kam.
type historyRepeats struct{ all, afterPoll, polls int }

// readEntry liest Eintrag i und wiederholt das bei Fehlern. Zwischen den
// Versuchen ist der Bus frei. Die Antwort nennt keine Nummer: Ist sie gleich dem
// Eintrag davor (last), war es vielleicht dessen verspaetete Antwort.
func (a *App) readEntry(ctx context.Context, reader bms.HistoryReader, bus bms.Bus, address, gen, i int, last string, count *historyRepeats) (e bms.HistoryEntry, readErr, err error) {
	for repeats, doubted := 0, false; ; repeats++ {
		first := false
		err = a.onBus(ctx, gen, func() error {
			first, count.polls = count.polls != a.polls, a.polls
			e, readErr = reader.HistoryEntry(ctx, bus, address, i)
			return nil
		})
		if ctx.Err() != nil {
			err = errHistoryStopped
		}
		if err != nil {
			return e, nil, err
		}
		if readErr == nil {
			if last == "" || e.Key != last || doubted {
				return e, nil, nil
			}
			doubted = true
		} else {
			var refused bms.ReturnError
			if repeats >= len(historyPauses) || errors.As(readErr, &refused) && repeats > 0 {
				return e, readErr, nil
			}
		}
		count.all++
		if first {
			count.afterPoll++
		}
		sleep(ctx, historyPauses[min(repeats, len(historyPauses)-1)])
	}
}

// historyFilter waehlt gespeicherte Eintraege aus.
type historyFilter struct {
	only     bool   // nur mit Alarm, Schutz oder Stoerung
	from, to string // Tage wie 2027-01-31 laut Uhr im BMS, beide eingeschlossen, leer = offen
}

func (f historyFilter) validate() error {
	for _, day := range []string{f.from, f.to} {
		if _, err := time.Parse(time.DateOnly, day); day != "" && err != nil {
			return errors.New("ungültiges Datum")
		}
	}
	if f.from != "" && f.to != "" && f.to < f.from {
		return errors.New("das Datum „bis“ liegt vor „von“")
	}
	return nil
}

func (f historyFilter) match(e bms.HistoryEntry) bool {
	day := e.Time[:min(len(e.Time), len(time.DateOnly))]
	return (!f.only || len(e.Alarms)+len(e.Protects)+len(e.Faults) > 0) && day >= f.from && (f.to == "" || day <= f.to)
}

// StoredHistory liefert die neuesten limit Eintraege (0 = alle), die zum Filter passen.
func (a *App) StoredHistory(address, limit int, filter historyFilter) (History, error) {
	out := History{Entries: []bms.HistoryEntry{}}
	path, err := a.packFile(kindHistory, address)
	if err != nil {
		out.Waiting = true
		return out, nil
	}
	reader, ok := bms.ByID(a.config().Driver).(bms.HistoryReader)
	if !ok {
		return out, nil
	}
	var stored historyFile
	if err := loadJSON(path, &stored); err != nil || stored.Read.IsZero() {
		return out, err
	}
	out.Read, out.Total, out.Missing, out.Refused, out.Gap = &stored.Read, len(stored.Raw), stored.Missing, stored.Refused, stored.Gap
	for _, raw := range stored.Raw {
		full := limit > 0 && len(out.Entries) >= limit
		if full && filter == (historyFilter{}) {
			break
		}
		e, err := reader.DecodeHistory(raw)
		if err != nil || !filter.match(e) {
			continue
		}
		if out.Matches++; !full {
			out.Entries = append(out.Entries, e)
		}
	}
	if filter == (historyFilter{}) {
		out.Matches = out.Total
	}
	return out, nil
}

// runHistory liest den Verlauf einmal am Tag von selbst, wenn das an ist.
func (a *App) runHistory(ctx context.Context) {
	for ; ctx.Err() == nil; sleep(ctx, 10*time.Second) {
		a.autoHistory(time.Now())
	}
}

// autoHistory beginnt beim ersten Akku, dessen Verlauf an der Reihe ist.
func (a *App) autoHistory(now time.Time) {
	a.mu.Lock()
	var due []int
	if a.cfg.HistoryDaily && a.ready() == nil {
		for address := range a.idents {
			if now.Sub(a.historyAuto[address]) >= historyRetry {
				due = append(due, address)
			}
		}
	}
	_, able := bms.ByID(a.cfg.Driver).(bms.HistoryReader)
	a.mu.Unlock()
	if !able {
		return
	}
	slices.Sort(due)
	for _, address := range due {
		path, err := a.packFile(kindHistory, address)
		if err != nil {
			continue
		}
		a.mu.Lock()
		read, cached := a.historyRead[path]
		a.mu.Unlock()
		if !cached {
			var stored historyFile
			if err := loadJSON(path, &stored); err != nil {
				a.log.note(true, "Verlauf von BMS-Adresse %d: %v", address, err)
			}
			read = stored.Read
			a.mu.Lock()
			a.historyRead[path] = read
			a.mu.Unlock()
		}
		if now.Sub(read) < historyDaily {
			continue
		}
		if a.StartHistory(address, false) == nil {
			a.mu.Lock()
			a.historyAuto[address] = now
			a.mu.Unlock()
		}
		return
	}
}

// onBus fuehrt work aus, sobald der Bus frei ist. Ist die normale Abfrage
// faellig, hat sie Vorrang, damit in den Messwerten keine Luecke entsteht.
func (a *App) onBus(ctx context.Context, gen int, work func() error) error {
	for {
		a.busMu.Lock()
		if !time.Now().After(a.nextPoll) {
			break
		}
		a.busMu.Unlock()
		if err := a.historyAllowed(ctx, gen); err != nil {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer a.busMu.Unlock()
	if err := a.historyAllowed(ctx, gen); err != nil {
		return err
	}
	return work()
}

var errHistoryStopped = errors.New("Lesen abgebrochen")

func (a *App) historyAllowed(ctx context.Context, gen int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		return errHistoryStopped
	case a.generation != gen:
		return errors.New("Lesen beendet, weil die Einrichtung geändert wurde")
	case a.paused:
		return errors.New("Lesen beendet, weil die RS485-Abfrage pausiert wurde")
	case a.noPins():
		return errNoPins
	}
	return nil
}

// StopHistory bricht das Lesen ab; das bisher Gelesene bleibt.
func (a *App) StopHistory() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.historyStop != nil {
		a.historyStop()
	}
}

func (a *App) historyRoutes(mux *http.ServeMux) {
	handle := func(pattern string, work func(r *http.Request, address int) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			address, err := strconv.Atoi(r.PathValue("address"))
			if err != nil || address < 0 || address >= 255 {
				http.Error(w, "Adresse ungültig", http.StatusBadRequest)
				return
			}
			v, err := work(r, address)
			reply(w, v, err)
		})
	}
	handle("GET /api/history/{address}", func(r *http.Request, address int) (any, error) {
		q := r.URL.Query()
		limit := 500
		if q.Has("limit") {
			var err error
			if limit, err = strconv.Atoi(q.Get("limit")); err != nil || limit < 0 {
				return nil, errors.New("Anzahl ungültig")
			}
		}
		filter := historyFilter{q.Get("only") == "1", q.Get("from"), q.Get("to")}
		if err := filter.validate(); err != nil {
			return nil, err
		}
		return a.StoredHistory(address, limit, filter)
	})
	handle("POST /api/history/{address}", func(r *http.Request, address int) (any, error) {
		return "ok", a.StartHistory(address, r.URL.Query().Get("all") == "1")
	})
	handle("POST /api/history/{address}/stop", func(*http.Request, int) (any, error) { a.StopHistory(); return "ok", nil })
}
