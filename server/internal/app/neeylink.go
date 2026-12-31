package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Der ESP32 haelt die Balancer ab Firmware 0.3.0 dauerhaft verbunden. So kommt
// niemand mit der Handy-App heran, ausser Bluetooth ist freigegeben.

const freeMaxMinutes = 30

type linkLoss struct{ count, code int }

// lossReason uebersetzt den Code des Bluetooth-Stacks (NimBLE, 0x200 + HCI-Code).
func lossReason(code int) string {
	switch code {
	case 0x208:
		return "Funkkontakt verloren"
	case 0x213:
		return "vom Balancer beendet"
	case 0x222:
		return "Balancer antwortet am Funk nicht mehr"
	case 0x23e:
		return "Verbindung kam nicht zustande"
	}
	return fmt.Sprintf("Code %d", code)
}

// freeLeft sagt, wie lange Bluetooth noch freigegeben ist. Der Aufrufer haelt a.mu.
func (a *App) freeLeft() time.Duration {
	return max(0, time.Until(a.neeyFree))
}

// NeeyFree meldet, ob Bluetooth gerade der Handy-App gehoert.
func (a *App) NeeyFree() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.freeLeft() > 0
}

// noteLinks uebernimmt den Stand der Dauerverbindungen. Der Aufrufer haelt a.mu.
func (a *App) noteLinks(info map[string]string, held []string) {
	if s, err := strconv.Atoi(info["free"]); err == nil {
		// Der ESP32 weiss es am besten, zum Beispiel nach einem Neustart.
		a.neeyFree = time.Time{}
		if s > 0 {
			a.neeyFree = time.Now().Add(time.Duration(s) * time.Second)
		}
	}
	links := map[string]string{}
	for i, mac := range held {
		if i < len(info["links"]) {
			links[mac] = map[byte]string{'0': "off", '1': "on"}[info["links"][i]]
		}
	}
	// Ab Firmware 0.3.2 zaehlt der ESP32 die Abrisse je Balancer und nennt den Grund.
	counts := info["lost"] != ""
	lost := map[string]linkLoss{}
	for i, part := range strings.Split(info["lost"], ",") {
		if n, code, ok := strings.Cut(part, ":"); ok && i < len(held) {
			var l linkLoss
			l.count, _ = strconv.Atoi(n)
			l.code, _ = strconv.Atoi(code)
			lost[held[i]] = l
			if before, known := a.linkLost[held[i]]; known && l.count > before.count {
				a.log.note(true, "Neey %s: Dauerverbindung abgerissen (%s), wird neu aufgebaut", held[i], lossReason(l.code))
			}
		}
	}
	a.linkLost = lost
	for mac, b := range a.balancers {
		if b.Link == links[mac] {
			continue
		}
		next := *b
		next.Link = links[mac]
		a.balancers[mac] = &next
		if a.freeLeft() > 0 {
			continue
		}
		switch {
		case next.Link == "on":
			a.log.note(true, "Neey %s: dauerhaft verbunden", mac)
		case b.Link == "on" && next.Link == "off" && !counts:
			a.log.note(true, "Neey %s: Dauerverbindung abgerissen, wird neu aufgebaut", mac)
		}
	}
}

// FreeNeey gibt Bluetooth fuer einige Minuten frei, 0 beendet das vorzeitig.
func (a *App) FreeNeey(ctx context.Context, minutes int) error {
	if minutes < 0 || minutes > freeMaxMinutes {
		return errors.New("Bluetooth lässt sich für höchstens 30 Minuten freigeben")
	}
	a.mu.Lock()
	ble, gen, canHold := a.ble, a.generation, a.gwInfo["maxlinks"] != ""
	reachable := a.cfg.Gateway != "" && a.gwErr == "" && a.gwInfo != nil
	a.mu.Unlock()
	if !reachable {
		return errors.New("der ESP32 ist gerade nicht erreichbar")
	}
	d := time.Duration(minutes) * time.Minute
	if canHold {
		if err := ble.Free(ctx, d); err != nil {
			return err
		}
	} else {
		// Aeltere Firmware trennt selbst nach jeder Abfrage. Es genuegt, keine
		// neue zu beginnen und die laufende abzuwarten.
		a.mu.Lock()
		a.neeyFree = time.Now().Add(d)
		a.mu.Unlock()
		if _, err := ble.Info(ctx); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.neeyFree = time.Now().Add(d)
	for mac, b := range a.balancers {
		// Die App kann Einstellungen aendern, deshalb danach alles neu lesen.
		next := *b
		next.settingsAt, next.Error = time.Time{}, ""
		a.balancers[mac] = &next
	}
	a.mu.Unlock()
	if minutes > 0 {
		a.log.note(true, "Bluetooth für %d Minuten freigegeben", minutes)
	} else {
		a.log.note(true, "Bluetooth-Freigabe beendet")
	}
	a.checkGateway(ctx, ble, gen)
	return nil
}

func (a *App) neeyLinkRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/neey-free", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Minutes int }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
			reply(w, nil, err)
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
		defer cancel()
		reply(w, "ok", a.FreeNeey(ctx, body.Minutes))
	})
}
