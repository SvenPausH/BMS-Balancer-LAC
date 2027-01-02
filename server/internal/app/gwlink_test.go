package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/gateway"
	"bmsbalancer/internal/sim"
)

func startLinked(t *testing.T) (*sim.Gateway, *App, http.Handler) {
	t.Helper()
	g, err := sim.Start(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	a, err := New(filepath.Join(t.TempDir(), "config.json"), g.RS485Port, g.BLEPort)
	if err != nil {
		t.Fatal(err)
	}
	a.WebPort, a.jobPause, a.ListenPort = g.WebPort, 20*time.Millisecond, 8080
	a.releaseURL = "http://127.0.0.1:1/"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return g, a, a.Handler()
}

func fakeFirmware(version string) []byte {
	b := make([]byte, 5000)
	b[0] = 0xE9
	copy(b[2000:], "BMS-GATEWAY-FIRMWARE="+version+"\x00")
	return b
}

func jobDone(t *testing.T, a *App) GatewayJob {
	t.Helper()
	waitFor(t, "Ende des Vorgangs", func() bool { return !a.Snapshot().GatewayJob.Running })
	return a.Snapshot().GatewayJob
}

func TestPairAndUnpair(t *testing.T) {
	g, a, h := startLinked(t)
	g.SetWebPassword("eigenes-passwort")
	pair := func(password string) (int, string) {
		var out any
		code := call(t, h, "POST", "/api/gateway/pair", fmt.Sprintf(`{"gateway":"127.0.0.1","password":%q}`, password), &out)
		return code, fmt.Sprint(out)
	}
	if code, text := pair(""); code != 400 || !strings.Contains(text, "eigenes Passwort") {
		t.Fatal(code, text)
	}
	if code, text := pair("geraten-geraten"); code != 400 || !strings.Contains(text, "lehnt das Passwort ab") || g.Paired() {
		t.Fatal(code, text)
	}
	// Geht die Bestaetigung verloren, muss es trotzdem klappen.
	g.DropReply()
	if code, text := pair("eigenes-passwort"); code != 200 || !g.Paired() {
		t.Fatal(code, text)
	}
	waitFor(t, "Verbindung mit Schlüssel", func() bool { s := a.Snapshot(); return s.GatewayErr == "" && s.Gateway["paired"] == "1" })
	waitFor(t, "Prüfung der Selbstmeldung", func() bool { return a.config().GatewayPaired && a.helloTested.After(time.Time{}) })

	// Die Adresse laesst sich aendern, der Schluessel bleibt und ist nie zu sehen.
	key := a.config().GatewayKey
	var s State
	call(t, h, "GET", "/api/state", "", &s)
	if len(key) != 64 || s.Config.GatewayKey != secretMask || !s.Config.GatewayPaired {
		t.Fatal(s.Config)
	}
	cfg := s.Config
	cfg.Gateway, cfg.GatewayPaired, cfg.GatewayKey = "localhost", false, "untergeschoben-untergeschoben"
	b, _ := json.Marshal(cfg)
	if code := call(t, h, "PUT", "/api/config", string(b), nil); code != 200 {
		t.Fatal(code)
	}
	if c := a.config(); c.GatewayKey != key || !c.GatewayPaired || c.Gateway != "localhost" {
		t.Fatal(c)
	}
	// Nach einem Neustart des Programms gilt die Verbindung weiter.
	if again, err := loadConfig(a.path); err != nil || again.GatewayKey != key || !again.GatewayPaired {
		t.Fatal(again, err)
	}

	g.DropReply()
	if code := call(t, h, "POST", "/api/gateway/unpair", `{}`, nil); code != 200 || g.Paired() || a.config().GatewayPaired || a.config().GatewayKey != "" {
		t.Fatal(code, a.config())
	}
	waitFor(t, "Verbindung ohne Schlüssel", func() bool { s := a.Snapshot(); return s.GatewayErr == "" && s.Gateway["paired"] == "0" })
}

func TestReleasedAtDevice(t *testing.T) {
	g, a, h := startLinked(t)
	if err := a.Pair(context.Background(), "127.0.0.1", ""); err != nil {
		t.Fatal(err)
	}
	g.Release()
	waitFor(t, "Hinweis", func() bool { return strings.Contains(a.Snapshot().GatewayErr, "am Gerät gelöst") })
	if code := call(t, h, "POST", "/api/gateway/unpair", `{}`, nil); code != 200 || a.config().GatewayPaired {
		t.Fatal(code)
	}
	if err := a.Pair(context.Background(), "127.0.0.1", ""); err != nil {
		t.Fatal(err)
	}
}

// Kann das Programm nicht speichern, darf der ESP32 nicht gesperrt zurueckbleiben.
func TestPairNeedsWritableConfig(t *testing.T) {
	g, a, _ := startLinked(t)
	if err := os.Mkdir(a.path+".neu", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.Pair(context.Background(), "127.0.0.1", ""); err == nil || g.Paired() {
		t.Fatal(err, g.Paired())
	}
}

func TestHelloMovesGateway(t *testing.T) {
	_, a, h := startLinked(t)
	if err := a.Pair(context.Background(), "127.0.0.1", ""); err != nil {
		t.Fatal(err)
	}
	key := a.config().GatewayKey
	send := func(key, ip string) int {
		r := httptest.NewRequest("POST", "/api/gateway/hello", strings.NewReader(gateway.Seal(key, "meldung", "ip="+ip+"\n")))
		r.Header.Set("X-BMS", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == 200 && w.Body.String() != "HELLO-OK" {
			t.Error(w.Body)
		}
		return w.Code
	}
	if code := send(strings.Repeat("0", 64), "127.0.0.1"); code != http.StatusForbidden {
		t.Error("fremde Meldung angenommen", code)
	}
	// Alte Adresse ohne Gateway: Die Meldung muss auch mit Passwortschutz ankommen.
	if err := a.SetAccess(AccessChange{View: PasswordChange{On: true, Password: "geheim-geheim"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.setGateway("127.0.0.77", key, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Ausfall", func() bool { return a.Snapshot().GatewayErr != "" })
	if code := send(key, "127.0.0.78"); code != 200 { // dort ist niemand
		t.Error(code)
	}
	waitFor(t, "Ende der Prüfung", func() bool { return !a.adopting.Load() })
	if a.config().Gateway != "127.0.0.77" {
		t.Error("ungeprüfte Adresse übernommen")
	}
	if code := send(key, "127.0.0.1"); code != 200 {
		t.Error(code)
	}
	waitFor(t, "neue Adresse", func() bool { return a.config().Gateway == "127.0.0.1" && a.Snapshot().GatewayErr == "" })
}

func TestWifiAndSettings(t *testing.T) {
	_, a, h := startLinked(t)
	if code := call(t, h, "PUT", "/api/gateway/wifi", `{"ssid":"x","password":""}`, nil); code != 400 {
		t.Error("ohne Verbindung erlaubt")
	}
	if err := a.Pair(context.Background(), "127.0.0.1", ""); err != nil {
		t.Fatal(err)
	}
	if code := call(t, h, "PUT", "/api/gateway/wifi", `{"ssid":"Neu","password":"falsches-passwort"}`, nil); code != 200 {
		t.Fatal(code)
	}
	if j := jobDone(t, a); !j.Failed || !strings.Contains(j.Text, "wieder das bisherige") {
		t.Error(j)
	}
	if code := call(t, h, "PUT", "/api/gateway/wifi", `{"ssid":"Neu","password":"richtiges-passwort"}`, nil); code != 200 {
		t.Fatal(code)
	}
	if j := jobDone(t, a); j.Failed {
		t.Error(j)
	}
	if code := call(t, h, "PUT", "/api/gateway/settings", `{"host":"akku","rx":26,"tx":27,"baud":115200}`, nil); code != 200 {
		t.Fatal(code)
	}
	var s map[string]string
	if call(t, h, "POST", "/api/gateway/settings", "", &s); s["ssid"] != "Neu" || s["baud"] != "115200" || s["rx"] != "26" || s["host"] != "akku" {
		t.Error(s)
	}
}

func TestFirmwareUpdate(t *testing.T) {
	g, a, h := startLinked(t)
	if err := a.Pair(context.Background(), "127.0.0.1", ""); err != nil {
		t.Fatal(err)
	}
	file, sums := fakeFirmware("0.3.10"), ""
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":"v0.12.0","assets":[{"name":"SHA256SUMS","browser_download_url":"%[1]s/sums"},{"name":"esp32-firmware-0.3.10.bin","browser_download_url":"%[1]s/fw"},{"name":"esp32-gateway-0.3.10-komplett.bin"}]}`, srv.URL)
	})
	mux.HandleFunc("/sums", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, sums) })
	mux.HandleFunc("/fw", func(w http.ResponseWriter, r *http.Request) { w.Write(file) })
	a.releaseURL = srv.URL + "/latest"

	upload := func(b []byte) int { return call(t, h, "POST", "/api/gateway/firmware/upload", string(b), nil) }
	komplett := fakeFirmware("0.3.0")
	komplett[0] = 0xFF
	for _, bad := range [][]byte{nil, []byte("kaputt"), komplett, make([]byte, 5000)} {
		if code := upload(bad); code != 400 {
			t.Error("falsche Datei angenommen")
		}
		if code := call(t, h, "POST", "/api/gateway/firmware/inspect", string(bad), nil); code != 400 {
			t.Error("falsche Datei nicht erkannt")
		}
	}
	var found struct{ Version string }
	if code := call(t, h, "POST", "/api/gateway/firmware/inspect", string(fakeFirmware("0.3.9")), &found); code != 200 || found.Version != "0.3.9" {
		t.Error(code, found)
	}
	if a.Snapshot().GatewayJob.Running {
		t.Error("die Prüfung allein darf nichts einspielen")
	}
	if code := upload(fakeFirmware("0.3.9")); code != 200 {
		t.Fatal(code)
	}
	if j := jobDone(t, a); j.Failed || j.Text != "Firmware 0.3.9 läuft." {
		t.Fatal(j)
	}
	if code := call(t, h, "POST", "/api/gateway/firmware/check", "", nil); code != 200 {
		t.Fatal(code)
	}
	waitFor(t, "Hinweis auf neue Firmware", func() bool { return a.Snapshot().Firmware.Newer })
	for version, newer := range map[string]bool{"0.11.9": true, "0.12.0": false, "0.12.1": false} {
		a.Version = version
		if f := a.Snapshot().Firmware; f.Program != "0.12.0" || f.ProgramNewer != newer {
			t.Error(version, f)
		}
	}
	install := func() GatewayJob {
		if code := call(t, h, "POST", "/api/gateway/firmware/install", "", nil); code != 200 {
			t.Fatal(code)
		}
		return jobDone(t, a)
	}
	sums = strings.Repeat("0", 64) + "  esp32-firmware-0.3.10.bin\n"
	if j := install(); !j.Failed || !strings.Contains(j.Text, "Prüfsumme") {
		t.Error(j)
	}
	sums = fmt.Sprintf("%x  esp32-firmware-0.3.10.bin\n", sha256.Sum256(file))
	g.BreakFirmware()
	if j := install(); !j.Failed || !strings.Contains(j.Text, "benutzt wieder 0.3.9") {
		t.Error(j)
	}
	if j := install(); j.Failed {
		t.Error(j)
	}
	waitFor(t, "kein Hinweis mehr", func() bool { return a.Snapshot().Gateway["fw"] == "0.3.10" && !a.Snapshot().Firmware.Newer })
}

// Nach dem ersten Aufspielen ist RS485 aus, bis jemand die Pins eintraegt.
func TestPinsNotSet(t *testing.T) {
	g, a, h := startLinked(t)
	g.ClearPins()
	if err := a.Pair(context.Background(), "127.0.0.1", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Hinweis auf fehlende Pins", func() bool { return a.Snapshot().Gateway["rs485"] == "0" })
	if _, err := a.FindBMS(context.Background(), ""); !errors.Is(err, errNoPins) {
		t.Fatal(err)
	}
	var s map[string]string
	if call(t, h, "POST", "/api/gateway/settings", "", &s); s["rx"] != "" || s["baud"] != "9600" {
		t.Fatal(s)
	}
	if code := call(t, h, "PUT", "/api/gateway/settings", `{"host":"akku","rx":35,"tx":33,"baud":9600}`, nil); code != 200 {
		t.Fatal(code)
	}
	waitFor(t, "RS485 eingeschaltet", func() bool { return a.Snapshot().Gateway["rs485"] == "1" })
	if f, err := a.FindBMS(context.Background(), ""); err != nil || len(f.Packs) == 0 {
		t.Fatal(f, err)
	}
}
