package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
)

// Verlauf und Einstellungen eines BMS bleiben im Datenordner. Sie gehoeren zur
// Seriennummer des BMS und nicht zur Adresse: Wird ein BMS getauscht oder die
// Reihenfolge geaendert, erscheinen sie trotzdem beim richtigen Akku.

const (
	kindHistory  = "verlauf"
	kindSettings = "einstellungen"

	identRetry = 30 * time.Second
)

var errNoIdent = errors.New("dieser Akku hat sich noch nicht gemeldet")

// identify fragt nach der Seriennummer. Der Aufrufer haelt a.busMu.
func (a *App) identify(ctx context.Context, driver bms.Driver, bus bms.Bus, address, gen int) error {
	ident, err := askIdent(ctx, driver, bus, address)
	if err != nil {
		return fmt.Errorf("Seriennummer des BMS: %w", err)
	}
	a.mu.Lock()
	var same []int
	for other, s := range a.idents {
		if other != address && s == ident && ident != "" {
			same = append(same, other)
		}
	}
	a.mu.Unlock()
	// Steht sie schon bei einer anderen Adresse, wurden die Akkus wohl
	// getauscht. Dann ist auch jene Adresse neu zu fragen.
	now := map[int]string{address: ident}
	for _, other := range same {
		if s, err := askIdent(ctx, driver, bus, other); err == nil {
			now[other] = s
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.generation != gen {
		return errors.New("die Einrichtung wurde geändert")
	}
	for _, other := range same {
		delete(a.idents, other)
	}
	maps.Copy(a.idents, now)
	return nil
}

func askIdent(ctx context.Context, driver bms.Driver, bus bms.Bus, address int) (ident string, err error) {
	d, ok := driver.(bms.Identifier)
	if !ok {
		return "", nil
	}
	for try := 0; try < 3; try++ {
		if ident, err = d.Identify(ctx, bus, address); err == nil || ctx.Err() != nil {
			break
		}
	}
	return ident, err
}

// identifyNew holt die Seriennummer nach, sobald ein Akku antwortet.
// Der Aufrufer haelt a.busMu.
func (a *App) identifyNew(ctx context.Context, driver bms.Driver, bus bms.Bus, address, gen int) {
	a.mu.Lock()
	_, known := a.idents[address]
	_, answers := a.packs[address]
	wait := known || !answers || a.bmsErrors[fmt.Sprint(address)] != "" || time.Since(a.identTried[address]) < identRetry
	if !wait {
		a.identTried[address] = time.Now()
	}
	a.mu.Unlock()
	if !wait {
		if err := a.identify(ctx, driver, bus, address, gen); err != nil {
			a.log.note(true, "BMS-Adresse %d: %v", address, err)
		}
	}
}

// packFile nennt die Datei eines Akkus, dessen Seriennummer bekannt ist.
func (a *App) packFile(kind string, address int) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ident, ok := a.idents[address]
	if !ok {
		return "", errNoIdent
	}
	unique := ident != ""
	for other, s := range a.idents {
		if other != address && s == ident {
			unique = false
		}
	}
	if !unique { // ohne eigene Seriennummer bleibt nur die Adresse
		ident += fmt.Sprintf("/%d", address)
	}
	sum := sha256.Sum256([]byte(a.cfg.Driver + "/" + ident))
	return filepath.Join(filepath.Dir(a.path), fmt.Sprintf("bms-%s-%x.json", kind, sum[:6])), nil
}

// loadJSON laesst v unveraendert, wenn es die Datei noch nicht gibt.
func loadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// saveJSON ersetzt die Datei in einem Zug.
func saveJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".neu"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SettingsRead sind die Einstellungen eines BMS und wann sie gelesen wurden.
type SettingsRead struct {
	Read    time.Time     `json:"read"`
	List    []bms.Setting `json:"list"`              // leer = noch nie gelesen
	Waiting bool          `json:"waiting,omitempty"` // der Akku hat sich noch nicht gemeldet
}

// ReadSettings liest alle Einstellungsbloecke eines BMS, ohne etwas zu
// aendern, und merkt sie sich.
func (a *App) ReadSettings(ctx context.Context, address int) (SettingsRead, error) {
	var out SettingsRead
	err := a.exclusive("Einstellungen lesen", func(cfg Config, bus *gateway.RS485) error {
		d := bms.ByID(cfg.Driver)
		if d == nil {
			return errors.New("noch kein BMS eingerichtet")
		}
		a.mu.Lock()
		gen := a.generation
		a.mu.Unlock()
		// Zuerst, damit die Werte sicher beim richtigen Akku landen.
		identErr := a.identify(ctx, d, bus, address, gen)
		path, _ := a.packFile(kindSettings, address)
		out = SettingsRead{Read: time.Now(), List: d.ReadSettings(ctx, bus, address)}
		if out.List == nil {
			return errors.New("für dieses BMS-Protokoll ist noch kein Lesen der Einstellungen eingebaut")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		good := 0
		for _, s := range out.List {
			if s.Error == "" {
				good++
			}
		}
		if good == 0 {
			return errors.New("das BMS hat keine Einstellung geliefert: " + out.List[0].Error)
		}
		if identErr == nil {
			identErr = saveJSON(path, out)
		}
		if identErr != nil {
			a.log.note(true, "Einstellungen von BMS-Adresse %d nicht gespeichert: %v", address, identErr)
		}
		return nil
	})
	return out, err
}

// StoredSettings liefert die zuletzt gelesenen Einstellungen, ohne das BMS zu fragen.
func (a *App) StoredSettings(address int) (SettingsRead, error) {
	var out SettingsRead
	path, err := a.packFile(kindSettings, address)
	if err != nil {
		return SettingsRead{Waiting: true}, nil
	}
	if err := loadJSON(path, &out); err != nil {
		return out, err
	}
	if d, ok := bms.ByID(a.config().Driver).(bms.SettingsDecoder); ok {
		d.DecodeSettings(out.List) // eine neuere Version kennt vielleicht mehr Felder
	}
	return out, nil
}

// forgetSettings verwirft den gemerkten Stand, weil geschrieben wurde.
func (a *App) forgetSettings(address int) {
	if path, err := a.packFile(kindSettings, address); err == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			a.log.note(true, "Gemerkte Einstellungen nicht gelöscht: %v", err)
		}
	}
}

func (a *App) settingsRoutes(mux *http.ServeMux) {
	handle := func(pattern string, work func(r *http.Request, address int) (SettingsRead, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			address, err := strconv.Atoi(r.PathValue("address"))
			if err != nil || address < 0 || address > 255 {
				http.Error(w, "Adresse ungültig", http.StatusBadRequest)
				return
			}
			v, err := work(r, address)
			reply(w, v, err)
		})
	}
	handle("GET /api/settings/{address}", func(_ *http.Request, address int) (SettingsRead, error) {
		v, err := a.StoredSettings(address)
		a.describeBMS(address, v.List)
		for i := range v.List {
			// Geaendert wird nur, was gerade frisch aus dem BMS kam.
			if s := &v.List[i]; s.Edits != nil || s.Clock {
				s.Edits, s.Clock, s.Locked = nil, false, "Änderbar nach „Neu lesen“"
			}
		}
		return v, err
	})
	handle("POST /api/settings/{address}", func(r *http.Request, address int) (SettingsRead, error) {
		v, err := a.ReadSettings(r.Context(), address)
		a.describeBMS(address, v.List)
		return v, err
	})
}
