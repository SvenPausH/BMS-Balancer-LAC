package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
	"bmsbalancer/internal/neey"
)

// PackState ist der letzte Stand eines Akkus.
type PackState struct {
	bms.Pack
	Updated   time.Time `json:"updated"`
	Overheard bool      `json:"overheard"` // mitgelesen statt selbst gefragt
}

// BalancerState ist der letzte Stand eines Balancers.
type BalancerState struct {
	MAC      string         `json:"mac"`
	Info     *neey.Info     `json:"info"`
	Settings *neey.Settings `json:"settings"`
	Cells    *neey.Cells    `json:"cells"`
	Updated  *time.Time     `json:"updated"`
	Error    string         `json:"error"`
	Link     string         `json:"link"` // Dauerverbindung: "on", "off", leer = wird abwechselnd verbunden

	newLayout  bool
	settingsAt time.Time
	raw        string // Einstellungsrahmen, fuer die Sicherung
}

// State ist alles, was die Oberflaeche anzeigt.
type State struct {
	Now         time.Time         `json:"now"`
	Demo        bool              `json:"demo"`
	Version     string            `json:"version"`
	BMSWrite    bool              `json:"bms_write"` // Hauptschalter fuer das Schreiben ins BMS
	Config      Config            `json:"config"`
	Drivers     []DriverInfo      `json:"drivers"`
	Paused      bool              `json:"paused"`
	Sniff       SniffState        `json:"sniff"`
	Busy        string            `json:"busy"`
	Gateway     map[string]string `json:"gateway"`
	GatewayErr  string            `json:"gateway_error"`
	BMSErrors   map[string]string `json:"bms_errors"` // je abgefragter Adresse
	Packs       []PackState       `json:"packs"`
	BalancerSet []BalancerState   `json:"balancers"`
	Events      []BMSEvent        `json:"events"` // Auffaelligkeiten, neueste zuerst
	Influx      OutputState       `json:"influx"`
	MQTT        OutputState       `json:"mqtt"`
	GatewayJob  GatewayJob        `json:"gateway_job"`
	Firmware    FirmwareState     `json:"firmware"`
	History     HistoryState      `json:"history"`
	NeeyFree    int               `json:"neey_free"` // so viele Sekunden ist Bluetooth noch freigegeben
}

// DriverInfo beschreibt ein BMS-Protokoll fuer die Auswahl.
type DriverInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Baud   int    `json:"baud"`
	Tested bool   `json:"tested"`
	Auto   bool   `json:"auto"` // wird ohne Auswahl mit gesucht

	History bool `json:"history"` // Verlauf im BMS lesbar
}

var driverInfos = func() []DriverInfo {
	var out []DriverInfo
	for _, d := range bms.Drivers {
		_, history := d.(bms.HistoryReader)
		out = append(out, DriverInfo{d.ID(), d.Name(), d.Baud(), d.Tested(), slices.Contains(bms.AutoDrivers, d), history})
	}
	return out
}()

