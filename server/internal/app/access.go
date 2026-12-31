package app

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// AccessConfig enthaelt die Pruefwerte der Passwoerter, nie die Passwoerter
// selbst. Leer bedeutet: ohne Passwort.
type AccessConfig struct {
	View   string `json:"view"`
	Config string `json:"config"`
}

// Rechte, aufsteigend.
const (
	levelNone = iota
	levelView
	levelConfig
)

const (
	sessionCookie = "bms_session"
	pbkdfRounds   = 600000
	minPassword   = 8
	maxFailures   = 5
	lockTime      = time.Minute
)

var sessionTime = map[int]time.Duration{levelView: 30 * 24 * time.Hour, levelConfig: 12 * time.Hour}

type session struct {
	level   int
	expires time.Time
}

type failure struct {
	count int
	until time.Time
}

// access verwaltet Anmeldungen. Sie gelten bis zum Neustart des Programms.
type access struct {
	mu       sync.Mutex
	cfg      AccessConfig
	sessions map[[32]byte]session
	failures map[string]failure
	hashing  sync.Mutex // das Pruefen ist absichtlich teuer, deshalb nacheinander
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, pbkdfRounds, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%x$%x", pbkdfRounds, salt, key), nil
}

func checkPassword(hash, password string) bool {
	part := strings.Split(hash, "$")
	if len(part) != 4 || part[0] != "pbkdf2-sha256" {
		return false
	}
	rounds, err := strconv.Atoi(part[1])
	salt, err2 := hex.DecodeString(part[2])
	want, err3 := hex.DecodeString(part[3])
	if err != nil || err2 != nil || err3 != nil || rounds < 1 || len(want) != 32 {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, rounds, 32)
	return err == nil && subtle.ConstantTimeCompare(key, want) == 1
}

// effective rechnet ein, welche Passwoerter eingeschaltet sind.
func (c AccessConfig) effective(level int) int {
	if c.View == "" {
		level = max(level, levelView)
	}
	if c.Config == "" && level >= levelView {
		level = levelConfig
	}
	return level
}

func (x *access) level(r *http.Request) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	level := levelNone
	if c, err := r.Cookie(sessionCookie); err == nil {
		if s, ok := x.sessions[sha256.Sum256([]byte(c.Value))]; ok && time.Now().Before(s.expires) {
			level = s.level
		}
	}
	return x.cfg.effective(level)
}

func (x *access) open(w http.ResponseWriter, level int) {
	b := make([]byte, 32)
	rand.Read(b)
	token := hex.EncodeToString(b)
	x.mu.Lock()
	defer x.mu.Unlock()
	now := time.Now()
	for k, s := range x.sessions {
		if now.After(s.expires) {
			delete(x.sessions, k)
		}
	}
	x.sessions[sha256.Sum256([]byte(token))] = session{level, now.Add(sessionTime[level])}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTime[level].Seconds())})
}

