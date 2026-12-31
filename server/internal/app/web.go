package app

import (
	"bytes"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed web
var webFiles embed.FS

// Handler liefert Oberflaeche und Schnittstelle.
func (a *App) Handler() http.Handler {
	files, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		s := a.Snapshot()
		who := a.accessState(r)
		if who.Level < levelConfig {
			s.Config = s.Config.forViewer()
		}
		reply(w, struct {
			State
			Access accessState `json:"access"`
		}{s, who}, nil)
	})
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		stats, lines := a.log.snapshot()
		reply(w, map[string]any{"stats": stats, "lines": lines, "debug": a.debug.state()}, nil)
	})
	mux.HandleFunc("GET /api/log", func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		if err := a.log.export(&b, a.Version); err != nil {
			reply(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="bms-protokoll-`+time.Now().Format("2006-01-02-1504")+`.txt"`)
		io.WriteString(w, a.scrub(b.String()))
	})
	mux.HandleFunc("PUT /api/config", func(w http.ResponseWriter, r *http.Request) {
		var cfg Config
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&cfg); err != nil {
			reply(w, nil, err)
			return
		}
		reply(w, "ok", a.SetConfig(cfg))
	})
	mux.HandleFunc("POST /api/pause", func(w http.ResponseWriter, r *http.Request) {
		a.SetPaused(true)
		reply(w, "ok", nil)
	})
	mux.HandleFunc("POST /api/resume", func(w http.ResponseWriter, r *http.Request) {
		a.SetPaused(false)
		reply(w, "ok", nil)
	})
	mux.HandleFunc("POST /api/find-bms", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.FindBMS(r.Context(), r.URL.Query().Get("driver"))
		reply(w, v, err)
	})
	mux.HandleFunc("POST /api/find-neey", func(w http.ResponseWriter, r *http.Request) {
		v, err := a.FindNeey(r.Context())
		reply(w, v, err)
	})
	mux.HandleFunc("POST /api/settings/{address}", func(w http.ResponseWriter, r *http.Request) {
		address, err := strconv.Atoi(r.PathValue("address"))
		if err != nil || address < 0 || address > 255 {
			http.Error(w, "Adresse ungültig", http.StatusBadRequest)
			return
		}
		v, err := a.ReadSettings(r.Context(), address)
		a.describeBMS(address, v)
		reply(w, v, err)
	})
	a.historyRoutes(mux)
	a.neeyRoutes(mux)
	a.neeyLinkRoutes(mux)
	a.bmsRoutes(mux)
	a.sniffRoutes(mux)
	a.debugRoutes(mux)
	a.accessRoutes(mux)
	a.gatewayRoutes(mux)
	return a.guard(mux)
}

// guard verhindert, dass fremde Webseiten im Browser Aktionen ausloesen:
// Aendernde Aufrufe brauchen einen Kopf, den nur die eigene Seite setzen kann.
// Danach prueft er das noetige Recht.
func (a *App) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-BMS") != "1" {
			http.Error(w, "Kopfzeile X-BMS fehlt", http.StatusForbidden)
			return
		}
		if need := needs(r); need > levelNone && a.access.level(r) < need {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "Bitte anmelden"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}
