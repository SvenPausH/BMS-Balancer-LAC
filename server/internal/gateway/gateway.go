// Package gateway spricht mit dem ESP32: RS485 transparent ueber einen
// TCP-Port, Bluetooth ueber ein Zeilenprotokoll auf einem zweiten.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Standardports der ESP32-Firmware.
const (
	PortRS485 = 2485
	PortBLE   = 2486
)

const (
	dialTimeout = 4 * time.Second
	deadAfter   = 15 * time.Second // so lange darf der Empfang unbestaetigt bleiben
)

func dial(ctx context.Context, host string, port int, key string) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout, KeepAlive: 10 * time.Second}
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("Gateway nicht erreichbar: %w", err)
	}
	limitSilence(c, deadAfter)
	if key != "" {
		if err := authenticate(c, port, key); err != nil {
			c.Close()
			return nil, err
		}
	}
	return c, nil
}

var errKeyNeeded = errors.New("ESP32 verlangt einen Schlüssel. Bitte unter Einrichten eintragen")

// KeyProof ist die Antwort auf die Zufallszahl des Gateways. Der Schluessel
// selbst geht nie durchs Netz.
func KeyProof(key, nonce string, port int) string {
	m := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(m, "%s:%d", nonce, port)
	return hex.EncodeToString(m.Sum(nil))
}

func authenticate(c net.Conn, port int, key string) error {
	c.SetDeadline(time.Now().Add(dialTimeout))
	defer c.SetDeadline(time.Time{})
	line := func() string {
		// Byteweise, damit nichts von den Daten danach verloren geht.
		var out []byte
		b := make([]byte, 1)
		for len(out) < 100 {
			if _, err := c.Read(b); err != nil || b[0] == '\n' {
				break
			}
			out = append(out, b[0])
		}
		return string(out)
	}
	first := line()
	nonce, ok := strings.CutPrefix(first, "AUTH ")
	if !ok && first == "" {
		// Ein ESP32 ohne Schluessel schweigt hier. Ein gestoertes WLAN sieht genauso aus.
		return errors.New("ESP32 meldet sich nicht zur Anmeldung. Meist ist nur das WLAN kurz gestört. Bleibt die Meldung bestehen, wurde die Verbindung am Gerät gelöst, der Schlüssel dort nie eingetragen oder die Firmware ist älter als 0.1.4")
	}
	if !ok {
		return errors.New("ESP32 fragt nicht nach dem Schlüssel. Die Verbindung wurde am Gerät gelöst, der Schlüssel dort nie eingetragen oder die Firmware ist älter als 0.1.4")
	}
	if _, err := io.WriteString(c, "AUTH "+KeyProof(key, nonce, port)+"\n"); err != nil {
		return fmt.Errorf("Anmeldung am ESP32: %w", err)
	}
	if line() != "OK" {
		return errors.New("ESP32 lehnt den Schlüssel ab")
	}
	return nil
}

// ErrTimeout meldet, dass ein Geraet nicht geantwortet hat.
var ErrTimeout = errors.New("keine Antwort")

var errEnded = errors.New("Verbindung wurde neu eingerichtet")

// Exchange beschreibt einen Versuch, eine Antwort zu bekommen.
type Exchange struct {
	Request, Received, Answer []byte
	Discarded                 []byte // vor dem Senden empfangen und verworfen
	Attempt                   int
	Duration                  time.Duration
	Err                       error
}

// RS485 ist die transparente Verbindung zum Bus. Sie wird bei Bedarf auf- und
// nach Fehlern neu aufgebaut.
type RS485 struct {
	Host    string
	Key     string // leer: Gateway ohne Schutz
	Port    int
	Timeout time.Duration
	Trace   func(Exchange) // erhaelt jeden Versuch, darf nil sein
	// Gap meldet, ob nach den zuletzt empfangenen Bytes eine Sendepause
	// folgt, weil ein anderer Teilnehmer vergeblich auf Antwort wartet.
	// Darf nil sein.
	Gap func(recent []byte) bool

	mu      sync.Mutex
	conn    net.Conn
	ended   bool
	recent  []byte    // Ende des mitgelesenen Verkehrs
	gapSeen time.Time // letzte erkannte Sendepause
}