// App haelt Verbindungen und Messwerte.
type App struct {
	Version    string
	Demo       bool
	WebPort    int // Webseite des ESP32
	ListenPort int // eigene Oberflaeche

	releaseURL string        // in Tests abweichend
	jobPause   time.Duration // zwischen zwei Nachfragen beim ESP32
	gwMu       sync.Mutex    // immer nur ein Vorgang am ESP32
	adopting   atomic.Bool   // eine gemeldete Adresse wird gerade geprueft

	path               string
	rs485Port, blePort int

	mu         sync.Mutex // schuetzt alles darunter
	cfg        Config
	rs485      *gateway.RS485
	ble        *gateway.BLE
	paused     bool
	busy       string
	gwInfo     map[string]string
	gwErr      string
	bmsErrors  map[string]string
	packs      map[int]PackState
	balancers  map[string]*BalancerState
	generation int // aendert sich mit jeder neuen Konfiguration

	gwJob       GatewayJob
	firmware    FirmwareState
	browserPort int                 // unter diesem Port hat ein Browser die Oberflaeche geoeffnet
	helloTested time.Time           // letzter Auftrag, die Selbstmeldung zu pruefen
	linkLost    map[string]linkLoss // zuletzt gemeldete Abrisse je Balancer
	neeyFree    time.Time           // bis dahin gehoert Bluetooth der Handy-App

	history     HistoryState
	historyRead map[string]time.Time // je Datei: wann zuletzt gelesen
	historyAuto map[int]time.Time    // je Adresse: letzter Versuch von selbst
	historyStop context.CancelFunc

	idents     map[int]string    // Seriennummer je Adresse, soweit gelesen
	identTried map[int]time.Time // letzter Versuch, sie zu lesen

	influxState OutputState
	mqttState   OutputState

	access access
	log    *journal
	debug  recorder

	overhearer  bms.Overhearer
	nextPoll    time.Time // nur von pollBMS benutzt, wie die beiden folgenden
	pollGen     int
	nextSummary time.Time
	polls       int // Zahl der normalen Abfragen, geschuetzt durch busMu

	events  []BMSEvent         // neueste zuerst
	watches map[int]*packWatch // je Adresse

	sniff sniffer

	BMSWrite bool // Hauptschalter fuer das Schreiben ins BMS, vor Run setzen

	busMu sync.Mutex // ein ganzer Lesevorgang am RS485
}

// New laedt die Konfiguration. Ports sind nur fuer die Simulation abweichend.
func New(path string, rs485Port, blePort int) (*App, error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return nil, err
	}
	a := &App{path: path, rs485Port: rs485Port, blePort: blePort, WebPort: gateway.PortWeb, releaseURL: releaseURL, jobPause: 3 * time.Second,
		historyRead: map[string]time.Time{}, historyAuto: map[int]time.Time{},
		log: newJournal(filepath.Join(filepath.Dir(path), "protokoll.txt"))}
	a.log.mirror = a.debug.add
	a.access = access{cfg: cfg.Access, sessions: map[[32]byte]session{}, failures: map[string]failure{}}
	a.loadEvents()
	a.apply(cfg)
	return a, nil
}

// apply uebernimmt cfg. Der Aufrufer haelt a.mu (ausser in New).
func (a *App) apply(cfg Config) {
	// Wurden nur die Ziele geaendert, laeuft die Abfrage ungestoert weiter.
	before, after := a.cfg, cfg
	before.Influx, before.MQTT, after.Influx, after.MQTT = InfluxConfig{}, MQTTConfig{}, InfluxConfig{}, MQTTConfig{}
	before.SkipFirmwareCheck, before.HistoryDaily = after.SkipFirmwareCheck, after.HistoryDaily
	before.HistoryMonths = after.HistoryMonths
	if a.rs485 != nil && reflect.DeepEqual(before, after) {
		a.cfg = cfg
		return
	}
	if a.rs485 != nil {
		go a.rs485.Shutdown()
		// Der ausgehandelte Schluessel gehoert zu genau einem ESP32: Bleibt er,
		// hat nur die Adresse gewechselt.
		sameChip := cfg.Gateway == a.cfg.Gateway || cfg.GatewayPaired && a.cfg.GatewayPaired && cfg.GatewayKey == a.cfg.GatewayKey
		if !sameChip {
			go func(ble *gateway.BLE) {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if err := ble.Retire(ctx); err != nil {
					a.log.note(true, "Der bisherige ESP32 ließ sich nicht mehr erreichen. Läuft er weiter, hält er die Balancer fest: %v", err)
				}
			}(a.ble)
			a.neeyFree = time.Time{}
		} else {
			go a.ble.Shutdown()
		}
	}
	if cfg.Gateway != a.cfg.Gateway {
		a.gwInfo, a.gwErr, a.linkLost = nil, "", nil
	}
	a.rs485 = &gateway.RS485{Host: cfg.Gateway, Key: cfg.GatewayKey, Port: a.rs485Port, Timeout: time.Duration(cfg.RS485TimeoMS) * time.Millisecond, Trace: a.trace}
	if cfg.Driver == (bms.RN{}).ID() {
		a.rs485.Gap = bms.RNGap(cfg.Addresses)
	}
	a.ble = &gateway.BLE{Host: cfg.Gateway, Key: cfg.GatewayKey, Port: a.blePort, Trace: a.traceBLE}
	for _, b := range cfg.Balancers {
		a.ble.Hold = append(a.ble.Hold, gateway.Device{MAC: b.MAC, Type: b.Type})
	}
	a.cfg = cfg
	a.packs = map[int]PackState{}
	a.idents, a.identTried = map[int]string{}, map[int]time.Time{}
	a.bmsErrors = map[string]string{}
	a.watches = map[int]*packWatch{}
	old := a.balancers
	a.balancers = map[string]*BalancerState{}
	for _, b := range cfg.Balancers {
		if s := old[b.MAC]; s != nil {
			a.balancers[b.MAC] = s
		} else {
			a.balancers[b.MAC] = &BalancerState{MAC: b.MAC}
		}
	}
	a.generation++
}

