// Package app verbindet Abfrage, Einstellungen und Weboberflaeche.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/output"
)

// Config sind die gespeicherten Einstellungen des Programms.
type Config struct {
	Gateway           string        `json:"gateway"`             // IP-Adresse oder Name des ESP32
	GatewayKey        string        `json:"gateway_key"`         // Schluessel fuer die Datenports des ESP32
	GatewayPaired     bool          `json:"gateway_paired"`      // fest verbunden, der Schluessel ist ausgehandelt
	SkipFirmwareCheck bool          `json:"skip_firmware_check"` // nicht auf GitHub nach neuen Versionen suchen
	HistoryDaily      bool          `json:"history_daily"`       // Verlauf im BMS einmal am Tag von selbst lesen
	HistoryMonths     int           `json:"history_months"`      // so lange bleiben gelesene Eintraege: 3, 12 oder -1 = fuer immer
	Driver            string        `json:"driver"`              // Treiber-Kennung, leer = noch nicht gesucht
	Addresses         []int         `json:"addresses"`           // abzufragende BMS-Adressen
	Balancers         []BalancerRef `json:"balancers"`           // Neey-Balancer
	PackNames         []PackName    `json:"pack_names"`          // eigene Namen der Akkus
	BMSWrite          []int         `json:"bms_write"`           // Akkus, deren Einstellungen geschrieben werden duerfen
	BMSSeconds        int           `json:"bms_seconds"`         // Abfrageabstand
	NeeySeconds       int           `json:"neey_seconds"`        // Abfrageabstand
	RS485TimeoMS      int           `json:"rs485_timeout"`       // Wartezeit auf eine Antwort in ms
	Influx            InfluxConfig  `json:"influx"`
	MQTT              MQTTConfig    `json:"mqtt"`
	Access            AccessConfig  `json:"access"`
}

// InfluxConfig beschreibt die Datenbank. Welche Felder gelten, haengt von der
// Version ab.
type InfluxConfig struct {
	Enabled  bool   `json:"enabled"`
	Version  string `json:"version"` // "1", "2" oder "3"
	URL      string `json:"url"`
	Database string `json:"database"` // bei Version 2 der Bucket
	Org      string `json:"org"`
	User     string `json:"user"`
	Password string `json:"password"`
	Token    string `json:"token"`
	Insecure bool   `json:"insecure"` // Zertifikat nicht pruefen
	Seconds  int    `json:"seconds"`
}

func (c InfluxConfig) target() output.Influx {
	return output.Influx{Version: c.Version, URL: c.URL, Database: c.Database, Org: c.Org,
		User: c.User, Password: c.Password, Token: c.Token, Insecure: c.Insecure}
}

