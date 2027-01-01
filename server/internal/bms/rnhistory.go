package bms

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// HistoryReader ist ein Treiber, der den im BMS gespeicherten Verlauf lesen kann.
type HistoryReader interface {
	// HistoryCount liefert die Zahl der gespeicherten Eintraege.
	HistoryCount(ctx context.Context, bus Bus, address int) (int, error)
	// HistoryEntry liest Eintrag index, der erste hat die Nummer 1.
	HistoryEntry(ctx context.Context, bus Bus, address, index int) (HistoryEntry, error)
	// DecodeHistory entschluesselt die Rohdaten eines frueher gelesenen Eintrags.
	DecodeHistory(raw string) (HistoryEntry, error)
}

// HistoryEntry ist ein Eintrag aus dem Speicher des BMS.
type HistoryEntry struct {
	Time      string    `json:"time"` // Uhr des BMS, ohne Zeitzone
	Voltage   float64   `json:"voltage"`
	Current   float64   `json:"current"`
	Remaining float64   `json:"remaining_ah"`
	Full      float64   `json:"full_ah"`
	MaxCell   float64   `json:"max_cell"`
	MinCell   float64   `json:"min_cell"`
	Cells     []float64 `json:"cells"`
	CellTemps []float64 `json:"cell_temps"`
	MOSTemps  []float64 `json:"mos_temps"`
	Ambient   []float64 `json:"ambient_temps"`
	Alarms    []string  `json:"alarms"`
	Protects  []string  `json:"protections"`
	Faults    []string  `json:"faults"`
	Raw       string    `json:"raw"`

	Key string `json:"-"` // gleich, wenn es derselbe Eintrag ist
}

// Der Verlauf steht nicht in der Protokollbeschreibung. Befehl und Aufbau sind
// aus der Gobel-Software 1.01.02_17 abgelesen: B8/01 liefert die Anzahl, B8/02
// einen Eintrag. Weitere Unterbefehle kennt auch diese Software nicht.
const (
	rnHistory      = 0xB8
	rnHistoryCount = 0x01
	rnHistoryEntry = 0x02
)

// rnHistoryRequest baut die Anfrage nach einem Eintrag, mit index 0 nach der
// Anzahl. Wo Antworten eine CRC32 haben, sendet die Gobel-Software C5 00 00 01.
func rnHistoryRequest(address, index int) ([]byte, error) {
	if index < 0 || index > 0xFFFF {
		return nil, fmt.Errorf("Eintrag %d gibt es nicht", index)
	}
	if index == 0 {
		return rnFrame(address, rnHistory, []byte{rnHistory, rnHistoryCount, 0xC5, 0x5C}), nil
	}
	return rnFrame(address, rnHistory, []byte{rnHistory, rnHistoryEntry, 0xC5, 0x5C, byte(index >> 8), byte(index), 0xC5, 0, 0, 1}), nil
}

func rnHistoryQuery(ctx context.Context, bus Bus, address, index int, cid3 byte) ([]byte, error) {
	if address < 0 || address >= 0xFF {
		return nil, errors.New("der Verlauf lässt sich nur für einen einzelnen Akku lesen")
	}
	req, err := rnHistoryRequest(address, index)
	if err != nil {
		return nil, err
	}
	resp, err := rnAsk(ctx, bus, req, address, rnHistory, cid3)
	if err != nil {
		return nil, err
	}
	return rnPayload(resp, rnHistory, cid3)
}

func (RN) HistoryCount(ctx context.Context, bus Bus, address int) (int, error) {
	data, err := rnHistoryQuery(ctx, bus, address, 0, rnHistoryCount)
	if err != nil {
		return 0, err
	}
	r := &reader{b: data}
	n := r.u16()
	return n, r.err
}

func (RN) HistoryEntry(ctx context.Context, bus Bus, address, index int) (HistoryEntry, error) {
	if index < 1 {
		return HistoryEntry{}, fmt.Errorf("Eintrag %d gibt es nicht", index)
	}
	data, err := rnHistoryQuery(ctx, bus, address, index, rnHistoryEntry)
	if err != nil {
		return HistoryEntry{}, err
	}
	return rnDecodeHistory(data)
}

func (RN) DecodeHistory(raw string) (HistoryEntry, error) {
	data, err := hex.DecodeString(raw)
	if err != nil {
		return HistoryEntry{}, err
	}
	return rnDecodeHistory(data)
}