func (a *App) trace(e gateway.Exchange) {
	a.mu.Lock()
	searching := strings.HasPrefix(a.busy, "BMS-Suche")
	a.mu.Unlock()
	a.log.exchange(e, searching)
	a.debug.exchange(e)
	a.overhear(e.Discarded)
	other := e.Received
	if i := bytes.Index(other, e.Answer); e.Answer != nil && i >= 0 {
		a.overhear(other[:i])
		other = other[i+len(e.Answer):]
	}
	a.overhear(other)
}

func (a *App) traceBLE(sent, received []byte, took time.Duration, err error) {
	result := "vollständig"
	if err != nil {
		result = err.Error()
	}
	a.debug.add("Bluetooth, %d ms: %s | gesendet % X | empfangen % X", took.Milliseconds(), result, sent, received)
}

// overhear uebernimmt Messwerte, die ein Akku einem anderen geschickt hat.
func (a *App) overhear(b []byte) {
	if a.config().Driver == (bms.PylontechConsole{}).ID() {
		return // hier haengt nur ein Geraet, dazwischen kommt nur seine Eingabezeile
	}
	packs := a.overhearer.Feed(b)
	if len(packs) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Driver != (bms.RN{}).ID() {
		return
	}
	for _, p := range packs {
		if slices.Contains(a.cfg.Addresses, p.Address) {
			now := time.Now()
			a.packs[p.Address] = PackState{Pack: p, Updated: now, Overheard: true}
			a.observe(p, now)
			delete(a.bmsErrors, fmt.Sprint(p.Address))
		}
	}
}

// overheardFresh meldet, ob der Akku gerade erst mitgelesen wurde und eine
// eigene Frage nur unnoetig Verkehr machen wuerde.
func (a *App) overheardFresh(address, seconds int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.packs[address]
	return ok && p.Overheard && time.Since(p.Updated) < time.Duration(max(15, 2*seconds))*time.Second
}

// SetConfig prueft, speichert und uebernimmt eine neue Konfiguration.
func (a *App) SetConfig(cfg Config) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg.normalize()
	cfg.defaults()
	cfg.Access = a.cfg.Access     // aendert nur SetAccess
	cfg.BMSWrite = a.cfg.BMSWrite // aendert nur SetBMSWrite
	if err := cfg.unmask(a.cfg); err != nil {
		return err
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	if err := saveConfig(a.path, cfg); err != nil {
		return fmt.Errorf("Speichern fehlgeschlagen: %w", err)
	}
	a.apply(cfg)
	return nil
}

