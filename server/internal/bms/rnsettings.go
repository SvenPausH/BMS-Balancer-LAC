package bms

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"strings"
)

// rnField ist ein Feld eines Einstellungsblocks. Ohne Namen ist die Bedeutung
// unbekannt; solche Bytes werden roh angezeigt.
type rnField struct {
	name string
	size int
	show func(raw []byte) string
}

func rnNumber(size int, signed bool, format string, factor float64) func(string) rnField {
	return func(name string) rnField {
		return rnField{name, size, func(raw []byte) string {
			var v int64
			for _, b := range raw {
				v = v<<8 | int64(b)
			}
			if signed {
				shift := 64 - 8*size
				v = v << shift >> shift
			}
			return strings.Replace(fmt.Sprintf(format, float64(v)*factor), ".", ",", 1)
		}}
	}
}

var (
	rnMV      = rnNumber(2, false, "%.3f V", 0.001)
	rnMV32    = rnNumber(4, false, "%.3f V", 0.001)
	rnDV      = rnNumber(2, false, "%.1f V", 0.1)
	rnDiff    = rnNumber(2, false, "%.0f mV", 1)
	rnMS      = rnNumber(2, false, "%.0f ms", 1)
	rnUS      = rnNumber(2, false, "%.0f µs", 1)
	rnMin     = rnNumber(2, false, "%.0f min", 1)
	rnA       = rnNumber(2, true, "%.2f A", 0.01)
	rnA32     = rnNumber(4, true, "%.2f A", 0.01)
	rnDA      = rnNumber(2, true, "%.1f A", 0.1)
	rnAh      = rnNumber(2, false, "%.2f Ah", 0.01)
	rnMW      = rnNumber(2, false, "%.0f mW", 1)
	rnUOhm    = rnNumber(2, false, "%.0f µΩ", 1)
	rnPercent = rnNumber(1, false, "%.0f %%", 1)
	rnCount   = rnNumber(1, false, "%.0f", 1)
	rnCount16 = rnNumber(2, false, "%.0f", 1)
	rnKelvin  = rnNumber(2, false, "%.0f K", 1)
	rnBaud    = rnNumber(4, false, "%.0f Baud", 1)
)

func rnUnknown(size int) rnField { return rnField{"", size, nil} }

// rnGuess kennzeichnet ein Feld, dessen Bedeutung nur aus Lage und Wert
// geschlossen ist. Die Gobel-Software zeigt es nicht an, die
// Protokollbeschreibung nennt es nicht. Es darf nie beschreibbar werden.
func rnGuess(f rnField) rnField {
	f.name += rnGuessed
	return f
}

const rnGuessed = " (vermutet)"

// rnCellMask zaehlt die gesetzten Bits, vermutlich eines je Zelle.
func rnCellMask(name string) rnField {
	return rnField{name, 8, func(raw []byte) string {
		if n := bits.OnesCount64(binary.BigEndian.Uint64(raw)); n > 0 {
			return fmt.Sprintf("%d Zellen (%X)", n, raw)
		}
		return "keine"
	}}
}

// rnTemp: Die Gobel-Software zieht bei Einstellungen glatt 273,0 K ab.
func rnTemp(name string) rnField {
	return rnField{name, 2, func(raw []byte) string {
		t := int(raw[0])<<8 | int(raw[1])
		return strings.Replace(fmt.Sprintf("%.1f °C", float64(t-2730)/10), ".", ",", 1)
	}}
}

// rnNamed haengt den in der Gobel-Software gesehenen Namen an eine Nummer.
func rnNamed(name string, names map[int]string) rnField {
	return rnField{name, 2, func(raw []byte) string {
		n := int(raw[0])<<8 | int(raw[1])
		if s := names[n]; s != "" {
			return fmt.Sprintf("%d (%s)", n, s)
		}
		return fmt.Sprint(n)
	}}
}

func rnCellType(name string) rnField {
	return rnField{name, 1, func(raw []byte) string {
		if raw[0] == 1 {
			return "LiFePO4"
		}
		return fmt.Sprintf("unbekannt (%d)", raw[0])
	}}
}

func rnTemps(high, low string) []rnField {
	var out []rnField
	for _, what := range []string{high, low} {
		out = append(out, rnTemp(what+" Alarm"), rnTemp(what+" Schutz"), rnGuess(rnMS(what+" Schutz Verzögerung")),
			rnTemp(what+" Rückkehr"), rnGuess(rnMS(what+" Rückkehr Verzögerung")))
	}
	return out
}

func rnCell(end ...rnField) []rnField {
	return append([]rnField{rnMV("Alarm"),
		rnMV("Schutz 1"), rnMS("Schutz 1 Verzögerung"), rnMV("Schutz 1 Rückkehr"), rnGuess(rnMS("Schutz 1 Rückkehr Verzögerung")),
		rnMV("Schutz 2"), rnMS("Schutz 2 Verzögerung"), rnMV("Schutz 2 Rückkehr"), rnGuess(rnMS("Schutz 2 Rückkehr Verzögerung")),
		rnA("Freigabestrom")}, end...)
}

