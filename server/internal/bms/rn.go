package bms

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// RN ist das Gobel-Power-RN-Protokoll (RN150), binaer mit Kopf 37 45.
// Quelle: github.com/fancyui/Gobel-Power-RN-BMS-RS485-ModBus
type RN struct{}

func (RN) ID() string   { return "rn" }
func (RN) Name() string { return "Gobel RN (RN150)" }

// Addresses sind 0 (einzelner Akku, so in der Gobel-Software) bis 16, dazu
// 0xFF: alle Akkus antworten gesammelt.
func (RN) Addresses() []int {
	a := make([]int, 0, 18)
	for i := 0; i <= 16; i++ {
		a = append(a, i)
	}
	return append(a, 0xFF)
}

// rnReadCommands sind die einzigen Befehle, die gesendet werden duerfen. Alle
// Schreibbefehle (A2, A8, C1, C3, C9, D1) fehlen absichtlich.
var rnReadCommands = map[byte]bool{
	0xA0: true, 0xA1: true, 0xA3: true, 0xB0: true, 0xB1: true,
	0xC0: true, 0xC2: true, 0xC8: true, 0xD0: true, 0xE0: true,
}

func rnChecksum(b []byte) uint16 {
	var sum uint16
	for _, v := range b {
		sum += uint16(v)
	}
	return -sum
}

func rnLength(n int) uint16 {
	sum := (n>>8 + n>>4&15 + n&15) & 15
	return uint16((16-sum)&15)<<12 | uint16(n)
}

// rnRequest baut eine Leseanfrage. cid3 = 0 bedeutet: ohne INFO-Feld.
func rnRequest(address int, cid2, cid3 byte) ([]byte, error) {
	if !rnReadCommands[cid2] {
		return nil, fmt.Errorf("Befehl %02X ist kein Lesebefehl und gesperrt", cid2)
	}
	var info []byte
	if cid3 != 0 {
		info = []byte{cid2, cid3, 0xC5, 0x5C}
	}
	l := rnLength(len(info))
	f := []byte{0x37, 0x45, 0x11, byte(address), 0x46, cid2, byte(l >> 8), byte(l)}
	f = append(f, info...)
	sum := rnChecksum(f[2:])
	return append(f, byte(sum>>8), byte(sum), 0x0D), nil
}

// rnExtract sucht im Puffer eine vollstaendige Antwort mit gueltiger Pruefsumme.
func rnExtract(buf []byte) []byte {
	for {
		i := bytes.Index(buf, []byte{0x37, 0x45})
		if i < 0 || len(buf)-i < 11 {
			return nil
		}
		buf = buf[i:]
		length := uint16(buf[6])<<8 | uint16(buf[7])
		n := int(length & 0x0FFF)
		if length == rnLength(n) {
			end := 8 + n + 3
			if len(buf) < end {
				return nil
			}
			sum := uint16(buf[end-3])<<8 | uint16(buf[end-2])
			if buf[end-1] == 0x0D && sum == rnChecksum(buf[2:end-3]) {
				return buf[:end]
			}
		}
		buf = buf[2:]
	}
}

// rnAnswer sucht die Antwort auf eine bestimmte Anfrage. Die Akkus reden auf
// demselben Bus auch untereinander. Deren Anfragen sehen aus wie Antworten, nur
// steht an der Stelle des Rueckgabewerts der Befehl (ab A0), zum Beispiel E0:
// "Anzahl paralleler Akkus lesen".
func rnAnswer(buf []byte, address int, cid2, cid3 byte) []byte {
	for {
		f, _, rest := nextFrame(buf)
		if f == nil || rnMatches(f, address, cid2, cid3) {
			return f
		}
		buf = rest
	}
}

// nextFrame liefert die naechste gueltige Nachricht, die Zahl der Bytes davor
// und den Rest danach.
func nextFrame(buf []byte) (f []byte, skipped int, rest []byte) {
	if f = rnExtract(buf); f == nil {
		return nil, 0, buf
	}
	skipped = bytes.Index(buf, f)
	return f, skipped, buf[skipped+len(f):]
}

// DescribeTraffic benennt alle gueltigen RN-Nachrichten in buf und zaehlt die
// Bytes, die zu keiner gehoeren.
func DescribeTraffic(buf []byte) (messages []string, garbled int) {
	for {
		f, skipped, rest := nextFrame(buf)
		if f == nil {
			return messages, garbled + len(buf)
		}
		garbled += skipped
		messages = append(messages, describe(f))
		buf = rest
	}
}

