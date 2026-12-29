package bms

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

// Echte Mitschnitte und Beispiele aus den Beschreibungen der Hersteller, siehe
// LIZENZEN.md. Seriennummern enthalten sie nicht.
var (
	// esphome-jk-bms, JK-BD6A17S6P-7.1.0H-UART-TTL.txt
	jkCapture = unhex("4E570121000000000600017930010C81020C81030C82040C81050C83060C81070C71080C81090C7C0A0C830B0C820C0C830D0C830E0C830F0C83100C82800012810010820010831401840045850F860287001189000005008A00108B00008C00038E16D08F1090900E42910DDE920005930A5A940ABE95000596012C97003C98012C99001E9A001E9B0D7A9C000A9D019E005A9F0046A00064A10064A20014A30046A40046A50000A60005A7FFECA8FFF6A910AA00000051AB01AC01AD02D5AE01AF01B0000AB114B231323334353600000000B300B4496E707574205573B532313036B600016400B748372E585F5F53372E312E30485F5FB800B900000000BA425433303732303230313230303030323030353231303031C001000000006800004AB1")
	// esphome-jbd-bms, JBD-SP04S034-L4S-200A-B-U
	jbdBasicCapture = unhex("DD03001D0618000001F201F400002C7C00000000000080640304030B8B0B8A0B84FA8D77")
	jbdCellCapture  = unhex("DD0400080F450F3D0F370F3DFEC677")
	// SEPLOS BMS Communication Protocol V2.0
	seplosAnalogExample = []byte("~2000460010960001100CD70CE90CF40CD60CEF0CE50CE10CDC0CE90CF00CE80CEF0CEA0CDA0CDE0CD8060BA60BA00B970BA60BA50BA2FD5C14A0344E0A426803134650004603E8149F0000000000000000DC6C\r")
	seplosAlarmExample  = []byte("~20004600A06000010F000000000000000000000000000000060000000000000000140000000000000300000200000000000000000002EB74\r")
	// bsc_fw, Kommentare in SylcinBms.cpp
	sylcinAnalogExample = []byte("~52014600408401100D1A0D1D0D180D180D180D1E0D1A0D1A0D170D1A0D180D1D0D270D1A0D1A0D1906003F004000400040003E003E0AB314F73599064E2000124464000000000000E1BE\r")
	sylcinAlarmExample  = []byte("~52014600F05C01100000000000000000000000000000000006000000000000000000000F0000000000A300000000000000000000EC0E\r")
	// XZH BMS Modbus-RTU Protocol V0.3 (Seplos)
	seplosV3Pack  = unhex("00042414A100004E204E20000003E803E800000CE40B800CE60CE40B820B7F000000B400B403E8DBF6")
	seplosV3Cells = unhex("0004340CE60CE40CE50CE40CE40CE50CE50CE40CE40CE40CE50CE50CE40CE50CE40CE40B810B820B7F0B7F0AAB0AAB0AAB0AAB0B910B8334DE")
	seplosV3State = unhex("0001120000000000000000100000000000000300006A24")
)

var errSilent = errors.New("keine Antwort")

// fakeBus antwortet nur auf genau die erwarteten Anfragen. Vor jeder Antwort
// kommen Muell und das Echo der Anfrage, wie an manchen Adaptern.
type fakeBus struct {
	t       *testing.T
	answers map[string][]byte
	asked   []string
}

func (b *fakeBus) Query(_ context.Context, request []byte, extract func([]byte) []byte) ([]byte, error) {
	b.asked = append(b.asked, fmt.Sprintf("%X", request))
	noise := append([]byte{0x00, 0xFF, 0x7E, 0xDD, 0x4E}, request...)
	if got := extract(noise); got != nil {
		b.t.Errorf("Echo als Antwort angenommen: %X", got)
	}
	answer, ok := b.answers[string(request)]
	if !ok {
		return nil, errSilent
	}
	if got := extract(append(slices.Clone(noise), answer[:len(answer)-1]...)); got != nil {
		b.t.Errorf("unvollständige Antwort angenommen: %X", got)
	}
	broken := slices.Clone(answer)
	broken[len(broken)/2] ^= 1
	if got := extract(broken); got != nil {
		b.t.Errorf("Antwort mit falscher Prüfsumme angenommen: %X", got)
	}
	if got := extract(append(noise, answer...)); got != nil {
		return got, nil
	}
	return nil, errSilent
}

