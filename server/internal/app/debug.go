package app

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
)

// Grenzen der Aufzeichnung: Der Anfang bleibt immer erhalten, danach fallen die
// aeltesten Zeilen heraus.
const (
	debugHead = 1 << 20
	debugTail = 3 << 20
)

// recorder haelt auf Wunsch jede Nachricht samt Ergebnis fest, damit andere
// Fehler in einem Protokoll finden koennen, dessen Geraet sie nicht haben. Er
// liegt nur im Arbeitsspeicher.
type recorder struct {
	mu                 sync.Mutex
	started, until     time.Time
	head, tail         []string
	headSize, tailSize int
	dropped            int
}

// DebugState beschreibt die Aufzeichnung fuer die Oberflaeche.
type DebugState struct {
	Active  bool       `json:"active"`
	Started *time.Time `json:"started"`
	Until   *time.Time `json:"until"`
	Lines   int        `json:"lines"`
	Dropped int        `json:"dropped"`
}

func (r *recorder) start(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.started, r.until = now, now.Add(d)
	r.head, r.tail, r.headSize, r.tailSize, r.dropped = nil, nil, 0, 0, 0
}

func (r *recorder) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now := time.Now(); now.Before(r.until) {
		r.until = now
	}
}

func (r *recorder) active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Before(r.until)
}

func (r *recorder) state() DebugState {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := DebugState{Active: time.Now().Before(r.until), Lines: len(r.head) + len(r.tail), Dropped: r.dropped}
	if !r.started.IsZero() {
		started, until := r.started, r.until
		s.Started, s.Until = &started, &until
	}
	return s
}

func (r *recorder) add(format string, args ...any) {
	if !r.active() {
		return
	}
	now := time.Now()
	text := strings.NewReplacer("\n", " ", "\r", " ").Replace(fmt.Sprintf(format, args...))
	line := now.Format("2006-01-02 15:04:05.000 ") + text + "\n"
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tail == nil && r.headSize+len(line) <= debugHead {
		r.head = append(r.head, line)
		r.headSize += len(line)
		return
	}
	r.tail = append(r.tail, line)
	r.tailSize += len(line)
	if r.tailSize <= debugTail {
		return
	}
	// Auf Vorrat streichen, damit das nicht bei jeder Zeile noetig ist.
	n := 0
	for ; n < len(r.tail)-1 && r.tailSize > debugTail*9/10; n++ {
		r.tailSize -= len(r.tail[n])
	}
	r.tail = append([]string(nil), r.tail[n:]...)
	r.dropped += n
}

// result haelt fest, was das Programm aus den Rohdaten gelesen hat.
func (r *recorder) result(what string, v any, err error) {
	if !r.active() {
		return
	}
	if err != nil {
		r.add("%s: Fehler: %v", what, err)
		return
	}
	b, _ := json.Marshal(v)
	r.add("%s: %s", what, b)
}

func (r *recorder) exchange(e gateway.Exchange) {
	if !r.active() {
		return
	}
	result := "keine gültige Antwort"
	if e.Err != nil {
		result = e.Err.Error()
	}
	if e.Answer != nil {
		result = fmt.Sprintf("gültige Antwort, %d Bytes ab Stelle %d", len(e.Answer), bytes.Index(e.Received, e.Answer))
	}
	before := ""
	if len(e.Discarded) > 0 {
		before = fmt.Sprintf(" | davor % X", e.Discarded)
	}
	r.add("RS485 Versuch %d, %d ms: %s%s | gesendet % X | empfangen % X",
		e.Attempt, e.Duration.Milliseconds(), result, before, e.Request, e.Received)
}

func (r *recorder) export(w io.Writer) {
	r.mu.Lock()
	head, tail, dropped := r.head, r.tail, r.dropped
	r.mu.Unlock()
	for _, l := range head {
		io.WriteString(w, l)
	}
	if dropped > 0 {
		fmt.Fprintf(w, "... %d Zeilen ausgelassen, die Aufzeichnung war zu groß ...\n", dropped)
	}
	for _, l := range tail {
		io.WriteString(w, l)
	}
}

var (
	hexRun = regexp.MustCompile(`\b[0-9A-F]{2}(?: [0-9A-F]{2}){4,}\b`)
	macAny = regexp.MustCompile(`(?i)\b[0-9a-f]{2}(?:[:-][0-9a-f]{2}){5}\b`)
	ipv4   = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
)

