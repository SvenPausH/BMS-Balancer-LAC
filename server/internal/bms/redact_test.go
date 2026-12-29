package bms

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestRedactKeepsMeasurements(t *testing.T) {
	for name, b := range map[string][]byte{
		"RN": rnAnalogExample, "RN-Warnungen": rnWarningExample, "JBD": jbdBasicCapture, "JBD-Zellen": jbdCellCapture,
		"Seplos": seplosAnalogExample, "Seplos-Alarme": seplosAlarmExample, "Sylcin": sylcinAnalogExample,
		"Seplos V3": seplosV3Pack, "Seplos V3 Zellen": seplosV3Cells,
	} {
		if got := Redact(b); got != fmt.Sprintf("% X", b) {
			t.Errorf("%s verändert: %s", name, got)
		}
	}
}

func TestRedactJK(t *testing.T) {
	at := func(what string) int { return bytes.Index(jkCapture, []byte(what)) }
	password, name, maker, version := at("123456"), at("Input Us"), at("BT3072"), at("H7.X__S7")
	// Auch abgeschnitten oder ohne gueltige Pruefsumme darf nichts durchkommen.
	broken := bytes.Clone(jkCapture)
	broken[len(broken)-1] ^= 1
	for n, b := range [][]byte{jkCapture, broken, jkCapture[:maker+5], jkCapture[:password+4]} {
		f := strings.Fields(Redact(b))
		for _, i := range []int{password, password + 3, name, name + 7, maker, maker + 23} {
			if i < len(f) && f[i] != "XX" {
				t.Errorf("Fall %d: Byte %d lesbar: %s", n, i, f[i])
			}
		}
		if version < len(f) && f[version] != "48" {
			t.Errorf("Fall %d: Softwareversion verdeckt", n)
		}
		if strings.Join(f[:200], " ") != fmt.Sprintf("% X", b[:200]) {
			t.Errorf("Fall %d: Messwerte verdeckt", n)
		}
	}
}

func TestRedactRNSerial(t *testing.T) {
	answer := func(cid2, cid3 byte, data string) []byte {
		info := append([]byte{cid2, cid3, 0xC5, 0x5C}, data...)
		l := rnLength(len(info))
		f := append([]byte{0x37, 0x45, 0x11, 1, 0x46, 0, byte(l >> 8), byte(l)}, info...)
		sum := rnChecksum(f[2:])
		return append(f, byte(sum>>8), byte(sum), 0x0D)
	}
	for _, c := range []struct {
		cid2, cid3 byte
		hidden     bool
	}{{0xA1, 0, true}, {0xC2, 6, true}, {0xC2, 0x0A, true}, {0xC2, 7, false}} {
		full := answer(c.cid2, c.cid3, "AB-12\x01\x02 345678901")
		for _, b := range [][]byte{full, full[:16]} {
			f := strings.Fields(Redact(append([]byte{0x00, 0x37}, b...)))
			for i := 14; i < min(len(f), 14+17); i++ {
				if (f[i] == "XX") != c.hidden {
					t.Errorf("%02X/%02X Byte %d: %s", c.cid2, c.cid3, i, f[i])
				}
			}
			if f[10] == "XX" {
				t.Error("Befehl verdeckt")
			}
		}
	}
}

func TestRedactHexText(t *testing.T) {
	// "SN12345678" als Hexzahlen im Text, wie PACE eine Seriennummer sendet.
	got := Redact([]byte("~25004600E0E10CE4534E31323334353637380CE5FFFF\r"))
	plain := bytes.ReplaceAll(unhex(strings.ReplaceAll(got, "XX", "2A")), []byte("*"), []byte("#"))
	if string(plain) != "~25004600E0E10CE4####################0CE5FFFF\r" {
		t.Errorf("%s", plain)
	}
}