// watch merkt sich das Ende des Verkehrs und meldet eine beginnende Pause.
func (r *RS485) watch(b []byte) bool {
	r.recent = append(r.recent, b...)
	if drop := len(r.recent) - 64; drop > 0 {
		r.recent = append([]byte(nil), r.recent[drop:]...)
	}
	if len(b) == 0 || r.Gap == nil || !r.Gap(r.recent) {
		return false
	}
	r.gapSeen = time.Now()
	return true
}

// awaitGap wartet auf die naechste Sendepause, falls es zuletzt welche gab.
func (r *RS485) awaitGap(e *Exchange) (found bool, err error) {
	if time.Since(r.gapSeen) > gapMemory {
		return false, nil
	}
	chunk := make([]byte, 1024)
	giveUp := time.Now().Add(gapWait)
	for first := true; time.Now().Before(giveUp); first = false {
		// Schon wartende Bytes koennen alt sein, darauf ist kein Verlass.
		deadline := giveUp
		if first {
			deadline = time.Now().Add(2 * time.Millisecond)
		}
		r.conn.SetReadDeadline(deadline)
		n, err := r.conn.Read(chunk)
		e.Discarded = append(e.Discarded, chunk[:n]...)
		if r.watch(chunk[:n]) && !first {
			return true, nil
		}
		if err != nil && !isTimeout(err) {
			return false, r.lost(err)
		}
	}
	return false, nil
}

// Shutdown beendet die Verbindung endgueltig, spaetere Anfragen schlagen fehl.
func (r *RS485) Shutdown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = true
	r.drop()
}

// Close gibt den Bus frei, zum Beispiel fuer die Software des Herstellers.
func (r *RS485) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drop()
}

func (r *RS485) drop() {
	if r.conn != nil {
		r.conn.Close()
		r.conn = nil
	}
}

// errDisturbed: es kamen Daten, aber keine passende Antwort.
var errDisturbed = errors.New("nur fremde oder gestörte Daten empfangen")

const (
	attempts = 3
	quiet    = 40 * time.Millisecond

	gapMemory = 10 * time.Second // so lange gilt der Bus als belebt
	gapWait   = 1500 * time.Millisecond
)

// Query sendet eine Anfrage und wartet, bis extract eine Antwort findet. Stoert
// anderer Verkehr am Bus, wird sie wiederholt. Das ist nur fuer Lesebefehle
// unbedenklich.
func (r *RS485) Query(ctx context.Context, request []byte, extract func([]byte) []byte) ([]byte, error) {
	return r.query(ctx, request, extract, attempts)
}

// Once ist derselbe Bus ohne Wiederholungen, fuer Schreibbefehle.
type Once struct{ *RS485 }

// Query sendet die Anfrage genau einmal.
func (o Once) Query(ctx context.Context, request []byte, extract func([]byte) []byte) ([]byte, error) {
	return o.query(ctx, request, extract, 1)
}

func (r *RS485) query(ctx context.Context, request []byte, extract func([]byte) []byte, attempts int) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.ended {
		return nil, errEnded
	}
	if r.conn == nil {
		c, err := dial(ctx, r.Host, r.Port, r.Key)
		if err != nil {
			return nil, err
		}
		r.conn = c
	}
	for i := 1; ; i++ {
		e := Exchange{Request: request, Attempt: i}
		started := time.Now()
		frame, err := r.exchange(&e, extract)
		if r.Trace != nil {
			e.Answer, e.Err, e.Duration = frame, err, time.Since(started)
			r.Trace(e)
		}
		if !errors.Is(err, errDisturbed) || i == attempts || ctx.Err() != nil {
			return frame, err
		}
	}
}

// Connect stellt die Verbindung her, ohne etwas an die BMS zu senden.
func (r *RS485) Connect(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return errEnded
	}
	if r.conn != nil {
		return nil
	}
	c, err := dial(ctx, r.Host, r.Port, r.Key)
	if err == nil {
		r.conn = c
	}
	return err
}