// SetPaused gibt den RS485-Bus frei oder nimmt die Abfrage wieder auf.
func (a *App) SetPaused(paused bool) {
	a.sniff.stop()
	a.mu.Lock()
	a.paused = paused
	bus := a.rs485
	a.mu.Unlock()
	if paused {
		// Auf eine laufende Abfrage warten, dann den Port wirklich freigeben.
		a.busMu.Lock()
		bus.Close()
		a.busMu.Unlock()
	}
}

// Snapshot liefert den aktuellen Stand fuer die Oberflaeche, ohne Passwoerter.
func (a *App) Snapshot() State {
	s := a.snapshot()
	s.Config = s.Config.masked()
	return s
}

func (a *App) snapshot() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := State{
		Now: time.Now(), Demo: a.Demo, Version: a.Version, BMSWrite: a.BMSWrite, Config: a.cfg, Drivers: driverInfos, Paused: a.paused, Sniff: a.sniff.snapshot(), Busy: a.busy,
		Gateway: a.gwInfo, GatewayErr: a.gwErr, BMSErrors: map[string]string{},
		Packs: []PackState{}, Events: append([]BMSEvent{}, a.events...), BalancerSet: []BalancerState{}, Influx: a.influxState, MQTT: a.mqttState,
		GatewayJob: a.gwJob, Firmware: a.firmware, NeeyFree: int(math.Ceil(a.freeLeft().Seconds())),
	}
	s.History = a.history
	s.Firmware.Newer = newerVersion(s.Firmware.Latest, a.gwInfo["fw"])
	s.Firmware.ProgramNewer = newerVersion(s.Firmware.Program, a.Version)
	for k, v := range a.bmsErrors {
		s.BMSErrors[k] = v
	}
	for _, p := range a.packs {
		s.Packs = append(s.Packs, p)
	}
	sort.Slice(s.Packs, func(i, j int) bool { return s.Packs[i].Address < s.Packs[j].Address })
	for _, b := range a.cfg.Balancers {
		s.BalancerSet = append(s.BalancerSet, *a.balancers[b.MAC])
	}
	return s
}

// Run fragt alle Geraete ab, bis ctx endet.
func (a *App) Run(ctx context.Context) {
	a.log.note(false, "Programm %s gestartet", a.Version)
	if a.BMSWrite {
		a.log.note(false, "Hauptschalter BMS_SCHREIBEN ist an")
	}
	var wg sync.WaitGroup
	for _, loop := range []func(context.Context) time.Duration{a.pollBMS, a.pollNeey} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				wait := loop(ctx)
				select {
				case <-ctx.Done():
				case <-time.After(wait):
				}
			}
		}()
	}
	for _, export := range []func(context.Context){a.runInflux, a.runMQTT, a.runFirmwareCheck, a.runHistory} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			export(ctx)
		}()
	}
	wg.Wait()
}

