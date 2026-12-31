package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"bmsbalancer/internal/bms"
)

// History ist ein aus dem BMS gelesener Verlauf, in der Reihenfolge des BMS.
type History struct {
	Read    time.Time          `json:"read"`
	Entries []bms.HistoryEntry `json:"entries"`
	Missing int                `json:"missing"` // nicht lesbare Eintraege
	Partial bool               `json:"partial"` // vorzeitig beendet
}

// HistoryState zeigt der Oberflaeche, wie weit das Lesen ist.
type HistoryState struct {
	Running bool   `json:"running"`
	Address int    `json:"address"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Error   string `json:"error"`
}

// historyGiveUp ist die Zahl der Fehler in Folge, nach der das Lesen endet.
const historyGiveUp = 5

// StartHistory liest den Verlauf eines Akkus im Hintergrund.
func (a *App) StartHistory(address int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ready(); err != nil {
		return err
	}
	reader, ok := bms.ByID(a.cfg.Driver).(bms.HistoryReader)
	if !ok {
		return errors.New("für dieses BMS-Protokoll ist noch kein Lesen des Verlaufs eingebaut")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	a.busy, a.historyStop = "Verlauf lesen", cancel
	a.history = HistoryState{Running: true, Address: address}
	bus, gen := a.rs485, a.generation
	go func() {
		defer cancel()
		h, err := a.readHistory(ctx, reader, bus, address, gen)
		a.mu.Lock()
		defer a.mu.Unlock()
		a.busy, a.history.Running = "", false
		if err != nil {
			a.history.Error = err.Error()
			a.log.note(true, "Verlauf von BMS-Adresse %d: %v", address, err)
		}
		if h.Entries != nil && a.generation == gen {
			a.histories[address] = h
		}
	}()
	return nil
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

func (a *App) readHistory(ctx context.Context, reader bms.HistoryReader, bus bms.Bus, address, gen int) (History, error) {
	h := History{Read: time.Now()}
	total := 0
	err := a.onBus(ctx, gen, func() (err error) {
		total, err = reader.HistoryCount(ctx, bus, address)
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			err = errHistoryStopped
		}
		return h, err
	}
	if total == 0 {
		return h, errors.New("im BMS ist kein Verlauf gespeichert")
	}
	failed := 0
	for i := 1; i <= total; i++ {
		var e bms.HistoryEntry
		var readErr error
		err := a.onBus(ctx, gen, func() error {
			e, readErr = reader.HistoryEntry(ctx, bus, address, i)
			return nil
		})
		if err == nil && ctx.Err() != nil {
			err = errHistoryStopped
		}
		if err == nil && readErr != nil {
			h.Missing++
			if failed++; failed == historyGiveUp {
				err = fmt.Errorf("%d Einträge nacheinander nicht lesbar, zuletzt Eintrag %d: %w", failed, i, readErr)
			}
		}
		if err != nil {
			h.Partial = true
			return h, err
		}
		if readErr == nil {
			failed = 0
			// Kommt waehrenddessen ein Eintrag hinzu, rueckt der letzte nach.
			if n := len(h.Entries); n == 0 || h.Entries[n-1].Raw != e.Raw {
				h.Entries = append(h.Entries, e)
			}
		}
		a.mu.Lock()
		a.history.Done, a.history.Total = i, total
		a.mu.Unlock()
	}
	return h, nil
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
	handle := func(pattern string, work func(address int) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			address, err := strconv.Atoi(r.PathValue("address"))
			if err != nil || address < 0 || address >= 255 {
				http.Error(w, "Adresse ungültig", http.StatusBadRequest)
				return
			}
			v, err := work(address)
			reply(w, v, err)
		})
	}
	handle("GET /api/history/{address}", func(address int) (any, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		h := a.histories[address]
		if h.Entries == nil {
			h.Entries = []bms.HistoryEntry{}
		}
		return h, nil
	})
	handle("POST /api/history/{address}", func(address int) (any, error) { return "ok", a.StartHistory(address) })
	handle("POST /api/history/{address}/stop", func(int) (any, error) { a.StopHistory(); return "ok", nil })
}
