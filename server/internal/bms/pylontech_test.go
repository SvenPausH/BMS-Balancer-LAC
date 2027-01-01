package bms

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Beispiel eines 50-Ah-Akkus aus der Beschreibung V2.8, mit gueltiger Pruefsumme.
const pylonExampleSmall = "~20014600C06E11010F0D450D440D450D440D450D440D3E0D450D4A0D4A0D4B0D4A0D4A0D4A0D4A050BC30BC30BC30BCD0BCD0000C725BF6802C3500002E553\r"

// Beispiel eines 74-Ah-Akkus aus "PYLON low voltage Protocol RS485 V3.3", Kapitel 4.
// Dort steht am Ende E1A2, das passt nicht zum gedruckten Inhalt; hier ist die
// Pruefsumme berichtigt.
const pylonExample = "~20024600F07A11020F0D450D440D450D440D450D440D3E0D450D4A0D4A0D4B0D4A0D4A0D4A0D4A050BC30BC30BC30BCD0BCD0000C725FFFF04FFFF000200CA58012110E27A\r"

// pylonFrame baut eine Antwort. Zu den Warnungen gibt es kein Beispiel.
func pylonFrame(version, address int, info string) string {
	body := fmt.Sprintf("%02X%02X4600%04X%s", version, address, rnLength(len(info)), info)
	return fmt.Sprintf("~%s%04X\r", body, paceChecksum([]byte(body)))
}

func pylonAnswers(t *testing.T, address int, analog, alarms string) map[string][]byte {
	t.Helper()
	req, err := pylonRequest(address, 0x44)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := pylonRequest(address, 0x42)
	return map[string][]byte{string(first): []byte(analog), string(req): []byte(alarms)}
}

const (
	pylonQuiet = "00020F" + "000000000000000000000000000000" + "050000000000" + "000000" + "0006000000"
	// Zelle 2 zu leer, Zelle 3 zu voll, Fuehler 1 zu warm, Akku zu leer und
	// Entladestrom zu hoch, Laden ein, Entladen aus, Zelle 10 gestoert.
	pylonTrouble = "00020F" + "000102000000000000000000000000" + "050200000000" + "000101" + "9202000002"
)

func TestPylontechExample(t *testing.T) {
	if req, _ := pylonRequest(2, 0x42); string(req) != "~20024642E00202FD33\r" {
		t.Errorf("Anfrage %q", req)
	}
	p := readOne(t, Pylontech{}, 2, pylonAnswers(t, 2, pylonExample, pylonFrame(0x20, 2, pylonQuiet)))
	check(t, p, 50.981, 0, 70, 51.8, 74, 2, 15, 3.397, 28, 28, 28, 29, 29)
	switches(t, p, true, true)
	quiet(t, p)

	if req, _ := pylonRequest(1, 0x42); string(req) != "~20014642E00201FD35\r" {
		t.Errorf("Anfrage %q", req)
	}
	p = readOne(t, Pylontech{}, 1, pylonAnswers(t, 1, pylonExampleSmall, pylonFrame(0x20, 1, pylonQuiet)))
	check(t, p, 50.981, 0, 98, 49, 50, 2, 15, 3.397, 28, 28, 28, 29, 29)
}

func TestPylontechSmallPackAndAlarms(t *testing.T) {
	// Nachgebaut: bis 65 Ah stehen die Kapazitaeten nur vorn; -4,0 A wie in der
	// Beschreibung, -12,4 Grad, andere Version in der Antwort, zweite Gruppe.
	analog := "0012" + "02" + "0CE40CE5" + "01" + "0A2F" + "FFD8" + "BF68" + "61A8" + "02" + "C350" + "0123"
	p := readOne(t, Pylontech{}, 0x12, pylonAnswers(t, 0x12, pylonFrame(0x25, 0x12, analog), pylonFrame(0x25, 0x12, pylonTrouble)))
	check(t, p, 49, -4, 50, 25, 50, 291, 2, 3.3, -12.4)
	switches(t, p, true, false)
	want := []string{"Zelle Unterspannung", "Zelle Überspannung", "Übertemperatur", "Akku Unterspannung", "Entladestrom zu hoch", "Zelle 10 gestört"}
	if !slices.Equal(p.Protections, want) || p.Warnings != nil {
		t.Errorf("%q %q", p.Protections, p.Warnings)
	}
}

func TestPylontechOnlyReads(t *testing.T) {
	for c := 0; c < 256; c++ {
		if _, err := pylonRequest(2, byte(c)); (err == nil) != (c == 0x42 || c == 0x44) {
			t.Errorf("Befehl %02X: %v", c, err)
		}
	}
}

func TestPylontechAnswers(t *testing.T) {
	if pylonAnswer([]byte(pylonExample), 3) != nil {
		t.Error("Antwort von Akku 2 für Akku 3 angenommen")
	}
	if got := pylonAnswer([]byte(pylonFrame(0x20, 3, "00")+pylonExample), 2); string(got) != pylonExample {
		t.Errorf("%q", got)
	}
	body := "200246900000"
	refused := pylonAnswer([]byte(fmt.Sprintf("~%s%04X\r", body, paceChecksum([]byte(body)))), 2)
	if refused == nil {
		t.Fatal("Ablehnung nicht erkannt")
	}
	if _, err := pacePayload(refused); err == nil || !strings.Contains(err.Error(), "90") {
		t.Error(err)
	}
	analog, _ := pacePayload([]byte(pylonExample))
	alarms := unhex(pylonQuiet)
	for n := range analog {
		if pylonAnalog(analog[:n], &Pack{}) == nil {
			t.Errorf("Messwerte: %d von %d Bytes angenommen", n, len(analog))
		}
	}
	for n := range alarms {
		if pylonAlarms(alarms[:n], &Pack{}) == nil {
			t.Errorf("Warnungen: %d von %d Bytes angenommen", n, len(alarms))
		}
	}
	if err := pylonAnalog(unhex("0002000000000000000002000000"+"00"), &Pack{}); err == nil {
		t.Error("Akku ohne Kapazität angenommen")
	}
}

func TestPylontechRedact(t *testing.T) {
	if got := Redact([]byte(pylonExample)); got != fmt.Sprintf("% X", pylonExample) {
		t.Error("Messwerte verdeckt")
	}
	// Seriennummer (Befehl 93), falls ein Wechselrichter sie abfragt.
	f := pylonFrame(0x20, 2, "02"+fmt.Sprintf("%X", "PPTAP01234567890"))
	if got := strings.Count(Redact([]byte(f)), "XX"); got != 32 {
		t.Errorf("%d Zeichen verdeckt", got)
	}
}