func (a *App) pollBMS(ctx context.Context) time.Duration {
	a.busMu.Lock()
	defer a.busMu.Unlock()
	a.mu.Lock()
	cfg, bus, paused, gen, noPins, history := a.cfg, a.rs485, a.paused, a.generation, a.noPins(), a.history.Running
	if noPins {
		clear(a.bmsErrors)
	}
	a.mu.Unlock()
	driver := bms.ByID(cfg.Driver)
	if paused && a.sniff.snapshot().Active {
		return a.listenOnly(func(handle func([]byte)) error {
			if err := bus.Connect(ctx); err != nil {
				return err
			}
			bus.Listen(ctx, 250*time.Millisecond, handle)
			return nil
		})
	}
	if cfg.Gateway == "" || driver == nil || paused || noPins {
		return time.Second
	}
	if now := time.Now(); now.After(a.nextSummary) {
		a.log.traffic(a.overhearer.Summary())
		a.nextSummary = now.Add(time.Minute)
	}
	if gen == a.pollGen && time.Now().Before(a.nextPoll) {
		if history {
			return 20 * time.Millisecond // bis zur naechsten Abfrage gehoert der Bus dem Verlauf
		}
		bus.Listen(ctx, 250*time.Millisecond, func(b []byte) {
			a.debug.add("RS485 mitgelesen | empfangen % X", b)
			a.overhear(b)
		})
		return 0
	}
	a.polls++
	a.pollGen, a.nextPoll = gen, time.Now().Add(time.Duration(cfg.BMSSeconds)*time.Second)
	for _, address := range cfg.Addresses {
		a.identifyNew(ctx, driver, bus, address, gen)
		if a.overheardFresh(address, cfg.BMSSeconds) {
			continue
		}
		packs, err := driver.Read(ctx, bus, address)
		if errors.Is(err, gateway.ErrTimeout) {
			// Einzelne Aussetzer sind am gemeinsamen Bus normal.
			packs, err = driver.Read(ctx, bus, address)
		}
		a.debug.result(fmt.Sprintf("Ergebnis BMS-Adresse %d", address), packs, err)
		a.mu.Lock()
		if a.generation != gen {
			a.mu.Unlock()
			return 0
		}
		key := fmt.Sprint(address)
		if err != nil {
			a.bmsErrors[key] = err.Error()
			// Danach koennte ein anderes BMS an dieser Adresse haengen.
			delete(a.idents, address)
			delete(a.identTried, address)
			a.watch(address).failed(err, time.Now())
			a.log.note(true, "BMS-Adresse %d: %v", address, err)
		} else {
			delete(a.bmsErrors, key)
			for _, p := range packs {
				now := time.Now()
				a.packs[p.Address] = PackState{Pack: p, Updated: now}
				a.observe(p, now)
			}
		}
		a.mu.Unlock()
	}
	return 0
}

func (a *App) pollNeey(ctx context.Context) time.Duration {
	a.mu.Lock()
	cfg, ble, gen := a.cfg, a.ble, a.generation
	a.mu.Unlock()
	if cfg.Gateway == "" {
		return time.Second
	}
	started := time.Now()
	if !a.checkGateway(ctx, ble, gen) {
		return time.Second
	}
	for _, ref := range cfg.Balancers {
		a.mu.Lock()
		if a.generation != gen {
			a.mu.Unlock()
			return 0
		}
		if a.busy == "Firmware-Update" || a.freeLeft() > 0 {
			a.mu.Unlock()
			return time.Second
		}
		state := *a.balancers[ref.MAC]
		a.mu.Unlock()
		err := readNeey(ctx, ble, ref, &state)
		a.debug.result("Ergebnis Neey "+ref.MAC, map[string]any{"info": state.Info, "settings": state.Settings, "cells": state.Cells}, err)
		state.Error = ""
		if err != nil && a.NeeyFree() {
			return time.Second // inzwischen freigegeben, kein Fehler
		}
		if err != nil {
			state.Error = err.Error()
			a.log.note(true, "Neey %s: %v", ref.MAC, err)
		}
		a.mu.Lock()
		if a.generation == gen {
			// Wurde waehrenddessen geschrieben, gelten dessen Einstellungen.
			latest := a.balancers[ref.MAC]
			state.Link = latest.Link
			if latest.settingsAt.After(state.settingsAt) {
				state.Info, state.Settings, state.settingsAt = latest.Info, latest.Settings, latest.settingsAt
				state.newLayout, state.raw = latest.newLayout, latest.raw
			}
			a.balancers[ref.MAC] = &state
		}
		a.mu.Unlock()
	}
	// In kurzen Schritten warten, damit neue Einstellungen sofort greifen und
	// ein Ausfall des Gateways bald auffaellt.
	checked := time.Now()
	for time.Since(started) < time.Duration(cfg.NeeySeconds)*time.Second && ctx.Err() == nil {
		if time.Since(checked) > 5*time.Second {
			if !a.checkGateway(ctx, ble, gen) {
				break
			}
			checked = time.Now()
		}
		time.Sleep(200 * time.Millisecond)
		a.mu.Lock()
		changed := a.generation != gen
		a.mu.Unlock()
		if changed {
			break
		}
	}
	return 0
}

