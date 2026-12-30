package gateway

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// PortWeb ist die Webseite des ESP32, ueber die auch die Verwaltung laeuft.
const PortWeb = 80

// DefaultPassword steht in jeder neuen Firmware.
const DefaultPassword = "bmsgateway"

// SameStart meldet, ob der ESP32 seit other nicht neu gestartet ist.
func (i Info) SameStart(other Info) bool { return i.boot == other.boot }

var (
	// ErrPassword: Der ESP32 hat ein eigenes Webseiten-Passwort.
	ErrPassword = errors.New("ESP32 lehnt das Passwort ab")
	// ErrOldFirmware: Firmware vor 0.2.0 kennt die Verwaltung nicht.
	ErrOldFirmware = errors.New("die Firmware des ESP32 ist zu alt, nötig ist mindestens 0.2.0")
	// ErrNotOurs: Der ESP32 erkennt den Schluessel nicht oder wir ihn nicht.
	ErrNotOurs = errors.New("der ESP32 kennt den Schlüssel dieses Programms nicht. Entweder wurde die Verbindung am Gerät gelöst oder es ist ein anderer ESP32")
)

// Manager verwaltet einen ESP32 ab Firmware 0.2.0. Das Gegenstueck steht in
// esp32-gateway/src/main.cpp unter "Verwaltung".
type Manager struct {
	Host string
	Port int
	Key  string
	// Ports, unter denen die Oberflaeche dieses Programms erreichbar ist. Dort
	// meldet sich der ESP32, wenn er eine neue IP-Adresse hat.
	Ports [2]int
}

// Info sind die Angaben, die jeder im Netz abrufen kann.
type Info struct {
	Firmware    string `json:"firmware"`
	Name        string `json:"name"`
	State       string `json:"state"`        // free, key (Schluessel von Hand) oder paired
	OwnPassword bool   `json:"own_password"` // Standardpasswort wurde geaendert

	boot, counter string
}

// Die Zeitgrenze gilt je Aufruf ueber den Kontext, Weiterleitungen gibt es nicht.
var manageClient = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true, DialContext: (&net.Dialer{Timeout: dialTimeout}).DialContext},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (m Manager) do(ctx context.Context, method, path, kind string, body io.Reader, size int64) (int, string, error) {
	r, err := http.NewRequestWithContext(ctx, method, "http://"+net.JoinHostPort(m.Host, strconv.Itoa(m.Port))+path, body)
	if err != nil {
		return 0, "", err
	}
	if body != nil {
		r.ContentLength = size
		r.Header.Set("Content-Type", kind)
	}
	resp, err := manageClient.Do(r)
	if err != nil {
		return 0, "", fmt.Errorf("ESP32 nicht erreichbar: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<14))
	return resp.StatusCode, string(b), err
}

func (m Manager) call(ctx context.Context, method, path, kind, body string) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if method == http.MethodGet {
		return m.do(ctx, method, path, "", nil, 0)
	}
	return m.do(ctx, method, path, kind, strings.NewReader(body), int64(len(body)))
}

func parseFields(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = v
		}
	}
	return out
}

// Info fragt, wer sich unter der Adresse meldet.
func (m Manager) Info(ctx context.Context) (Info, error) {
	code, text, err := m.call(ctx, http.MethodGet, "/manage", "", "")
	if err != nil {
		return Info{}, err
	}
	if code == http.StatusNotFound {
		return Info{}, ErrOldFirmware
	}
	f := parseFields(text)
	if code != http.StatusOK || f["boot"] == "" || f["ctr"] == "" {
		return Info{}, errors.New("unter dieser Adresse antwortet kein BMS-Gateway")
	}
	return Info{f["fw"], f["name"], f["state"], f["ownpass"] == "1", f["boot"], f["ctr"]}, nil
}

func mac(key, message string) []byte {
	m := hmac.New(sha256.New, []byte(key))
	io.WriteString(m, message)
	return m.Sum(nil)
}