// MQTTConfig beschreibt den Broker.
type MQTTConfig struct {
	Enabled  bool   `json:"enabled"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	TLS      bool   `json:"tls"`
	Insecure bool   `json:"insecure"` // Zertifikat nicht pruefen
	User     string `json:"user"`
	Password string `json:"password"`
	Topic    string `json:"topic"`  // Anfang aller Themen
	Retain   bool   `json:"retain"` // Broker merkt sich die letzten Werte
	Seconds  int    `json:"seconds"`

	HomeAssistant bool `json:"home_assistant"` // Geraete in Home Assistant anlegen
}

func (c MQTTConfig) target(id string, will output.Message) output.MQTT {
	return output.MQTT{Host: c.Host, Port: c.Port, TLS: c.TLS, Insecure: c.Insecure,
		User: c.User, Password: c.Password, ClientID: id, Will: will}
}

// secretMask steht in der Oberflaeche anstelle gespeicherter Passwoerter.
const secretMask = "********"

// masked liefert die Konfiguration ohne Passwoerter.
func (c Config) masked() Config {
	c.Access = AccessConfig{}
	for _, s := range []*string{&c.GatewayKey, &c.Influx.Password, &c.Influx.Token, &c.MQTT.Password} {
		if *s != "" {
			*s = secretMask
		}
	}
	return c
}

// forViewer laesst alles weg, was nur zum Konfigurieren noetig ist.
func (c Config) forViewer() Config {
	c.GatewayKey, c.Influx, c.MQTT = "", InfluxConfig{}, MQTTConfig{}
	return c
}

// unmask setzt die gespeicherten Passwoerter wieder ein. Zeigt das Ziel jetzt
// woandershin, muessen sie neu eingegeben werden: Sonst koennte jeder im
// Heimnetz sie sich zuschicken lassen.
func (c *Config) unmask(old Config) error {
	if c.GatewayPaired = old.GatewayPaired; c.GatewayPaired {
		// Der ausgehandelte Schluessel gehoert zum ESP32, nicht zu dessen
		// Adresse, und verlaesst das Programm nie.
		c.GatewayKey = old.GatewayKey
	}
	sameInflux := c.Influx.URL == old.Influx.URL && c.Influx.Insecure == old.Influx.Insecure
	sameMQTT := c.MQTT.Host == old.MQTT.Host && c.MQTT.Port == old.MQTT.Port && c.MQTT.TLS == old.MQTT.TLS && c.MQTT.Insecure == old.MQTT.Insecure
	for _, s := range []struct {
		value *string
		old   string
		same  bool
		name  string
	}{
		{&c.GatewayKey, old.GatewayKey, c.Gateway == old.Gateway, "Gateway: den Schlüssel"},
		{&c.Influx.Password, old.Influx.Password, sameInflux, "InfluxDB: das Passwort"},
		{&c.Influx.Token, old.Influx.Token, sameInflux, "InfluxDB: das Token"},
		{&c.MQTT.Password, old.MQTT.Password, sameMQTT, "MQTT: das Passwort"},
	} {
		if *s.value != secretMask {
			continue
		}
		if !s.same {
			return errors.New(s.name + " bitte neu eingeben, weil Adresse oder Verschlüsselung geändert wurde")
		}
		*s.value = s.old
	}
	return nil
}

// BalancerRef beschreibt einen eingerichteten Balancer.
type BalancerRef struct {
	MAC  string `json:"mac"`
	Type int    `json:"type"`
	Name string `json:"name"`
	Pack *int   `json:"pack"` // Adresse des zugehoerigen Akkus
}

// PackName ordnet einer BMS-Adresse einen Namen zu.
type PackName struct {
	Address int    `json:"address"`
	Name    string `json:"name"`
}

func (c *Config) defaults() {
	if c.HistoryMonths == 0 {
		c.HistoryMonths = 12
	}
	if c.BMSSeconds == 0 {
		c.BMSSeconds = 5
	}
	if c.NeeySeconds == 0 {
		c.NeeySeconds = 30
	}
	if c.RS485TimeoMS == 0 {
		c.RS485TimeoMS = 800
	}
	if c.Influx.Version == "" {
		c.Influx.Version = "1"
	}
	if c.Influx.Seconds == 0 {
		c.Influx.Seconds = 10
	}
	if c.MQTT.Port == 0 {
		c.MQTT.Port = 1883
	}
	if c.MQTT.Topic == "" {
		c.MQTT.Topic = "bms-balancer"
	}
	if c.MQTT.Seconds == 0 {
		c.MQTT.Seconds = 10
	}
	if c.Addresses == nil {
		c.Addresses = []int{}
	}
	if c.BMSWrite == nil {
		c.BMSWrite = []int{}
	}
	if c.Balancers == nil {
		c.Balancers = []BalancerRef{}
	}
	if c.PackNames == nil {
		c.PackNames = []PackName{}
	}
}

var (
	macPattern  = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)
	hostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.\-]*[A-Za-z0-9])?$`)
)

func (c *Config) validate() error {
	c.Gateway = strings.TrimSpace(c.Gateway)
	if c.Gateway != "" && net.ParseIP(c.Gateway) == nil && !hostPattern.MatchString(c.Gateway) {
		return errors.New("Gateway: bitte nur die IP-Adresse oder den Namen eintragen, ohne http:// und Port")
	}
	if n := len(c.GatewayKey); n > 0 && (n < 12 || n > 64) {
		return errors.New("Gateway: der Schlüssel braucht 12 bis 64 Zeichen")
	}
	if c.Driver != "" && bms.ByID(c.Driver) == nil {
		return fmt.Errorf("BMS-Protokoll %q ist unbekannt", c.Driver)
	}
	for _, a := range c.Addresses {
		if a < 0 || a > 255 {
			return fmt.Errorf("BMS-Adresse %d ist ungültig", a)
		}
	}
	if len(c.Addresses) > 32 || len(c.Balancers) > 32 || len(c.PackNames) > 64 {
		return errors.New("zu viele Geräte")
	}
	for i := range c.Balancers {
		b := &c.Balancers[i]
		b.MAC = strings.ToLower(strings.TrimSpace(b.MAC))
		if !macPattern.MatchString(b.MAC) || b.Type < 0 || b.Type > 3 {
			return fmt.Errorf("Bluetooth-Adresse %q ist ungültig", b.MAC)
		}
	}
	if c.BMSSeconds < 1 || c.BMSSeconds > 3600 || c.NeeySeconds < 5 || c.NeeySeconds > 3600 {
		return errors.New("Abfrageabstand: BMS 1 bis 3600 s, Neey 5 bis 3600 s")
	}
	if c.HistoryMonths != 3 && c.HistoryMonths != 12 && c.HistoryMonths != -1 {
		return errors.New("Aufbewahrung des Verlaufs: 3 Monate, 12 Monate oder -1 für immer")
	}
	if c.RS485TimeoMS < 100 || c.RS485TimeoMS > 10000 {
		return errors.New("Wartezeit RS485: 100 bis 10000 ms")
	}
	if err := c.Influx.validate(); err != nil {
		return fmt.Errorf("InfluxDB: %w", err)
	}
	if err := c.MQTT.validate(); err != nil {
		return fmt.Errorf("MQTT: %w", err)
	}
	return nil
}

