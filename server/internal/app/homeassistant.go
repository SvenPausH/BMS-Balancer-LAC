package app

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/output"
)

// Home Assistant legt Geraete von selbst an, wenn ihre Beschreibung unter
// homeassistant/device/<Kennung>/config liegt ("MQTT Discovery"). Beschrieben
// werden nur Anzeigen, nichts zum Schalten oder Einstellen.
// https://www.home-assistant.io/integrations/mqtt/#mqtt-discovery

const haPrefix = "homeassistant"

var haUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// haPart beschreibt einen Messwert eines Geraets.
type haPart map[string]any

type haDevice struct {
	driver string // anderes BMS-Protokoll, andere Messwerte
	parts  map[string]haPart
	sent   string // zuletzt angenommene Beschreibung
}

// haDevices merkt sich, was Home Assistant kennt, je Thema der Beschreibung.
type haDevices map[string]*haDevice

func (p haPart) with(key string, value any) haPart {
	p[key] = value
	return p
}

func haSensor(name, value, unit, class string, digits int) haPart {
	p := haPart{"platform": "sensor", "name": name, "value_template": "{{ " + value + " }}",
		"state_class": "measurement", "suggested_display_precision": digits}
	if unit != "" {
		p["unit_of_measurement"] = unit
	}
	if class != "" {
		p["device_class"] = class
	}
	return p
}

func haText(name, value string) haPart {
	return haPart{"platform": "sensor", "name": name, "value_template": "{{ " + value + " }}"}
}

func haBinary(name, condition, class string) haPart {
	p := haPart{"platform": "binary_sensor", "name": name, "value_template": "{{ 'ON' if " + condition + " else 'OFF' }}"}
	if class != "" {
		p["device_class"] = class
	}
	return p
}

// haList zeigt eine Liste von Meldungen. Laenger als 255 Zeichen darf ein
// Zustand in Home Assistant nicht sein.
func haList(name, list string) haPart {
	return haText(name, "(("+list+" or []) | join(', ') or 'keine')[:255]").with("entity_category", "diagnostic")
}

func haCells(parts map[string]haPart, list string, cells []float64) {
	for i, v := range cells {
		if v > 0 { // sonst nicht belegt
			parts[fmt.Sprintf("cell_%02d", i+1)] = haSensor(fmt.Sprintf("Zelle %02d", i+1), fmt.Sprintf("%s[%d]", list, i), "V", "voltage", 3)
		}
	}
	if minNo, _, _, _ := extremes(cells); minNo > 0 {
		parts["cell_min"] = haSensor("Kleinste Zellspannung", "value_json.cell_min", "V", "voltage", 3)
		parts["cell_max"] = haSensor("Größte Zellspannung", "value_json.cell_max", "V", "voltage", 3)
		parts["cell_diff"] = haSensor("Zelldifferenz", "value_json.cell_diff", "V", "voltage", 3)
	}
}

func haPackParts(p PackState) map[string]haPart {
	parts := map[string]haPart{
		"voltage":          haSensor("Spannung", "value_json.voltage", "V", "voltage", 2),
		"current":          haSensor("Strom", "value_json.current", "A", "current", 1),
		"power":            haSensor("Leistung", "value_json.power", "W", "power", 0),
		"soc":              haSensor("Ladestand", "value_json.soc", "%", "battery", 0),
		"cycles":           haSensor("Ladezyklen", "value_json.cycles", "", "", 0).with("state_class", "total_increasing"),
		"balancing":        haBinary("Ausgleich", "value_json.balancing or value_json.balancer_active | default(false)", "running"),
		"problem":          haBinary("Störung", "value_json.warnings or value_json.protections", "problem"),
		"warnings_text":    haList("Warnungen", "value_json.warnings"),
		"protections_text": haList("Schutzabschaltungen", "value_json.protections"),
	}
	haCells(parts, "value_json.cells", p.Cells)
	if p.Full > 0 || p.Remaining > 0 {
		parts["remaining_ah"] = haSensor("Restkapazität", "value_json.remaining_ah", "Ah", "", 1)
	}
	if p.Full > 0 {
		parts["full_ah"] = haSensor("Volle Kapazität", "value_json.full_ah", "Ah", "", 1)
	}
	if p.SOH != nil {
		parts["soh"] = haSensor("Gesundheit (SOH)", "value_json.soh", "%", "", 0)
	}
	if p.MaxCharge != nil {
		parts["max_charge_a"] = haSensor("Erlaubter Ladestrom", "value_json.max_charge_a", "A", "current", 0)
	}
	if p.MaxDisch != nil {
		parts["max_discharge_a"] = haSensor("Erlaubter Entladestrom", "value_json.max_discharge_a", "A", "current", 0)
	}
	if p.ChargeMOS != nil {
		parts["charge_mos"] = haBinary("Laden freigegeben", "value_json.charge_mos", "")
	}
	if p.DischMOS != nil {
		parts["discharge_mos"] = haBinary("Entladen freigegeben", "value_json.discharge_mos", "")
	}
	for _, t := range p.Temps {
		// Ueber den Namen, weil manche BMS fehlende Fuehler auslassen.
		name, _ := json.Marshal(t.Name)
		parts["temp_"+haID(t.Name)] = haSensor("Temperatur "+t.Name,
			"value_json.temps | selectattr('name', 'eq', "+string(name)+") | map(attribute='value') | first | default(none)", "°C", "temperature", 1)
	}
	return parts
}

