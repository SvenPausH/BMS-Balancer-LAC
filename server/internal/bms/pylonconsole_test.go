package bms

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Kopfzeilen und Werte aus veroeffentlichten Ausgaben: neuere Firmware am
// US5000 (Fehlermeldung zu pylontech-console), aeltere am US2000. Die Zeilen
// drumherum (Echo, @, Ende) sind nach der ESPHome-Komponente nachgebaut.
const (
	pwrNew = "Power Volt   Curr   Tempr  Tlow   Tlow.Id  Thigh  Thigh.Id Vlow   Vlow.Id  Vhigh  Vhigh.Id Base.St  Volt.St  Curr.St  Temp.St  Coulomb  Time                 B.V.St   B.T.St   MosTempr M.T.St   SysAlarm.St\r\n" +
		"1     49423  0      21600  19300  8        19700  0        3294   0        3295   1        Idle     Normal   Normal   Normal   60%      2026-10-12 19:36:03  Normal   Normal   21500    Normal   Normal\r\n" +
		"2     49423  0      20800  18600  8        19000  0        3294   0        3295   1        Idle     Normal   Normal   Normal   60%      2026-10-12 19:33:10  Normal   Normal   20600    Normal   Normal\r\n" +
		"3     -      -      -      -      -        -      -        -      -        -      -        Absent   -        -        -        -        -                    -        -        -        -        -\r\n"
	pwrOld = "Power Volt   Curr   Tempr  Tlow   Thigh  Vlow   Vhigh  Base.St  Volt.St  Curr.St  Temp.St  Coulomb  Time                 B.V.St   B.T.St\r\n" +
		"1     51345  -914   36000  34000  35000  3421   3424   Dischg   OV       Normal   Normal   52%      2025-03-09 19:11:40  Normal   Normal\r\n"
	batHead = "Battery  Volt     Curr     Tempr    Base State   Volt. State  Curr. State  Temp. State  SOC          Coulomb      BAL\r\n"
)

func console(command, body string) string {
	return command + "\r\n@\r\n" + body + "Command completed successfully\r\n$$\r\n\r\npylon>"
}

func batTable(mv, cells int, special string) string {
	s := batHead
	for i := 0; i < cells; i++ {
		mah, bal := 60020, "N"
		if special != "" && i == 4 {
			mah, bal = 59000, special
		}
		s += fmt.Sprintf("%-8d %-8d 0        19700    Idle         Normal       Normal       Normal       60%%          %d mAH    %s\r\n", i, mv, mah, bal)
	}
	return s
}

// consoleBus prueft zugleich, dass keine angefangene Antwort genommen wird.
func consoleBus(t *testing.T, answers map[string]string) queryFunc {
	return func(request []byte, extract func([]byte) []byte) ([]byte, error) {
		answer, ok := answers[strings.TrimSpace(string(request))]
		if !ok {
			return nil, errSilent
		}
		end := strings.LastIndex(answer, "$$")
		for n := 0; n <= end; n += 7 {
			if extract([]byte(answer[:n])) != nil {
				t.Errorf("angefangene Antwort auf %q angenommen", request)
			}
		}
		if got := extract([]byte("\r\npylon>" + answer)); got != nil {
			return got, nil
		}
		return nil, errSilent
	}
}

type queryFunc func(request []byte, extract func([]byte) []byte) ([]byte, error)

func (f queryFunc) Query(_ context.Context, request []byte, extract func([]byte) []byte) ([]byte, error) {
	return f(request, extract)
}

func TestPylontechConsole(t *testing.T) {
	packs, err := PylontechConsole{}.Read(context.Background(), consoleBus(t, map[string]string{
		"pwr":    console("pwr", pwrNew),
		"bat 1":  console("bat 1", batTable(3294, 15, "")),
		"bat 2":  console("bat 2", batTable(3295, 15, "Y")),
		"stat 1": console("stat 1", "Device address           1\r\nCYCLE Times     :       12\r\nLifeAlarm Times :        0\r\n"),
	}), 0xFF)
	if err != nil || len(packs) != 2 || packs[0].Address != 1 || packs[1].Address != 2 {
		t.Fatal(err, packs)
	}
	check(t, packs[0], 49.423, 0, 60, 60.02, 0, 12, 15, 3.294, 21.6, 19.3, 19.7, 21.5)
	quiet(t, packs[0])
	check(t, packs[1], 49.423, 0, 60, 59, 0, 0, 15, 3.295, 20.8, 18.6, 19, 20.6)
	if !slices.Equal(packs[1].Balancing, []int{5}) {
		t.Error(packs[1].Balancing)
	}
}

