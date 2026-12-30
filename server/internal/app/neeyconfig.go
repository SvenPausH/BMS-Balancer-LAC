package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"bmsbalancer/internal/gateway"
	"bmsbalancer/internal/neey"
)

// NeeyBackup sind die Einstellungen eines Balancers vor einer Aenderung.
type NeeyBackup struct {
	Time   time.Time   `json:"time"`
	MAC    string      `json:"mac"`
	Model  string      `json:"model"`
	Values neey.Values `json:"values"`
	Raw    string      `json:"raw"`
}

// NeeyConfig ist alles, was die Oberflaeche zum Aendern braucht.
type NeeyConfig struct {
	MAC     string       `json:"mac"`
	Fields  []neey.Field `json:"fields"`
	Values  neey.Values  `json:"values"`
	Backups []NeeyBackup `json:"backups"`
}

// NeeyResult ist das Ergebnis je geaenderter Einstellung.
type NeeyResult struct {
	Name   string `json:"name"`
	Old    string `json:"old"`
	Wanted string `json:"wanted"`
	Actual string `json:"actual"` // leer, wenn das Ruecklesen misslang
	OK     bool   `json:"ok"`
}

func (a *App) backupPath() string {
	return filepath.Join(filepath.Dir(a.path), "neey-sicherungen.jsonl")
}

// saveBackup haengt die Sicherung an und stellt sicher, dass sie auf der Platte liegt.
func (a *App) saveBackup(b NeeyBackup) error { return appendLine(a.backupPath(), b) }