func rnMatches(f []byte, address int, cid2, cid3 byte) bool {
	if f[5] != 0 {
		return f[5] < 0xA0
	}
	info := f[8 : len(f)-3]
	if len(info) < 2 || info[0] != cid2 || info[1] != cid3 {
		return false
	}
	// Messwerte und Warnungen nennen den Akku: 0 und 0xFF stehen fuer mehrere.
	if (cid2 == 0xB0 || cid2 == 0xB1) && address != 0 && address != 0xFF && len(info) > 5 {
		return int(info[5]) == address
	}
	return true
}

var rnReturnCodes = map[byte]string{
	0x01: "Version falsch", 0x02: "Prüfsumme falsch", 0x03: "Längenprüfsumme falsch",
	0x04: "Befehl unbekannt", 0x05: "Befehlsformat falsch", 0x06: "Daten ungültig",
	0x90: "Adresse falsch", 0x91: "Kommunikationsfehler",
}

// rnQuery sendet eine Leseanfrage und liefert die Nutzdaten ohne INFO-Kopf und CRC32.
func rnQuery(ctx context.Context, bus Bus, address int, cid2, cid3 byte) ([]byte, error) {
	req, err := rnRequest(address, cid2, cid3)
	if err != nil {
		return nil, err
	}
	resp, err := bus.Query(ctx, req, func(buf []byte) []byte { return rnAnswer(buf, address, cid2, cid3) })
	if err != nil {
		return nil, err
	}
	return rnPayload(resp, cid2, cid3)
}

func rnPayload(resp []byte, cid2, cid3 byte) ([]byte, error) {
	if rtn := resp[5]; rtn != 0 {
		text := rnReturnCodes[rtn]
		if text == "" {
			text = "unbekannt"
		}
		return nil, fmt.Errorf("BMS meldet Fehler %02X (%s)", rtn, text)
	}
	info := resp[8 : len(resp)-3]
	if len(info) < 8 {
		return nil, errShort
	}
	if info[0] != cid2 || info[1] != cid3 {
		return nil, fmt.Errorf("Antwort gehört zu Befehl %02X/%02X statt %02X/%02X", info[0], info[1], cid2, cid3)
	}
	// Die CRC32 am Ende wird nicht geprueft: laut BSC-Quelltext gibt es damit
	// bei Gobel ein Problem. Die Pruefsumme des Rahmens ist bereits geprueft.
	return info[4 : len(info)-4], nil
}

func (RN) Read(ctx context.Context, bus Bus, address int) ([]Pack, error) {
	data, err := rnQuery(ctx, bus, address, 0xB0, 0)
	if err != nil {
		return nil, err
	}
	packs, err := rnAnalog(data)
	if err != nil {
		return nil, fmt.Errorf("Messwerte: %w", err)
	}
	data, err = rnQuery(ctx, bus, address, 0xB1, 0)
	if err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	if err := rnWarnings(data, packs); err != nil {
		return nil, fmt.Errorf("Warnungen: %w", err)
	}
	return packs, nil
}

func rnAnalog(data []byte) ([]Pack, error) {
	r := &reader{b: data}
	n := r.u8()
	packs := make([]Pack, 0, n)
	for i := 0; i < n && r.err == nil; i++ {
		var p Pack
		p.Address = r.u8()
		p.Current = float64(r.i16()) / 100
		p.Voltage = float64(r.u32()) / 1000
		p.Remaining = float64(r.u16()) / 100
		r.u8() // immer 05: Anzahl der folgenden Werte
		p.Full = float64(r.u16()) / 100
		p.Design = float64(r.u16()) / 100
		p.Cycles = r.u16()
		p.SOC = float64(r.u8())
		p.SOH = ptr(float64(r.u8()))
		r.u8() // Anzahl parallel
		r.u8() // Slave-Adresse
		for c := r.u8(); c > 0 && r.err == nil; c-- {
			p.Cells = append(p.Cells, float64(r.u16())/1000)
		}
		for _, name := range []string{"Zellen", "MOSFET", "Umgebung"} {
			count := r.u8()
			for t := 1; t <= count && r.err == nil; t++ {
				label := name
				if count > 1 {
					label = fmt.Sprintf("%s %d", name, t)
				}
				p.Temps = append(p.Temps, Temp{label, r.temp()})
			}
		}
		packs = append(packs, p)
	}
	if r.err == nil && n == 0 {
		return nil, fmt.Errorf("keine Akkus in der Antwort")
	}
	return packs, r.err
}

var rnProtection = [3][8]string{
	{"Zelle Überspannung", "Zelle Unterspannung", "Akku Überspannung", "Akku Unterspannung",
		"Ladestrom zu hoch", "Entladestrom zu hoch", "Kurzschluss", "Ladegerät-Spannung zu hoch"},
	{"Laden: Übertemperatur", "Entladen: Übertemperatur", "Laden: Untertemperatur", "Entladen: Untertemperatur",
		"MOSFET Übertemperatur", "Umgebung zu warm", "Umgebung zu kalt", ""},
	{"Ladestand niedrig", "Temperaturunterschied zu hoch"},
}

