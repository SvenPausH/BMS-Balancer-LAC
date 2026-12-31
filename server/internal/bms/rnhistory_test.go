package bms

import (
	"encoding/hex"
	"fmt"
	"reflect"
	"testing"
)

func TestHistoryRequest(t *testing.T) {
	// Mitschnitt der Gobel-Software (Uhr stellen): derselbe Rahmenbau mit C5 00 00 01.
	got := rnFrame(2, 0xC3, []byte{0xC3, 0x09, 0xC5, 0x5C, 0x02, 0x1A, 0x0C, 0x1D, 0x14, 0x10, 0x22, 0xC5, 0, 0, 1})
	if want := "3745110246c3100fc309c55c021a0c1d141022c5000001fb870d"; hex.EncodeToString(got) != want {
		t.Errorf("%x statt %s", got, want)
	}
	for index, want := range map[int]string{0: "b8c004b801c55c", 1: "b8600ab802c55c0001c5000001", 500: "b8600ab802c55c01f4c5000001"} {
		f, err := rnHistoryRequest(1, index)
		if err != nil || hex.EncodeToString(f[5:len(f)-3]) != want || rnExtract(f) == nil {
			t.Errorf("Eintrag %d: %x, %v", index, f, err)
		}
	}
	if _, err := rnHistoryRequest(1, 0x10000); err == nil {
		t.Error("zu grosse Nummer angenommen")
	}
	if _, err := rnRequest(1, 0xB8, 3); err == nil {
		t.Error("unbekannter Unterbefehl angenommen")
	}
}

// Erster Eintrag aus dem Verlauf eines echten RN150, wie ihn die
// Gobel-Software als CSV speichert, in das Rahmenformat zurueckgerechnet.
func TestDecodeHistory(t *testing.T) {
	stamp := 19<<26 | 46<<20 | 19<<15 | 29<<10 | 12<<6 | 26
	b := fmt.Sprintf("01%08x%04x%08x%04x%04x%04x%04x", stamp, 0, 51030, 16774, 27636, 3190, 3179)
	b += "01000100" + "01800000" + "0000" + "00000010" + "10"
	cells := []float64{3.188, 3.188, 3.189, 3.189, 3.187, 3.186, 3.190, 3.189, 3.189, 3.185, 3.184, 3.186, 3.188, 3.190, 3.189, 3.179}
	for _, v := range cells {
		b += fmt.Sprintf("%04x", int(v*1000+.5))
	}
	b += fmt.Sprintf("04%04x%04x%04x%04x01%04x01%04x", 2731+160, 2731+170, 2731+160, 2731-55, 2731+180, 2731+180) + fmt.Sprintf("%080x", 0)
	raw, err := hex.DecodeString(b)
	if err != nil {
		t.Fatal(err)
	}
	e, err := rnDecodeHistory(raw)
	if err != nil {
		t.Fatal(err)
	}
	if e.Time != "2026-12-29 19:46:19" || e.Voltage != 51.03 || e.Remaining != 167.74 || e.Full != 276.36 || e.MaxCell != 3.19 || e.MinCell != 3.179 {
		t.Errorf("%+v", e)
	}
	if !reflect.DeepEqual(e.Cells, cells) || !reflect.DeepEqual(e.CellTemps, []float64{16, 17, 16, -5.5}) || e.MOSTemps[0] != 18 || e.Ambient[0] != 18 {
		t.Errorf("%+v", e)
	}
	if !reflect.DeepEqual(e.Alarms, []string{"Zelle Überspannung", "Zellunterschied zu groß"}) || !reflect.DeepEqual(e.Protects, []string{"Zelle Überspannung", "Voll geladen"}) || !reflect.DeepEqual(e.Faults, []string{"Sonstige Störung (Bit 28)"}) {
		t.Errorf("%q %q %q", e.Alarms, e.Protects, e.Faults)
	}
	if _, err := rnDecodeHistory(raw[:50]); err == nil {
		t.Error("zu kurzer Eintrag angenommen")
	}
}
