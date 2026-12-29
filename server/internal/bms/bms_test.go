package bms

import (
	"bytes"
	"encoding/hex"
	"reflect"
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
	v := rnDecodeSetting(0xC0, 1, data)
	if len(v) != 8 || v[7].Value != "-2 A" || v[1].Value != "3,650 V" || v[4].Value != "3,800 V" {
		t.Errorf("%v", v)
	}
	if rnDecodeSetting(0xC0, 2, data[:20]) != nil {
		t.Error("Unterspannung mit unbekannter Länge entschlüsselt")
	}
	if v := rnDecodeSetting(0xC2, 6, []byte("\x01\x00JLD-BMS V0.00.05\x00\x00")); len(v) != 1 || v[0].Value != "JLD-BMS V0.00.05" {
		t.Errorf("Text falsch: %v", v)
	}
	if v := rnDecodeSetting(0xC2, 4, []byte{1, 1, 0x0D, 0x48, 0, 30}); v != nil {
		t.Errorf("Zahlen als Text gelesen: %v", v)
	}
	data, err = rnPayload(rnExtract(rnInverterEx), 0xC2, 0x40)
	if err != nil {
		t.Fatal(err)
	}
	v = rnDecodeSetting(0xC2, 0x40, data)
	want := []Value{{"Ladeschlussspannung", "57,4 V"}, {"Entladeschlussspannung", "41,6 V"},
		{"Max. Ladestrom", "35,0 A"}, {"Max. Entladestrom", "-155,5 A"}}
	if !reflect.DeepEqual(v, want) {
		t.Errorf("%v", v)
	}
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
