package neey

import (
	"encoding/hex"
	"testing"
)

func frame(t *testing.T, name string) []byte {
	t.Helper()
	b, err := hex.DecodeString(frames[name])
	if err != nil || len(b) == 0 {
		t.Fatal(name, err)
	}
	return b
}

func TestRequestsMatchCaptures(t *testing.T) {
	for cmd, want := range map[byte]string{
		CmdDeviceInfo: "aa5511010100140000000000000000000000" + "26ff",
		CmdCellInfo:   "aa5511010200140000000000000000000000" + "27ff",
		CmdSettings:   "aa5511010400140000000000000000000000" + "29ff",
	} {
		got, err := Request(cmd)
		if err != nil || hex.EncodeToString(got) != want {
			t.Errorf("%02X: %x, %v", cmd, got, err)
		}
	}
	for cmd := 0; cmd < 256; cmd++ {
		if _, err := Request(byte(cmd)); err == nil && cmd != 1 && cmd != 2 && cmd != 4 {
			t.Errorf("Befehl %02X wurde nicht abgelehnt", cmd)
		}
	}
}

func TestRealCaptures(t *testing.T) {
	for _, c := range []struct {
		device, model, status          string
		cell1, total, current, temp    float64
		trigger, maxA, start, sleep, c float64
	}{
		{"ek-24s4eb", "EK-24S4EB", status[10], 3.3254, 53.22, 0, 25.71, .005, 4, 3.45, 3.4, 314},
		{"ek-24s10eb", "EK-24S10EB", status[10], 3.2896, 52.638, 0, 16.07, .02, 8, 3.42, 3.35, 280},
		{"gw-24s4eb", "GW-24S4EB", status[5], 3.3218, 53.16, 2.056, 26.48, .004, 2, 0, 3, 280},
		{"ek-b24s8e200a", "EK-B24S8E200A", status[5], 0, 0, -8.055, 28.20, .003, 8, 3.38, 3.4, 320},
	} {
		t.Run(c.device, func(t *testing.T) {
			// Alle Rahmen in 20-Byte-Stuecken, davor Muell.
			var a Assembler
			got := map[byte][]byte{}
			stream := []byte{0x55, 0x00, 0xAA}
			for _, n := range []string{"DEVICE_INFO", "SETTINGS", "CELL_INFO"} {
				stream = append(stream, frame(t, c.device+"/"+n+"_FRAME")...)
			}
			for len(stream) > 0 {
				n := min(20, len(stream))
				for _, f := range a.Add(stream[:n]) {
					got[f[4]] = f
				}
				stream = stream[n:]
			}
			if len(got) != 3 {
				t.Fatalf("%d statt 3 Rahmen", len(got))
			}
			info, err := DecodeInfo(got[CmdDeviceInfo])
			if err != nil || info.Model != c.model {
				t.Errorf("%+v %v", info, err)
			}
			s, newLayout, err := DecodeSettings(got[CmdSettings])
			if err != nil || s.CellCount != 16 || !s.Enabled {
				t.Errorf("%+v %v", s, err)
			}
			near(t, "trigger", s.Trigger, c.trigger, .0001)
			near(t, "maxA", s.MaxCurrent, c.maxA, .001)
			near(t, "start", s.StartVoltage, c.start, .001)
			near(t, "sleep", s.SleepVoltage, c.sleep, .001)
			near(t, "capacity", s.Capacity, c.c, .1)
			v, err := DecodeCells(got[CmdCellInfo], newLayout)
			if err != nil || len(v.Voltages) != 16 || v.Status != c.status {
				t.Errorf("%+v %v", v, err)
			}
			if c.cell1 > 0 {
				near(t, "cell1", v.Voltages[0], c.cell1, .001)
				near(t, "total", v.Total, c.total, .01)
			}
			near(t, "current", v.Current, c.current, .01)
			near(t, "temp", v.Temps[0], c.temp, .01)
			if want, ok := map[string]uint32{"ek-24s4eb": 126803, "ek-24s10eb": 332859, "gw-24s4eb": 257597}[c.device]; ok != (v.Uptime != nil) || ok && *v.Uptime != want {
				t.Error("Laufzeit", v.Uptime)
			}
			t.Log(v.Errors)
		})
	}
}

func near(t *testing.T, what string, got, want, tolerance float64) {
	t.Helper()
	if got < want-tolerance || got > want+tolerance {
		t.Errorf("%s: %v statt %v", what, got, want)
	}
}
