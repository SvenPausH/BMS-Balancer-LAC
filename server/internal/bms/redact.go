package bms

import (
	"bytes"
	"fmt"
	"strings"
)

// Redact schreibt Rohdaten als Hexzahlen und ersetzt Seriennummern und
// Passwoerter durch XX. Es muss auch bei verstuemmelten Daten wirken, denn
// gerade die reicht jemand zur Fehlersuche ein.
func Redact(b []byte) string {
	hide := make([]bool, len(b))
	cover := func(from, n int) {
		for i := max(0, from); i < min(from+n, len(b)); i++ {
			hide[i] = true
		}
	}
	keep := redactRN(b, cover)
	redactJK(b, cover)
	for _, at := range pylonWords.FindAllIndex(b, -1) {
		for i := at[0]; i < at[1]; i++ {
			keep[i] = true
		}
	}
	hideText(b, 1, keep, cover)
	// PACE und Seplos senden Hexzahlen als Text; darin ebenso suchen.
	for at := 0; ; {
		i := bytes.IndexByte(b[at:], '~')
		if i < 0 {
			break
		}
		start := at + i + 1
		n := 0
		for start+n < len(b) && isHexDigit(b[start+n]) {
			n++
		}
		if n >= 12 {
			for k := start; k < start+n; k++ {
				hide[k] = false // eben als langer Text verdeckt
			}
			raw := make([]byte, n/2)
			for k := range raw {
				fmt.Sscanf(string(b[start+2*k:start+2*k+2]), "%02X", &raw[k])
			}
			hideText(raw, 2, nil, func(from, count int) { cover(start+from, count) })
		}
		at = start
	}
	var out strings.Builder
	for i, v := range b {
		if i > 0 {
			out.WriteByte(' ')
		}
		if hide[i] {
			out.WriteString("XX")
		} else {
			fmt.Fprintf(&out, "%02X", v)
		}
	}
	return out.String()
}

func isHexDigit(v byte) bool {
	return v >= '0' && v <= '9' || v >= 'A' && v <= 'F' || v >= 'a' && v <= 'f'
}

// hideText verdeckt jede Folge von mindestens acht Buchstaben und Ziffern.
// scale ist die Zahl der Stellen in den Rohdaten je Zeichen.
func hideText(b []byte, scale int, keep []bool, cover func(from, n int)) {
	run := 0
	for i := 0; i <= len(b); i++ {
		if i < len(b) && (keep == nil || !keep[i]) &&
			(b[i] >= '0' && b[i] <= '9' || b[i] >= 'A' && b[i] <= 'Z' || b[i] >= 'a' && b[i] <= 'z') {
			run++
			continue
		}
		if run >= 8 {
			cover((i-run)*scale, run*scale)
		}
		run = 0
	}
}

// redactRN verdeckt die Seriennummern (A1, C2/06, C2/0A) und liefert die
// Stellen der Softwareversion (C2/07), die lesbar bleiben soll.
func redactRN(b []byte, cover func(from, n int)) (keep []bool) {
	keep = make([]bool, len(b))
	for i := 0; i+10 <= len(b); i++ {
		if b[i] != 0x37 || b[i+1] != 0x45 || b[i+2] != 0x11 || b[i+4] != 0x46 || b[i+5] != 0 {
			continue
		}
		n := int(b[i+6]&15)<<8 | int(b[i+7])
		// Hinter Befehl und Unterbefehl steht meist noch C5 5C.
		start, end := i+10, min(i+8+n, len(b))
		if bytes.HasPrefix(b[start:], []byte{0xC5, 0x5C}) {
			start += 2
		}
		switch code := [2]byte{b[i+8], b[i+9]}; {
		case code[0] == 0xA1, code == [2]byte{0xC2, 0x06}, code == [2]byte{0xC2, 0x0A}:
			cover(start, end-start)
		case code == [2]byte{0xC2, 0x07}:
			for k := start; k < end; k++ {
				keep[k] = true
			}
		}
	}
	return keep
}

// redactJK verdeckt Passwort (B2), Geraetename (B4) und Herstellernummer (BA).
// Es sucht sie am Feld davor, damit es auch ohne heilen Rahmen klappt.
func redactJK(b []byte, cover func(from, n int)) {
	if !bytes.Contains(b, []byte{0x4E, 0x57}) {
		return
	}
	for i := range b {
		for _, f := range []struct {
			before, gap int
			id          byte
			size        int
		}{{0xB1, 2, 0xB2, 10}, {0xB3, 2, 0xB4, 8}, {0xB9, 5, 0xBA, 24}} {
			if b[i] == f.id && i >= f.gap && int(b[i-f.gap]) == f.before {
				cover(i+1, f.size)
			}
		}
	}
}
