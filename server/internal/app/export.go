package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"bmsbalancer/internal/output"
)

// OutputState zeigt, ob ein Ziel die Daten annimmt.
type OutputState struct {
	OK       *time.Time `json:"ok"` // letzte erfolgreiche Uebertragung
	Error    string     `json:"error"`
	Buffered int        `json:"buffered"` // Messpunkte, die auf die Datenbank warten
}

const (
	influxBuffer = 20 << 20 // Bytes; aelteste Werte fallen zuerst weg
	influxBatch  = 500 << 10
)

// fresh merkt sich, welche Staende schon verschickt sind.
type fresh map[string]time.Time

func (f fresh) isNew(key string, at time.Time) bool {
	if f[key].Equal(at) {
		return false
	}
	f[key] = at
	return true
}

func (c Config) packName(address int) string {
	for _, n := range c.PackNames {
		if n.Address == address && strings.TrimSpace(n.Name) != "" {
			return n.Name
		}
	}
	return "Akku " + strconv.Itoa(address)
}

func (c Config) balancer(mac string) (name, pack string) {
	for _, b := range c.Balancers {
		if b.MAC != mac {
			continue
		}
		if name = strings.TrimSpace(b.Name); name == "" {
			name = "Neey " + mac
		}
		if b.Pack != nil {
			pack = strconv.Itoa(*b.Pack)
		}
	}
	return name, pack
}

// extremes liefert kleinste und groesste Zellspannung samt Nummer. Nicht
// belegte Eingaenge (0 V) zaehlen nicht.
func extremes(cells []float64) (minNo, maxNo int, low, high float64) {
	for i, v := range cells {
		if v <= 0 {
			continue
		}
		if minNo == 0 || v < low {
			minNo, low = i+1, v
		}
		if maxNo == 0 || v > high {
			maxNo, high = i+1, v
		}
	}
	return
}

func addExtremes(p *output.Point, cells []float64) {
	minNo, maxNo, low, high := extremes(cells)
	if minNo == 0 {
		return
	}
	p.Float("cell_min", low).Float("cell_max", high).Float("cell_diff", round3(high-low)).
		Int("cell_min_no", minNo).Int("cell_max_no", maxNo)
}

func round3(v float64) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 3, 64), 64)
	return r
}