// checkGateway holt den Status des Gateways und meldet, ob es erreichbar ist
// und die Konfiguration noch gilt.
func (a *App) checkGateway(ctx context.Context, ble *gateway.BLE, gen int) bool {
	info, err := ble.Info(ctx)
	held := ble.Held()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.generation != gen {
		return false
	}
	if err != nil {
		if a.gwErr != err.Error() {
			a.log.note(true, "ESP32: %v", err)
		}
		a.gwErr = err.Error()
		return false
	}
	if restarted(a.gwInfo, info) {
		a.log.note(true, "ESP32 wurde neu gestartet: %s", describeGateway(info))
	} else if a.gwErr != "" || a.gwInfo == nil {
		a.log.note(true, "ESP32 verbunden: %s", describeGateway(info))
	}
	a.noteLinks(info, held)
	a.gwInfo, a.gwErr = info, ""
	if a.cfg.GatewayPaired && info["hello"] == "-" && time.Since(a.helloTested) > time.Minute {
		a.helloTested = time.Now()
		go a.testHello()
	}
	return true
}

func readNeey(ctx context.Context, ble *gateway.BLE, ref BalancerRef, state *BalancerState) error {
	return ble.Session(ctx, ref.MAC, ref.Type, func(s *gateway.Session) error {
		// Einstellungen aendern sich selten: beim ersten Mal und alle 10 Minuten.
		if state.Settings == nil || time.Since(state.settingsAt) > 10*time.Minute {
			if err := readNeeySettings(s, state); err != nil {
				return err
			}
		}
		f, err := askNeey(s, neey.CmdCellInfo)
		if err != nil {
			return fmt.Errorf("Messwerte: %w", err)
		}
		cells, err := neey.DecodeCells(f, state.newLayout)
		if err != nil {
			return err
		}
		now := time.Now()
		state.Cells, state.Updated = &cells, &now
		return nil
	})
}

func readNeeySettings(s *gateway.Session, state *BalancerState) error {
	f, err := askNeey(s, neey.CmdDeviceInfo)
	if err != nil {
		return fmt.Errorf("Geräteinfo: %w", err)
	}
	info, err := neey.DecodeInfo(f)
	if err != nil {
		return err
	}
	if f, err = askNeey(s, neey.CmdSettings); err != nil {
		return fmt.Errorf("Einstellungen: %w", err)
	}
	settings, newLayout, err := neey.DecodeSettings(f)
	if err != nil {
		return err
	}
	state.Info, state.Settings, state.newLayout, state.settingsAt = &info, &settings, newLayout, time.Now()
	state.raw = hex.EncodeToString(f)
	return nil
}

func askNeey(s *gateway.Session, command byte) ([]byte, error) {
	req, err := neey.Request(command)
	if err != nil {
		return nil, err
	}
	return exchangeNeey(s, req, func(f []byte) bool { return f[4] == command })
}

func exchangeNeey(s *gateway.Session, req []byte, wanted func([]byte) bool) ([]byte, error) {
	var assembler neey.Assembler
	var found []byte
	// Laenger als die 10 Sekunden, nach denen der ESP32 einen Abriss feststellt.
	err := s.Exchange(req, 11*time.Second, func(chunk []byte) bool {
		for _, f := range assembler.Add(chunk) {
			if wanted(f) {
				found = f
			}
		}
		return found != nil
	})
	return found, err
}

var errNoPins = errors.New("am ESP32 sind die RS485-Pins noch nicht eingestellt")

// noPins meldet, dass der RS485-Anschluss des ESP32 aus ist, weil noch niemand
// die Pins eingetragen hat (ab Firmware 0.3.1). Der Aufrufer haelt a.mu.
func (a *App) noPins() bool { return a.gwInfo["rs485"] == "0" }

var errBusy = errors.New("es läuft bereits ein Vorgang")

