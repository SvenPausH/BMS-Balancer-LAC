// Package app verbindet Abfrage, Einstellungen und Weboberflaeche.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"bmsbalancer/internal/bms"
)

// Config sind die gespeicherten Einstellungen des Programms.
type Config struct {
	Gateway      string        `json:"gateway"`       // IP-Adresse oder Name des ESP32
	Driver       string        `json:"driver"`        // Treiber-Kennung, leer = noch nicht gesucht
	Addresses    []int         `json:"addresses"`     // abzufragende BMS-Adressen
	Balancers    []BalancerRef `json:"balancers"`     // Neey-Balancer
	PackNames    []PackName    `json:"pack_names"`    // eigene Namen der Akkus
	BMSSeconds   int           `json:"bms_seconds"`   // Abfrageabstand
	NeeySeconds  int           `json:"neey_seconds"`  // Abfrageabstand
	RS485TimeoMS int           `json:"rs485_timeout"` // Wartezeit auf eine Antwort in ms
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
	if c.BMSSeconds == 0 {
		c.BMSSeconds = 5
	}
	if c.NeeySeconds == 0 {
		c.NeeySeconds = 30
	}
	if c.RS485TimeoMS == 0 {
		c.RS485TimeoMS = 800
	}
	if c.Addresses == nil {
		c.Addresses = []int{}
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
	if c.RS485TimeoMS < 100 || c.RS485TimeoMS > 10000 {
		return errors.New("Wartezeit RS485: 100 bis 10000 ms")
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