// influxLines baut die Messpunkte aller neuen Staende.
func influxLines(s State, sent fresh) []string {
	var out []string
	for _, p := range s.Packs {
		if !sent.isNew("bms"+strconv.Itoa(p.Address), p.Updated) {
			continue
		}
		point := func(measurement string) *output.Point {
			return output.NewPoint(measurement).Tag("pack", strconv.Itoa(p.Address)).Tag("name", s.Config.packName(p.Address))
		}
		m := point("bms_pack").Float("voltage", p.Voltage).Float("current", p.Current).Float("power", round3(p.Voltage*p.Current)).
			Float("soc", p.SOC).Int("cycles", p.Cycles).
			Int("balancing_cells", len(p.Balancing)).
			Int("warnings", len(p.Warnings)).Int("protections", len(p.Protections)).
			Text("warnings_text", strings.Join(p.Warnings, ", ")).Text("protections_text", strings.Join(p.Protections, ", "))
		addExtremes(m, p.Cells)
		// Nicht jedes BMS nennt seine Kapazitaet.
		if p.Full > 0 || p.Remaining > 0 {
			m.Float("remaining_ah", p.Remaining)
		}
		if p.Full > 0 {
			m.Float("full_ah", p.Full)
		}
		if p.BalancerActive != nil {
			m.Bool("balancer_active", *p.BalancerActive)
		}
		for key, v := range map[string]*float64{"soh": p.SOH, "max_charge_a": p.MaxCharge, "max_discharge_a": p.MaxDisch} {
			if v != nil {
				m.Float(key, *v)
			}
		}
		for key, v := range map[string]*bool{"charge_mos": p.ChargeMOS, "discharge_mos": p.DischMOS} {
			if v != nil {
				m.Bool(key, *v)
			}
		}
		out = append(out, m.Line(p.Updated))
		for i, v := range p.Cells {
			out = append(out, point("bms_cell").Tag("cell", fmt.Sprintf("%02d", i+1)).Float("voltage", v).Line(p.Updated))
		}
		for _, t := range p.Temps {
			out = append(out, point("bms_temp").Tag("sensor", t.Name).Float("temperature", t.Value).Line(p.Updated))
		}
	}
	for _, e := range s.Events {
		// Gleicher Zeitpunkt und gleiche Tags: erneutes Senden aendert nichts.
		if !sent.isNew(fmt.Sprint("event", e.Address, e.Kind, e.Time.UnixNano()), e.Time) {
			continue
		}
		m := output.NewPoint("bms_event").Tag("pack", strconv.Itoa(e.Address)).Tag("kind", e.Kind).
			Text("text", e.Text()).Float("soc_before", e.SOCBefore).Float("soc_after", e.SOCAfter).
			Float("remaining_before_ah", e.RemainingBefore).Float("remaining_after_ah", e.RemainingAfter)
		out = append(out, m.Line(e.Time))
	}
	for _, b := range s.BalancerSet {
		if b.Cells == nil || b.Updated == nil || !sent.isNew(b.MAC, *b.Updated) {
			continue
		}
		name, pack := s.Config.balancer(b.MAC)
		point := func(measurement string) *output.Point {
			return output.NewPoint(measurement).Tag("pack", pack).Tag("name", name).Tag("mac", b.MAC)
		}
		m := point("neey").Float("voltage", b.Cells.Total).Float("current", b.Cells.Current).
			Bool("balancing", b.Cells.Balancing).Text("status", b.Cells.Status).
			Int("errors", len(b.Cells.Errors)).Text("errors_text", strings.Join(b.Cells.Errors, ", "))
		for i, t := range b.Cells.Temps {
			m.Float("temperature_"+strconv.Itoa(i+1), t)
		}
		addExtremes(m, b.Cells.Voltages)
		out = append(out, m.Line(*b.Updated))
		for i, v := range b.Cells.Voltages {
			if v <= 0 {
				continue // nicht belegt
			}
			c := point("neey_cell").Tag("cell", fmt.Sprintf("%02d", i+1)).Float("voltage", v)
			if i < len(b.Cells.Resistances) {
				c.Float("resistance", b.Cells.Resistances[i])
			}
			out = append(out, c.Line(*b.Updated))
		}
	}
	return out
}

// mqttMessages baut je Geraet eine Nachricht mit allen Werten.
func mqttMessages(s State, sent fresh) []output.Message {
	var out []output.Message
	add := func(topic string, v any) {
		if b, err := json.Marshal(v); err == nil {
			out = append(out, output.Message{Topic: s.Config.MQTT.Topic + "/" + topic, Payload: b, Retain: s.Config.MQTT.Retain})
		}
	}
	for _, p := range s.Packs {
		if sent.isNew("bms"+strconv.Itoa(p.Address), p.Updated) {
			_, _, low, high := extremes(p.Cells)
			add("pack/"+strconv.Itoa(p.Address), struct {
				Name string `json:"name"`
				PackState
				Power    float64 `json:"power"`
				CellMin  float64 `json:"cell_min"`
				CellMax  float64 `json:"cell_max"`
				CellDiff float64 `json:"cell_diff"`
			}{s.Config.packName(p.Address), p, round3(p.Voltage * p.Current), low, high, round3(high - low)})
		}
	}
	for _, b := range s.BalancerSet {
		if b.Cells != nil && b.Updated != nil && sent.isNew(b.MAC, *b.Updated) {
			name, pack := s.Config.balancer(b.MAC)
			_, _, low, high := extremes(b.Cells.Voltages)
			add("neey/"+strings.ReplaceAll(b.MAC, ":", ""), struct {
				Name string `json:"name"`
				Pack string `json:"pack"`
				BalancerState
				CellMin  float64 `json:"cell_min"`
				CellMax  float64 `json:"cell_max"`
				CellDiff float64 `json:"cell_diff"`
			}{name, pack, b, low, high, round3(high - low)})
		}
	}
	return out
}

func (a *App) setOutput(which *OutputState, what string, err error, buffered int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	text := ""
	if err != nil {
		text = err.Error()
	} else {
		now := time.Now()
		which.OK = &now
	}
	if text != which.Error {
		if text != "" {
			a.log.local(true, "%s", text)
		} else {
			a.log.local(true, "%s: Übertragung läuft wieder", what)
		}
	}
	which.Error, which.Buffered = text, buffered
}