func TestPylontechConsoleOldFirmware(t *testing.T) {
	bat := strings.ReplaceAll(strings.ReplaceAll(batTable(3423, 15, ""), " N\r", "\r"), "BAL", "")
	packs, err := PylontechConsole{}.Read(context.Background(), consoleBus(t, map[string]string{
		"pwr": console("pwr", pwrOld), "bat 1": console("bat 1", bat)}), 0xFF)
	if err != nil || len(packs) != 1 {
		t.Fatal(err, packs)
	}
	check(t, packs[0], 51.345, -0.914, 52, 60.02, 0, 0, 15, 3.423, 36, 34, 35)
	if !slices.Equal(packs[0].Warnings, []string{"Spannung: OV"}) {
		t.Error(packs[0].Warnings)
	}
}

// Ohne Pruefsumme muessen verlorene Zeichen am Aufbau auffallen.
func TestPylontechConsoleBroken(t *testing.T) {
	bat := batTable(3294, 15, "")
	for name, c := range map[string][2]string{
		"Spalte fehlt":           {strings.Replace(pwrNew, " Idle ", " ", 1), bat},
		"Wert unlesbar":          {strings.Replace(pwrNew, "49423", "49x23", 1), bat},
		"Akku doppelt":           {strings.Replace(pwrNew, "\n2 ", "\n1 ", 1), bat},
		"ohne Kopf":              {pwrNew[strings.Index(pwrNew, "\n")+1:], bat},
		"kein Akku":              {pwrNew[:strings.Index(pwrNew, "\n")+1], bat},
		"Zelle fehlt":            {pwrNew, strings.Replace(bat, "\n7 ", "\nx ", 1)},
		"letzte Zellen fehlen":   {pwrNew, batTable(3294, 13, "")},
		"Zellspannung verkürzt":  {pwrNew, strings.Replace(bat, "3294", "329", 1)},
		"unbekannter Befehl":     {"Unknown command\r\n", bat},
		"Zellen: unbek. Antwort": {pwrNew, "Invalid command\r\n"},
	} {
		if packs, err := (PylontechConsole{}).Read(context.Background(), consoleBus(t, map[string]string{
			"pwr": console("pwr", c[0]), "bat 1": console("bat 1", c[1]), "bat 2": console("bat 2", bat)}), 0xFF); err == nil {
			t.Errorf("%s angenommen: %+v", name, packs)
		}
	}
	// Die verspaetete Antwort auf einen anderen Befehl zaehlt nicht.
	if pylonReply([]byte(console("bat 1", bat)), []byte("bat 2\n")) != nil || pylonReply([]byte(console("bat 12", bat)), []byte("bat 1\n")) != nil {
		t.Error("Antwort eines anderen Akkus angenommen")
	}
}

func TestPylontechConsoleOnlyReads(t *testing.T) {
	for _, name := range []string{"shut", "trst", "updata", "time", "login", "bat 1\nshut", "", "PWR", "data"} {
		for pack := -1; pack < 20; pack++ {
			if _, err := pylonCommand(name, pack); err == nil {
				t.Errorf("Befehl %q %d erlaubt", name, pack)
			}
		}
	}
	for _, pack := range []int{-1, 0, 17} {
		if _, err := pylonCommand("bat", pack); err == nil {
			t.Errorf("Akku %d erlaubt", pack)
		}
	}
}

func TestRedactPylontechConsole(t *testing.T) {
	plain := func(s string) string { return strings.TrimSpace(fmt.Sprintf("% X", s)) }
	if s := console("pwr", pwrNew); Redact([]byte(s)) != plain(s) {
		t.Error("Messwerte sind verdeckt")
	}
	if got := Redact([]byte("Barcode : PPTBH0123456789\r\n")); strings.Contains(got, plain("0123")) || !strings.Contains(got, plain("Barcode")) {
		t.Error(got)
	}
}