// normalize ergaenzt ein fehlendes http:// und entfernt Leerzeichen.
func (c *Config) normalize() {
	for _, s := range []*string{&c.Gateway, &c.GatewayKey, &c.Influx.URL, &c.Influx.Database, &c.Influx.Org, &c.Influx.User, &c.Influx.Token,
		&c.MQTT.Host, &c.MQTT.User, &c.MQTT.Topic} {
		*s = strings.TrimSpace(*s)
	}
	c.Influx.URL = strings.TrimRight(c.Influx.URL, "/")
	if c.Influx.URL != "" && !strings.Contains(c.Influx.URL, "://") {
		c.Influx.URL = "http://" + c.Influx.URL
	}
	c.MQTT.Topic = strings.Trim(c.MQTT.Topic, "/")
}

func (c *InfluxConfig) validate() error {
	if c.Version != "1" && c.Version != "2" && c.Version != "3" {
		return errors.New("Version muss 1, 2 oder 3 sein")
	}
	if c.Seconds < 1 || c.Seconds > 3600 {
		return errors.New("Schreibabstand 1 bis 3600 s")
	}
	if c.URL != "" {
		u, err := url.Parse(c.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("Adresse bitte in der Form http://192.168.1.10:8086 eintragen, Benutzer und Passwort in die eigenen Felder")
		}
	}
	if !c.Enabled {
		return nil
	}
	if c.URL == "" {
		return errors.New("Adresse fehlt")
	}
	if c.Database == "" {
		return errors.New("Datenbank oder Bucket fehlt")
	}
	if c.Version == "2" && (c.Org == "" || c.Token == "") {
		return errors.New("Version 2 braucht Organisation und Token")
	}
	return nil
}

func (c *MQTTConfig) validate() error {
	if c.Host != "" && net.ParseIP(c.Host) == nil && !hostPattern.MatchString(c.Host) {
		return errors.New("bitte nur die IP-Adresse oder den Namen eintragen, ohne mqtt:// und Port")
	}
	if c.Port < 1 || c.Port > 65535 || c.Seconds < 1 || c.Seconds > 3600 {
		return errors.New("Port 1 bis 65535, Sendeabstand 1 bis 3600 s")
	}
	if len(c.Topic) > 100 || strings.ContainsAny(c.Topic, "+#$\x00") || strings.Contains(c.Topic, "//") {
		return errors.New("Thema darf + # $ und doppelte Schrägstriche nicht enthalten")
	}
	// Auf dem Broker eines Victron GX loesen W/ und R/ Schreib- und
	// Lesebefehle an der Anlage aus, N/ gehoert deren Messwerten.
	switch first, _, _ := strings.Cut(c.Topic, "/"); strings.ToUpper(first) {
	case "N", "R", "W":
		return errors.New("Themen, die mit N/, R/ oder W/ beginnen, gehören der Victron-Anlage")
	}
	if len(c.User) > 1000 || len(c.Password) > 1000 {
		return errors.New("Benutzer oder Passwort zu lang")
	}
	if c.User == "" && c.Password != "" {
		return errors.New("zum Passwort gehört ein Benutzer")
	}
	if c.Enabled && c.Host == "" {
		return errors.New("Adresse fehlt")
	}
	return nil
}

func loadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	if err == nil {
		if err := json.Unmarshal(b, &c); err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
	}
	c.defaults()
	if err := c.validate(); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func saveConfig(path string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".neu"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