func rnPack(end ...rnField) []rnField {
	return append([]rnField{rnMV32("Alarm"), rnMV32("Schutz"), rnMS("Verzögerung"), rnMV32("Rückkehr"),
		rnGuess(rnMS("Rückkehr Verzögerung")), rnA("Freigabestrom")}, end...)
}

// rnLayouts ist der Aufbau der Bloecke hinter Anzahl und Adresse. Quellen: die
// Beispiele der Protokollbeschreibung (C0/01, C2/40) und der Vergleich der
// Rohdaten eines RN150 mit der Anzeige der Gobel-Software fuer denselben Akku.
var rnLayouts = map[[2]byte][]rnField{
	{0xC0, 0x01}: rnCell(rnGuess(rnPercent("Freigabe unter Ladestand"))),
	{0xC0, 0x02}: rnCell(),
	{0xC0, 0x03}: {rnMV("Obere Spannung"), rnMV("Untere Spannung")},
	{0xC0, 0x04}: rnPack(rnGuess(rnPercent("Freigabe unter Ladestand"))),
	{0xC0, 0x05}: rnPack(),
	{0xC0, 0x06}: {rnA("Alarm"), rnA("Schutz"), rnMS("Verzögerung"), rnMS("Automatische Freigabe nach"),
		rnCount("Sperre nach Versuchen"), rnA("Freigabestrom")},
	{0xC0, 0x07}: {rnA("Alarm"), rnA("Schutz 1.1"), rnMS("Schutz 1.1 Verzögerung"), rnA("Schutz 1.2"),
		rnMS("Schutz 1.2 Verzögerung"), rnMS("Automatische Freigabe nach"), rnCount("Sperre nach Versuchen"), rnA("Freigabestrom")},
	{0xC0, 0x08}: {rnA32("Kurzschlussstrom"), rnUS("Verzögerung"), rnMS("Automatische Freigabe nach"),
		rnCount("Sperre nach Versuchen"), rnA("Freigabestrom")},
	{0xC0, 0x09}: rnTemps("Übertemperatur", "Untertemperatur"),
	{0xC0, 0x0A}: rnTemps("Übertemperatur", "Untertemperatur"),
	{0xC0, 0x0B}: rnTemps("Übertemperatur", "Untertemperatur"),
	{0xC0, 0x0C}: rnTemps("Laden", "Entladen"),
	// Die Gobel-Software zeigt nur eine Gruppe, gesendet werden zwei gleiche.
	{0xC0, 0x0D}: rnTemps("Heizfolie", "Heizfolie (2)"),
	{0xC0, 0x0E}: {rnPercent("Alarm"), rnPercent("Abschaltung"), rnPercent("Freigabe")},
	{0xC2, 0x01}: {rnCount("Zellenzahl"), rnGuess(rnCellMask("Belegte Zellen")), rnCellType("Zelltyp"), rnAh("Nennkapazität"),
		rnAh("Volle Kapazität"), rnAh("Restkapazität"), rnCount16("Zyklen"), rnUnknown(5)},
	{0xC2, 0x02}: {rnUOhm("Stromsensor"), rnMV("Spannungsgrenze Hardware"), rnNumber(2, false, "%.2f A", 0.01)("Stromgrenze Hardware"),
		rnPercent("SOC-Schwelle"), rnA("Ladeschlussstrom")},
	{0xC2, 0x03}: {rnMW("Eigenverbrauch"), rnMV("Schlafspannung Zelle"), rnMin("Ruhezeit"), rnMin("Prüfzeit"), rnMV("SHIP-Spannung Zelle")},
	{0xC2, 0x04}: {rnMV("Startspannung"), rnDiff("Startdifferenz"), rnGuess(rnDiff("Enddifferenz"))},
	{0xC2, 0x05}: {rnCount("Adresse"), rnBaud("RS232"), rnBaud("RS485"), rnBaud("CAN")},
	// Die letzten Felder stehen in Response-Inverter-Info der Beschreibung. Das
	// aeltere Beispiel nennt "Voll ab Ladestand" noch "SOC endoff".
	{0xC2, 0x40}: {{"Status", 2, rnInverterState}, rnCount("Akkus parallel"), rnCount("CAN-Anschluss"),
		rnNamed("CAN-Protokoll Nr.", map[int]string{10: "Victron"}), rnCount("RS485-Anschluss"), rnNamed("RS485-Protokoll Nr.", map[int]string{5: "PylonV3.5"}),
		rnDV("Ladeschlussspannung"), rnDV("Entladeschlussspannung"), rnPercent("Ladestand Erhaltungsladung"), rnPercent("Voll ab Ladestand"),
		rnDA("Max. Ladestrom"), rnDA("Max. Entladestrom"),
		rnPercent("Zwangsladung Beginn Ladestand"), rnPercent("Zwangsladung Ende Ladestand"),
		rnMV("Zwangsladung Beginn Zellspannung"), rnMV("Zwangsladung Ende Zellspannung"),
		rnKelvin("Strombegrenzung bei Kälte Beginn"), rnKelvin("Strombegrenzung bei Kälte Ende"),
		rnDA("Ladestrom bei Kälte")},
	// Acht Bytes wie der Balancing-Zustand in B1.
	{0xD0, 0x01}: {rnGuess(rnCellMask("Ausgleich aktiv"))},
}

