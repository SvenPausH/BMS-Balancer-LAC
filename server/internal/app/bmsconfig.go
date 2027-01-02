package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
)

// bmsOrder muss an jedem Akku zuerst klappen, in dieser Reihenfolge. Die Stufe
// eines Akkus ist die Zahl der geschafften Bloecke, danach (stageAll) sind alle
// Bloecke aus bms.rnLimits frei.
var bmsOrder = []string{bms.RNClock, bms.RNSOCAlarm}

var stageAll = len(bmsOrder)

// Geschrieben wird nur, wenn beides eingeschaltet ist: der Hauptschalter
// BMS_SCHREIBEN beim Start des Programms und der Haken fuer den Akku.
var (
	errBMSLocked = errors.New("Ändern ist gesperrt, weil der Hauptschalter BMS_SCHREIBEN aus ist")
	errPackOff   = errors.New("Ändern ist für diesen Akku gesperrt, der Haken oben ist nicht gesetzt")
)

// SetBMSWrite setzt den Haken, der das Schreiben fuer einen Akku erlaubt.
func (a *App) SetBMSWrite(address int, on bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if on && !a.BMSWrite {
		return errBMSLocked
	}
	next := a.cfg
	next.BMSWrite = slices.DeleteFunc(slices.Clone(a.cfg.BMSWrite), func(n int) bool { return n == address })
	if on {
		next.BMSWrite = append(next.BMSWrite, address)
	}
	if err := saveConfig(a.path, next); err != nil {
		return fmt.Errorf("Speichern fehlgeschlagen: %w", err)
	}
	a.cfg = next
	a.log.note(false, "Schreiben für BMS-Adresse %d %s", address, map[bool]string{true: "erlaubt", false: "gesperrt"}[on])
	return nil
}

const (
	resultOK         = "ok"
	resultUnchanged  = "unchanged"  // alte Werte stehen noch da
	resultUnknown    = "unknown"    // Ruecklesen misslungen
	resultUnexpected = "unexpected" // etwas anderes steht da: Schreiben wird gesperrt
)

// BMSRecord ist eine Zeile der Sicherungsdatei. Vor dem Schreiben entsteht eine
// Zeile ohne Result, danach eine zweite mit Result.
type BMSRecord struct {
	Time    time.Time          `json:"time"`
	Address int                `json:"address"`
	Code    string             `json:"code"`
	Name    string             `json:"name"`
	Old     string             `json:"old"`
	New     string             `json:"new"`
	Values  map[string]float64 `json:"values,omitempty"` // alte Werte
	Text    string             `json:"text,omitempty"`   // dieselben zum Anzeigen
	Result  string             `json:"result,omitempty"`
}

// BMSResult ist das Ergebnis eines Schreibvorgangs.
type BMSResult struct {
	OK      bool         `json:"ok"`
	Message string       `json:"message"`
	Items   []NeeyResult `json:"items"`
}

func (a *App) bmsBackupPath() string {
	return filepath.Join(filepath.Dir(a.path), "bms-sicherungen.jsonl")
}

func (a *App) saveBMSRecord(r BMSRecord) error {
	return appendLine(a.bmsBackupPath(), r)
}

// bmsRecords liefert alle Zeilen zu einem Akku, aelteste zuerst.
func (a *App) bmsRecords(address int) ([]BMSRecord, error) {
	data, err := os.ReadFile(a.bmsBackupPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []BMSRecord
	for lines := bufio.NewScanner(bytes.NewReader(data)); lines.Scan(); {
		var r BMSRecord
		if json.Unmarshal(lines.Bytes(), &r) == nil && r.Address == address && r.Code != "" {
			out = append(out, r)
		}
	}
	return out, nil
}

// bmsStage sagt, was an diesem Akku geschrieben werden darf.
func (a *App) bmsStage(address int) (stage int, err error) {
	a.mu.Lock()
	on := slices.Contains(a.cfg.BMSWrite, address)
	a.mu.Unlock()
	if !a.BMSWrite {
		return 0, errBMSLocked
	} else if !on {
		return 0, errPackOff
	}
	records, err := a.bmsRecords(address)
	if err != nil {
		return 0, err
	}
	for _, r := range records {
		switch {
		case r.Result == resultUnexpected:
			return 0, fmt.Errorf("Schreiben ist für diesen Akku gesperrt: Nach dem Schreiben von „%s“ am %s stand im BMS etwas Unerwartetes. Bitte die Protokolldatei weitergeben",
				r.Name, r.Time.Format("02.01.2006 15:04"))
		case r.Result != resultOK:
		case stage < len(bmsOrder) && r.Code == bmsOrder[stage]:
			stage++
		}
	}
	return stage, nil
}

// stageAllows sagt, warum ein Block noch gesperrt ist, oder nichts.
func stageAllows(stage int, code string) string {
	if i := slices.Index(bmsOrder, code); i >= 0 && i <= stage || stage >= stageAll {
		return ""
	}
	return fmt.Sprintf("Änderbar, sobald „%s“ einmal erfolgreich geschrieben ist", bms.RNName(bmsOrder[stage]))
}

func (a *App) cellCount(address int) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.packs[address].Cells)
}