func haBalancerParts(b BalancerState) map[string]haPart {
	parts := map[string]haPart{
		"voltage":     haSensor("Spannung", "value_json.cells.total", "V", "voltage", 2),
		"current":     haSensor("Ausgleichsstrom", "value_json.cells.current", "A", "current", 2),
		"balancing":   haBinary("Ausgleich", "value_json.cells.balancing", "running"),
		"status":      haText("Status", "value_json.cells.status"),
		"problem":     haBinary("Störung", "value_json.cells.errors", "problem"),
		"errors_text": haList("Fehler", "value_json.cells.errors"),
	}
	haCells(parts, "value_json.cells.voltages", b.Cells.Voltages)
	for i := range b.Cells.Temps {
		n := strconv.Itoa(i + 1)
		parts["temperature_"+n] = haSensor("Temperatur "+n, "value_json.cells.temps["+strconv.Itoa(i)+"]", "°C", "temperature", 1)
	}
	return parts
}

// haID macht aus einem Text eine Kennung, wie Home Assistant sie erlaubt.
func haID(text string) string {
	text = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss").Replace(strings.ToLower(text))
	return strings.Trim(haUnsafe.ReplaceAllString(text, "_"), "_")
}

// expire ist die Zeit in Sekunden, nach der ein ausbleibender Wert als nicht
// verfuegbar gilt. Einzelne ausgefallene Abfragen sollen nicht stoeren.
func expire(poll, send int) int { return max(120, 5*(poll+send)) }

// messages liefert die Beschreibungen, die Home Assistant noch nicht kennt,
// und loescht Geraete, die nicht mehr eingerichtet sind.
func (h haDevices) messages(s State) []output.Message {
	cfg := s.Config
	root := haID(cfg.MQTT.Topic)
	var out []output.Message
	remove := func(topic string) {
		out = append(out, output.Message{Topic: topic, Retain: true})
		delete(h, topic)
	}
	wanted := map[string]bool{}
	announce := func(id, state, name, model, driver string, seconds int, parts map[string]haPart) {
		id = root + "_" + id
		topic := haPrefix + "/device/" + id + "/config"
		wanted[topic] = true
		if parts == nil {
			return // noch nichts gelesen, Bekanntes bleibt stehen
		}
		if d := h[topic]; d != nil && d.driver != driver {
			remove(topic)
		}
		d := h[topic]
		if d == nil {
			d = &haDevice{driver: driver, parts: map[string]haPart{}}
			h[topic] = d
		}
		// Fehlt ein Wert nur in dieser Abfrage, bleibt er trotzdem angemeldet.
		maps.Copy(d.parts, parts)
		for key, p := range d.parts {
			p["unique_id"] = id + "_" + key
			p["expire_after"] = seconds
		}
		b, err := json.Marshal(map[string]any{
			"device":             map[string]any{"identifiers": []string{id}, "name": name, "model": model},
			"origin":             map[string]any{"name": "BMS-Balancer-LAC", "sw_version": s.Version, "support_url": "https://github.com/SvenPausH/BMS-Balancer-LAC"},
			"availability_topic": cfg.MQTT.Topic + "/status",
			"state_topic":        cfg.MQTT.Topic + "/" + state,
			"components":         d.parts,
		})
		if err == nil && string(b) != d.sent {
			d.sent = string(b)
			out = append(out, output.Message{Topic: topic, Payload: b, Retain: true})
		}
	}
	if cfg.MQTT.Enabled && cfg.MQTT.HomeAssistant {
		model := "BMS"
		if d := bms.ByID(cfg.Driver); d != nil {
			model = d.Name()
		}
		packs := map[int]map[string]haPart{}
		for _, a := range cfg.Addresses {
			packs[a] = nil
		}
		for _, p := range s.Packs {
			packs[p.Address] = haPackParts(p)
		}
		for _, a := range slices.Sorted(maps.Keys(packs)) {
			n := strconv.Itoa(a)
			announce("pack_"+n, "pack/"+n, cfg.packName(a), model, cfg.Driver, expire(cfg.BMSSeconds, cfg.MQTT.Seconds), packs[a])
		}
		for _, b := range s.BalancerSet {
			var parts map[string]haPart
			if b.Cells != nil {
				parts = haBalancerParts(b)
			}
			name, _ := cfg.balancer(b.MAC)
			mac := strings.ReplaceAll(b.MAC, ":", "")
			announce("neey_"+mac, "neey/"+mac, name, "Neey-Balancer", "", expire(cfg.NeeySeconds, cfg.MQTT.Seconds), parts)
		}
	}
	for _, topic := range slices.Sorted(maps.Keys(h)) {
		if !wanted[topic] {
			remove(topic)
		}
	}
	return out
}

// resend laesst nach einer neuen Verbindung alles noch einmal senden, falls
// der Broker es vergessen hat.
func (h haDevices) resend() {
	for _, d := range h {
		d.sent = ""
	}
}

// sameHome sagt, ob angemeldete Geraete nach einer Aenderung noch gelten.
func (c MQTTConfig) sameHome(old MQTTConfig) bool {
	return c.Enabled && c.HomeAssistant && c.Host == old.Host && c.Port == old.Port && c.Topic == old.Topic
}

// haPause gibt Home Assistant Zeit, neue Geraete anzulegen, bevor deren erste
// Werte kommen. Werte, die niemand abonniert hat, verwirft der Broker.
const haPause = 3 * time.Second
