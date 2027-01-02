package bms

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RN ist das Protokoll der BMS von Refinergy (RN150, verbaut von Gobel Power),
// binaer mit Kopf 37 45.
// Quelle: github.com/fancyui/Gobel-Power-RN-BMS-RS485-ModBus
type RN struct{}

func (RN) ID() string   { return "rn" }
func (RN) Name() string { return "Refinergy RN (RN150)" }
func (RN) Baud() int    { return 9600 }
func (RN) Tested() bool { return true }

// Addresses sind 0 (einzelner Akku, so in der Gobel-Software) bis 16, dazu
// 0xFF: alle Akkus antworten gesammelt.
func (RN) Addresses() []int {
	a := make([]int, 0, 18)
	for i := 0; i <= 16; i++ {
		a = append(a, i)
	}
	return append(a, 0xFF)
}

// rnReadCommands sind die einzigen Befehle, die rnRequest baut. Den Verlauf
// liest rnHistoryRequest, Schreiben geht nur mit rnWriteRequest.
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
	return rnFrame(address, cid2, info), nil
}

func rnFrame(address int, cid2 byte, info []byte) []byte {
	l := rnLength(len(info))
	f := []byte{0x37, 0x45, 0x11, byte(address), 0x46, cid2, byte(l >> 8), byte(l)}
	f = append(f, info...)
	sum := rnChecksum(f[2:])
	return append(f, byte(sum>>8), byte(sum), 0x0D)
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

// RNGap erkennt die Sendepausen des Hauptakkus. Er sucht staendig weitere Akkus
// (E0) und wartet bei jeder unbenutzten Adresse etwa 0,25 s auf Antwort.
func RNGap(addresses []int) func([]byte) bool {
	return func(recent []byte) bool {
		if len(recent) < 15 {
			return false
		}
		f := recent[len(recent)-15:]
		return len(rnExtract(f)) == 15 && f[5] == 0xE0 && !slices.Contains(addresses, int(f[3]))
	}
}

func rnMatches(f []byte, address int, cid2, cid3 byte) bool {
	if f[5] != 0 {
		return f[5] < 0xA0 && (address == 0 || address == 0xFF || int(f[3]) == address)
	}
	info := f[8 : len(f)-3]
	if len(info) < 2 || info[0] != cid2 || info[1] != cid3 {
		return false
	}
	if cid2 == rnHistory && address != 0 && int(f[3]) != address {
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
	resp, err := rnQueryFrame(ctx, bus, address, cid2, cid3)
	if err != nil {
		return nil, err
	}
	return rnPayload(resp, cid2, cid3)
}

func rnQueryFrame(ctx context.Context, bus Bus, address int, cid2, cid3 byte) ([]byte, error) {
	req, err := rnRequest(address, cid2, cid3)
	if err != nil {
		return nil, err
	}
	return rnAsk(ctx, bus, req, address, cid2, cid3)
}

func rnAsk(ctx context.Context, bus Bus, req []byte, address int, cid2, cid3 byte) ([]byte, error) {
	for try := 1; ; try++ {
		resp, err := bus.Query(ctx, req, func(buf []byte) []byte { return rnAnswer(buf, address, cid2, cid3) })
		if err != nil {
			return nil, err
		}
		// Eine Fehlermeldung kommt auch, wenn die Anfrage durch einen
		// Zusammenstoss verstuemmelt ankam. Deshalb einmal nachfragen.
		if resp[5] == 0 || try == 2 {
			return resp, nil
		}
	}
}

// ReturnError ist ein Fehlercode, mit dem ein RN-BMS antwortet.
type ReturnError byte

// RNInvalidData meldet ein RN150 bei den Messwerten kurz nach dem Einschalten.
const RNInvalidData ReturnError = 0x06

func (e ReturnError) Error() string {
	text := rnReturnCodes[byte(e)]
	if text == "" {
		text = "unbekannt"
	}
	return fmt.Sprintf("BMS meldet Fehler %02X (%s)", byte(e), text)
}

func rnReturnError(rtn byte) error { return ReturnError(rtn) }

func rnPayload(resp []byte, cid2, cid3 byte) ([]byte, error) {
	if rtn := resp[5]; rtn != 0 {
		return nil, rnReturnError(rtn)
	}
	info := resp[8 : len(resp)-3]
	if len(info) < 8 {
		return nil, errShort
	}
	if info[0] != cid2 || info[1] != cid3 {
		return nil, fmt.Errorf("Antwort gehört zu Befehl %02X/%02X statt %02X/%02X", info[0], info[1], cid2, cid3)
	}
	// Die CRC32 am Ende prueft nur RNReadBlock vor dem Schreiben. Zum Anzeigen
	// reicht die Pruefsumme des Rahmens.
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

// rnSettings sind alle lesbaren Bloecke. C2/06 und C2/07 sind nach ihrem Inhalt
// benannt; in der Protokollbeschreibung sind beide vertauscht.
var rnSettings = []struct {
	cid2, cid3 byte
	name       string
}{
	{0xA0, 0, "Protokollversion"},
	{0xA1, 0, "Seriennummer"},
	{0xA3, 0, "Produktinfo"},
	{0xC0, 0x01, "Zelle Überspannung"},
	{0xC0, 0x02, "Zelle Unterspannung"},
	{0xC0, 0x03, "Zelle Ausfallspannung"},
	{0xC0, 0x04, "Akku Überspannung"},
	{0xC0, 0x05, "Akku Unterspannung"},
	{0xC0, 0x06, "Ladestrom"},
	{0xC0, 0x07, "Entladestrom"},
	{0xC0, 0x08, "Kurzschluss"},
	{0xC0, 0x09, "Temperatur Laden"},
	{0xC0, 0x0A, "Temperatur Entladen"},
	{0xC0, 0x0B, "Umgebungstemperatur"},
	{0xC0, 0x0C, "MOSFET-Temperatur"},
	{0xC0, 0x0D, "Heizfolie"},
	{0xC0, 0x0E, "Ladestand niedrig"},
	{0xC2, 0x01, "Akku-Aufbau"},
	{0xC2, 0x02, "Strom und Laden"},
	{0xC2, 0x03, "Energieparameter"},
	{0xC2, 0x04, "Balancing"},
	{0xC2, 0x05, "Kommunikation"},
	{0xC2, 0x06, "BMS-Seriennummer"},
	{0xC2, 0x07, "BMS-Softwareversion"},
	{0xC2, 0x08, "Protokollversion (C2)"},
	{0xC2, 0x09, "Uhrzeit"},
	{0xC2, 0x0A, "Akku-Seriennummer"},
	// C2/0B (Funktionsschalter) beantwortet der RN150 nicht, die Schalter
	// stehen auch in B1.
	{0xB1, 0x00, "Funktionsschalter"},
	{0xC2, 0x40, "Wechselrichter"},
	{0xC8, 0x01, "Kalibrierstatus"},
	{0xC8, 0x02, "Kalibrierwerte"},
	{0xD0, 0x01, "Balancing-Zustand"},
	{0xD0, 0x02, "Zustand der Funktionsschalter"},
	{0xE0, 0x01, "Anzahl paralleler Akkus"},
}

func (RN) ReadSettings(ctx context.Context, bus Bus, address int) []Setting {
	var out []Setting
	tries := 4
	for _, s := range rnSettings {
		if ctx.Err() != nil {
			break
		}
		set := Setting{Code: fmt.Sprintf("%02X/%02X", s.cid2, s.cid3), Name: s.name}
		// Einzelne Antworten bleiben aus. Schweigt das BMS ganz, nicht jedes Mal
		// so oft nachfragen.
		var data []byte
		var err error
		var refused ReturnError
		for try := 0; try < tries; try++ {
			if data, err = rnQuery(ctx, bus, address, s.cid2, s.cid3); err == nil || errors.As(err, &refused) || ctx.Err() != nil {
				break
			}
		}
		tries = 4
		if err != nil {
			set.Error = err.Error()
			if refused == 0 {
				tries = 1
			}
		} else {
			set.Raw = strings.ToUpper(hex.EncodeToString(data))
			rnDescribeSetting(&set, s.cid2, s.cid3, data)
		}
		out = append(out, set)
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
	return out
}

func rnDescribeSetting(set *Setting, cid2, cid3 byte, data []byte) {
	set.Values, set.Note = rnDecodeSetting(cid2, cid3, data), ""
	if set.Values == nil {
		set.Note = "Noch nicht entschlüsselt"
	} else if cid2 == 0xB1 {
		set.Note = "Zuordnung nach der Protokollbeschreibung, nicht mit der Gobel-Software verglichen"
	}
}

// DecodeSettings entschluesselt frueher gelesene Bloecke noch einmal.
func (RN) DecodeSettings(list []Setting) {
	for i := range list {
		for _, s := range rnSettings {
			if list[i].Code != fmt.Sprintf("%02X/%02X", s.cid2, s.cid3) || list[i].Error != "" {
				continue
			}
			list[i].Name = s.name
			if data, err := hex.DecodeString(list[i].Raw); err == nil {
				rnDescribeSetting(&list[i], s.cid2, s.cid3, data)
			}
		}
	}
}

// Identify liefert die Seriennummer des BMS (C2/06). Davor stehen eine 1 und
// die Adresse, dahinter Nullen.
func (RN) Identify(ctx context.Context, bus Bus, address int) (string, error) {
	data, err := rnQuery(ctx, bus, address, 0xC2, 0x06)
	if err != nil {
		return "", err
	}
	if len(data) < 2 {
		return "", errShort
	}
	if int(data[1]) != address {
		return "", fmt.Errorf("Antwort kommt von Adresse %d", data[1])
	}
	return string(bytes.Trim(data[2:], "\x00\xff ")), nil
}