// scrub macht einen Text zum Weitergeben fertig: ohne Seriennummern,
// Passwoerter und Netzwerkadressen.
func (a *App) scrub(text string) string {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	text = hexRun.ReplaceAllStringFunc(text, func(s string) string {
		b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
		if err != nil {
			return s
		}
		return bms.Redact(b)
	})
	numbers := map[string]int{}
	number := func(kind string) func(string) string {
		return func(s string) string {
			key := kind + strings.ToLower(strings.ReplaceAll(s, "-", ":"))
			if numbers[key] == 0 {
				numbers[kind]++
				numbers[key] = numbers[kind]
			}
			return fmt.Sprintf("<%s %d>", kind, numbers[key])
		}
	}
	for _, b := range cfg.Balancers {
		number("MAC")(b.MAC) // Nummern in der Reihenfolge der Einrichtung
	}
	text = macAny.ReplaceAllStringFunc(text, number("MAC"))
	text = ipv4.ReplaceAllStringFunc(text, number("IP"))
	for _, secret := range []string{cfg.GatewayKey, cfg.Influx.Password, cfg.Influx.Token, cfg.MQTT.Password,
		cfg.Gateway, cfg.Influx.URL, cfg.MQTT.Host} {
		if len(secret) >= 6 {
			text = strings.ReplaceAll(text, secret, "<entfernt>")
		}
	}
	return text
}

// debugText ist die fertige Datei.
func (a *App) debugText() (string, error) {
	state := a.debug.state()
	if state.Started == nil {
		return "", errors.New("es gibt noch keine Aufzeichnung")
	}
	a.mu.Lock()
	cfg, info := a.cfg, a.gwInfo
	a.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "BMS-Balancer-LAC %s, Debug-Aufzeichnung ab %s\n", a.Version, state.Started.Format("2006-01-02 15:04:05"))
	if d := bms.ByID(cfg.Driver); d != nil {
		tested := "ungetestet"
		if d.Tested() {
			tested = "getestet"
		}
		fmt.Fprintf(&b, "BMS-Protokoll: %s (%s, %s, nötig %d Baud), Adressen %v, alle %d s, Wartezeit %d ms\n",
			d.Name(), d.ID(), tested, d.Baud(), cfg.Addresses, cfg.BMSSeconds, cfg.RS485TimeoMS)
	} else {
		b.WriteString("BMS-Protokoll: keines eingerichtet\n")
	}
	fmt.Fprintf(&b, "Neey-Balancer: %d, alle %d s\n", len(cfg.Balancers), cfg.NeeySeconds)
	if info != nil {
		fmt.Fprintf(&b, "ESP32: %s\n", describeGateway(info))
	}
	b.WriteString("XX in Rohdaten: Seriennummer, Passwort oder ähnlicher Text, vor dem Speichern entfernt.\n\n")
	a.debug.export(&b)
	return a.scrub(b.String()), nil
}

// StartDebug beginnt eine neue Aufzeichnung.
func (a *App) StartDebug(d time.Duration) {
	a.debug.start(d)
	a.mu.Lock()
	defer a.mu.Unlock()
	// Geraetedaten und Einstellungen der Balancer sollen mit hinein.
	for _, b := range a.balancers {
		b.settingsAt = time.Time{}
	}
}

func (a *App) debugRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/debug/start", func(w http.ResponseWriter, r *http.Request) {
		minutes, err := strconv.Atoi(r.URL.Query().Get("minutes"))
		if err != nil || minutes < 1 || minutes > 24*60 {
			reply(w, nil, errors.New("die Dauer muss zwischen 1 und 1440 Minuten liegen"))
			return
		}
		a.StartDebug(time.Duration(minutes) * time.Minute)
		reply(w, "ok", nil)
	})
	mux.HandleFunc("POST /api/debug/stop", func(w http.ResponseWriter, r *http.Request) {
		a.debug.stop()
		reply(w, "ok", nil)
	})
	mux.HandleFunc("GET /api/debug", func(w http.ResponseWriter, r *http.Request) {
		text, err := a.debugText()
		reply(w, map[string]string{"text": text}, err)
	})
}
