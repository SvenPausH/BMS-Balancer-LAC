package app

import (
	"fmt"
	"strconv"
	"time"
)

// resetReason uebersetzt esp_reset_reason() des ESP32 in Klartext.
func resetReason(code string) string {
	text, ok := map[string]string{
		"1": "Strom eingeschaltet oder Reset-Taste",
		"3": "gewollter Neustart durch die Firmware (WLAN weg, neue Einstellungen oder Update)",
		"4": "Absturz der Firmware",
		"5": "Firmware hing (Interrupt-Watchdog)",
		"6": "Firmware hing länger als 90 s (Watchdog)",
		"7": "Hardware-Watchdog, meist beim Einschalten mit unruhiger Versorgung",
		"9": "Unterspannung am ESP32",
	}[code]
	if !ok {
		return "unbekannt (" + code + ")"
	}
	return text + " (" + code + ")"
}

// bootTime rechnet die Laufzeit in Sekunden in den Startzeitpunkt um.
func bootTime(uptime string) (time.Time, bool) {
	s, err := strconv.Atoi(uptime)
	return time.Now().Add(-time.Duration(s) * time.Second), err == nil
}

// restarted meldet, ob die Laufzeit gegenueber der letzten Abfrage gefallen ist.
func restarted(before, now map[string]string) bool {
	old, err1 := strconv.Atoi(before["uptime"])
	cur, err2 := strconv.Atoi(now["uptime"])
	return err1 == nil && err2 == nil && cur < old
}

func describeGateway(info map[string]string) string {
	since := "läuft seit " + info["uptime"] + " s"
	if t, ok := bootTime(info["uptime"]); ok {
		since = "gestartet " + t.Format("02.01. 15:04:05")
	}
	return fmt.Sprintf("Firmware %s, %s, Grund des letzten Neustarts: %s, WLAN %s dBm, freier Speicher %s (Minimum %s)",
		info["fw"], since, resetReason(info["reset"]), info["rssi"], info["heap"], info["minheap"])
}