func readOne(t *testing.T, d Driver, address int, answers map[string][]byte) Pack {
	t.Helper()
	packs, err := d.Read(context.Background(), &fakeBus{t: t, answers: answers}, address)
	if err != nil || len(packs) != 1 {
		t.Fatalf("%s: %v, %d Akkus", d.Name(), err, len(packs))
	}
	if packs[0].Address != address {
		t.Errorf("Adresse %d", packs[0].Address)
	}
	return packs[0]
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Errorf("%s: %v, erwartet %v", what, got, want)
	}
}

func check(t *testing.T, p Pack, voltage, current, soc, remaining, full float64, cycles, cells int, firstCell float64, temps ...float64) {
	t.Helper()
	near(t, "Spannung", p.Voltage, voltage)
	near(t, "Strom", p.Current, current)
	near(t, "SOC", p.SOC, soc)
	near(t, "Restkapazität", p.Remaining, remaining)
	near(t, "Kapazität", p.Full, full)
	near(t, "Zyklen", float64(p.Cycles), float64(cycles))
	if len(p.Cells) != cells {
		t.Fatalf("%d Zellen, erwartet %d", len(p.Cells), cells)
	}
	near(t, "Zelle 1", p.Cells[0], firstCell)
	if len(p.Temps) != len(temps) {
		t.Fatalf("Temperaturen %v, erwartet %v", p.Temps, temps)
	}
	for i, v := range temps {
		near(t, p.Temps[i].Name, p.Temps[i].Value, v)
	}
}

func switches(t *testing.T, p Pack, charge, discharge bool) {
	t.Helper()
	if p.ChargeMOS == nil || p.DischMOS == nil || *p.ChargeMOS != charge || *p.DischMOS != discharge {
		t.Errorf("Schalter: Laden %v, Entladen %v", p.ChargeMOS, p.DischMOS)
	}
}

func quiet(t *testing.T, p Pack) {
	t.Helper()
	if len(p.Warnings)+len(p.Protections)+len(p.Balancing) != 0 {
		t.Errorf("unerwartete Meldungen: %v %v %v", p.Warnings, p.Protections, p.Balancing)
	}
}

func TestJKCapture(t *testing.T) {
	p := readOne(t, JK{}, 1, map[string][]byte{string(jkRequest): jkCapture})
	check(t, p, 51.21, -0.69, 15, 12.15, 81, 17, 16, 3.201, 18, 16, 16)
	switches(t, p, true, true)
	quiet(t, p)
}

func TestJBDCapture(t *testing.T) {
	answers := map[string][]byte{
		string(unhex("DDA50300FFFD77")): jbdBasicCapture,
		string(unhex("DDA50400FFFC77")): jbdCellCapture,
	}
	p := readOne(t, JBD{}, 1, answers)
	check(t, p, 15.6, 0, 100, 4.98, 5, 0, 4, 3.909, 22.4, 22.3, 21.7)
	switches(t, p, true, true)
	quiet(t, p)

	// Nachgebaut: grosse BMS zaehlen in 100 mA, Zellen 1 und 3 gleichen aus.
	data := slices.Clone(jbdBasicCapture[4:33])
	copy(data[2:], unhex("FB2E0BB80FA0"))
	data[13], data[17], data[20] = 5, 2, 0x83
	p, err := jbdBasic(data, 1)
	near(t, "Strom", p.Current, -123.4)
	near(t, "Rest", p.Remaining, 300)
	near(t, "Voll", p.Full, 400)
	if err != nil || !slices.Equal(p.Balancing, []int{1, 3}) || !slices.Equal(p.Protections, []string{"Zelle Unterspannung"}) {
		t.Error(err, p.Balancing, p.Protections)
	}
}

func TestSeplosExample(t *testing.T) {
	alarmReq, _ := seplosRequest(0x20, 0, 0x44)
	p := readOne(t, Seplos{}, 0, map[string][]byte{"~20004642E00200FD37\r": seplosAnalogExample, string(alarmReq): seplosAlarmExample})
	check(t, p, 52.8, -6.76, 78.7, 133.9, 170, 70, 16, 3.287, 25.1, 24.5, 23.6, 25.1, 25, 24.7)
	near(t, "Nennkapazität", p.Design, 180)
	near(t, "SOH", *p.SOH, 100)
	switches(t, p, true, true)
}

func TestSylcinExample(t *testing.T) {
	alarmReq, _ := seplosRequest(0x52, 1, 0x44)
	p := readOne(t, Sylcin{}, 1, map[string][]byte{"~52014642E00201FD30\r": sylcinAnalogExample, string(alarmReq): sylcinAlarmExample})
	check(t, p, 53.67, 27.39, 68, 137.21, 200, 18, 16, 3.354, 23, 24, 24, 24, 22, 22)
	near(t, "SOH", *p.SOH, 100)
}