func rnInverterState(raw []byte) string {
	names := bitNames(raw[0], [8]string{"Wechselrichter verbunden", "Parallelbetrieb", "Hauptakku", "",
		"Laden frei", "Entladen frei", "Zwangsladung", "voll geladen"})
	if raw[1]&1 != 0 {
		names = append(names, "Überspannung")
	}
	if len(names) == 0 {
		return "keine Meldung"
	}
	return strings.Join(names, ", ")
}

// rnDecodeSetting entschluesselt nur Bloecke mit bekanntem Aufbau und genau
// passender Laenge.
func rnDecodeSetting(cid2, cid3 byte, data []byte) []Value {
	if fields, ok := rnLayouts[[2]byte{cid2, cid3}]; ok {
		return rnDecodeFields(fields, data)
	}
	switch {
	case cid2 == 0xB1:
		return rnSwitches(data)
	case (cid2 == 0xA0 || cid2 == 0xC2 && cid3 == 0x08) && len(data) > 0:
		v := data[len(data)-1]
		return []Value{{"Version", fmt.Sprintf("%d.%d", v>>4, v&15)}}
	case cid2 == 0xC2 && cid3 == 0x09:
		if len(data) != 8 {
			return nil
		}
		t := data[2:]
		return []Value{{"Uhr im BMS", fmt.Sprintf("%02d.%02d.20%02d %02d:%02d:%02d", t[3], t[4], t[5], t[2], t[1], t[0])}}
	case cid2 == 0xA1 && len(data) > 1: // Laenge, Text
		return rnTexts(data[1:])
	case cid2 == 0xA3:
		return rnTexts(data)
	case cid2 == 0xC2 && cid3 == 0x07 && len(data) > 3: // Anzahl, Adresse, Laenge, Text
		return rnTexts(data[3:])
	case cid2 == 0xC2 && len(data) > 2:
		return rnTexts(data[2:])
	}
	return nil
}

// rnSwitches liest die Funktionsschalter aus der Antwort mit den Warnungen.
func rnSwitches(data []byte) []Value {
	r := &reader{b: data}
	r.take(2) // Anzahl, Adresse
	for i := 0; i < 4; i++ {
		r.take(r.u8()) // Warnungen je Zelle und Fuehler
	}
	r.take(3 + 4) // Strom- und Spannungswarnungen, Schutzzustand
	f := r.take(4)
	if r.err != nil {
		return nil
	}
	var out []Value
	for i, name := range []string{"Signalton", "Alarm-LED", "Strombegrenzung 5 A", "Strombegrenzung 10 A",
		"Ladestand-LEDs", "Ausgleich in Ruhe", "Ausgleich (BMS)"} {
		v := "aus"
		if f[0]&(1<<i) != 0 {
			v = "ein"
		}
		out = append(out, Value{name, v})
	}
	off := bitNames(^f[1], [8]string{"", "", "", "Zelle Überspannung", "Zelle Unterspannung", "Akku Überspannung", "Akku Unterspannung", "Ladestrom"})
	off = append(off, bitNames(^f[2], [8]string{"Entladestrom", "Zelle Übertemperatur", "Zelle Untertemperatur", "Umgebungstemperatur", "MOSFET-Temperatur"})...)
	if len(off) == 0 {
		off = []string{"keine"}
	}
	return append(out, Value{"Abgeschaltete Schutzfunktionen", strings.Join(off, ", ")})
}

func rnDecodeFields(fields []rnField, data []byte) []Value {
	size := 2 // Anzahl Akkus, Adresse
	for _, f := range fields {
		size += f.size
	}
	if len(data) != size {
		return nil
	}
	data = data[2:]
	var out []Value
	var unknown []string
	for _, f := range fields {
		raw := data[:f.size]
		data = data[f.size:]
		if f.name == "" {
			unknown = append(unknown, fmt.Sprintf("%X", raw))
		} else {
			out = append(out, Value{f.name, f.show(raw)})
		}
	}
	if len(unknown) > 0 {
		out = append(out, Value{"Bedeutung unbekannt", strings.Join(unknown, " ")})
	}
	return out
}

// rnTexts liefert mit Nullbytes getrennte Texte, sonst nil.
func rnTexts(data []byte) []Value {
	var out []Value
	for _, part := range strings.Split(strings.TrimRight(string(data), "\x00 "), "\x00") {
		for _, c := range []byte(part) {
			if c < 0x20 || c > 0x7E {
				return nil
			}
		}
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, Value{"Text", part})
		}
	}
	return out
}