// Listen hoert hoechstens d lang nur zu. Ohne bestehende Verbindung wartet es.
func (r *RS485) Listen(ctx context.Context, d time.Duration, handle func([]byte)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == nil {
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
		return
	}
	chunk := make([]byte, 1024)
	r.conn.SetReadDeadline(time.Now().Add(d))
	for ctx.Err() == nil {
		n, err := r.conn.Read(chunk)
		if n > 0 {
			r.watch(chunk[:n])
			handle(chunk[:n])
		}
		if isTimeout(err) {
			return
		}
		if err != nil {
			r.drop() // die naechste Abfrage verbindet neu und meldet Fehler
			return
		}
	}
}

func (r *RS485) exchange(e *Exchange, extract func([]byte) []byte) ([]byte, error) {
	buf := make([]byte, 0, 1024)
	chunk := make([]byte, 1024)

	gap, err := r.awaitGap(e)
	if err != nil {
		return nil, err
	}
	// Sonst warten, bis der Bus kurz still ist, und alles bis dahin verwerfen.
	for giveUp := time.Now().Add(time.Second); !gap && time.Now().Before(giveUp); {
		r.conn.SetReadDeadline(time.Now().Add(quiet))
		n, err := r.conn.Read(chunk)
		e.Discarded = append(e.Discarded, chunk[:n]...)
		r.watch(chunk[:n])
		if isTimeout(err) {
			break
		} else if err != nil {
			return nil, r.lost(err)
		}
	}

	if bytes.HasPrefix(e.Discarded, []byte("AUTH ")) {
		r.drop()
		return nil, errKeyNeeded
	}
	r.conn.SetWriteDeadline(time.Now().Add(dialTimeout))
	if _, err := r.conn.Write(e.Request); err != nil {
		return nil, r.lost(err)
	}
	r.conn.SetReadDeadline(time.Now().Add(r.Timeout))
	for len(buf) < 16384 {
		n, err := r.conn.Read(chunk)
		buf = append(buf, chunk[:n]...)
		e.Received = buf
		if bytes.HasPrefix(buf, []byte("AUTH ")) {
			r.drop()
			return nil, errKeyNeeded
		}
		if frame := extract(buf); frame != nil {
			return frame, nil
		}
		if isTimeout(err) {
			if len(buf) > 0 {
				return nil, fmt.Errorf("%w (%d Bytes)", errDisturbed, len(buf))
			}
			return nil, ErrTimeout
		}
		if err != nil {
			return nil, r.lost(err)
		}
	}
	return nil, errors.New("zu viele Daten ohne gültige Antwort")
}

func (r *RS485) lost(err error) error {
	r.drop()
	if errors.Is(err, io.EOF) {
		return errors.New("Gateway hat die Verbindung beendet (ESP32 ausgefallen oder RS485 von einem anderen Programm belegt?)")
	}
	return fmt.Errorf("Verbindung zum Gateway verloren: %w", err)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// Device ist ein gefundenes Bluetooth-Geraet.
type Device struct {
	MAC  string `json:"mac"`
	Type int    `json:"type"`
	RSSI int    `json:"rssi"`
	Name string `json:"name"`
}

// BLE ist die Bluetooth-Seite des Gateways. Es redet immer nur mit einem
// Geraet, deshalb laufen alle Aufrufe nacheinander.
type BLE struct {
	Host string
	Key  string
	Port int
	// Hold sind die Geraete, die das Gateway dauerhaft verbinden soll (ab
	// Firmware 0.3.0). Fuer aeltere Firmware bleibt es beim Wechsel.
	Hold []Device
	// Trace erhaelt jeden Datenaustausch, darf nil sein.
	Trace func(sent, received []byte, took time.Duration, err error)

	mu    sync.Mutex
	conn  net.Conn
	lines *bufio.Reader
	ended bool
	freed time.Time // letzte Trennung von einem Geraet
	held  []string  // auf dieser Verbindung bestaetigte Dauerverbindungen, nil = noch nicht gemeldet
	holds bool      // die Firmware kann Dauerverbindungen
}

// holdFor waehlt aus, was bei max Verbindungen dauerhaft gehalten wird. Reichen
// sie nicht fuer alle, bleibt eine frei, um die uebrigen abwechselnd zu lesen.
func holdFor(all []Device, max int) []Device {
	if len(all) > max {
		return all[:max-1]
	}
	return all
}

// command sendet eine Zeile und wartet auf die Antwort want.
func (b *BLE) command(ctx context.Context, line, want string) error {
	if err := b.send(ctx, line); err != nil {
		return err
	}
	return b.receive(10*time.Second, func(word, rest string) (bool, error) {
		if word == "ERR" {
			return true, errors.New(rest)
		}
		return word == want, nil
	})
}

// announce meldet dem Gateway die Dauerverbindungen, einmal je Verbindung.
func (b *BLE) announce(ctx context.Context, maxLinks string) error {
	max, err := strconv.Atoi(maxLinks)
	if b.holds = err == nil && max > 1; !b.holds || b.held != nil {
		return nil
	}
	line, held := "HOLD", []string{}
	for _, d := range holdFor(b.Hold, max) {
		line += fmt.Sprintf(" %s/%d", d.MAC, d.Type)
		held = append(held, d.MAC)
	}
	if err := b.command(ctx, line, "HOLDING"); err != nil {
		return fmt.Errorf("Dauerverbindungen: %w", err)
	}
	b.held = held
	return nil
}

// Held liefert die Geraete der Dauerverbindungen in der Reihenfolge von
// "links" aus Info.
func (b *BLE) Held() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.held...)
}

