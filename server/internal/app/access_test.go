package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestAccess(t *testing.T) {
	path := t.TempDir() + "/config.json"
	a, err := New(path, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetConfig(Config{MQTT: MQTTConfig{Host: "broker", User: "nutzer"}}); err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	do := func(cookie *http.Cookie, method, target, body string) (int, string, *http.Cookie) {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("X-BMS", "1")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		b, _ := io.ReadAll(w.Result().Body)
		var c *http.Cookie
		if cs := w.Result().Cookies(); len(cs) > 0 {
			c = cs[0]
		}
		return w.Code, string(b), c
	}
	want := func(what string, cookie *http.Cookie, view, configure int) {
		t.Helper()
		if code, _, _ := do(cookie, "GET", "/api/state", ""); code != view {
			t.Errorf("%s: Ansehen %d statt %d", what, code, view)
		}
		if code, _, _ := do(cookie, "GET", "/api/log", ""); code != view {
			t.Errorf("%s: Protokoll %d statt %d", what, code, view)
		}
		for _, c := range [][2]string{{"POST", "/api/resume"}} {
			if code, _, _ := do(cookie, c[0], c[1], ""); code != configure {
				t.Errorf("%s: %s %d statt %d", what, c[1], code, configure)
			}
		}
		if configure != 200 {
			for _, c := range [][2]string{{"PUT", "/api/config"}, {"PUT", "/api/access"}, {"POST", "/api/pause"}, {"POST", "/api/debug/start?minutes=5"}, {"POST", "/api/find-bms"}, {"POST", "/api/find-neey"}} {
				if code, _, _ := do(cookie, c[0], c[1], "{}"); code != 401 {
					t.Errorf("%s: %s ohne Recht möglich: %d", what, c[1], code)
				}
			}
		}
	}
	want("ohne Schutz", nil, 200, 200)

	if code, _, _ := do(nil, "PUT", "/api/access", `{"config":{"on":true,"password":"kurz"}}`); code != 400 {
		t.Error("kurzes Passwort angenommen")
	}
	code, _, admin := do(nil, "PUT", "/api/access", `{"config":{"on":true,"password":"konfigurieren"}}`)
	if code != 200 || admin == nil || !admin.HttpOnly || admin.SameSite != http.SameSiteStrictMode {
		t.Fatal(code, admin)
	}
	want("nur Konfigurieren geschützt", nil, 200, 401)
	want("angemeldet", admin, 200, 200)
	if _, body, _ := do(nil, "GET", "/api/state", ""); strings.Contains(body, "nutzer") || strings.Contains(body, "pbkdf2") {
		t.Error("Zuschauer sieht Zugangsdaten")
	}
	if _, body, _ := do(admin, "GET", "/api/state", ""); !strings.Contains(body, "nutzer") || strings.Contains(body, "pbkdf2") {
		t.Error("Konfiguration falsch oder Prüfwert sichtbar")
	}

	old := admin
	if code, _, admin = do(admin, "PUT", "/api/access", `{"view":{"on":true,"password":"anschauen"},"config":{"on":true}}`); code != 200 {
		t.Fatal(code)
	}
	want("beides geschützt", nil, 401, 401)
	want("alte Anmeldung", old, 401, 401)
	_, _, viewer := do(nil, "POST", "/api/login", `{"password":"anschauen"}`)
	want("Zuschauer", viewer, 200, 401)
	_, _, again := do(nil, "POST", "/api/login", `{"password":"konfigurieren"}`)
	want("Konfigurieren", again, 200, 200)
	do(viewer, "POST", "/api/logout", "")
	want("abgemeldet", viewer, 401, 401)

	// Speichern der uebrigen Einstellungen darf den Schutz nicht entfernen.
	b, _ := json.Marshal(a.Snapshot().Config)
	if code, body, _ := do(admin, "PUT", "/api/config", string(b)); code != 200 {
		t.Fatal(body)
	}
	want("nach dem Speichern", nil, 401, 401)
	saved, _ := os.ReadFile(path)
	if strings.Contains(string(saved), "anschauen") || !strings.Contains(string(saved), "pbkdf2") {
		t.Error("Passwort steht im Klartext in der Datei")
	}
	b2, err := New(path, 1, 2)
	if err != nil || b2.access.cfg != a.access.cfg {
		t.Error("Schutz übersteht den Neustart nicht", err)
	}

	for i := 0; i < maxFailures; i++ {
		if code, _, c := do(nil, "POST", "/api/login", `{"password":"falsch!!"}`); code != 400 || c != nil {
			t.Fatal(code, c)
		}
	}
	if code, body, _ := do(nil, "POST", "/api/login", `{"password":"anschauen"}`); code != 400 || !strings.Contains(body, "warten") {
		t.Error("keine Sperre nach falschen Versuchen", body)
	}

	if err := ResetAccess(path); err != nil {
		t.Fatal(err)
	}
	if c, err := New(path, 1, 2); err != nil || c.access.cfg != (AccessConfig{}) || c.cfg.MQTT.User != "nutzer" {
		t.Error("Zurücksetzen fehlgeschlagen", err)
	}
}

func TestOnlyViewPassword(t *testing.T) {
	c := AccessConfig{View: "x"}
	if c.effective(levelNone) != levelNone || c.effective(levelView) != levelConfig {
		t.Error("nur Ansehen geschützt: falsche Rechte")
	}
}
