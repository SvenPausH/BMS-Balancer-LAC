package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"bmsbalancer/internal/gateway"
)

// GatewayJob ist ein laengerer Vorgang am ESP32. Er laeuft weiter, auch wenn
// der Browser zugeht.
type GatewayJob struct {
	Running bool   `json:"running"`
	Text    string `json:"text"`
	Failed  bool   `json:"failed"`
}

func (a *App) manager(cfg Config) gateway.Manager {
	a.mu.Lock()
	defer a.mu.Unlock()
	return gateway.Manager{Host: cfg.Gateway, Port: a.WebPort, Key: cfg.GatewayKey, Ports: [2]int{a.browserPort, a.ListenPort}}
}

func (a *App) config() Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

// linked liefert die Verwaltung des fest verbundenen ESP32.
func (a *App) linked() (gateway.Manager, error) {
	cfg := a.config()
	if !cfg.GatewayPaired {
		return gateway.Manager{}, errors.New("bitte zuerst mit dem ESP32 verbinden")
	}
	return a.manager(cfg), nil
}

// setGateway speichert, welcher ESP32 benutzt wird.
func (a *App) setGateway(host, key string, paired bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cfg
	next.Gateway, next.GatewayKey, next.GatewayPaired = host, key, paired
	if err := next.validate(); err != nil {
		return err
	}
	if err := saveConfig(a.path, next); err != nil {
		return fmt.Errorf("Speichern fehlgeschlagen: %w", err)
	}
	a.apply(next)
	return nil
}

// Pair verbindet das Programm fest mit einem ESP32.
func (a *App) Pair(ctx context.Context, host, password string) error {
	if !a.gwMu.TryLock() {
		return errBusy
	}
	defer a.gwMu.Unlock()
	next := a.config()
	next.Gateway = host
	if err := next.validate(); err != nil {
		return err
	}
	if next.Gateway == "" {
		return errors.New("bitte die IP-Adresse des ESP32 eintragen")
	}
	m := a.manager(next)
	info, err := m.Info(ctx)
	if err != nil {
		return err
	}
	if password == "" {
		if info.OwnPassword {
			return errors.New("die Webseite des ESP32 hat ein eigenes Passwort, bitte eintragen")
		}
		password = gateway.DefaultPassword
	}
	if m.Key, err = m.Agree(ctx, password); err != nil {
		return err
	}
	// Erst sichern, dann bestaetigen: Sonst waere der ESP32 gesperrt und der
	// Schluessel verloren, wenn das Speichern scheitert.
	next.GatewayKey, next.GatewayPaired = m.Key, true
	if err := saveConfig(a.path, next); err != nil {
		return fmt.Errorf("Speichern fehlgeschlagen: %w", err)
	}
	for try := 0; ; try++ {
		if _, err = m.Status(ctx); err == nil {
			break
		}
		if try == 5 || ctx.Err() != nil {
			return errors.Join(fmt.Errorf("der ESP32 hat die Verbindung nicht bestätigt: %w", err), saveConfig(a.path, a.config()))
		}
		sleep(ctx, 2*time.Second)
	}
	a.log.note(true, "ESP32 %s fest verbunden, Firmware %s", info.Name, info.Firmware)
	return a.setGateway(next.Gateway, m.Key, true)
}