// Free laesst alle Geraete fuer d los, damit die Handy-App herankommt. Danach
// oder mit d = 0 verbindet das Gateway sie wieder.
func (b *BLE) Free(ctx context.Context, d time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.command(ctx, "FREE "+strconv.Itoa(int(d.Seconds())), "OK")
}

// Retire laesst die Balancer dieses Gateways dauerhaft los und beendet die
// Verbindung. Sonst hielte ein ausgemusterter ESP32 sie vor dem neuen fest.
func (b *BLE) Retire(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var err error
	if b.holds && !b.ended {
		err = b.command(ctx, "HOLD", "HOLDING")
	}
	b.ended = true
	b.drop()
	return err
}

// Shutdown beendet die Verbindung endgueltig, spaetere Aufrufe schlagen fehl.
func (b *BLE) Shutdown() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ended = true
	b.drop()
}

func (b *BLE) drop() {
	if b.conn != nil {
		b.conn.Close()
		b.conn = nil
	}
	b.held = nil
}

func (b *BLE) send(ctx context.Context, line string) error {
	if b.ended {
		return errEnded
	}
	if b.conn == nil {
		c, err := dial(ctx, b.Host, b.Port, b.Key)
		if err != nil {
			return err
		}
		b.conn, b.lines = c, bufio.NewReader(c)
	}
	b.conn.SetWriteDeadline(time.Now().Add(dialTimeout))
	if _, err := io.WriteString(b.conn, line+"\n"); err != nil {
		b.drop()
		return fmt.Errorf("Verbindung zum Gateway verloren: %w", err)
	}
	return nil
}

// receive liest bis zum Ablauf der Frist Zeilen, bis handle fertig meldet.
func (b *BLE) receive(timeout time.Duration, handle func(word, rest string) (bool, error)) error {
	if b.conn == nil {
		return errors.New("Verbindung zum Gateway verloren")
	}
	b.conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		line, err := b.lines.ReadString('\n')
		if err != nil {
			// Nach einer Fristueberschreitung kann eine halbe Zeile fehlen.
			b.drop()
			if isTimeout(err) {
				return ErrTimeout
			}
			return errors.New("Gateway hat die Verbindung beendet (Bluetooth von einem anderen Programm belegt?)")
		}
		word, rest, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		if word == "AUTH" {
			b.drop()
			return errKeyNeeded
		}
		if done, err := handle(word, rest); done || err != nil {
			return err
		}
	}
}

// Info liefert die Statusangaben des Gateways.
func (b *BLE) Info(ctx context.Context) (map[string]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out, err := b.info(ctx)
	if err != nil || out["maxlinks"] == "" || b.held != nil {
		return out, err
	}
	if err := b.announce(ctx, out["maxlinks"]); err != nil {
		return nil, err
	}
	return b.info(ctx) // jetzt passt "links" zur neuen Liste
}

func (b *BLE) info(ctx context.Context) (map[string]string, error) {
	if err := b.send(ctx, "INFO"); err != nil {
		return nil, err
	}
	out := map[string]string{}
	err := b.receive(5*time.Second, func(word, rest string) (bool, error) {
		if word != "INFO" {
			return false, nil
		}
		for _, f := range strings.Fields(rest) {
			if k, v, ok := strings.Cut(f, "="); ok {
				out[k] = v
			}
		}
		return true, nil
	})
	return out, err
}