func appendLine(path string, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	// Der Zeilenanfang trennt auch von einer zuvor abgebrochenen Zeile.
	if _, err := f.Write(append(append([]byte("\n"), line...), '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// backups liefert die letzten Sicherungen eines Balancers, neueste zuerst.
func (a *App) backups(mac string) ([]NeeyBackup, error) {
	out := []NeeyBackup{}
	data, err := os.ReadFile(a.backupPath())
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	for lines := bufio.NewScanner(bytes.NewReader(data)); lines.Scan(); {
		var b NeeyBackup
		if json.Unmarshal(lines.Bytes(), &b) == nil && b.MAC == mac {
			out = append([]NeeyBackup{b}, out[:min(len(out), 19)]...)
		}
	}
	return out, nil
}

func (a *App) balancer(mac string) (ref BalancerRef, state BalancerState, ble *gateway.BLE, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, b := range a.cfg.Balancers {
		if b.MAC == mac {
			return b, *a.balancers[mac], a.ble, nil
		}
	}
	return ref, state, nil, errors.New("dieser Balancer ist nicht eingerichtet")
}

// NeeyConfig liefert die zuletzt gelesenen Einstellungen und ihre Grenzen.
func (a *App) NeeyConfig(mac string) (NeeyConfig, error) {
	_, s, _, err := a.balancer(mac)
	if err != nil {
		return NeeyConfig{}, err
	}
	if s.Settings == nil {
		if s.Error != "" {
			return NeeyConfig{}, errors.New("die Einstellungen konnten noch nicht gelesen werden: " + s.Error)
		}
		return NeeyConfig{}, errors.New("die Einstellungen werden noch gelesen, bitte kurz warten")
	}
	fields, err := neey.Fields(*s.Info, *s.Settings, s.newLayout)
	if err != nil {
		return NeeyConfig{}, err
	}
	backups, err := a.backups(mac)
	return NeeyConfig{MAC: mac, Fields: fields, Values: s.Settings.Values(), Backups: backups}, err
}

// WriteNeey schreibt geaenderte Einstellungen. before ist der Stand, den der
// Benutzer beim Bestaetigen gesehen hat.
func (a *App) WriteNeey(ctx context.Context, mac string, before, want neey.Values) ([]NeeyResult, error) {
	ref, state, ble, err := a.balancer(mac)
	if err != nil {
		return nil, err
	}
	if a.NeeyFree() {
		return nil, errors.New("Bluetooth ist gerade für die Handy-App freigegeben. Bitte zuerst wieder verbinden")
	}
	var changes []neey.Field
	var old neey.Values
	wrote := false
	writeErr := ble.Session(ctx, ref.MAC, ref.Type, func(s *gateway.Session) error {
		if err := readNeeySettings(s, &state); err != nil {
			return err
		}
		fields, err := neey.Fields(*state.Info, *state.Settings, state.newLayout)
		if err != nil {
			return err
		}
		old = state.Settings.Values()
		for _, f := range fields {
			if seen, ok := before[f.Key]; !ok || !f.Same(seen, old[f.Key]) {
				return errors.New("die Einstellungen im Balancer haben sich inzwischen geändert. Bitte neu laden und noch einmal prüfen")
			}
		}
		if changes, err = neey.Changes(fields, old, want); err != nil {
			return err
		}
		if len(changes) == 0 {
			return errors.New("es gibt nichts zu ändern")
		}
		if err := a.saveBackup(NeeyBackup{time.Now(), mac, state.Info.Model, old, state.raw}); err != nil {
			return fmt.Errorf("die Sicherung der alten Werte ist fehlgeschlagen: %w", err)
		}
		for _, f := range changes {
			req, err := neey.WriteRequest(f, want[f.Key])
			if err != nil {
				return err
			}
			wrote = true
			if _, err := exchangeNeey(s, req, f.Confirms); err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
		}
		return nil
	})
	if !wrote {
		if old != nil {
			a.storeNeeySettings(mac, state)
		}
		if writeErr != nil {
			writeErr = fmt.Errorf("es wurde nichts geschrieben: %w", writeErr)
		}
		return nil, writeErr
	}

	// Danach neu auslesen: So gilt nur, was das Geraet auch behalten hat, und es
	// klappt auch nach einem Abbruch.
	actual := neey.Values(nil)
	var readErr error
	for try := 0; try < 2 && actual == nil; try++ {
		readErr = ble.Session(ctx, ref.MAC, ref.Type, func(s *gateway.Session) error { return readNeeySettings(s, &state) })
		if readErr == nil {
			actual = state.Settings.Values()
			a.storeNeeySettings(mac, state)
		}
	}
	results := make([]NeeyResult, 0, len(changes))
	for _, f := range changes {
		r := NeeyResult{Name: f.Name, Old: f.Text(old[f.Key]), Wanted: f.Text(want[f.Key])}
		if actual != nil {
			r.Actual = f.Text(actual[f.Key])
			r.OK = f.Same(actual[f.Key], want[f.Key])
		}
		a.log.note(true, "Neey %s, %s: alt %s, geschrieben %s, zurückgelesen %q", mac, r.Name, r.Old, r.Wanted, r.Actual)
		results = append(results, r)
	}
	if writeErr != nil {
		a.log.note(true, "Neey %s: Schreiben abgebrochen: %v", mac, writeErr)
	}
	if readErr != nil {
		a.log.note(true, "Neey %s: Rücklesen fehlgeschlagen: %v", mac, readErr)
	}
	return results, nil
}

func (a *App) storeNeeySettings(mac string, from BalancerState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.balancers[mac]; s != nil {
		next := *s
		next.Info, next.Settings, next.settingsAt = from.Info, from.Settings, from.settingsAt
		next.newLayout, next.raw = from.newLayout, from.raw
		a.balancers[mac] = &next
	}
}

func (a *App) neeyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/neey/{mac}", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.NeeyConfig(r.PathValue("mac"))
		reply(w, v, err)
	})
	mux.HandleFunc("PUT /api/neey/{mac}", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Before, Values neey.Values }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&body); err != nil {
			reply(w, nil, err)
			return
		}
		// Ein geschlossener Browser darf das Schreiben nicht mittendrin abbrechen.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
		defer cancel()
		v, err := a.WriteNeey(ctx, r.PathValue("mac"), body.Before, body.Values)
		reply(w, v, err)
	})
}