func TestSeplosV3Example(t *testing.T) {
	p := readOne(t, SeplosV3{}, 0, map[string][]byte{
		string(unhex("0004100000127516")): seplosV3Pack,
		string(unhex("00041100001A752C")): seplosV3Cells,
		string(unhex("00011200009038CF")): seplosV3State,
	})
	check(t, p, 52.81, 0, 100, 200, 200, 0, 16, 3.302, 21.4, 21.5, 21.2, 21.2, 23, 21.6)
	near(t, "Ladestrom", *p.MaxCharge, 180)
	switches(t, p, true, true)
	quiet(t, p)
}

// Von DALY und JK Inverter gibt es keinen seriellen Mitschnitt. Die Rahmen sind
// nach der Beschreibung nachgebaut und pruefen nur, ob Programm und Beschreibung
// zusammenpassen.
func dalyFrame(command byte, data string) []byte {
	f := append([]byte{0xA5, 0x01, command, 8}, unhex(data)...)
	return append(f, dalyChecksum(f))
}

func TestDalyConstructed(t *testing.T) {
	answers := map[string][]byte{}
	add := func(command byte, data ...string) {
		req, err := dalyRequest(command)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range data {
			answers[string(req)] = append(answers[string(req)], dalyFrame(command, d)...)
		}
	}
	add(0x90, "0214 0000 74CC 0323")                          // 53,2 V, -10,0 A, 80,3 %
	add(0x93, "02 01 00 05 0001 86A0")                        // Laden ein, Entladen aus, 100 Ah
	add(0x94, "04 02 00 00 00 0011 00")                       // 4 Zellen, 2 Fuehler, 17 Zyklen
	add(0x95, "01 0CE4 0CE5 0CE6 00", "02 0CE7 0000 0000 00") // 3,300 V ...
	add(0x96, "01 41 26 00 00 00 00 00")                      // 25 und -2 Grad
	add(0x97, "05 00 00 00 00 00 00 00")
	add(0x98, "01 02 00 00 00 00 04 00")
	p := readOne(t, Daly{}, 1, answers)
	check(t, p, 53.2, -10, 80.3, 100, 0, 17, 4, 3.3, 25, -2)
	near(t, "Zelle 4", p.Cells[3], 3.303)
	switches(t, p, true, false)
	if !slices.Equal(p.Balancing, []int{1, 3}) || !slices.Equal(p.Warnings, []string{"Zelle Überspannung"}) ||
		!slices.Equal(p.Protections, []string{"Laden: Übertemperatur", "Kurzschluss"}) {
		t.Error(p.Balancing, p.Warnings, p.Protections)
	}
}

func modbusFrame(address int, function byte, data []byte) []byte {
	f := append([]byte{byte(address), function, byte(len(data))}, data...)
	crc := modbusCRC(f)
	return append(f, byte(crc), byte(crc>>8))
}

func jkInverterAnswers(t *testing.T, address int) map[string][]byte {
	answers := map[string][]byte{}
	add := func(start, count int, data []byte) {
		req, err := modbusRequest(address, modbusHolding, start, count)
		if err != nil || len(data) != 2*count {
			t.Fatal(err, len(data))
		}
		answers[string(req)] = modbusFrame(address, modbusHolding, data)
	}
	cells := make([]byte, 74)
	for i := 0; i < 16; i++ {
		cells[2*i], cells[2*i+1] = 0x0C, 0xE4
	}
	add(0x1200, 37, cells)
	add(0x128A, 28, unhex("00FA 00000000 0000CE40 00000000 FFFFD8F0 00C8 FFF6"+
		"00000010 0000 01 50 0003D090 0004E200 00000011 00000000 64 00000000000000 01 00"))
	add(0x12F8, 3, unhex("00D2 F830 00DC")) // der mittlere Fuehler fehlt
	return answers
}

func TestJKInverterConstructed(t *testing.T) {
	p := readOne(t, JKInverter{}, 3, jkInverterAnswers(t, 3))
	check(t, p, 52.8, -10, 80, 250, 320, 17, 16, 3.3, 25, 20, -1, 21, 22)
	near(t, "SOH", *p.SOH, 100)
	switches(t, p, true, false)
	if !*p.BalancerActive || !slices.Equal(p.Protections, []string{"Zelle Überspannung"}) {
		t.Error(*p.BalancerActive, p.Protections)
	}
}