// Scan sucht Bluetooth-Geraete.
func (b *BLE) Scan(ctx context.Context, seconds int) ([]Device, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.send(ctx, "SCAN "+strconv.Itoa(seconds)); err != nil {
		return nil, err
	}
	devices := []Device{}
	err := b.receive(time.Duration(seconds+10)*time.Second, func(word, rest string) (bool, error) {
		if word == "DEV" {
			if f := strings.SplitN(rest, " ", 4); len(f) >= 3 {
				d := Device{MAC: strings.ToLower(f[0])}
				d.Type, _ = strconv.Atoi(f[1])
				d.RSSI, _ = strconv.Atoi(f[2])
				if len(f) == 4 {
					d.Name = strings.ToValidUTF8(strings.TrimSpace(f[3]), "?")
				}
				devices = append(devices, d)
			}
		}
		return word == "SCANEND", nil
	})
	return devices, err
}

// blePause liegt zwischen dem Trennen und der naechsten Verbindung. Firmware bis
// 0.1.2 meldet DISCONNECTED schon, wenn die Trennung erst beginnt, und lehnt
// eine sofort folgende Verbindung mit "nicht erreichbar" ab.
const blePause = 2 * time.Second

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Session verbindet ein Geraet, fuehrt use aus und trennt danach wieder. Haelt
// das Gateway das Geraet dauerhaft, waehlt es die Verbindung nur aus.
func (b *BLE) Session(ctx context.Context, mac string, addrType int, use func(*Session) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var err error
	pause := func() {
		if !slices.Contains(b.held, mac) {
			b.freed = time.Now()
		}
	}
	for try := 1; ; try++ {
		if err = sleep(ctx, time.Until(b.freed.Add(blePause))); err != nil {
			return err
		}
		started := time.Now()
		refused := false
		if err = b.send(ctx, fmt.Sprintf("CONN %s %d", mac, addrType)); err != nil {
			return err
		}
		err = b.receive(75*time.Second, func(word, rest string) (bool, error) {
			if word == "ERR" {
				refused = true
				return true, errors.New(rest)
			}
			return word == "CONNECTED", nil
		})
		if err == nil {
			break
		}
		took := time.Since(started)
		// Ein echter Verbindungsversuch dauert Sekunden. Kommt die Absage
		// sofort, war das Gateway noch mit dem vorigen Geraet beschaeftigt.
		if !refused || took > 2*time.Second || try == 3 {
			return fmt.Errorf("%w (Versuch %d, nach %.1f s)", err, try, took.Seconds())
		}
		b.freed = time.Now()
	}
	useErr := use(&Session{b, ctx})
	if b.conn == nil {
		b.freed = time.Now()
	} else {
		if err := b.send(ctx, "DISC"); err == nil {
			b.receive(5*time.Second, func(word, _ string) (bool, error) { return word == "DISCONNECTED", nil })
		}
		pause()
	}
	return useErr
}

// Session ist eine bestehende Bluetooth-Verbindung.
type Session struct {
	b   *BLE
	ctx context.Context
}

// Exchange sendet data und reicht Benachrichtigungen an handle weiter, bis
// dieses fertig meldet.
func (s *Session) Exchange(data []byte, timeout time.Duration, handle func([]byte) bool) (err error) {
	var received []byte
	if s.b.Trace != nil {
		started := time.Now()
		defer func() { s.b.Trace(data, received, time.Since(started), err) }()
	}
	if err := s.b.send(s.ctx, "TX "+hex.EncodeToString(data)); err != nil {
		return err
	}
	return s.b.receive(timeout, func(word, rest string) (bool, error) {
		switch word {
		case "ERR":
			return true, errors.New(rest)
		case "DISCONNECTED":
			return true, errors.New("Bluetooth-Verbindung abgebrochen")
		case "RX":
			chunk, err := hex.DecodeString(rest)
			if err != nil {
				return true, errors.New("ungültige Daten vom Gateway")
			}
			received = append(received, chunk...)
			return handle(chunk), nil
		}
		return false, nil
	})
}
