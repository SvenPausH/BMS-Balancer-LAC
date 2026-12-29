package bms

import "testing"

func TestMonitorRoutine(t *testing.T) {
	for _, c := range []struct {
		cid2, cid3 byte
		routine    bool
	}{{0xC2, 0x0A, true}, {0xC2, 0x09, false}, {0xC0, 0x0A, false}, {0xB0, 0, true}} {
		req, err := rnRequest(2, c.cid2, c.cid3)
		if err != nil {
			t.Fatal(err)
		}
		var m Monitor
		if out := m.Feed(req); len(out) != 1 || out[0].Routine != c.routine {
			t.Errorf("%02X/%02X: %+v", c.cid2, c.cid3, out)
		}
	}
}