func (a *App) resetOutput(which *OutputState) {
	a.mu.Lock()
	*which = OutputState{}
	a.mu.Unlock()
}

// every ruft step jede Sekunde auf, bis ctx endet.
func every(ctx context.Context, step func()) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			step()
		}
	}
}

func (a *App) runInflux(ctx context.Context) {
	var cfg InfluxConfig
	var client *http.Client
	var buffer []string
	size := 0
	sent := fresh{}
	var next, retry time.Time
	every(ctx, func() {
		s := a.snapshot()
		if s.Config.Influx != cfg {
			cfg = s.Config.Influx
			if client != nil {
				client.CloseIdleConnections()
			}
			client, buffer, size, next, retry = cfg.target().Client(), nil, 0, time.Time{}, time.Time{}
			a.resetOutput(&a.influxState)
		}
		if !cfg.Enabled {
			return
		}
		now := time.Now()
		if now.After(next) {
			next = now.Add(time.Duration(cfg.Seconds) * time.Second)
			for _, l := range influxLines(s, sent) {
				buffer = append(buffer, l)
				size += len(l)
			}
			for size > influxBuffer {
				size -= len(buffer[0])
				buffer = buffer[1:]
			}
		}
		if len(buffer) == 0 || now.Before(retry) {
			return
		}
		// Nach einem Ausfall in Haeppchen nachliefern.
		n, batch := 0, bytes.Buffer{}
		for n < len(buffer) && batch.Len() < influxBatch {
			batch.WriteString(buffer[n])
			n++
		}
		err := cfg.target().Write(ctx, client, batch.Bytes())
		if ctx.Err() != nil {
			return
		}
		if err == nil || errors.Is(err, output.ErrRejected) {
			buffer = append([]string(nil), buffer[n:]...)
			size -= batch.Len()
		} else {
			retry = time.Now().Add(10 * time.Second)
		}
		a.setOutput(&a.influxState, "InfluxDB", err, len(buffer))
	})
}

func (a *App) runMQTT(ctx context.Context) {
	var cfg MQTTConfig
	var conn *output.Conn
	sent := fresh{}
	home := haDevices{}
	var next, ping, retry time.Time
	random := make([]byte, 6)
	rand.Read(random)
	id := "bms-balancer-" + hex.EncodeToString(random)
	status := func(text string) output.Message {
		return output.Message{Topic: cfg.Topic + "/status", Payload: []byte(text), Retain: true}
	}
	quit := func() {
		if conn != nil {
			conn.Publish([]output.Message{status("offline")})
			conn.Close()
			conn = nil
		}
	}
	every(ctx, func() {
		s := a.snapshot()
		if s.Config.MQTT != cfg {
			if !s.Config.MQTT.sameHome(cfg) {
				if conn != nil {
					conn.Publish(home.messages(State{})) // alle abmelden
				}
				home = haDevices{}
			}
			quit()
			cfg, sent, next, retry = s.Config.MQTT, fresh{}, time.Time{}, time.Time{}
			a.resetOutput(&a.mqttState)
		}
		now := time.Now()
		if !cfg.Enabled || now.Before(retry) {
			return
		}
		var messages []output.Message
		var err error
		if conn == nil {
			if conn, err = cfg.target(id, status("offline")).Dial(ctx); err == nil {
				messages = append(messages, status("online"))
				sent = fresh{} // der Broker soll sofort den aktuellen Stand haben
				home.resend()
				next = time.Time{}
			}
		}
		if err == nil {
			if added := home.messages(s); len(added) > 0 {
				messages = append(messages, added...)
				sent, next = fresh{}, now.Add(haPause)
			}
			if now.After(next) {
				next = now.Add(time.Duration(cfg.Seconds) * time.Second)
				messages = append(messages, mqttMessages(s, sent)...)
			}
			if len(messages) == 0 && now.Before(ping) {
				return
			}
			ping = now.Add(30 * time.Second)
			if err = conn.Publish(messages); err != nil {
				conn.Close()
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			conn = nil
			retry = time.Now().Add(10 * time.Second)
		}
		a.setOutput(&a.mqttState, "MQTT", err, 0)
	})
	quit()
}