// describeBMS ergaenzt gelesene Bloecke um das, was daran aenderbar ist.
func (a *App) describeBMS(address int, list []bms.Setting) {
	a.mu.Lock()
	rn := a.cfg.Driver == (bms.RN{}).ID()
	a.mu.Unlock()
	if !rn {
		return
	}
	cells := a.cellCount(address)
	stage, err := a.bmsStage(address)
	for i := range list {
		s := &list[i]
		data, bad := hex.DecodeString(s.Raw)
		if bad != nil || s.Error != "" {
			continue
		}
		edits := bms.RNEdits(s.Code, data, cells)
		_, clock := bms.RNClockTime(data, time.Local)
		clock = clock && s.Code == bms.RNClock
		if edits == nil && !clock {
			continue
		}
		if err != nil {
			s.Locked = err.Error()
		} else if s.Locked = stageAllows(stage, s.Code); s.Locked == "" {
			s.Edits, s.Clock = edits, clock
		}
	}
}

// BMSBackups liefert die Staende vor den letzten Aenderungen, neueste zuerst.
func (a *App) BMSBackups(address int) ([]BMSRecord, error) {
	records, err := a.bmsRecords(address)
	out := []BMSRecord{}
	for _, r := range slices.Backward(records) {
		if r.Result == "" && r.Values != nil && len(out) < 20 {
			out = append(out, r)
		}
	}
	return out, err
}

// readBlock liest mit Wiederholung, denn am Bus redet auch der Hauptakku. An
// einem echten Akku 2 blieb etwa jede achte Antwort aus, auch dreimal nacheinander.
func readBlock(ctx context.Context, bus bms.Bus, address int, code string) (data []byte, err error) {
	for try := 0; try < 6; try++ {
		if data, err = bms.RNReadBlock(ctx, bus, address, code); err == nil || ctx.Err() != nil {
			return data, err
		}
	}
	return nil, err
}

// bmsWatched liest die Bloecke, die sich nicht von selbst aendern.
func bmsWatched(ctx context.Context, bus bms.Bus, address int, except string) (map[string]string, error) {
	out := map[string]string{}
	for _, code := range bms.RNStable {
		if code == except {
			continue
		}
		data, err := readBlock(ctx, bus, address, code)
		if err != nil {
			return nil, fmt.Errorf("Block %s: %w", code, err)
		}
		out[code] = fmt.Sprintf("%X", data)
	}
	return out, nil
}

// WriteBMS schreibt einen Einstellungsblock. seen ist der Block, den der
// Benutzer beim Bestaetigen gesehen hat; bei der Uhr zaehlt stattdessen zone.
func (a *App) WriteBMS(ctx context.Context, address int, code, seen string, want map[string]float64, zone *time.Location) (BMSResult, error) {
	var result BMSResult
	err := a.exclusive("BMS-Einstellungen schreiben", func(cfg Config, bus *gateway.RS485) error {
		wrote := false
		err := a.writeBMS(ctx, cfg, bus, address, code, seen, want, zone, &result, &wrote)
		if wrote {
			a.forgetSettings(address)
		}
		if err != nil && !wrote {
			err = fmt.Errorf("es wurde nichts geschrieben: %w", err)
		}
		return err
	})
	return result, err
}

