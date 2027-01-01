package bms

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// PylontechConsole liest dieselben Akkus wie Pylontech ueber den Anschluss
// "Console". Das ist RS232 mit Textbefehlen; am Hauptakku antworten alle Akkus.
// RS485 und CAN bleiben so fuer den Wechselrichter frei. Aufbau der Tabellen
// nach veroeffentlichten Ausgaben, siehe LIZENZEN.md.
type PylontechConsole struct{}

func (PylontechConsole) ID() string                                       { return "pylontech-console" }
func (PylontechConsole) Name() string                                     { return "Pylontech über Console (US5000 und andere)" }
func (PylontechConsole) Baud() int                                        { return 115200 }
func (PylontechConsole) Tested() bool                                     { return false }
func (PylontechConsole) ReadSettings(context.Context, Bus, int) []Setting { return nil }

// Addresses: Der Hauptakku antwortet fuer alle gemeinsam.
func (PylontechConsole) Addresses() []int { return []int{0xFF} }

// pylonCommand laesst nur drei Anzeigebefehle durch. Die Konsole kennt auch
// welche zum Abschalten, Neustarten, Uhrstellen und Aktualisieren.
func pylonCommand(name string, pack int) ([]byte, error) {
	switch {
	case name == "pwr" && pack == 0:
		return []byte("pwr\n"), nil
	case (name == "bat" || name == "stat") && pack >= 1 && pack <= 16:
		return fmt.Appendf(nil, "%s %d\n", name, pack), nil
	}
	return nil, fmt.Errorf("Befehl %q ist nicht zum Lesen und gesperrt", name)
}

// pylonReply liefert alles, sobald hinter dem Echo des Befehls die Zeile "$$"
// steht. Ohne Echo koennte es die verspaetete Antwort auf den vorigen sein.
func pylonReply(buf, request []byte) []byte {
	if _, reply, ok := pylonText(buf, request); ok && pylonEnd.MatchString(reply) {
		return buf
	}
	return nil
}

var (
	pylonEnd = regexp.MustCompile(`(?m)^\s*\$\$\s*$`)
	// pylonWords sind lange Woerter der Konsole, die im Debug lesbar bleiben.
	pylonWords  = regexp.MustCompile(`\b(MosTempr|SysAlarm|LifeAlarm|completed|successfully)\b`)
	pylonCycles = regexp.MustCompile(`(?mi)^\s*CYCLE Times\s*:\s*(\d+)\s*$`)
)

func pylonText(buf, request []byte) (before, reply string, ok bool) {
	text := strings.ReplaceAll(string(buf), "\r", "\n")
	return strings.Cut(text, string(request)) // endet mit \n, "bat 1" ist also nicht "bat 10"
}

func consoleQuery(ctx context.Context, bus Bus, name string, pack int) ([]string, error) {
	req, err := pylonCommand(name, pack)
	if err != nil {
		return nil, err
	}
	f, err := bus.Query(ctx, req, func(buf []byte) []byte { return pylonReply(buf, req) })
	if err != nil {
		return nil, err
	}
	_, reply, _ := pylonText(f, req)
	return strings.Split(reply[:pylonEnd.FindStringIndex(reply)[0]], "\n"), nil
}

