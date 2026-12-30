package sim

import (
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"bmsbalancer/internal/gateway"
)

// manage bildet die Verwaltung der Firmware nach (/manage, /pair, /firmware).
type manage struct {
	mu          sync.Mutex
	paired      bool
	pending     string // ausgehandelter, noch nicht benutzter Schluessel
	transcript  string
	boot        int
	count       int
	fields      map[string]string // Einstellungen und Ergebnisse
	want        map[string]string // angekuendigte Firmware
	server      *http.Server
	WebPassword string
	dropReply   bool // die naechste Antwort auf einen Befehl geht verloren
	badFirmware bool // die naechste Firmware laeuft nicht an
}

// SetWebPassword aendert das Passwort der ESP32-Webseite.
func (g *Gateway) SetWebPassword(p string) {
	g.manage.mu.Lock()
	defer g.manage.mu.Unlock()
	g.manage.WebPassword = p
}

// DropReply laesst die naechste Antwort auf einen Befehl verloren gehen.
func (g *Gateway) DropReply() {
	g.manage.mu.Lock()
	defer g.manage.mu.Unlock()
	g.manage.dropReply = true
}

// BreakFirmware laesst die naechste Firmware nicht anlaufen.
func (g *Gateway) BreakFirmware() {
	g.manage.mu.Lock()
	defer g.manage.mu.Unlock()
	g.manage.badFirmware = true
}

// Release loest die Verbindung wie der Taster am Geraet.
func (g *Gateway) Release() {
	g.manage.mu.Lock()
	g.manage.paired = false
	g.manage.WebPassword = gateway.DefaultPassword
	g.manage.restart()
	g.manage.mu.Unlock()
	g.SetKey("")
}

// Paired meldet, ob der ESP32 fest verbunden ist.
func (g *Gateway) Paired() bool {
	g.manage.mu.Lock()
	defer g.manage.mu.Unlock()
	return g.manage.paired
}

// ClearPins stellt den Zustand nach dem ersten Aufspielen her: RS485 ist aus.
func (g *Gateway) ClearPins() {
	g.manage.mu.Lock()
	defer g.manage.mu.Unlock()
	g.manage.fields["rx"], g.manage.fields["tx"] = "", ""
}

func (m *manage) restart() { m.boot, m.count = m.boot+1, 1 }

func (g *Gateway) firmware() string {
	g.manage.mu.Lock()
	defer g.manage.mu.Unlock()
	return g.manage.fields["fw"]
}

func (g *Gateway) infoExtra() string {
	m := &g.manage
	m.mu.Lock()
	defer m.mu.Unlock()
	pins := " rs485=1"
	if m.fields["rx"] == "" {
		pins = " rs485=0"
	}
	if !m.paired {
		return pins + " paired=0"
	}
	return pins + fmt.Sprintf(" paired=1 trial=0 wifi=%s hello=%s", m.fields["wifi"], m.fields["hello"])
}

func (g *Gateway) startManage() error {
	m := &g.manage
	m.WebPassword, m.boot, m.count = gateway.DefaultPassword, 1, 1
	m.fields = map[string]string{"fw": "Simulation", "name": "BMS-Gateway-DEMO", "ssid": "Demo-WLAN", "host": "bms-gateway",
		"rx": "16", "tx": "17", "baud": "9600", "wifi": "-", "hello": "-", "trial": "0"}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	g.WebPort = l.Addr().(*net.TCPAddr).Port
	g.listeners = append(g.listeners, l)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manage", g.manageInfo)
	mux.HandleFunc("POST /manage", g.manageCommand)
	mux.HandleFunc("POST /pair", g.pair)
	mux.HandleFunc("POST /firmware", g.receiveFirmware)
	m.server = &http.Server{Handler: mux}
	go m.server.Serve(l)
	return nil
}

func (g *Gateway) manageInfo(w http.ResponseWriter, r *http.Request) {
	m := &g.manage
	m.mu.Lock()
	defer m.mu.Unlock()
	state, own := "free", 0
	if m.paired {
		state = "paired"
	}
	if m.WebPassword != gateway.DefaultPassword {
		own = 1
	}
	fmt.Fprintf(w, "fw=%s\nname=%s\nstate=%s\nownpass=%d\nboot=%d\nctr=%d\n", m.fields["fw"], m.fields["name"], state, own, m.boot, m.count)
}