func rnWarnings(data []byte, packs []Pack) error {
	r := &reader{b: data}
	n := r.u8()
	for i := 0; i < n && r.err == nil; i++ {
		address := r.u8()
		var warn, prot []string
		groups := []string{"Zelle %d Spannung", "Zelltemperatur %d", "Umgebungstemperatur %d", "MOSFET-Temperatur %d"}
		for _, format := range groups {
			count := r.u8()
			for c := 1; c <= count && r.err == nil; c++ {
				warn = append(warn, warningText(fmt.Sprintf(format, c), r.u8())...)
			}
		}
		for _, what := range []string{"Ladestrom", "Akkuspannung", "Entladestrom"} {
			warn = append(warn, warningText(what, r.u8())...)
		}
		protection := r.take(4)
		function := r.take(4)
		r.take(4) // Betriebszustand, nicht dokumentiert
		fault := r.take(4)
		r.take(4) // Warnzustand, nicht dokumentiert
		balance := r.take(4)
		r.take(4) // zweiter Balancing-Zustand
		r.take(2) // Wechselrichter-Status
		maxCharge, maxDischarge := r.u16(), r.u16()
		if r.err != nil {
			break
		}
		for b := range rnProtection {
			prot = append(prot, bitNames(protection[b], rnProtection[b])...)
		}
		if fault[0]|fault[1]|fault[2]|fault[3] != 0 {
			prot = append(prot, "Störungscode "+strings.ToUpper(hex.EncodeToString(fault)))
		}
		for p := range packs {
			if packs[p].Address != address {
				continue
			}
			packs[p].Warnings, packs[p].Protections = warn, prot
			packs[p].ChargeMOS = ptr(function[1]&1 != 0)
			packs[p].DischMOS = ptr(function[1]&2 != 0)
			packs[p].MaxCharge = ptr(float64(maxCharge) / 10)
			packs[p].MaxDisch = ptr(float64(maxDischarge) / 10)
			for c := range packs[p].Cells {
				if c < 32 && balance[c/8]&(1<<(c%8)) != 0 {
					packs[p].Balancing = append(packs[p].Balancing, c+1)
				}
			}
		}
	}
	return r.err
}

// rnSettings sind alle lesbaren Bloecke. fields nennt die Felder in der
// Reihenfolge der Gobel-Software. Die Rohdaten koennen weitere, dort nicht
// gezeigte Felder enthalten, deshalb werden sie nicht danach zerlegt.
var rnSettings = []struct {
	cid2, cid3 byte
	name       string
	fields     string
}{
	{0xA0, 0, "Protokollversion", ""},
	{0xA1, 0, "Seriennummer", ""},
	{0xA3, 0, "Produktinfo", ""},
	{0xC0, 0x01, "Zelle Überspannung", ""},
	{0xC0, 0x02, "Zelle Unterspannung", ""},
	{0xC0, 0x03, "Zelle Ausfallspannung", "obere Spannung, untere Spannung"},
	{0xC0, 0x04, "Akku Überspannung", "Alarm, Schutz, Verzögerung, Rückkehr, Freigabestrom"},
	{0xC0, 0x05, "Akku Unterspannung", "Alarm, Schutz, Verzögerung, Rückkehr, Freigabestrom"},
	{0xC0, 0x06, "Ladestrom", "Alarm, Schutz, Verzögerung, automatische Freigabe, Sperrversuche, Freigabestrom"},
	{0xC0, 0x07, "Entladestrom", "Alarm, Schutz 1.1 mit Verzögerung, Schutz 1.2 mit Verzögerung, automatische Freigabe, Sperrversuche, Freigabestrom"},
	{0xC0, 0x08, "Kurzschluss", "Schutz 2 mit Verzögerung, Kurzschlussstrom mit Verzögerung, automatische Freigabe, Sperrversuche, Freigabestrom"},
	{0xC0, 0x09, "Temperatur Laden", "Übertemperatur und Untertemperatur je Alarm, Schutz, Rückkehr"},
	{0xC0, 0x0A, "Temperatur Entladen", "Übertemperatur und Untertemperatur je Alarm, Schutz, Rückkehr"},
	{0xC0, 0x0B, "Umgebungstemperatur", "Übertemperatur und Untertemperatur je Alarm, Schutz, Rückkehr"},
	{0xC0, 0x0C, "MOSFET-Temperatur", "für Laden und Entladen je Alarm, Schutz, Rückkehr"},
	{0xC0, 0x0D, "Heizfolie", "Alarm, Schutz, Rückkehr"},
	{0xC0, 0x0E, "Ladestand niedrig", "Alarm, Abschaltung, Freigabe"},
	{0xC2, 0x01, "Akku-Aufbau", "Zellenzahl, Zelltyp, Nennkapazität, volle Kapazität, Restkapazität, Zyklen"},
	{0xC2, 0x02, "Strom und Laden", "Stromsensor, Spannungs- und Stromgrenze der Hardware, SOC-Schwelle, Ladeschlussstrom"},
	{0xC2, 0x03, "Energieparameter", "Eigenverbrauch, Schlafspannung, Ruhezeit, Prüfzeit, SHIP-Spannung"},
	{0xC2, 0x04, "Balancing", "Startspannung, Startdifferenz"},
	{0xC2, 0x05, "Kommunikation", "Adresse, Baudraten RS232, RS485 und CAN"},
	{0xC2, 0x06, "Versionen", ""},
	{0xC2, 0x07, "BMS-Produktion", ""},
	{0xC2, 0x08, "Protokollversion (C2)", ""},
	{0xC2, 0x09, "Uhrzeit", ""},
	{0xC2, 0x0A, "Akku-Produktion", ""},
	{0xC2, 0x0B, "Funktionsschalter", ""},
	{0xC2, 0x40, "Wechselrichter", ""},
	{0xC8, 0x01, "Kalibrierstatus", ""},
	{0xC8, 0x02, "Kalibrierwerte", ""},
	{0xD0, 0x01, "Balancing-Zustand", ""},
	{0xD0, 0x02, "Zustand der Funktionsschalter", ""},
	{0xE0, 0x01, "Anzahl paralleler Akkus", ""},
}