func aead(key string) cipher.AEAD {
	block, err := aes.NewCipher(mac(key, "verwaltung"))
	if err != nil {
		panic(err)
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return g
}

// Seal verschluesselt text. purpose bindet die Nachricht an ihre Aufgabe.
func Seal(key, purpose, text string) string {
	nonce := make([]byte, 12)
	rand.Read(nonce)
	return hex.EncodeToString(aead(key).Seal(nonce, nonce, []byte(text), []byte(purpose)))
}

// Open prueft und entschluesselt.
func Open(key, purpose, message string) (string, error) {
	b, err := hex.DecodeString(message)
	if err != nil || len(b) < 12 || key == "" {
		return "", ErrNotOurs
	}
	text, err := aead(key).Open(nil, b[:12], b[12:], []byte(purpose))
	if err != nil {
		return "", ErrNotOurs
	}
	return string(text), nil
}

// OpenHello prueft die Meldung eines ESP32, der eine neue IP-Adresse hat.
func OpenHello(key, message string) (map[string]string, error) {
	text, err := Open(key, "meldung", message)
	return parseFields(text), err
}

// Command schickt einen Befehl. Kommt die Antwort, stammt sie sicher vom ESP32
// mit demselben Schluessel und gehoert zu genau diesem Befehl.
func (m Manager) Command(ctx context.Context, fields ...string) (map[string]string, error) {
	info, err := m.Info(ctx)
	if err != nil {
		return nil, err
	}
	var text strings.Builder
	for i, p := range m.Ports {
		fmt.Fprintf(&text, "port%d=%d\n", i+1, p)
	}
	for i := 0; i+1 < len(fields); i += 2 {
		if strings.ContainsAny(fields[i+1], "\n\r\x00") {
			return nil, errors.New("Steuerzeichen sind nicht erlaubt")
		}
		fmt.Fprintf(&text, "%s=%s\n", fields[i], fields[i+1])
	}
	order := info.boot + ":" + info.counter
	message := Seal(m.Key, "befehl:"+order, text.String())
	code, reply, err := m.call(ctx, http.MethodPost, "/manage", "text/plain", message)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, ErrNotOurs
	}
	plain, err := Open(m.Key, "antwort:"+order+":"+message[:24], reply)
	if err != nil {
		return nil, err
	}
	out := parseFields(plain)
	if out["error"] != "" {
		return nil, errors.New("ESP32: " + out["error"])
	}
	return out, nil
}

// Status liefert die Einstellungen des ESP32.
func (m Manager) Status(ctx context.Context) (map[string]string, error) {
	return m.Command(ctx, "cmd", "status")
}

// Agree handelt einen Schluessel aus. password ist das der ESP32-Webseite.
// Dauerhaft wird die Verbindung erst mit dem ersten Befehl danach.
func (m Manager) Agree(ctx context.Context, password string) (string, error) {
	own, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	pub := hex.EncodeToString(own.PublicKey().Bytes())
	step := func(name, value string) (string, error) {
		code, text, err := m.call(ctx, http.MethodPost, "/pair", "application/x-www-form-urlencoded", url.Values{name: {value}}.Encode())
		switch {
		case err != nil:
			return "", err
		case code == http.StatusOK:
			return text, nil
		case code == http.StatusNotFound:
			return "", ErrOldFirmware
		case code == http.StatusForbidden:
			return "", ErrPassword
		case code == http.StatusConflict:
			return "", errors.New("der ESP32 ist schon fest mit einem Go-Programm verbunden. Bitte dort oder am Gerät lösen")
		case code == http.StatusTooManyRequests:
			return "", errors.New("zu viele falsche Passwörter, bitte eine Minute warten")
		}
		return "", fmt.Errorf("ESP32 bricht das Verbinden ab (%d)", code)
	}
	text, err := step("pub", pub)
	if err != nil {
		return "", err
	}
	raw, err := hex.DecodeString(text)
	if err != nil {
		return "", errors.New("ESP32 antwortet ungültig")
	}
	peer, err := ecdh.P256().NewPublicKey(raw)
	if err != nil {
		return "", errors.New("ESP32 antwortet ungültig")
	}
	secret, err := own.ECDH(peer)
	if err != nil {
		return "", err
	}
	transcript := pub + ":" + text + ":" + hex.EncodeToString(secret)
	proof := func(who string) string { return hex.EncodeToString(mac(password, who+":"+transcript)) }
	answer, err := step("proof", proof("go"))
	if err != nil {
		return "", err
	}
	if !hmac.Equal([]byte(answer), []byte(proof("esp"))) {
		return "", errors.New("das Gegenüber kennt das Passwort der ESP32-Webseite nicht")
	}
	return hex.EncodeToString(mac(transcript, "bms-gateway")), nil
}

// Upload kuendigt eine Firmware an und uebertraegt sie. Der ESP32 prueft die
// Pruefsumme, bevor er sie benutzt, und startet dann neu.
func (m Manager) Upload(ctx context.Context, firmware []byte) error {
	sum := sha256.Sum256(firmware)
	if _, err := m.Command(ctx, "cmd", "firmware", "size", strconv.Itoa(len(firmware)), "sha", hex.EncodeToString(sum[:])); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	code, text, err := m.do(ctx, http.MethodPost, "/firmware", "application/octet-stream", bytes.NewReader(firmware), int64(len(firmware)))
	if err != nil {
		return err
	}
	if code != http.StatusOK || text != "OK" {
		return errors.New("die Übertragung ist fehlgeschlagen, die alte Firmware bleibt aktiv")
	}
	return nil
}