func sign(key, text string) string {
	h := hmac.New(sha256.New, []byte(key))
	io.WriteString(h, text)
	return hex.EncodeToString(h.Sum(nil))
}

func (g *Gateway) pair(w http.ResponseWriter, r *http.Request) {
	m := &g.manage
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.paired {
		http.Error(w, "paired", http.StatusConflict)
		return
	}
	if pub := r.FormValue("pub"); pub != "" {
		raw, _ := hex.DecodeString(pub)
		peer, err := ecdh.P256().NewPublicKey(raw)
		if err != nil {
			http.Error(w, "pub", http.StatusBadRequest)
			return
		}
		own, _ := ecdh.P256().GenerateKey(rand.Reader)
		secret, _ := own.ECDH(peer)
		mine := hex.EncodeToString(own.PublicKey().Bytes())
		m.transcript = pub + ":" + mine + ":" + hex.EncodeToString(secret)
		io.WriteString(w, mine)
		return
	}
	if m.transcript == "" || r.FormValue("proof") != sign(m.WebPassword, "go:"+m.transcript) {
		m.transcript = ""
		http.Error(w, "password", http.StatusForbidden)
		return
	}
	m.pending = sign(m.transcript, "bms-gateway")
	io.WriteString(w, sign(m.WebPassword, "esp:"+m.transcript))
	m.transcript = ""
}

func (g *Gateway) manageCommand(w http.ResponseWriter, r *http.Request) {
	m := &g.manage
	m.mu.Lock()
	defer m.mu.Unlock()
	g.mu.Lock()
	key := g.Key
	g.mu.Unlock()
	first := !m.paired && m.pending != ""
	if first {
		key = m.pending
	}
	body, _ := io.ReadAll(r.Body)
	order := fmt.Sprintf("%d:%d", m.boot, m.count)
	text, err := gateway.Open(key, "befehl:"+order, string(body))
	if err != nil || !m.paired && !first {
		http.Error(w, "denied", http.StatusForbidden)
		return
	}
	m.count++
	f := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			f[k] = v
		}
	}
	var out strings.Builder
	out.WriteString("ok=1\n")
	if first {
		m.paired, m.pending = true, ""
		m.restart()
		go g.SetKey(key)
	}
	switch f["cmd"] {
	case "status":
		for k, v := range m.fields {
			fmt.Fprintf(&out, "%s=%s\n", k, v)
		}
	case "hello":
		m.fields["hello"] = "ok"
	case "wifi":
		m.fields["wifi"] = "nowifi"
		if f["pass"] != "falsches-passwort" {
			m.fields["wifi"], m.fields["ssid"] = "ok", f["ssid"]
		}
	case "set":
		for _, k := range []string{"host", "rx", "tx", "baud"} {
			m.fields[k] = f[k]
		}
		m.restart()
	case "unpair":
		m.paired = false
		m.restart()
		go g.SetKey("")
	case "firmware":
		m.want = f
	default:
		out.Reset()
		out.WriteString("error=Unbekannter Befehl\n")
	}
	if m.dropReply {
		m.dropReply = false
		panic(http.ErrAbortHandler)
	}
	io.WriteString(w, gateway.Seal(key, "antwort:"+order+":"+string(body[:24]), out.String()))
}

var marker = regexp.MustCompile(`BMS-GATEWAY-FIRMWARE=([0-9.]+)`)

func (g *Gateway) receiveFirmware(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	time.Sleep(50 * time.Millisecond)
	m := &g.manage
	m.mu.Lock()
	defer m.mu.Unlock()
	sum := sha256.Sum256(b)
	if m.want == nil || m.want["size"] != strconv.Itoa(len(b)) || m.want["sha"] != hex.EncodeToString(sum[:]) {
		http.Error(w, "failed", http.StatusBadRequest)
		return
	}
	m.want = nil
	if !m.badFirmware {
		m.fields["fw"] = string(marker.FindSubmatch(b)[1])
	}
	m.badFirmware = false
	m.restart()
	io.WriteString(w, "OK")
}