// Unpair loest die Verbindung. Mit force vergisst nur das Programm den
// Schluessel, der ESP32 bleibt gesperrt.
func (a *App) Unpair(ctx context.Context, force bool) error {
	if !a.gwMu.TryLock() {
		return errBusy
	}
	defer a.gwMu.Unlock()
	m, err := a.linked()
	if err != nil {
		return err
	}
	if !force {
		if _, err := m.Command(ctx, "cmd", "unpair"); err != nil {
			// Vielleicht ging nur die Antwort verloren, oder er wurde am Geraet geloest.
			if info, err2 := m.Info(ctx); err2 != nil || info.State == "paired" {
				return err
			}
		}
	}
	a.log.note(true, "Feste Verbindung zum ESP32 gelöst")
	return a.setGateway(m.Host, "", false)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// startJob startet einen Vorgang im Hintergrund. Es laeuft immer nur einer.
func (a *App) startJob(text string, work func(ctx context.Context, progress func(string)) (string, error)) error {
	if !a.gwMu.TryLock() {
		return errBusy
	}
	set := func(j GatewayJob) {
		a.mu.Lock()
		a.gwJob = j
		a.mu.Unlock()
	}
	set(GatewayJob{Running: true, Text: text})
	go func() {
		defer a.gwMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		done, err := work(ctx, func(s string) { set(GatewayJob{Running: true, Text: s}) })
		if err != nil {
			set(GatewayJob{Text: err.Error(), Failed: true})
			a.log.note(true, "ESP32: %v", err)
			return
		}
		set(GatewayJob{Text: done})
		a.log.note(true, "ESP32: %s", done)
	}()
	return nil
}

// SetWifi laesst den ESP32 ein anderes WLAN ausprobieren. Er behaelt es nur,
// wenn das Programm ihn darueber erreicht.
func (a *App) SetWifi(ssid, password string) error {
	if ssid == "" || len(ssid) > 32 {
		return errors.New("der WLAN-Name braucht 1 bis 32 Zeichen")
	}
	if n := len(password); n > 0 && (n < 8 || n > 63) {
		return errors.New("das WLAN-Passwort braucht 8 bis 63 Zeichen")
	}
	if strings.ContainsAny(ssid+password, "\n\r\x00") {
		return errors.New("Steuerzeichen sind nicht erlaubt")
	}
	m, err := a.linked()
	if err != nil {
		return err
	}
	return a.startJob("Der ESP32 probiert das neue WLAN aus. Das dauert bis zu vier Minuten.", func(ctx context.Context, _ func(string)) (string, error) {
		if _, err := m.Command(ctx, "cmd", "wifi", "ssid", ssid, "pass", password); err != nil {
			return "", err
		}
		ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
		defer cancel()
		for ; ctx.Err() == nil; sleep(ctx, a.jobPause) {
			m, err := a.linked() // die Adresse kann sich inzwischen geaendert haben
			if err != nil {
				return "", err
			}
			s, err := m.Status(ctx)
			if err != nil {
				continue
			}
			switch s["wifi"] {
			case "ok":
				return "Neues WLAN übernommen.", nil
			case "nowifi":
				return "", errors.New("das neue WLAN war nicht erreichbar oder das Passwort ist falsch. Der ESP32 benutzt wieder das bisherige")
			case "nocontact":
				return "", errors.New("im neuen WLAN konnten sich ESP32 und Programm nicht erreichen. Der ESP32 benutzt wieder das bisherige")
			case "nosave":
				return "", errors.New("der ESP32 konnte das neue WLAN nicht speichern und benutzt wieder das bisherige")
			}
		}
		return "", errors.New("der ESP32 hat sich nach dem WLAN-Wechsel nicht mehr gemeldet. Bitte im Router nach seiner IP-Adresse sehen und sie hier eintragen")
	})
}

// GatewaySettings sind die Einstellungen, die sonst auf der ESP32-Webseite stehen.
type GatewaySettings struct {
	Host string `json:"host"`
	RX   int    `json:"rx"`
	TX   int    `json:"tx"`
	Baud int    `json:"baud"`
}

func (a *App) SetGatewaySettings(ctx context.Context, s GatewaySettings) error {
	if !regexp.MustCompile(`^[A-Za-z0-9-]{1,31}$`).MatchString(s.Host) {
		return errors.New("Name im Netz: 1 bis 31 Buchstaben, Ziffern oder Bindestriche")
	}
	if !a.gwMu.TryLock() {
		return errBusy
	}
	defer a.gwMu.Unlock()
	m, err := a.linked()
	if err != nil {
		return err
	}
	_, err = m.Command(ctx, "cmd", "set", "host", s.Host, "rx", strconv.Itoa(s.RX), "tx", strconv.Itoa(s.TX), "baud", strconv.Itoa(s.Baud))
	return err
}

// hello verarbeitet die Meldung eines ESP32, der das Programm vermisst.
func (a *App) hello(message string) error {
	cfg := a.config()
	if !cfg.GatewayPaired {
		return gateway.ErrNotOurs
	}
	f, err := gateway.OpenHello(cfg.GatewayKey, message)
	if err != nil {
		return err
	}
	ip := net.ParseIP(f["ip"])
	if ip == nil {
		return errors.New("IP-Adresse fehlt")
	}
	a.mu.Lock()
	lost := a.gwErr != ""
	a.mu.Unlock()
	if !lost || ip.String() == cfg.Gateway || !a.adopting.CompareAndSwap(false, true) {
		return nil
	}
	go func() {
		defer a.adopting.Store(false)
		// Die Meldung koennte alt und wiederholt sein. Erst wenn sich der ESP32
		// dort mit dem Schluessel ausweist, gilt die Adresse.
		next := cfg
		next.Gateway = ip.String()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := a.manager(next).Status(ctx); err != nil {
			a.log.note(true, "ESP32 meldet die Adresse %s, ist dort aber nicht erreichbar: %v", ip, err)
			return
		}
		if now := a.config(); now.Gateway != cfg.Gateway || now.GatewayKey != cfg.GatewayKey {
			return // inzwischen von Hand geaendert
		}
		if err := a.setGateway(ip.String(), cfg.GatewayKey, true); err != nil {
			a.log.note(true, "Neue Adresse des ESP32: %v", err)
			return
		}
		a.log.note(true, "ESP32 hat eine neue Adresse: %s", ip)
	}()
	return nil
}

// testHello laesst den ESP32 pruefen, ob er das Programm von sich aus erreicht.
func (a *App) testHello() {
	m, err := a.linked()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := m.Command(ctx, "cmd", "hello"); err != nil {
		a.log.note(false, "ESP32, Selbstmeldung prüfen: %v", err)
	}
}

// ------------------------------------------------------------------- Firmware

const (
	releaseURL  = "https://api.github.com/repos/SvenPausH/BMS-Balancer-LAC/releases/latest"
	firmwareMax = 0x1E0000 // Platz fuer eine Firmware im ESP32
)

var (
	firmwareFile   = regexp.MustCompile(`^esp32-firmware-(\d+\.\d+\.\d+)\.bin$`)
	programTag     = regexp.MustCompile(`^v(\d+\.\d+\.\d+)$`)
	firmwareMarker = regexp.MustCompile(`BMS-GATEWAY-FIRMWARE=(\d+\.\d+\.\d+)\x00`)
)

// FirmwareState sagt, ob es auf GitHub eine neuere Firmware oder ein neueres
// Go-Programm gibt.
type FirmwareState struct {
	Latest  string     `json:"latest"`
	URL     string     `json:"url"`
	Newer   bool       `json:"newer"` // neuer als die im ESP32
	Checked *time.Time `json:"checked"`
	Error   string     `json:"error"`

	Program      string `json:"program"` // Go-Programm im neuesten Release
	ProgramNewer bool   `json:"program_newer"`

	sums string
}

func versionNumbers(v string) (out [3]int, ok bool) {
	n, err := fmt.Sscanf(v, "%d.%d.%d", &out[0], &out[1], &out[2])
	return out, n == 3 && err == nil
}

func newerVersion(a, than string) bool {
	x, ok1 := versionNumbers(a)
	y, ok2 := versionNumbers(than)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "bms-balancer")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return nil, fmt.Errorf("GitHub nicht erreichbar: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub antwortet mit %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("die Datei von GitHub ist unerwartet groß")
	}
	return b, err
}

