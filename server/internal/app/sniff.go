package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"bmsbalancer/internal/bms"
)

const sniffMax = 8 << 20

// sniffer haelt fest, was ein anderes Programm mit den BMS am selben RS485
// redet. Unser Programm sendet waehrenddessen nichts.
type sniffer struct {
	mu      sync.Mutex
	monitor bms.Monitor
	last    time.Time
	text    strings.Builder
	state   SniffState
	pending []byte    // Raw: laufende Nachricht
	since   time.Time // Raw: ihr Beginn
}

// sniffGap trennt beim rohen Mithoeren zwei Nachrichten. Das ist deutlich
// laenger als ein Zeichen und kuerzer als die Denkpause eines BMS.
const sniffGap = 30 * time.Millisecond

// SniffState zeigt der Oberflaeche, ob etwas ankommt.
type SniffState struct {
	Active  bool       `json:"active"`
	Started *time.Time `json:"started"`
	Routine int        `json:"routine"` // Nachrichten der Akkus untereinander
	Other   int        `json:"other"`   // alles uebrige, also das andere Programm
	Writes  int        `json:"writes"`
	Garbled int        `json:"garbled"` // unlesbare Bytes
	Last    *time.Time `json:"last"`    // letzte Nachricht des anderen Programms
	Full    bool       `json:"full"`
	Error   string     `json:"error"`
	Raw     bool       `json:"raw"` // Protokoll nicht zerlegt, Trennung nach Sendepausen
}

func (s *sniffer) start(raw bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.monitor, s.state = bms.Monitor{}, SniffState{Active: true, Started: &now, Raw: raw}
	s.pending = nil
	s.text.Reset()
}

func (s *sniffer) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Raw {
		s.flushRaw()
	}
	s.state.Active = false
}

func (s *sniffer) snapshot() SniffState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *sniffer) failed(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Error = ""
	if err != nil {
		s.state.Error = err.Error()
	}
}

// feed nimmt Bytes auf; ohne Bytes raeumt es nach einer Pause Reste ab.
func (s *sniffer) feed(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.state.Active {
		return
	}
	now := time.Now()
	if s.state.Raw {
		if len(s.pending) > 0 && now.Sub(s.last) > sniffGap {
			s.flushRaw()
		}
		if len(b) > 0 {
			if len(s.pending) == 0 {
				s.since = now
			}
			s.pending, s.last = append(s.pending, b...), now
			if len(s.pending) >= 4096 {
				s.flushRaw()
			}
		}
		return
	}
	var messages []bms.Message
	if len(b) > 0 {
		s.last = now
		messages = s.monitor.Feed(b)
	} else if now.Sub(s.last) > 2*time.Second {
		messages = s.monitor.Flush()
	}
	for _, m := range messages {
		switch {
		case m.Text == "":
			s.state.Garbled += len(m.Raw)
			m.Text = "unlesbar"
		case m.Routine:
			s.state.Routine++
			continue // steht in jeder Protokolldatei und wuerde alles zudecken
		default:
			s.state.Other++
			s.state.Last = &now
		}
		if m.Write {
			s.state.Writes++
		}
		s.write(now, m.Text, m.Raw)
	}
}

func (s *sniffer) write(at time.Time, text string, raw []byte) {
	if s.text.Len() > sniffMax {
		s.state.Full = true
		return
	}
	fmt.Fprintf(&s.text, "%s %s | % X\n", at.Format("2006-01-02 15:04:05.000"), text, raw)
}

func (s *sniffer) flushRaw() {
	if len(s.pending) == 0 {
		return
	}
	at := s.last
	s.state.Other++
	s.state.Last = &at
	s.write(s.since, fmt.Sprintf("%d Bytes", len(s.pending)), s.pending)
	s.pending = nil
}

// StartSniff haelt die eigene Abfrage an und hoert nur noch zu.
func (a *App) StartSniff() error {
	a.mu.Lock()
	gateway, driver := a.cfg.Gateway, a.cfg.Driver
	a.mu.Unlock()
	if gateway == "" {
		return errors.New("bitte zuerst die Adresse des Gateways speichern")
	}
	a.SetPaused(true)
	a.sniff.start(driver != (bms.RN{}).ID())
	return nil
}

func (a *App) sniffText() (string, error) {
	s := a.sniff.snapshot()
	if s.Started == nil {
		return "", errors.New("es wurde noch nichts mitgehört")
	}
	a.sniff.mu.Lock()
	text := a.sniff.text.String()
	a.sniff.mu.Unlock()
	if s.Raw {
		return a.scrub(fmt.Sprintf("BMS-Balancer-LAC %s, RS485 roh mitgehört ab %s\nNachrichten: %d, getrennt nach Sendepausen über %d ms\n\n%s",
			a.Version, s.Started.Format("2006-01-02 15:04:05"), s.Other, sniffGap.Milliseconds(), text)), nil
	}
	return a.scrub(fmt.Sprintf("BMS-Balancer-LAC %s, mitgehört ab %s\nNachrichten des anderen Programms und Antworten: %d, davon Schreibbefehle: %d\n"+
		"Nachrichten der Akkus untereinander (nicht aufgeführt): %d, unlesbare Bytes: %d\n\n%s",
		a.Version, s.Started.Format("2006-01-02 15:04:05"), s.Other, s.Writes, s.Routine, s.Garbled, text)), nil
}

// listenOnly hoert eine kurze Zeit zu. Der Aufrufer haelt busMu.
func (a *App) listenOnly(listen func(func([]byte)) error) time.Duration {
	err := listen(func(b []byte) {
		a.sniff.feed(b)
		a.overhear(b)
	})
	a.sniff.feed(nil)
	a.sniff.failed(err)
	if err != nil {
		return 2 * time.Second
	}
	return 0
}

func (a *App) sniffRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/sniff", func(w http.ResponseWriter, r *http.Request) {
		reply(w, "ok", a.StartSniff())
	})
	mux.HandleFunc("GET /api/sniff", func(w http.ResponseWriter, r *http.Request) {
		text, err := a.sniffText()
		reply(w, map[string]string{"text": text}, err)
	})
}