// Kein neuer Treiber darf etwas anderes als Lesebefehle bauen koennen.
func TestNewDriversOnlyRead(t *testing.T) {
	for i := 0; i < 256; i++ {
		c := byte(i)
		if _, err := modbusRequest(1, c, 0, 1); (err == nil) != (c == 1 || c == 3 || c == 4) {
			t.Errorf("Modbus-Funktion %02X: %v", c, err)
		}
		if _, err := dalyRequest(c); (err == nil) != (c >= 0x90 && c <= 0x98) {
			t.Errorf("DALY-Befehl %02X: %v", c, err)
		}
		if _, err := seplosRequest(0x20, 1, c); (err == nil) != (c == 0x42 || c == 0x44) {
			t.Errorf("Seplos-Befehl %02X: %v", c, err)
		}
		if f := jbdRequest(c); f[1] != 0xA5 {
			t.Errorf("JBD-Anfrage %X ist kein Lesen", f)
		}
	}
	if jkRequest[8] != 0x06 {
		t.Error("JK-Anfrage ist kein Lesen")
	}
}

// Antworten eines anderen Akkus am selben Bus duerfen nicht zaehlen.
func TestForeignAddressIgnored(t *testing.T) {
	if seplosAnswer(seplosAnalogExample, 0x20, 1) != nil || seplosAnswer(seplosAnalogExample, 0x52, 0) != nil {
		t.Error("Seplos")
	}
	both := append(slices.Clone(sylcinAnalogExample), seplosAnalogExample...)
	if !bytes.Equal(seplosAnswer(both, 0x20, 0), seplosAnalogExample) {
		t.Error("Seplos hinter fremder Antwort nicht gefunden")
	}
	if modbusAnswer(seplosV3Pack, 1, modbusInput, 36) != nil {
		t.Error("Modbus")
	}
}

func TestModbusError(t *testing.T) {
	req, _ := modbusRequest(3, modbusHolding, 0x1200, 37)
	f := []byte{3, 0x83, 2}
	crc := modbusCRC(f)
	_, err := JKInverter{}.Read(context.Background(), &fakeBus{t: t, answers: map[string][]byte{string(req): append(f, byte(crc), byte(crc>>8))}}, 3)
	if err == nil || !strings.Contains(err.Error(), "Modbus-Fehler 02") {
		t.Error(err)
	}
}

// Verkuerzte Nutzdaten muessen einen Fehler geben, nie einen Absturz.
func TestTruncatedData(t *testing.T) {
	analog, _ := pacePayload(seplosAnalogExample)
	alarm, _ := pacePayload(seplosAlarmExample)
	sylAnalog, _ := pacePayload(sylcinAnalogExample)
	sylAlarm, _ := pacePayload(sylcinAlarmExample)
	for name, c := range map[string]struct {
		data   []byte
		must   int // so viele Bytes sind mindestens noetig
		decode func([]byte) error
	}{
		"JBD":           {jbdBasicCapture[4:33], 29, func(b []byte) error { _, err := jbdBasic(b, 1); return err }},
		"JK":            {jkCapture[11 : len(jkCapture)-9], 60, func(b []byte) error { _, err := jkDecode(b, 1); return err }},
		"Seplos":        {analog, 60, func(b []byte) error { return seplosAnalog(b, &Pack{}) }},
		"Seplos-Alarme": {alarm, 40, func(b []byte) error { return seplosAlarms(b, &Pack{}) }},
		"Sylcin":        {sylAnalog, 60, func(b []byte) error { return sylcinAnalog(b, &Pack{}) }},
		"Sylcin-Alarme": {sylAlarm, 30, func(b []byte) error { return sylcinAlarms(b, &Pack{}) }},
		"Seplos-V3-Pack": {seplosV3Pack[3:39], 34, func(b []byte) error {
			_, err := seplosV3Decode(b, seplosV3Cells[3:55], seplosV3State[3:21], 0)
			return err
		}},
	} {
		if err := c.decode(c.data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for n := range c.data {
			if err := c.decode(c.data[:n]); err == nil && n < c.must {
				t.Errorf("%s: %d von %d Bytes angenommen", name, n, len(c.data))
			}
		}
	}
}

func TestDriverList(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range Drivers {
		if seen[d.ID()] || d.Name() == "" || d.Baud() < 1200 || len(d.Addresses()) == 0 {
			t.Errorf("Treiber %q unvollständig oder doppelt", d.ID())
		}
		seen[d.ID()] = true
		if d.Tested() != (d.ID() == "rn") {
			t.Errorf("%s: nur das RN150 ist an echter Hardware bestätigt", d.ID())
		}
	}
	if len(AutoDrivers) != 2 || AutoDrivers[0].ID() != "rn" || AutoDrivers[1].ID() != "pace" {
		t.Error("automatische Suche hat sich geändert")
	}
}