func (RN) ReadSettings(ctx context.Context, bus Bus, address int) []Setting {
	var out []Setting
	for _, s := range rnSettings {
		if ctx.Err() != nil {
			break
		}
		set := Setting{Code: fmt.Sprintf("%02X/%02X", s.cid2, s.cid3), Name: s.name}
		if data, err := rnQuery(ctx, bus, address, s.cid2, s.cid3); err != nil {
			set.Error = err.Error()
		} else {
			set.Raw = strings.ToUpper(hex.EncodeToString(data))
			set.Values = rnDecodeSetting(s.cid2, s.cid3, data)
			switch {
			case s.cid2 == 0xC0 && s.cid3 == 0x02 && set.Values != nil:
				set.Note = "Aufbau vermutet, wie bei Zelle Überspannung"
			case set.Values == nil && s.fields != "":
				set.Note = "Noch nicht entschlüsselt. Enthält: " + s.fields
			}
		}
		out = append(out, set)
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
	return out
}

// rnDecodeSetting entschluesselt nur Bloecke, deren Aufbau beschrieben ist.
func rnDecodeSetting(cid2, cid3 byte, data []byte) []Value {
	r := &reader{b: data}
	r.take(2) // Anzahl Akkus, Adresse
	var out []Value
	add := func(name, format string, v any) {
		out = append(out, Value{name, strings.Replace(fmt.Sprintf(format, v), ".", ",", 1)})
	}
	mv := func(name string) { add(name, "%.3f V", float64(r.u16())/1000) }
	ms := func(name string) { add(name, "%d ms", r.u16()) }
	switch {
	case cid2 == 0xC0 && (cid3 == 0x01 || cid3 == 0x02):
		// Beschrieben ist nur 01 (Ueberspannung). Bei 02 zeigt die Gobel-Software
		// dieselben Felder; nur bei gleicher Laenge wird gleich gelesen.
		if len(data) != 23 {
			return nil
		}
		mv("Alarm")
		mv("Schutz 1")
		ms("Schutz 1 Verzögerung")
		mv("Schutz 1 Rückkehr")
		r.take(2)
		mv("Schutz 2")
		ms("Schutz 2 Verzögerung")
		mv("Schutz 2 Rückkehr")
		r.take(2)
		add("Freigabestrom", "%.0f A", float64(r.i16())/100)
	case cid2 == 0xC2 && cid3 == 0x40:
		r.take(9)
		add("Ladeschlussspannung", "%.1f V", float64(r.u16())/10)
		add("Entladeschlussspannung", "%.1f V", float64(r.u16())/10)
		r.take(2)
		add("Max. Ladestrom", "%.1f A", float64(r.i16())/10)
		add("Max. Entladestrom", "%.1f A", float64(r.i16())/10)
	default:
		if text := printable(data); text != "" {
			return []Value{{"Text", text}}
		}
		return nil
	}
	if r.err != nil {
		return nil
	}
	return out
}

// printable liefert Seriennummern und Versionen als Text, sonst "".
func printable(data []byte) string {
	if len(data) < 3 {
		return ""
	}
	text := strings.TrimRight(string(data[2:]), "\x00 ")
	if len(text) < 6 {
		return ""
	}
	for _, c := range []byte(text) {
		if c < 0x20 || c > 0x7E {
			return ""
		}
	}
	return text
}