func (a *App) writeBMS(ctx context.Context, cfg Config, bus *gateway.RS485, address int, code, seen string,
	want map[string]float64, zone *time.Location, result *BMSResult, wrote *bool) error {
	if cfg.Driver != (bms.RN{}).ID() {
		return errors.New("Schreiben ist nur für den RN150 eingebaut")
	}
	stage, err := a.bmsStage(address)
	if err != nil {
		return err
	}
	if why := stageAllows(stage, code); why != "" {
		return errors.New(why)
	}
	clock := code == bms.RNClock
	cells := a.cellCount(address)
	if cells == 0 {
		return errors.New("dieser Akku liefert gerade keine Messwerte")
	}
	var watched map[string]string
	if stage < stageAll { // Bei den ersten Versuchen auch alle anderen Bloecke vergleichen.
		if watched, err = bmsWatched(ctx, bus, address, code); err != nil {
			return err
		}
	}
	old, err := readBlock(ctx, bus, address, code)
	if err != nil {
		return err
	}
	readAt := time.Now()
	record := BMSRecord{Time: readAt, Address: address, Code: code, Name: bms.RNName(code), Old: fmt.Sprintf("%X", old)}
	var next []byte
	var edits []bms.Edit
	if clock {
		if next, err = bms.RNClockData(old, time.Now().In(zone)); err != nil {
			return err
		}
	} else {
		if !strings.EqualFold(seen, record.Old) {
			return errors.New("die Einstellungen im BMS haben sich inzwischen geändert. Bitte neu lesen und noch einmal prüfen")
		}
		if next, err = bms.RNChange(code, old, cells, want); err != nil {
			return err
		}
		edits = bms.RNEdits(code, old, cells)
		record.Values = map[string]float64{}
		var texts []string
		for _, e := range edits {
			record.Values[e.Name] = e.Value
			texts = append(texts, e.Name+" "+e.Text(e.Value))
		}
		record.Text = strings.Join(texts, " · ")
	}
	record.New = fmt.Sprintf("%X", next)
	if err := a.saveBMSRecord(record); err != nil {
		return fmt.Errorf("die Sicherung der alten Werte ist fehlgeschlagen: %w", err)
	}

	oldClock, _ := bms.RNClockTime(old, zone)
	var actual []byte
	var writeErr, readErr error
	outcome := resultUnknown
	tries := 2
	if clock { // Ging die Uhr schon richtig, zaehlt nur die Bestaetigung, und die bleibt oft aus.
		tries = 5
	}
	for try := 0; try < tries; try++ {
		if clock {
			next, _ = bms.RNClockData(old, time.Now().In(zone))
		}
		*wrote = true
		writeErr = bms.RNWriteBlock(ctx, gateway.Once{RS485: bus}, address, code, next)
		// Wie schnell ein bestaetigter Wert lesbar ist, ist nicht bekannt. Steht
		// noch der alte da, wird deshalb mehrmals nachgelesen.
		for _, wait := range []time.Duration{300 * time.Millisecond, time.Second, 2 * time.Second, 3 * time.Second} {
			time.Sleep(wait)
			if actual, readErr = readBlock(ctx, bus, address, code); readErr != nil {
				outcome = resultUnknown
				break
			}
			if clock {
				outcome = clockOutcome(oldClock, readAt, actual, zone, writeErr == nil)
			} else {
				outcome = blockOutcome(old, next, actual)
			}
			if outcome != resultUnchanged || writeErr != nil {
				break
			}
		}
		if readErr != nil {
			break
		}
		// Nur wenn der Befehl wohl verloren ging, noch einmal senden.
		if outcome != resultUnchanged || writeErr == nil {
			break
		}
	}

	message := ""
	switch outcome {
	case resultOK:
		message = "Geschrieben und zurückgelesen."
	case resultUnchanged:
		message = "Das BMS hat den neuen Wert nicht übernommen. Es gelten weiter die bisherigen Werte."
	case resultUnknown:
		message = "Das Zurücklesen ist fehlgeschlagen. Es ist nicht sicher, welche Werte jetzt im BMS stehen. Bitte die Einstellungen neu lesen und vergleichen."
	case resultUnexpected:
		message = "Im BMS steht etwas anderes als gewünscht. Weiteres Schreiben ist für diesen Akku gesperrt. Bitte die Werte mit der Gobel-Software prüfen und die Protokolldatei weitergeben."
	}
	if writeErr != nil {
		message += " Meldung beim Schreiben: " + writeErr.Error() + "."
	}
	if watched != nil {
		after, err := bmsWatched(ctx, bus, address, code)
		if err != nil {
			if outcome == resultOK {
				outcome = resultUnknown
				message = "Der Wert ist geschrieben, aber die übrigen Einstellungen ließen sich danach nicht alle vergleichen (" + err.Error() + "). Bitte noch einmal versuchen."
			}
		} else {
			for _, c := range bms.RNStable {
				if after[c] != watched[c] {
					outcome = resultUnexpected
					message = fmt.Sprintf("Beim Schreiben hat sich auch „%s“ verändert (vorher %s, jetzt %s). Weiteres Schreiben ist für diesen Akku gesperrt. Bitte die Protokolldatei weitergeben.", bms.RNName(c), watched[c], after[c])
					break
				}
			}
		}
	}

	if clock {
		item := NeeyResult{Name: "Uhr im BMS", Old: clockText(old, zone), Wanted: clockText(next, zone), OK: outcome == resultOK}
		if readErr == nil {
			item.Actual = clockText(actual, zone)
		}
		result.Items = append(result.Items, item)
	} else {
		goal, now := bms.RNEdits(code, next, cells), bms.RNEdits(code, actual, cells)
		for i, e := range edits {
			if goal[i].Value == e.Value && (now == nil || now[i].Value == e.Value) {
				continue
			}
			item := NeeyResult{Name: e.Name, Old: e.Text(e.Value), Wanted: e.Text(goal[i].Value)}
			if now != nil {
				item.Actual, item.OK = e.Text(now[i].Value), now[i].Value == goal[i].Value
			}
			result.Items = append(result.Items, item)
		}
	}
	result.OK, result.Message = outcome == resultOK, message
	record.Time, record.New, record.Result = time.Now(), fmt.Sprintf("%X", next), outcome
	a.log.note(true, "BMS Adresse %d, Block %s: alt %s, geschrieben %s, zurückgelesen %X, Ergebnis %s. %s", address, code, record.Old, record.New, actual, outcome, message)
	if err := a.saveBMSRecord(record); err != nil {
		result.Message += " Das Ergebnis ließ sich nicht speichern: " + err.Error()
	}
	return nil
}