func rnDecodeHistory(data []byte) (HistoryEntry, error) {
	r := &reader{b: data}
	e := HistoryEntry{Raw: strings.ToUpper(hex.EncodeToString(data))}
	r.u8() // Adresse
	t := uint32(r.u32())
	e.Time = fmt.Sprintf("20%02d-%02d-%02d %02d:%02d:%02d", t&31, t>>6&15, t>>10&31, t>>15&31, t>>20&63, t>>26)
	e.Current = float64(r.i16()) / 100
	e.Voltage = float64(r.u32()) / 1000
	e.Remaining = float64(r.u16()) / 100
	e.Full = float64(r.u16()) / 100
	e.MaxCell = float64(r.u16()) / 1000
	e.MinCell = float64(r.u16()) / 1000
	e.Alarms = historyNames(r.take(4), rnHistoryAlarms, "Sonstiger Alarm")
	e.Protects = historyNames(r.take(4), rnHistoryProtects, "Sonstiger Schutz")
	r.take(2) // zeigt auch die Gobel-Software nicht an
	e.Faults = historyNames(r.take(4), rnHistoryFaults, "Sonstige Störung")
	for n := r.u8(); n > 0 && r.err == nil; n-- {
		e.Cells = append(e.Cells, float64(r.u16())/1000)
	}
	for _, list := range []*[]float64{&e.CellTemps, &e.MOSTemps, &e.Ambient} {
		for n := r.u8(); n > 0 && r.err == nil; n-- {
			*list = append(*list, r.temp())
		}
	}
	// Dahinter stehen 40 Bytes ("Custom data"), deren Bedeutung unbekannt ist.
	// Sie, die Adresse und die 2 unbekannten Bytes gehoeren nicht zum Schluessel,
	// denn ob sie bei jedem Lesen gleich bleiben, ist nicht belegt.
	if r.err == nil {
		const unknown = 1 + 4 + 2 + 4 + 4*2 + 8
		known := data[:len(data)-len(r.b)]
		e.Key = string(known[1:unknown]) + string(known[unknown+2:])
	}
	return e, r.err
}

func historyNames(bits []byte, names []string, other string) []string {
	out := []string{}
	for b := 0; b < 8*len(bits); b++ {
		if bits[b/8]&(1<<(b%8)) == 0 {
			continue
		}
		name := fmt.Sprintf("%s (Bit %d)", other, b)
		if b < len(names) && names[b] != "" {
			name = names[b]
		}
		out = append(out, name)
	}
	return out
}

// Bedeutung der Bits laut Gobel-Software; leere Namen sind dort reserviert.
var (
	rnHistoryAlarms = []string{
		"Zelle Überspannung", "Zelle Unterspannung", "Akku Überspannung", "Akku Unterspannung",
		"Ladestrom zu hoch", "Entladestrom zu hoch", "SOH niedrig", "",
		"Laden: Übertemperatur", "Entladen: Übertemperatur", "Laden: Untertemperatur", "Entladen: Untertemperatur",
		"Umgebung zu warm", "Umgebung zu kalt", "MOSFET Übertemperatur", "Ladestand niedrig",
		"Zellunterschied zu groß", "Temperaturunterschied zu groß", "Uhr geht ungenau",
	}
	rnHistoryProtects = []string{
		"Zelle Überspannung", "Zelle Unterspannung", "Akku Überspannung", "Akku Unterspannung",
		"Ladestrom zu hoch", "Entladestrom zu hoch", "Kurzschluss", "Ladegerät-Spannung zu hoch",
		"Laden: Übertemperatur", "Entladen: Übertemperatur", "Laden: Untertemperatur", "Entladen: Untertemperatur",
		"MOSFET Übertemperatur", "Umgebung zu warm", "Umgebung zu kalt", "Voll geladen",
		"Entladen beendet (Ladestand)", "Temperaturunterschied zu groß",
	}
	rnHistoryFaults = []string{
		"Lade-MOSFET", "Entlade-MOSFET", "Temperaturfühler", "", "Zelle", "Messung", "Strombegrenzung", "Heizfolie",
		"Spannungsmessung", "Spannungsmessleitung unterbrochen", "Temperaturmessung", "Temperaturmessleitung unterbrochen",
		"Strommessung", "Falsche Einstellungen", "Parallelschaltung", "Vorladeschaltung",
		"Vorentladeschaltung", "Kommunikation", "Ladegerät", "Ladegerät verpolt",
		"Zellspannung zu niedrig", "Stromausfall", "Uhr läuft nicht", "Uhr geht stark falsch",
		"Speicher (EEPROM)", "Last", "Interne Verbindung (I2C)", "Gespeicherte Daten",
	}
)
