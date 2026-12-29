package app

import (
	"strings"
	"testing"
)

func TestReset(t *testing.T) {
	if s := resetReason("7"); !strings.HasPrefix(s, "Hardware-Watchdog") || !strings.HasSuffix(s, "(7)") {
		t.Error(s)
	}
	if s := resetReason("42"); s != "unbekannt (42)" {
		t.Error(s)
	}
	up := func(s string) map[string]string { return map[string]string{"uptime": s} }
	if !restarted(up("2313"), up("12")) || restarted(up("12"), up("22")) || restarted(nil, up("5")) {
		t.Error("Neustart falsch erkannt")
	}
}
