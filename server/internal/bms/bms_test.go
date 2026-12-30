package bms

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// Beispiele aus github.com/fancyui/Gobel-Power-RN-BMS-RS485-ModBus.
var (
	rnAnalogExample  = unhex("37 45 11 01 46 00 F0 4D B0 00 C5 5C 01 01 FA 61 00 00 C8 91 35 5B 05 71 48 6D 60 00 03 2F 64 01 00 10 0C 8D 0C 8D 0C 8B 0C 8C 0C 8B 0C 8B 0C 8E 0C 8E 0C 8F 0C 88 0C 89 0C 8D 0C 8E 0C 8D 0C 8D 0C 85 04 0B B0 0B AD 0B AE 0B AD 01 0B B9 01 0B C1 48 D4 F2 A5 E6 78 0D")
	rnWarningExample = unhex("37 45 11 01 46 00 30 49 B1 00 C5 5C 01 01 10 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 04 00 00 00 00 01 00 01 00 00 00 00 00 00 00 00 F6 FB FF FF 55 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 00 01 00 01 5E 06 13 D0 BD 54 01 F6 A6 0D")
	rnOVPExample     = unhex("37 45 11 01 46 00 00 1F C0 01 C5 5C 01 01 0D AC 0E 42 03 E8 0D 48 03 E8 0E D8 03 E8 0D 48 00 32 FF 38 60 88 17 4D 9D F4 F9 0D")
	rnInverterEx     = unhex("37 45 11 01 46 00 50 29 C2 40 C5 5C 01 01 01 00 01 01 00 01 01 00 02 02 3E 01 A0 00 00 01 5E F9 ED 00 00 00 00 00 00 00 00 00 00 00 00 85 17 AB E1 F7 B5 0D")
)

func TestRNRequestsMatchDocumentation(t *testing.T) {
	for _, c := range []struct {
		cid2, cid3 byte
		want       string
	}{
		{0xB0, 0, "37 45 11 01 46 B0 00 00 FE F8 0D"},
		{0xB1, 0, "37 45 11 01 46 B1 00 00 FE F7 0D"},
		{0xC0, 1, "37 45 11 01 46 C0 C0 04 C0 01 C5 5C FC 42 0D"},
		{0xC2, 0x40, "37 45 11 01 46 C2 C0 04 C2 40 C5 5C FB FF 0D"},
	} {
		got, err := rnRequest(1, c.cid2, c.cid3)
		if err != nil || !bytes.Equal(got, unhex(c.want)) {
			t.Errorf("%02X/%02X: %X, %v; erwartet %s", c.cid2, c.cid3, got, err, c.want)
		}
	}
}

func TestWriteCommandsAreRefused(t *testing.T) {
	for _, cid2 := range []byte{0xA2, 0xA8, 0xC1, 0xC3, 0xC9, 0xD1} {
		if _, err := rnRequest(1, cid2, 1); err == nil {
			t.Errorf("Schreibbefehl %02X wurde nicht abgelehnt", cid2)
		}
	}
	for cid2 := 0; cid2 < 256; cid2++ {
		if _, err := paceRequest(0, byte(cid2)); err == nil && cid2 != 0x42 && cid2 != 0x44 {
			t.Errorf("PACE-Befehl %02X wurde nicht abgelehnt", cid2)
		}
	}
}

