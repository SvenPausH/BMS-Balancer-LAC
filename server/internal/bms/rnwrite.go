package bms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// Schreiben am RN150. C1/xx schreibt den Block, den C0/xx liest, C3/xx den von
// C2/xx, mit denselben Feldern in derselben Reihenfolge. Deshalb wird immer der
// ganze gelesene Block zurueckgeschickt und nur das geaenderte Feld ersetzt.
//
// Der Rahmen weicht von der Protokollbeschreibung ab: vor den Feldern steht nur
// die Adresse und dahinter C5 00 00 01 statt einer CRC32. So baut ihn die
// Gobel-Software 1.01.02_17 fuer alle Bloecke; fuer die Uhr (C3/09) und den
// SOC-Alarm (C1/0E) belegen das Mitschnitte mit Bestaetigung des BMS.

// Edit ist ein aenderbarer Wert eines Einstellungsblocks.
type Edit struct {
	Name   string  `json:"name"`
	Unit   string  `json:"unit"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	Digits int     `json:"digits"`
	Value  float64 `json:"value"`

	offset, size int
	factor       float64
	zero         int64 // Rohwert bei 0
}

// Codes der Bloecke mit besonderer Rolle bei der stufenweisen Freigabe.
const (
	RNClock    = "C2/09"
	RNSOCAlarm = "C0/0E"
)

// RNStable sind die Bloecke, die sich ohne Schreiben nicht aendern. An ihnen
// zeigt sich, ob ein Schreibbefehl etwas anderes getroffen hat als gedacht.
var RNStable = []string{"C0/01", "C0/02", "C0/03", "C0/04", "C0/05", "C0/06", "C0/07", "C0/08", "C0/09", "C0/0A",
	"C0/0B", "C0/0C", "C0/0D", "C0/0E", "C2/02", "C2/03", "C2/04", "C2/05"}

// RNName liefert den Namen eines Blocks.
func RNName(code string) string {
	for _, s := range rnSettings {
		if fmt.Sprintf("%02X/%02X", s.cid2, s.cid3) == code {
			return s.name
		}
	}
	return code
}

type rnLimit struct {
	name     string
	min, max float64
	perCell  bool // Grenzen gelten je Zelle
}

// rnLimits nennt je Block die aenderbaren Felder. Was hier fehlt, bleibt
// gesperrt: Kurzschlussschutz, Akku-Aufbau, Stromsensor, Kommunikation,
// Wechselrichter, Kalibrierung und alles mit unklarem Aufbau. Auch die
// Stromgrenzen: Dafuer nimmt die Gobel-Software C0/86 und C0/87 statt C0/06 und
// C0/07. Die Grenzen passen zu LiFePO4-Zellen.
var rnLimits = map[string][]rnLimit{
	"C0/01": {{"Alarm", 3.3, 3.65, false}, {"Schutz 1", 3.4, 3.7, false}, {"Schutz 1 Verzögerung", 500, 5000, false},
		{"Schutz 1 Rückkehr", 3.3, 3.6, false}, {"Schutz 2", 3.4, 3.8, false}, {"Schutz 2 Verzögerung", 500, 5000, false},
		{"Schutz 2 Rückkehr", 3.3, 3.6, false}, {"Freigabestrom", -5, -1.2, false}},
	"C0/02": {{"Alarm", 2.4, 3.2, false}, {"Schutz 1", 2.3, 3.1, false}, {"Schutz 1 Verzögerung", 500, 5000, false},
		{"Schutz 1 Rückkehr", 2.5, 3.3, false}, {"Schutz 2", 2.2, 3.1, false}, {"Schutz 2 Verzögerung", 500, 5000, false},
		{"Schutz 2 Rückkehr", 2.5, 3.3, false}, {"Freigabestrom", 0.2, 2, false}},
	"C0/04": {{"Alarm", 3.3, 3.65, true}, {"Schutz", 3.35, 3.65, true}, {"Verzögerung", 500, 5000, false}, {"Rückkehr", 3.3, 3.6, true}, {"Freigabestrom", -5, -1.2, false}},
	"C0/05": {{"Alarm", 2.4, 3.2, true}, {"Schutz", 2.3, 3.1, true}, {"Verzögerung", 500, 5000, false}, {"Rückkehr", 2.5, 3.3, true}, {"Freigabestrom", 0.2, 2, false}},
	"C0/09": {{"Übertemperatur Alarm", 30, 55, false}, {"Übertemperatur Schutz", 35, 60, false}, {"Übertemperatur Rückkehr", 30, 55, false},
		{"Untertemperatur Alarm", 0, 20, false}, {"Untertemperatur Schutz", 0, 15, false}, {"Untertemperatur Rückkehr", 0, 20, false}},
	"C0/0A": {{"Übertemperatur Alarm", 30, 60, false}, {"Übertemperatur Schutz", 35, 65, false}, {"Übertemperatur Rückkehr", 30, 60, false},
		{"Untertemperatur Alarm", -20, 20, false}, {"Untertemperatur Schutz", -20, 15, false}, {"Untertemperatur Rückkehr", -20, 20, false}},
	RNSOCAlarm: {{"Alarm", 0, 50, false}, {"Abschaltung", 0, 50, false}, {"Freigabe", 0, 60, false}},
	"C2/04":    {{"Startspannung", 3.3, 3.65, false}, {"Startdifferenz", 5, 200, false}},
}

// rnOrder sind Paare, bei denen der erste Wert nicht ueber dem zweiten liegen darf.
var rnOrder = map[string][][2]string{
	RNSOCAlarm: {{"Abschaltung", "Alarm"}, {"Alarm", "Freigabe"}},
	"C0/01":    {{"Alarm", "Schutz 1"}, {"Schutz 1", "Schutz 2"}, {"Schutz 1 Rückkehr", "Schutz 1"}, {"Schutz 2 Rückkehr", "Schutz 2"}},
	"C0/02":    {{"Schutz 1", "Alarm"}, {"Schutz 2", "Schutz 1"}, {"Schutz 1", "Schutz 1 Rückkehr"}, {"Schutz 2", "Schutz 2 Rückkehr"}},
	"C0/04":    {{"Alarm", "Schutz"}, {"Rückkehr", "Schutz"}},
	"C0/05":    {{"Schutz", "Alarm"}, {"Schutz", "Rückkehr"}},
	"C0/09": {{"Übertemperatur Alarm", "Übertemperatur Schutz"}, {"Übertemperatur Rückkehr", "Übertemperatur Schutz"},
		{"Untertemperatur Schutz", "Untertemperatur Alarm"}, {"Untertemperatur Schutz", "Untertemperatur Rückkehr"}},
	"C0/0A": {{"Übertemperatur Alarm", "Übertemperatur Schutz"}, {"Übertemperatur Rückkehr", "Übertemperatur Schutz"},
		{"Untertemperatur Schutz", "Untertemperatur Alarm"}, {"Untertemperatur Schutz", "Untertemperatur Rückkehr"}},
}

// rnStrict sind Paare aus rnOrder, die auch nicht gleich sein duerfen: Schutz
// und Rueckkehr auf demselben Wert liessen den Akku staendig schalten.
func rnStrict(pair [2]string) bool {
	return strings.Contains(pair[0]+pair[1], "Rückkehr") || pair[1] == "Freigabe"
}

func rnCode(code string) (cid2, cid3 byte, err error) {
	b, err := hex.DecodeString(strings.Replace(code, "/", "", 1))
	if err != nil || len(b) != 2 {
		return 0, 0, fmt.Errorf("unbekannter Block %q", code)
	}
	return b[0], b[1], nil
}

// rnUnit leitet aus der Anzeige eines Feldes Einheit und Umrechnung ab.
func rnUnit(f rnField, value []byte) (e Edit, ok bool) {
	text := f.show(value)
	i := strings.LastIndexByte(text, ' ')
	e = Edit{Name: f.name, Unit: text[i+1:], size: f.size}
	switch e.Unit {
	case "V":
		e.factor, e.Digits = 0.001, 3
		if f.size == 4 {
			e.Digits = 2
		}
	case "A":
		e.factor, e.Digits = 0.01, 1
	case "mV", "ms", "%":
		e.factor = 1
	case "°C":
		e.factor, e.Digits, e.zero = 0.1, 1, 2730
	default:
		return e, false
	}
	return e, true
}

// RNEdits liefert die aenderbaren Werte eines Blocks. data ist die Antwort ab
// der Anzahl der Akkus, cells die Zellenzahl.
func RNEdits(code string, data []byte, cells int) []Edit {
	cid2, cid3, err := rnCode(code)
	if err != nil {
		return nil
	}
	fields := rnLayouts[[2]byte{cid2, cid3}]
	limits := rnLimits[code]
	if limits == nil || rnDecodeFields(fields, data) == nil {
		return nil
	}
	var out []Edit
	at := 2
	for _, f := range fields {
		raw := data[at : at+f.size]
		for _, l := range limits {
			if l.name != f.name {
				continue
			}
			e, ok := rnUnit(f, raw)
			if !ok || l.perCell && (cells < 8 || cells > 16) {
				return nil
			}
			e.offset, e.Min, e.Max = at, l.min, l.max
			if l.perCell {
				e.Min, e.Max = l.min*float64(cells), l.max*float64(cells)
			}
			e.Min, e.Max = e.round(e.Min), e.round(e.Max)
			e.Value = e.read(data)
			out = append(out, e)
		}
		at += f.size
	}
	if len(out) != len(limits) {
		return nil
	}
	return out
}

func (e Edit) round(v float64) float64 {
	p := math.Pow10(e.Digits)
	return math.Round(v*p) / p
}

func (e Edit) read(data []byte) float64 {
	raw := data[e.offset : e.offset+e.size]
	var v int64
	switch {
	case e.size == 1:
		v = int64(raw[0])
	case e.size == 2 && e.Unit == "A":
		v = int64(int16(binary.BigEndian.Uint16(raw)))
	case e.size == 2:
		v = int64(binary.BigEndian.Uint16(raw))
	default:
		v = int64(binary.BigEndian.Uint32(raw))
	}
	return math.Round(float64(v-e.zero)*e.factor*1000) / 1000
}

func (e Edit) write(data []byte, value float64) {
	v := int64(math.Round(value/e.factor)) + e.zero
	for i := e.size - 1; i >= 0; i-- {
		data[e.offset+i] = byte(v)
		v >>= 8
	}
}

// Text zeigt einen Wert mit Einheit.
func (e Edit) Text(v float64) string {
	return strings.Replace(fmt.Sprintf("%.*f %s", e.Digits, v, e.Unit), ".", ",", 1)
}

// RNChange setzt die gewuenschten Werte (nach Name) in eine Kopie des Blocks ein.
func RNChange(code string, data []byte, cells int, want map[string]float64) ([]byte, error) {
	edits := RNEdits(code, data, cells)
	if edits == nil {
		return nil, fmt.Errorf("der Block %s ist zum Schreiben gesperrt", code)
	}
	out := bytes.Clone(data)
	known := 0
	for _, e := range edits {
		v, ok := want[e.Name]
		if !ok {
			continue
		}
		known++
		if math.Abs(v-e.Value) < 0.2*math.Pow10(-e.Digits) {
			continue
		}
		if math.IsNaN(v) || v < e.Min-1e-9 || v > e.Max+1e-9 {
			return nil, fmt.Errorf("%s: erlaubt sind %s bis %s", e.Name, e.Text(e.Min), e.Text(e.Max))
		}
		if math.Abs(v-e.round(v)) > 1e-6 {
			return nil, fmt.Errorf("%s: zu viele Nachkommastellen", e.Name)
		}
		e.write(out, v)
	}
	if known != len(want) {
		return nil, errors.New("unbekannter Wert in der Anfrage")
	}
	if bytes.Equal(out, data) {
		return nil, errors.New("es gibt nichts zu ändern")
	}
	next := map[string]float64{}
	cid2, cid3, _ := rnCode(code)
	at := 2
	for _, f := range rnLayouts[[2]byte{cid2, cid3}] {
		if f.name != "" {
			if e, ok := rnUnit(f, out[at:at+f.size]); ok {
				e.offset = at
				next[f.name] = e.read(out)
			}
		}
		at += f.size
	}
	for _, pair := range rnOrder[code] {
		a, b := next[pair[0]], next[pair[1]]
		if a > b || a == b && rnStrict(pair) {
			return nil, fmt.Errorf("„%s“ muss unter „%s“ liegen", pair[0], pair[1])
		}
	}
	return out, nil
}

// RNClockData baut den Uhrzeitblock mit der Zeit t.
func RNClockData(data []byte, t time.Time) ([]byte, error) {
	if len(data) != 8 {
		return nil, fmt.Errorf("die Uhrzeit im BMS hat einen unerwarteten Aufbau (%X)", data)
	}
	if t.Year() < 2026 || t.Year() > 2099 {
		return nil, errors.New("die Uhr dieses Rechners geht offensichtlich falsch")
	}
	return []byte{data[0], data[1], byte(t.Second()), byte(t.Minute()), byte(t.Hour()), byte(t.Day()), byte(t.Month()), byte(t.Year() - 2000)}, nil
}

// RNClockTime liest den Uhrzeitblock.
func RNClockTime(data []byte, loc *time.Location) (time.Time, bool) {
	if len(data) != 8 {
		return time.Time{}, false
	}
	t := time.Date(2000+int(data[7]), time.Month(data[6]), int(data[5]), int(data[4]), int(data[3]), int(data[2]), 0, loc)
	return t, int(t.Month()) == int(data[6]) && t.Day() == int(data[5]) && data[4] < 24 && data[3] < 60 && data[2] < 60
}

// rnCRC ist die CRC32 des STM32-Rechenwerks: Polynom 04C11DB7, Startwert
// FFFFFFFF, wortweise mit dem niederwertigen Byte zuerst, mit Nullen aufgefuellt.
// Sie beginnt beim Byte 46 (CID1) und nicht erst bei den Daten, wie es die
// Protokollbeschreibung sagt. Geprueft an 24 Bloecken zweier RN150.
func rnCRC(b []byte) uint32 {
	c := uint32(0xFFFFFFFF)
	for len(b) > 0 {
		var w [4]byte
		b = b[copy(w[:], b):]
		c ^= binary.LittleEndian.Uint32(w[:])
		for i := 0; i < 32; i++ {
			if c>>31 != 0 {
				c = c<<1 ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// rnWriteRequest baut den Schreibbefehl. data hat den Aufbau des gelesenen
// Blocks: Anzahl, Adresse, Felder.
func rnWriteRequest(address int, code string, data []byte) ([]byte, error) {
	cid2, cid3, err := rnCode(code)
	if err != nil {
		return nil, err
	}
	if rnLimits[code] == nil && code != RNClock {
		return nil, fmt.Errorf("der Block %s ist zum Schreiben gesperrt", code)
	}
	if address < 0 || address > 16 || len(data) < 3 || data[0] != 1 || int(data[1]) != address {
		return nil, errors.New("die Daten gehören nicht zu genau diesem Akku")
	}
	fields := bytes.Clone(data[2:])
	if code == RNClock {
		slices.Reverse(fields) // gelesen Sekunde bis Jahr, geschrieben Jahr bis Sekunde
	}
	info := append([]byte{cid2 + 1, cid3, 0xC5, 0x5C, data[1]}, fields...)
	return rnFrame(address, cid2+1, append(info, 0xC5, 0, 0, 1)), nil
}

// RNReadBlock liest einen Block und prueft dabei auch die CRC32. Stimmt sie
// nicht mit unserer Rechnung ueberein, darf an dieses BMS nicht geschrieben werden.
func RNReadBlock(ctx context.Context, bus Bus, address int, code string) ([]byte, error) {
	cid2, cid3, err := rnCode(code)
	if err != nil {
		return nil, err
	}
	resp, err := rnQueryFrame(ctx, bus, address, cid2, cid3)
	if err != nil {
		return nil, err
	}
	data, err := rnPayload(resp, cid2, cid3)
	if err != nil {
		return nil, err
	}
	end := len(resp) - 7
	if binary.BigEndian.Uint32(resp[end:]) != rnCRC(resp[4:end]) {
		return nil, errors.New("dieses BMS bildet die Prüfsumme CRC32 anders als bekannt")
	}
	return data, nil
}

// RNWriteBlock schreibt einen Block. Ob er angekommen ist, zeigt nur das
// Ruecklesen; ein Fehler kann auch eine verlorene Antwort sein.
func RNWriteBlock(ctx context.Context, bus Bus, address int, code string, data []byte) error {
	req, err := rnWriteRequest(address, code, data)
	if err != nil {
		return err
	}
	resp, err := bus.Query(ctx, req, func(buf []byte) []byte {
		for {
			f, _, rest := nextFrame(buf)
			if f == nil {
				return nil
			}
			info := f[8 : len(f)-3]
			// Rueckgabewerte liegen unter A0, darueber sind es Anfragen der Akkus.
			if f[5] < 0xA0 && (address == 0 || int(f[3]) == address) &&
				(f[5] != 0 || len(info) == 0 || len(info) > 1 && info[0] == req[5] && info[1] == req[9]) {
				return f
			}
			buf = rest
		}
	})
	if err != nil {
		return err
	}
	if resp[5] != 0 {
		return rnReturnError(resp[5])
	}
	return nil
}
