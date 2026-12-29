package app

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
)

const (
	journalMaxSize = 2 << 20 // danach beginnt eine neue Datei, eine alte bleibt
	journalRecent  = 200
)

// Stats zaehlt die Anfragen am RS485 seit dem Programmstart.
type Stats struct {
	Since     time.Time `json:"since"`
	Clean     int       `json:"clean"`     // Antwort ohne Stoerung
	Mixed     int       `json:"mixed"`     // Antwort da, dazu andere Daten
	Disturbed int       `json:"disturbed"` // nur andere Daten, keine Antwort
	Silent    int       `json:"silent"`    // gar nichts empfangen
	Foreign   int       `json:"foreign"`   // fremde Nachrichten mit gueltiger Pruefsumme
	Garbled   int       `json:"garbled"`   // Anfragen mit unlesbaren Bytes
}

// journal schreibt Ereignisse in eine Datei und merkt sich die letzten.
type journal struct {
	path string

	mu     sync.Mutex
	recent []string
	stats  Stats
	failed bool // Schreibfehler wurde schon gemeldet
	mirror func(format string, args ...any)
}

func newJournal(path string) *journal {
	return &journal{path: path, stats: Stats{Since: time.Now()}}
}

// note haelt ein Ereignis fest. Wichtige erscheinen auch auf der Konsole.
func (j *journal) note(important bool, format string, args ...any) {
	if j.mirror != nil {
		j.mirror("%s", fmt.Sprintf(format, args...))
	}
	j.local(important, format, args...)
}

// local gilt fuer alles, was nicht in die Debug-Aufzeichnung soll: Anmeldungen
// und Datenbank gehen niemanden etwas an, Rohdaten stehen dort schon.
func (j *journal) local(important bool, format string, args ...any) {
	text := strings.NewReplacer("\n", " ", "\r", " ").Replace(fmt.Sprintf(format, args...))
	if important {
		log.Print(text)
	}
	line := time.Now().Format("2006-01-02 15:04:05.000 ") + text
	j.mu.Lock()
	defer j.mu.Unlock()
	j.recent = append(j.recent, line)
	if len(j.recent) > journalRecent {
		j.recent = append([]string(nil), j.recent[len(j.recent)-journalRecent:]...)
	}
	if err := j.write(line + "\n"); err != nil && !j.failed {
		j.failed = true
		log.Printf("Protokolldatei: %v", err)
	}
}

func (j *journal) write(line string) error {
	if info, err := os.Stat(j.path); err == nil && info.Size() > journalMaxSize {
		if err := os.Rename(j.path, j.path+".alt"); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(j.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(j.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(line)
	return errors.Join(err, f.Close())
}

// export schreibt Zaehler und das ganze Protokoll nach w, das Aelteste zuerst.
func (j *journal) export(w io.Writer, version string) error {
	j.mu.Lock()
	s := j.stats
	var content bytes.Buffer
	for _, path := range []string{j.path + ".alt", j.path} {
		b, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			j.mu.Unlock()
			return err
		}
		content.Write(b)
	}
	j.mu.Unlock()
	fmt.Fprintf(w, "BMS-Balancer-LAC %s, Protokoll vom %s\n", version, time.Now().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(w, "RS485 seit %s: sauber %d, Antwort mit Fremddaten %d, gestört %d, keine Antwort %d; fremde Nachrichten %d, Anfragen mit unlesbaren Bytes %d\n\n",
		s.Since.Format("2006-01-02 15:04:05"), s.Clean, s.Mixed, s.Disturbed, s.Silent, s.Foreign, s.Garbled)
	_, err := content.WriteTo(w)
	return err
}

func (j *journal) snapshot() (Stats, []string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stats, append([]string{}, j.recent...)
}

// traffic fasst den mitgelesenen Verkehr einer Minute zusammen.
func (j *journal) traffic(counts map[string]int, garbled int) {
	if len(counts) == 0 && garbled == 0 {
		return
	}
	var parts []string
	for what, n := range counts {
		parts = append(parts, fmt.Sprintf("%s: %dx", what, n))
	}
	sort.Strings(parts)
	if garbled > 0 {
		parts = append(parts, fmt.Sprintf("%d Bytes unlesbar", garbled))
	}
	j.note(false, "Mitgelesen in der letzten Minute: %s", strings.Join(parts, ", "))
}

// exchange wertet einen Versuch am RS485 aus. searching gilt bei der BMS-Suche:
// dort sind unbeantwortete Adressen normal.
func (j *journal) exchange(e gateway.Exchange, searching bool) {
	if e.Err != nil && len(e.Received) == 0 && !errors.Is(e.Err, gateway.ErrTimeout) {
		return // Verbindungsfehler, wird an anderer Stelle gemeldet
	}
	other := e.Received
	if e.Answer != nil {
		if i := bytes.Index(other, e.Answer); i >= 0 {
			other = append(bytes.Clone(other[:i]), other[i+len(e.Answer):]...)
		}
	}
	foreign, garbled := bms.DescribeTraffic(other)

	j.mu.Lock()
	switch {
	case e.Answer != nil && len(other) == 0:
		j.stats.Clean++
	case e.Answer != nil:
		j.stats.Mixed++
	case len(other) > 0:
		j.stats.Disturbed++
	case !searching:
		j.stats.Silent++
	}
	j.stats.Foreign += len(foreign)
	if garbled > 0 {
		j.stats.Garbled++
	}
	j.mu.Unlock()

	if len(other) == 0 && (e.Answer != nil || searching) {
		return
	}
	result := "Antwort erhalten"
	if e.Answer == nil {
		result = "keine passende Antwort"
	}
	var what []string
	if len(foreign) > 0 {
		what = append(what, "fremd: "+strings.Join(foreign, ", "))
	}
	if garbled > 0 {
		what = append(what, fmt.Sprintf("%d Bytes unlesbar", garbled))
	}
	if len(other) == 0 {
		what = append(what, "nichts empfangen")
	}
	line := fmt.Sprintf("RS485 Versuch %d, %d ms: %s; %s | gesendet % X | empfangen % X",
		e.Attempt, e.Duration.Milliseconds(), result, strings.Join(what, "; "), e.Request, e.Received)
	j.local(false, "%s", line)
}