func blockOutcome(old, want, actual []byte) string {
	switch {
	case bytes.Equal(actual, want):
		return resultOK
	case bytes.Equal(actual, old):
		return resultUnchanged
	}
	return resultUnexpected
}

const clockTolerance = 10 * time.Second

// clockOutcome beurteilt die zurueckgelesene Uhr. Ging sie schon vorher richtig,
// beweist sie nichts; dann zaehlt nur eine Bestaetigung des BMS.
func clockOutcome(old, readAt time.Time, actual []byte, zone *time.Location, confirmed bool) string {
	now, ok := bms.RNClockTime(actual, zone)
	near := func(a, b time.Time) bool { return a.Sub(b).Abs() <= clockTolerance }
	kept := near(now, old.Add(time.Since(readAt)))
	switch {
	case !ok:
		return resultUnexpected
	case near(now, time.Now()) && (!kept || confirmed):
		return resultOK
	case kept:
		return resultUnchanged
	}
	return resultUnexpected
}

func clockText(data []byte, zone *time.Location) string {
	t, ok := bms.RNClockTime(data, zone)
	if !ok {
		return fmt.Sprintf("unlesbar (%X)", data)
	}
	return t.Format("02.01.2006 15:04:05")
}

func (a *App) bmsRoutes(mux *http.ServeMux) {
	address := func(r *http.Request) (int, error) {
		n, err := strconv.Atoi(r.PathValue("address"))
		if err != nil || n < 0 || n > 16 {
			return 0, errors.New("Adresse ungültig")
		}
		return n, nil
	}
	mux.HandleFunc("GET /api/bms/{address}/backups", func(w http.ResponseWriter, r *http.Request) {
		n, err := address(r)
		if err != nil {
			reply(w, nil, err)
			return
		}
		v, err := a.BMSBackups(n)
		reply(w, v, err)
	})
	mux.HandleFunc("PUT /api/bms/{address}/write", func(w http.ResponseWriter, r *http.Request) {
		n, err := address(r)
		var body struct{ On bool }
		if err == nil {
			err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body)
		}
		if err == nil {
			err = a.SetBMSWrite(n, body.On)
		}
		reply(w, struct{}{}, err)
	})
	mux.HandleFunc("PUT /api/bms/{address}", func(w http.ResponseWriter, r *http.Request) {
		n, err := address(r)
		var body struct {
			Code, Raw string
			Values    map[string]float64
			Offset    int // Minuten zu UTC im Browser: der Server laeuft in Docker oft in UTC
		}
		if err == nil {
			err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&body)
		}
		if err == nil && (body.Offset < -14*60 || body.Offset > 14*60) {
			err = errors.New("Zeitzone ungültig")
		}
		if err != nil {
			reply(w, nil, err)
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
		defer cancel()
		v, err := a.WriteBMS(ctx, n, body.Code, body.Raw, body.Values, time.FixedZone("Browser", body.Offset*60))
		reply(w, v, err)
	})
}