// CheckFirmware sieht nach, welches Go-Programm und welche Firmware das neueste
// Release enthaelt.
func (a *App) CheckFirmware(ctx context.Context) error {
	now := time.Now()
	s := FirmwareState{Checked: &now}
	b, err := fetch(ctx, a.releaseURL, 4<<20)
	var release struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err == nil {
		err = json.Unmarshal(b, &release)
	}
	if m := programTag.FindStringSubmatch(release.Tag); m != nil {
		s.Program = m[1]
	}
	for _, f := range release.Assets {
		if m := firmwareFile.FindStringSubmatch(f.Name); m != nil {
			s.Latest, s.URL = m[1], f.URL
		} else if f.Name == "SHA256SUMS" {
			s.sums = f.URL
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil { // das zuletzt Gefundene bleibt gueltig
		a.firmware.Error, a.firmware.Checked = err.Error(), &now
		return err
	}
	a.firmware = s
	return nil
}

// runFirmwareCheck sucht einmal am Tag, solange das eingeschaltet ist.
func (a *App) runFirmwareCheck(ctx context.Context) {
	for next := time.Now().Add(10 * time.Second); ctx.Err() == nil; sleep(ctx, 2*time.Second) {
		cfg := a.config()
		if a.Demo || cfg.SkipFirmwareCheck || time.Now().Before(next) {
			continue
		}
		next = time.Now().Add(24 * time.Hour)
		if err := a.CheckFirmware(ctx); err != nil && ctx.Err() == nil {
			a.log.local(false, "Suche nach neuen Versionen: %v", err)
			next = time.Now().Add(time.Hour)
		}
	}
}

// inspectFirmware weist alles ab, was keine Firmware fuer dieses Gateway ist.
func inspectFirmware(b []byte) (version string, err error) {
	m := firmwareMarker.FindSubmatch(b)
	switch {
	case m != nil && b[0] == 0xFF:
		return "", errors.New("das ist die Komplettdatei für das Aufspielen per Kabel. Hier bitte esp32-firmware-….bin nehmen")
	case m == nil || len(b) < 1000 || b[0] != 0xE9 || b[12] != 0 || b[13] != 0:
		return "", errors.New("das ist keine Firmware für dieses Gateway (ab Version 0.2.0)")
	case len(b) > firmwareMax:
		return "", errors.New("die Firmware ist zu groß für den ESP32")
	}
	return string(m[1]), nil
}

// download holt die neueste Firmware und prueft sie.
func (a *App) download(ctx context.Context) ([]byte, error) {
	a.mu.Lock()
	f := a.firmware
	a.mu.Unlock()
	if f.URL == "" || f.sums == "" {
		return nil, errors.New("im neuesten Release liegt keine Firmware")
	}
	sums, err := fetch(ctx, f.sums, 1<<16)
	if err != nil {
		return nil, err
	}
	b, err := fetch(ctx, f.URL, firmwareMax)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	want := hex.EncodeToString(sum[:]) + "  esp32-firmware-" + f.Latest + ".bin"
	for _, line := range strings.Split(string(sums), "\n") {
		if strings.TrimSpace(line) == want {
			return b, nil
		}
	}
	return nil, errors.New("die Prüfsumme der heruntergeladenen Firmware stimmt nicht")
}

// UpdateFirmware spielt file ein, ohne file die neueste von GitHub.
func (a *App) UpdateFirmware(file []byte) error {
	m, err := a.linked()
	if err != nil {
		return err
	}
	if file != nil {
		if _, err := inspectFirmware(file); err != nil {
			return err
		}
	}
	return a.startJob("Firmware wird vorbereitet …", func(ctx context.Context, progress func(string)) (string, error) {
		if file == nil {
			progress("Firmware wird von GitHub geladen …")
			if file, err = a.download(ctx); err != nil {
				return "", err
			}
		}
		version, err := inspectFirmware(file)
		if err != nil {
			return "", err
		}
		before, err := m.Info(ctx)
		if err != nil {
			return "", err
		}
		if err := a.transfer(ctx, m, file, version, progress); err != nil {
			return "", err
		}
		progress("Übertragen. Der ESP32 startet mit Firmware " + version + " …")
		// Meldet sich die neue Firmware nicht, kehrt der ESP32 nach fuenf
		// Minuten von selbst zur alten zurueck.
		ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
		defer cancel()
		for ; ctx.Err() == nil; sleep(ctx, a.jobPause) {
			m, err := a.linked()
			if err != nil {
				return "", err
			}
			info, err := m.Info(ctx)
			if err != nil || info.SameStart(before) {
				continue
			}
			s, err := m.Status(ctx)
			if err != nil {
				continue
			}
			if s["fw"] != version {
				return "", fmt.Errorf("Firmware %s ist nicht richtig angelaufen. Der ESP32 benutzt wieder %s", version, s["fw"])
			}
			if s["trial"] != "1" {
				return "Firmware " + version + " läuft.", nil
			}
			progress("Firmware " + version + " läuft auf Probe. Nach einer Minute gilt sie als gut. Bitte so lange den Strom nicht abschalten.")
		}
		return "", errors.New("der ESP32 hat sich nach dem Update nicht mehr gemeldet")
	})
}

// transfer uebertraegt die Firmware. BMS und Balancer haben so lange Pause.
func (a *App) transfer(ctx context.Context, m gateway.Manager, file []byte, version string, progress func(string)) error {
	a.mu.Lock()
	if a.busy != "" {
		a.mu.Unlock()
		return errBusy
	}
	a.busy = "Firmware-Update"
	a.mu.Unlock()
	defer a.setBusy("")
	a.busMu.Lock()
	defer a.busMu.Unlock()
	progress("Firmware " + version + " wird übertragen. Bitte den Strom nicht abschalten …")
	return m.Upload(ctx, file)
}

// ---------------------------------------------------------------- Schnittstelle

// portOf liest den Port, unter dem der Browser die Oberflaeche geoeffnet hat.
// Im Docker-Container kennt das Programm ihn sonst nicht.
func portOf(r *http.Request) int {
	_, port, err := net.SplitHostPort(r.Host)
	if n, err2 := strconv.Atoi(port); err == nil && err2 == nil && n > 0 && n < 65536 {
		return n
	}
	return 80
}

func (a *App) gatewayRoutes(mux *http.ServeMux) {
	read := func(w http.ResponseWriter, r *http.Request, v any) bool {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<13)).Decode(v); err != nil {
			reply(w, nil, err)
			return false
		}
		a.mu.Lock()
		a.browserPort = portOf(r)
		a.mu.Unlock()
		return true
	}
	mux.HandleFunc("POST /api/gateway/probe", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Gateway string }
		if !read(w, r, &body) {
			return
		}
		cfg := Config{Gateway: body.Gateway}
		cfg.defaults()
		err := cfg.validate()
		if err == nil && cfg.Gateway == "" {
			err = errors.New("bitte die IP-Adresse des ESP32 eintragen")
		}
		if err != nil {
			reply(w, nil, err)
			return
		}
		info, err := a.manager(cfg).Info(r.Context())
		if errors.Is(err, gateway.ErrOldFirmware) {
			reply(w, map[string]bool{"old": true}, nil)
			return
		}
		reply(w, info, err)
	})
	mux.HandleFunc("POST /api/gateway/pair", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Gateway, Password string }
		if read(w, r, &body) {
			// Nicht mittendrin abbrechen, wenn der Browser zugeht.
			reply(w, "ok", a.Pair(context.WithoutCancel(r.Context()), body.Gateway, body.Password))
		}
	})
	mux.HandleFunc("POST /api/gateway/unpair", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Force bool }
		if read(w, r, &body) {
			reply(w, "ok", a.Unpair(context.WithoutCancel(r.Context()), body.Force))
		}
	})
	mux.HandleFunc("POST /api/gateway/settings", func(w http.ResponseWriter, r *http.Request) {
		m, err := a.linked()
		var s map[string]string
		if err == nil {
			s, err = m.Status(r.Context())
		}
		reply(w, s, err)
	})
	mux.HandleFunc("PUT /api/gateway/settings", func(w http.ResponseWriter, r *http.Request) {
		var body GatewaySettings
		if read(w, r, &body) {
			reply(w, "ok", a.SetGatewaySettings(r.Context(), body))
		}
	})
	mux.HandleFunc("PUT /api/gateway/wifi", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ SSID, Password string }
		if read(w, r, &body) {
			reply(w, "ok", a.SetWifi(body.SSID, body.Password))
		}
	})
	mux.HandleFunc("POST /api/gateway/firmware/check", func(w http.ResponseWriter, r *http.Request) {
		reply(w, "ok", a.CheckFirmware(r.Context()))
	})
	mux.HandleFunc("POST /api/gateway/firmware/install", func(w http.ResponseWriter, r *http.Request) {
		reply(w, "ok", a.UpdateFirmware(nil))
	})
	file := func(w http.ResponseWriter, r *http.Request) ([]byte, error) {
		var b bytes.Buffer
		if _, err := b.ReadFrom(http.MaxBytesReader(w, r.Body, 8<<20)); err != nil || b.Len() == 0 {
			return nil, errors.New("die Datei ließ sich nicht lesen")
		}
		return b.Bytes(), nil
	}
	// Prueft nur und nennt die Version, damit die Oberflaeche nachfragen kann.
	mux.HandleFunc("POST /api/gateway/firmware/inspect", func(w http.ResponseWriter, r *http.Request) {
		var version string
		b, err := file(w, r)
		if err == nil {
			version, err = inspectFirmware(b)
		}
		reply(w, map[string]string{"version": version}, err)
	})
	mux.HandleFunc("POST /api/gateway/firmware/upload", func(w http.ResponseWriter, r *http.Request) {
		b, err := file(w, r)
		if err == nil {
			err = a.UpdateFirmware(b)
		}
		reply(w, "ok", err)
	})
	// Kommt vom ESP32 selbst, der sich mit dem Schluessel ausweist.
	mux.HandleFunc("POST /api/gateway/hello", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<12))
		if err == nil {
			err = a.hello(string(b))
		}
		if err != nil {
			http.Error(w, "abgelehnt", http.StatusForbidden)
			return
		}
		io.WriteString(w, "HELLO-OK")
	})
}