func (PylontechConsole) Read(ctx context.Context, bus Bus, _ int) ([]Pack, error) {
	lines, err := consoleQuery(ctx, bus, "pwr", 0)
	if err != nil {
		return nil, err
	}
	packs, err := consolePower(lines)
	if err != nil {
		return nil, fmt.Errorf("Messwerte: %w", err)
	}
	for i := range packs {
		p := &packs[i]
		if lines, err = consoleQuery(ctx, bus, "bat", p.Address); err == nil {
			err = consoleCells(lines, p)
		}
		if err != nil {
			return nil, fmt.Errorf("Zellen von Akku %d: %w", p.Address, err)
		}
		// Die Zyklen sind kein Grund, alle anderen Werte zu verwerfen.
		if lines, err = consoleQuery(ctx, bus, "stat", p.Address); err == nil {
			if m := pylonCycles.FindStringSubmatch(strings.Join(lines, "\n")); m != nil {
				p.Cycles, _ = strconv.Atoi(m[1])
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return packs, nil
}

// consoleTable sucht die Kopfzeile, die mit first beginnt, und liefert sie und
// alle folgenden Zeilen, die mit einer Zahl anfangen.
func consoleTable(lines []string, first string) (head []string, rows [][]string) {
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if f[0] == first {
			head, rows = f, nil
		} else if _, err := strconv.Atoi(f[0]); err == nil && head != nil {
			rows = append(rows, f)
		}
	}
	return head, rows
}

// consolePower wertet "pwr" aus. Neuere Firmware hat mehr Spalten, deshalb
// zaehlt die Kopfzeile. Die Konsole sendet keine Pruefsumme: Eine Zeile, die
// nicht genau zum Kopf passt, macht die ganze Antwort ungueltig.
func consolePower(lines []string) ([]Pack, error) {
	head, rows := consoleTable(lines, "Power")
	if head == nil {
		return nil, errors.New("Tabelle fehlt")
	}
	var packs []Pack
	for _, row := range rows {
		if slices.Contains(row, "Absent") {
			continue
		}
		if i := slices.Index(head, "Time"); i >= 0 && len(row) == len(head)+1 { // Datum und Uhrzeit
			row = slices.Concat(row[:i], []string{row[i] + " " + row[i+1]}, row[i+2:])
		}
		if len(row) != len(head) {
			return nil, fmt.Errorf("Zeile von Akku %s ist unvollständig", row[0])
		}
		value := map[string]string{}
		for i, name := range head {
			value[name] = row[i]
		}
		var bad error
		number := func(name string) float64 {
			v, err := strconv.Atoi(strings.TrimSuffix(value[name], "%"))
			if err != nil {
				bad = fmt.Errorf("Akku %s: %s fehlt oder ist unlesbar", row[0], name)
			}
			return float64(v)
		}
		p := Pack{Address: int(number("Power")), Voltage: number("Volt") / 1000, Current: number("Curr") / 1000, SOC: number("Coulomb")}
		for _, t := range [][2]string{{"Tempr", "BMS"}, {"Tlow", "Zellen (kälteste)"}, {"Thigh", "Zellen (wärmste)"}, {"MosTempr", "MOSFET"}} {
			if v := value[t[0]]; v != "" && v != "-" {
				p.Temps = append(p.Temps, Temp{t[1], round(number(t[0])/1000, 1)})
			}
		}
		if bad != nil {
			return nil, bad
		}
		if p.Address < 1 || p.Address > 16 || p.SOC < 0 || p.SOC > 100 ||
			slices.ContainsFunc(packs, func(o Pack) bool { return o.Address == p.Address }) {
			return nil, fmt.Errorf("Zeile von Akku %s ist unglaubwürdig", row[0])
		}
		// Die Woerter fuer Stoerungen sind nicht dokumentiert, deshalb stehen sie
		// so da, wie das BMS sie nennt.
		for _, s := range [][2]string{{"Volt.St", "Spannung"}, {"Curr.St", "Strom"}, {"Temp.St", "Temperatur"}, {"B.V.St", "Zellspannung"},
			{"B.T.St", "Zelltemperatur"}, {"M.T.St", "MOSFET-Temperatur"}, {"SysAlarm.St", "System"}} {
			if v := value[s[0]]; v != "" && v != "-" && v != "Normal" {
				p.Warnings = append(p.Warnings, s[1]+": "+v)
			}
		}
		switch v := value["Base.St"]; v {
		case "Charge", "Dischg", "Idle", "":
		case "Balance":
			p.BalancerActive = ptr(true)
		default:
			p.Warnings = append(p.Warnings, "Zustand: "+v)
		}
		packs = append(packs, p)
	}
	if packs == nil {
		return nil, errors.New("kein Akku in der Tabelle")
	}
	return packs, nil
}

// consoleCells wertet "bat" aus: Nummer ab 0, Spannung in mV, Strom,
// Temperatur, vier Zustaende, je nach Firmware Ladestand, Kapazitaet in mAh
// und ob die Zelle ausgeglichen wird.
func consoleCells(lines []string, p *Pack) error {
	_, rows := consoleTable(lines, "Battery")
	if len(rows) == 0 {
		return errors.New("Tabelle fehlt")
	}
	sum, lowest := 0.0, math.Inf(1)
	for i, row := range rows {
		if row[0] != strconv.Itoa(i) || len(row) < 9 {
			return fmt.Errorf("Zeile von Zelle %d fehlt oder ist unvollständig", i+1)
		}
		mv, err := strconv.Atoi(row[1])
		if err != nil {
			return fmt.Errorf("Spannung von Zelle %d ist unlesbar", i+1)
		}
		p.Cells = append(p.Cells, float64(mv)/1000)
		sum += float64(mv) / 1000
		if at := slices.IndexFunc(row, func(s string) bool { return strings.EqualFold(s, "mAH") }); at > 0 {
			if mah, err := strconv.Atoi(row[at-1]); err == nil {
				lowest = min(lowest, float64(mah)/1000)
			}
		}
		if row[len(row)-1] == "Y" {
			p.Balancing = append(p.Balancing, i+1)
		}
	}
	if math.Abs(sum-p.Voltage) > p.Voltage/20 {
		return errors.New("Zellspannungen passen nicht zur Akkuspannung")
	}
	if !math.IsInf(lowest, 1) { // die leerste Zelle begrenzt den Akku
		p.Remaining = lowest
	}
	return nil
}