func (x *access) close(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		x.mu.Lock()
		delete(x.sessions, sha256.Sum256([]byte(c.Value)))
		x.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

var errWrongPassword = errors.New("Passwort falsch")

// verify liefert das Recht, das zum Passwort gehoert.
func (x *access) verify(from, password string) (int, error) {
	// Erst warten, dann zaehlen: gleichzeitige Versuche umgehen die Sperre sonst.
	x.hashing.Lock()
	defer x.hashing.Unlock()
	x.mu.Lock()
	cfg, f := x.cfg, x.failures[from]
	x.mu.Unlock()
	if wait := time.Until(f.until); wait > 0 {
		return 0, fmt.Errorf("zu viele falsche Versuche, bitte %d Sekunden warten", int(wait.Seconds())+1)
	}
	level := levelNone
	if len(password) <= 1000 {
		if cfg.Config != "" && checkPassword(cfg.Config, password) {
			level = levelConfig
		} else if cfg.View != "" && checkPassword(cfg.View, password) {
			level = levelView
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if level != levelNone {
		delete(x.failures, from)
		return level, nil
	}
	if len(x.failures) > 1000 {
		clear(x.failures)
	}
	if f.count++; f.count >= maxFailures {
		f = failure{0, time.Now().Add(lockTime)}
	}
	x.failures[from] = f
	return 0, errWrongPassword
}

// AccessChange ist eine Aenderung aus der Oberflaeche.
type AccessChange struct {
	View   PasswordChange `json:"view"`
	Config PasswordChange `json:"config"`
}

// PasswordChange schaltet ein Passwort ein oder aus. Ein leeres Passwort
// laesst das bisherige gelten.
type PasswordChange struct {
	On       bool   `json:"on"`
	Password string `json:"password"`
}

func (p PasswordChange) apply(old string) (string, error) {
	switch {
	case !p.On:
		return "", nil
	case p.Password == "" && old != "":
		return old, nil
	case utf8.RuneCountInString(p.Password) < minPassword || len(p.Password) > 1000:
		return "", fmt.Errorf("Passwort braucht mindestens %d Zeichen", minPassword)
	}
	return hashPassword(p.Password)
}

// SetAccess speichert die Passwoerter und beendet alle Anmeldungen.
func (a *App) SetAccess(change AccessChange) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cfg
	var err error
	if next.Access.View, err = change.View.apply(a.cfg.Access.View); err != nil {
		return fmt.Errorf("Ansehen: %w", err)
	}
	if next.Access.Config, err = change.Config.apply(a.cfg.Access.Config); err != nil {
		return fmt.Errorf("Konfigurieren: %w", err)
	}
	if err := saveConfig(a.path, next); err != nil {
		return fmt.Errorf("Speichern fehlgeschlagen: %w", err)
	}
	a.cfg = next
	a.access.mu.Lock()
	defer a.access.mu.Unlock()
	a.access.cfg = next.Access
	clear(a.access.sessions)
	return nil
}

// ResetAccess loescht vergessene Passwoerter aus der Konfigurationsdatei.
func ResetAccess(path string) error {
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	cfg.Access = AccessConfig{}
	return saveConfig(path, cfg)
}

type accessState struct {
	View   bool `json:"view"`   // Passwort zum Ansehen eingeschaltet
	Config bool `json:"config"` // Passwort zum Konfigurieren eingeschaltet
	Level  int  `json:"level"`  // Recht dieses Browsers: 0 nichts, 1 ansehen, 2 konfigurieren
}

func (a *App) accessState(r *http.Request) accessState {
	level := a.access.level(r)
	a.access.mu.Lock()
	defer a.access.mu.Unlock()
	return accessState{a.access.cfg.View != "", a.access.cfg.Config != "", level}
}

func (a *App) accessRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/access", func(w http.ResponseWriter, r *http.Request) {
		reply(w, a.accessState(r), nil)
	})
	mux.HandleFunc("PUT /api/access", func(w http.ResponseWriter, r *http.Request) {
		var change AccessChange
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<13)).Decode(&change); err != nil {
			reply(w, nil, err)
			return
		}
		err := a.SetAccess(change)
		if err == nil {
			a.access.open(w, levelConfig) // wer das durfte, bleibt angemeldet
		}
		reply(w, "ok", err)
	})
	mux.HandleFunc("POST /api/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Password string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<13)).Decode(&body); err != nil {
			reply(w, nil, err)
			return
		}
		from, _, _ := net.SplitHostPort(r.RemoteAddr)
		level, err := a.access.verify(from, body.Password)
		if err != nil {
			a.log.local(true, "Anmeldung von %s abgelehnt: %v", from, err)
		} else {
			a.access.open(w, level)
		}
		reply(w, "ok", err)
	})
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		a.access.close(w, r)
		reply(w, "ok", nil)
	})
}

// needs liefert das noetige Recht fuer einen Aufruf.
func needs(r *http.Request) int {
	path := r.URL.Path
	switch {
	case !strings.HasPrefix(path, "/api/"), path == "/api/login", path == "/api/logout",
		path == "/api/gateway/hello", // prueft den Schluessel selbst

		path == "/api/access" && r.Method == http.MethodGet:
		return levelNone
	case r.Method == http.MethodGet, r.Method == http.MethodHead, strings.HasPrefix(path, "/api/settings/"), strings.HasPrefix(path, "/api/history/"):
		return levelView // BMS-Einstellungen und Verlauf werden nur gelesen
	}
	return levelConfig
}
