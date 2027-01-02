package main

import "testing"

func TestBMSWrite(t *testing.T) {
	for v, want := range map[string]bool{"": false, "no": false, "0": false, "yes": true, " YES ": true, "ja": true, "true": true} {
		if on, err := bmsWrite(v); err != nil || on != want {
			t.Error(v, on, err)
		}
	}
	if _, err := bmsWrite("2"); err == nil {
		t.Error("2 angenommen")
	}
}