func TestRNExample(t *testing.T) {
	// Muell davor und Teilstuecke duerfen nicht stoeren.
	noisy := append([]byte{0x00, 0x37, 0x45, 0xFF}, rnAnalogExample...)
	if rnExtract(noisy[:40]) != nil {
		t.Fatal("unvollständige Antwort angenommen")
	}
	frame := rnExtract(noisy)
	if !bytes.Equal(frame, rnAnalogExample) {
		t.Fatalf("Rahmen nicht erkannt: %X", frame)
	}
	broken := bytes.Clone(rnAnalogExample)
	broken[30] ^= 1
	if rnExtract(broken) != nil {
		t.Fatal("falsche Prüfsumme angenommen")
	}

	data, err := rnPayload(frame, 0xB0, 0)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := rnAnalog(data)
	if err != nil || len(packs) != 1 {
		t.Fatal(packs, err)
	}
	data, err = rnPayload(rnExtract(rnWarningExample), 0xB1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := rnWarnings(data, packs); err != nil {
		t.Fatal(err)
	}
	p := packs[0]
	if p.Address != 1 || p.Current != -14.39 || p.Voltage != 51.345 || p.Remaining != 136.59 ||
		p.Full != 290 || p.Design != 280 || p.Cycles != 3 || p.SOC != 47 || *p.SOH != 100 {
		t.Errorf("Werte falsch: %+v", p)
	}
	if len(p.Cells) != 16 || p.Cells[0] != 3.213 || p.Cells[15] != 3.205 {
		t.Errorf("Zellen falsch: %v", p.Cells)
	}
	if len(p.Temps) != 6 || p.Temps[5] != (Temp{"Umgebung", 27.8}) {
		t.Errorf("Temperaturen falsch: %v", p.Temps)
	}
	if !*p.ChargeMOS || !*p.DischMOS || *p.MaxCharge != 35 || *p.MaxDisch != 155.5 {
		t.Errorf("Status falsch: %+v", p)
	}
	if p.Warnings != nil || p.Protections != nil || p.Balancing != nil {
		t.Errorf("unerwartete Meldungen: %+v", p)
	}
}

func TestRNIgnoresForeignTraffic(t *testing.T) {
	// Anfrage E0/01 eines anderen Akkus, danach unsere Antwort.
	foreign, err := rnRequest(2, 0xE0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if f := rnAnswer(foreign, 1, 0xB0, 0); f != nil {
		t.Errorf("fremde Anfrage als Antwort gelesen: %X", f)
	}
	own, _ := rnRequest(1, 0xB0, 0) // Echo der eigenen Anfrage
	buf := append(append(own, foreign...), rnAnalogExample...)
	if !bytes.Equal(rnAnswer(buf, 1, 0xB0, 0), rnAnalogExample) {
		t.Error("eigene Antwort nach fremdem Verkehr nicht gefunden")
	}
	if rnAnswer(rnAnalogExample, 2, 0xB0, 0) != nil || rnAnswer(rnAnalogExample, 1, 0xB1, 0) != nil {
		t.Error("Antwort eines anderen Akkus oder Befehls angenommen")
	}
	messages, garbled := DescribeTraffic(append([]byte{1, 2, 3}, buf...))
	if len(messages) != 3 || messages[1] != "Anfrage E0/01 Adresse 2" || messages[2] != "Antwort B0/00 Adresse 1" || garbled != 3 {
		t.Error(messages, garbled)
	}
	refused := []byte{0x37, 0x45, 0x11, 1, 0x46, 0x04, 0, 0}
	sum := rnChecksum(refused[2:])
	refused = append(refused, byte(sum>>8), byte(sum), 0x0D)
	if !bytes.Equal(rnAnswer(refused, 1, 0xC0, 3), refused) {
		t.Error("Fehlerantwort des BMS nicht erkannt")
	}
}

// Mitschnitt vom Bus zweier RN150: Der Hauptakku sucht weitere Akkus (E0/02)
// und fragt Akku 2 ab.
func TestOverhearRealTraffic(t *testing.T) {
	stream := unhex("37 45 11 0D 46 E0 C0 04 E0 02 C5 5C FB F5 0D" + "37 45 11 02 46 B0 00 00 FE F7 0D" +
		"37 45 11 02 46 00 F0 4D B0 00 C5 5C 01 02 00 00 00 00 CB 0E 27 2E 05 6D 1A 6D 60 01 D9 23 5F 00 02 10 0C A3 0C A9 0C A7 0C A9 0C AB 0C AC 0C A9 0C AA 0C A4 0C A6 0C A9 0C A9 0C AD 0C AB 0C AC 0C B1 04 0B 51 0B 53 0B 51 0B 55 01 0B 57 01 0B 73 65 EA 8A E5 E8 30 0D" +
		"37 45 11 02 46 B1 00 00 FE F6 0D")
	// Die Antwort auf B1 stammt aus dem Beispiel der Beschreibung, fuer Akku 2.
	warning := bytes.Clone(rnWarningExample)
	warning[3], warning[13] = 2, 2
	sum := rnChecksum(warning[2 : len(warning)-3])
	warning[len(warning)-3], warning[len(warning)-2] = byte(sum>>8), byte(sum)
	stream = append(stream, warning...)

	var o Overhearer
	var got []Pack
	for i := 0; i < len(stream); i += 7 {
		got = append(got, o.Feed(stream[i:min(i+7, len(stream))])...)
	}
	if len(got) != 1 || got[0].Address != 2 || got[0].Voltage != 51.982 || got[0].SOC != 35 || got[0].Cycles != 473 ||
		got[0].Cells[15] != 3.249 || !*got[0].ChargeMOS {
		t.Fatalf("%+v", got)
	}
	counts, garbled := o.Summary()
	if garbled != 0 || len(counts) != 5 || counts["Anfrage E0/02 Adresse 13"] != 1 || counts["Antwort B0/00 Adresse 2"] != 1 {
		t.Error(counts, garbled)
	}
}

func TestRNGap(t *testing.T) {
	gap := RNGap([]int{1, 2})
	scan := func(address int) []byte { f, _ := rnRequest(address, 0xE0, 2); return f }
	if !gap(scan(9)) || !gap(append(scan(2), scan(3)...)) {
		t.Error("Pause nicht erkannt")
	}
	if gap(scan(2)) || gap(append(scan(9), 0x37)) || gap(scan(9)[:14]) || gap(rnAnalogExample) {
		t.Error("Pause erkannt, obwohl noch jemand sendet")
	}
}

func TestRNTwoPacks(t *testing.T) {
	data, _ := rnPayload(rnAnalogExample, 0xB0, 0)
	second := bytes.Clone(data[1:])
	second[0] = 2
	packs, err := rnAnalog(append(append([]byte{2}, data[1:]...), second...))
	if err != nil || len(packs) != 2 || packs[1].Address != 2 || packs[1].Voltage != 51.345 {
		t.Fatal(packs, err)
	}
	if _, err := rnAnalog(data[:20]); err == nil {
		t.Fatal("gekürzte Daten angenommen")
	}
}

func TestRNSettings(t *testing.T) {
	data, err := rnPayload(rnExtract(rnOVPExample), 0xC0, 1)
	if err != nil {
		t.Fatal(err)
	}
	get := func(cid2, cid3 byte, raw []byte) map[string]string {
		m := map[string]string{}
		for _, v := range rnDecodeSetting(cid2, cid3, raw) {
			m[v.Name] = v.Value
		}
		return m
	}
	check := func(got map[string]string, want ...string) {
		t.Helper()
		for i := 0; i < len(want); i += 2 {
			if got[want[i]] != want[i+1] {
				t.Errorf("%s: %q statt %q", want[i], got[want[i]], want[i+1])
			}
		}
	}
	check(get(0xC0, 1, data), "Alarm", "3,500 V", "Schutz 1", "3,650 V", "Schutz 2", "3,800 V", "Freigabestrom", "-2,00 A")

	// Rohdaten eines RN150, verglichen mit der Anzeige der Gobel-Software.
	check(get(0xC0, 2, unhex("01020A2809C403E80A8C03E8092E03E80A8C00320064")), "Alarm", "2,600 V", "Schutz 1", "2,500 V",
		"Schutz 2", "2,350 V", "Schutz 2 Rückkehr", "2,700 V", "Freigabestrom", "1,00 A")
	check(get(0xC0, 4, unhex("01010000DDE00000E4200BB80000D48003E8FF3860")), "Alarm", "56,800 V", "Schutz", "58,400 V",
		"Verzögerung", "3000 ms", "Rückkehr", "54,400 V", "Freigabestrom", "-2,00 A", "Rückkehr Verzögerung (vermutet)", "1000 ms",
		"Freigabe unter Ladestand (vermutet)", "96 %", "Bedeutung unbekannt", "")
	check(get(0xC0, 6, unhex("010138A43A9803E8753003FF38")), "Alarm", "145,00 A", "Schutz", "150,00 A", "Sperre nach Versuchen", "3")
	check(get(0xC0, 7, unhex("0101C568C3740BB8B1E000327530030064")), "Alarm", "-150,00 A", "Schutz 1.1", "-155,00 A",
		"Schutz 1.2", "-200,00 A", "Schutz 1.2 Verzögerung", "50 ms", "Automatische Freigabe nach", "30000 ms")
	check(get(0xC0, 8, unhex("0101FFFF63C000467530030064")), "Kurzschlussstrom", "-400,00 A", "Verzögerung", "70 µs")
	check(get(0xC0, 0x0A, unhex("01010C9E0CD000640C9E07D00A4609E200640A4607D0")), "Übertemperatur Schutz", "55,0 °C",
		"Untertemperatur Alarm", "-10,0 °C", "Untertemperatur Schutz", "-20,0 °C")
	check(get(0xC0, 0x0C, unhex("01010E2E0F2800640DFC07D00E2E0F2800640DFC03E8")), "Laden Schutz", "115,0 °C", "Entladen Rückkehr", "85,0 °C")
	check(get(0xC2, 1, unhex("010210FFFF000000000000016D606D1A271D01D90000000000")), "Zellenzahl", "16", "Zelltyp", "LiFePO4",
		"Nennkapazität", "280,00 Ah", "Volle Kapazität", "279,30 Ah", "Zyklen", "473", "Belegte Zellen (vermutet)", "16 Zellen (FFFF000000000000)")
	check(get(0xC2, 4, unhex("01010E42001E0014")), "Startdifferenz", "30 mV", "Enddifferenz (vermutet)", "20 mV")
	check(get(0xD0, 1, unhex("01010000000000000000")), "Ausgleich aktiv (vermutet)", "keine")
	check(get(0xC2, 2, unhex("010100810E423E806000C8")), "Stromsensor", "129 µΩ", "Stromgrenze Hardware", "160,00 A",
		"SOC-Schwelle", "96 %", "Ladeschlussstrom", "2,00 A")
	check(get(0xC2, 3, unhex("010102200BB805A005A00A5A")), "Eigenverbrauch", "544 mW", "SHIP-Spannung Zelle", "2,650 V")
	check(get(0xC2, 5, unhex("0101FF00002580000025800007A120")), "Adresse", "255", "RS485", "9600 Baud", "CAN", "500000 Baud")
	check(get(0xC2, 9, unhex("010120200F1D0C1A")), "Uhr im BMS", "29.12.2026 15:32:32")
	check(get(0xC2, 0x40, unhex("010107000201000A010005022801C000000578FA24000000000000000000000000")),
		"CAN-Protokoll Nr.", "10 (Victron)", "RS485-Protokoll Nr.", "5 (PylonV3.5)",
		"Status", "Wechselrichter verbunden, Parallelbetrieb, Hauptakku", "Akkus parallel", "2",
		"Ladeschlussspannung", "55,2 V", "Max. Entladestrom", "-150,0 A",
		"Zwangsladung Beginn Ladestand", "0 %", "Ladestrom bei Kälte", "0,0 A", "Bedeutung unbekannt", "")
	check(get(0xA1, 0, []byte("\x05A1234\x00")), "Text", "A1234")
	check(get(0xC2, 7, []byte("\x01\x01PJLD-BMS V0\x00\x00")), "Text", "JLD-BMS V0")
	if v := rnDecodeSetting(0xA3, 0, []byte("AKKU-1\x006246\x00")); len(v) != 2 || v[1].Value != "6246" {
		t.Error(v)
	}

	// Aufbau laut Beschreibung, Schalter wie bei einem echten RN150 (D6 FB FF).
	warnings := unhex("0102100000000000000000000000000000000004000000000100010000000000000000D6FBFF0555000000")
	check(get(0xB1, 0, warnings), "Signalton", "aus", "Alarm-LED", "ein", "Strombegrenzung 10 A", "aus", "Ausgleich in Ruhe", "aus",
		"Ausgleich (BMS)", "ein", "Abgeschaltete Schutzfunktionen", "keine")

	for code, limits := range rnLimits {
		for _, l := range limits {
			if strings.HasSuffix(l.name, rnGuessed) {
				t.Errorf("%s: vermutetes Feld %q darf nicht beschreibbar sein", code, l.name)
			}
		}
	}

	// Bei unerwarteter Laenge lieber nichts anzeigen als etwas Falsches.
	for key := range rnLayouts {
		if v := rnDecodeSetting(key[0], key[1], make([]byte, 3)); v != nil {
			t.Errorf("%X mit falscher Länge entschlüsselt: %v", key, v)
		}
	}
	data, err = rnPayload(rnExtract(rnInverterEx), 0xC2, 0x40)
	if err != nil {
		t.Fatal(err)
	}
	check(get(0xC2, 0x40, data), "Ladeschlussspannung", "57,4 V", "Entladeschlussspannung", "41,6 V",
		"Max. Ladestrom", "35,0 A", "Max. Entladestrom", "-155,5 A")
}

// Beispiel aus dem Kommentar von GobelBms_PC200.cpp (BSC).
func TestPACEExample(t *testing.T) {
	req, _ := paceRequest(0, 0x42)
	if string(req) != "~25004642E002FFFD06\r" {
		t.Errorf("Anfrage falsch: %q", req)
	}
	resp := unhex("7E3235303034363030463037413030303131303044343230443134304431333044313330443133304431333044313330443133304431313044313230443133304431313044313130443132304431303044313330363042423730424237304242383042423630424233304242443030303044313535313238453033313338383030303031333838453341430D")
	frame := paceExtract(resp)
	if frame == nil {
		t.Fatal("Rahmen nicht erkannt")
	}
	data, err := pacePayload(frame)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := paceAnalog(data, 0)
	if err != nil || len(packs) != 1 {
		t.Fatal(packs, err)
	}
	p := packs[0]
	if p.Voltage != 53.589 || p.Remaining != 47.5 || p.Full != 50 || p.SOC != 95 || p.Cells[0] != 3.394 || p.Temps[0].Value != 26.8 {
		t.Errorf("%+v", p)
	}
}