// ready prueft, ob ein Vorgang am RS485 beginnen darf. Der Aufrufer haelt a.mu.
func (a *App) ready() error {
	switch {
	case a.busy != "":
		return errBusy
	case a.paused:
		return errors.New("die RS485-Abfrage ist pausiert, bitte zuerst fortsetzen")
	case a.cfg.Gateway == "":
		return errors.New("bitte zuerst die Adresse des Gateways speichern")
	case a.noPins():
		return errNoPins
	}
	return nil
}

// exclusive haelt die regelmaessige BMS-Abfrage an, solange work laeuft.
func (a *App) exclusive(what string, work func(cfg Config, bus *gateway.RS485) error) error {
	a.mu.Lock()
	if err := a.ready(); err != nil {
		a.mu.Unlock()
		return err
	}
	a.busy = what
	a.mu.Unlock()
	defer a.setBusy("")
	a.busMu.Lock()
	defer a.busMu.Unlock()
	a.mu.Lock()
	cfg, bus := a.cfg, a.rs485
	a.mu.Unlock()
	return work(cfg, bus)
}

func (a *App) setBusy(what string) {
	a.mu.Lock()
	a.busy = what
	a.mu.Unlock()
}

// Found ist das Ergebnis der BMS-Suche.
type Found struct {
	Driver    string `json:"driver"`
	Name      string `json:"name"`
	Addresses []int  `json:"addresses"`
	Packs     []int  `json:"packs"`
}

// FindBMS probiert alle Adressen durch: mit dem Protokoll driverID oder, wenn
// es leer ist, mit denen aus bms.AutoDrivers.
func (a *App) FindBMS(ctx context.Context, driverID string) (Found, error) {
	var result Found
	drivers := bms.AutoDrivers
	if driverID != "" {
		d := bms.ByID(driverID)
		if d == nil {
			return result, fmt.Errorf("BMS-Protokoll %q ist unbekannt", driverID)
		}
		drivers = []bms.Driver{d}
	}
	hint := fmt.Sprintf("Bitte Verkabelung (A/B), Pins und Baudrate (%d) im ESP32 prüfen", drivers[0].Baud())
	err := a.exclusive("BMS-Suche", func(_ Config, bus *gateway.RS485) error {
		var last error
		for _, d := range drivers {
			seen := map[int]bool{}
			f := Found{Driver: d.ID(), Name: d.Name()}
			for _, address := range d.Addresses() {
				a.setBusy(fmt.Sprintf("BMS-Suche: %s, Adresse %d", d.Name(), address))
				packs, err := d.Read(ctx, bus, address)
				a.debug.result(fmt.Sprintf("BMS-Suche %s, Adresse %d", d.ID(), address), packs, err)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					if !errors.Is(err, gateway.ErrTimeout) {
						last = fmt.Errorf("%s, Adresse %d: %w", d.Name(), address, err)
					}
					continue
				}
				added := false
				for _, p := range packs {
					if !seen[p.Address] {
						seen[p.Address], added = true, true
						f.Packs = append(f.Packs, p.Address)
					}
				}
				if added {
					f.Addresses = append(f.Addresses, address)
				}
			}
			if len(f.Addresses) > 0 {
				sort.Ints(f.Packs)
				result = f
				return nil
			}
		}
		if last != nil {
			return fmt.Errorf("kein BMS erkannt. Letzter Fehler: %w. %s", last, hint)
		}
		return errors.New("kein BMS hat geantwortet. " + hint)
	})
	return result, err
}

// FindNeey sucht Bluetooth-Geraete.
func (a *App) FindNeey(ctx context.Context) ([]gateway.Device, error) {
	a.mu.Lock()
	host, ble := a.cfg.Gateway, a.ble
	a.mu.Unlock()
	if host == "" {
		return nil, errors.New("bitte zuerst die Adresse des Gateways speichern")
	}
	return ble.Scan(ctx, 8)
}
