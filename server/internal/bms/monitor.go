package bms

import "fmt"

// Message ist ein Stueck Busverkehr beim reinen Mithoeren.
type Message struct {
	Text    string // Beschreibung, bei Unlesbarem leer
	Raw     []byte
	Routine bool // staendiger Verkehr der Akkus untereinander (E0, B0, B1, C2/0A)
	Write   bool // Schreibbefehl
}

// Monitor zerlegt mitgehoerten RN-Verkehr in Nachrichten. Er sendet nichts.
type Monitor struct{ buf []byte }

// Feed nimmt empfangene Bytes auf.
func (m *Monitor) Feed(b []byte) []Message {
	m.buf = append(m.buf, b...)
	var out []Message
	for {
		f, skipped, rest := nextFrame(m.buf)
		if f == nil {
			break
		}
		if skipped > 0 {
			out = append(out, Message{Raw: append([]byte(nil), m.buf[:skipped]...)})
		}
		out = append(out, rnMessage(append([]byte(nil), f...)))
		m.buf = rest
	}
	if drop := len(m.buf) - overhearKeep; drop > 0 {
		out = append(out, Message{Raw: append([]byte(nil), m.buf[:drop]...)})
		m.buf = append([]byte(nil), m.buf[drop:]...)
	}
	return out
}

// Flush liefert nach einer Sendepause, was zu keiner Nachricht wurde.
func (m *Monitor) Flush() []Message {
	if len(m.buf) == 0 {
		return nil
	}
	out := []Message{{Raw: m.buf}}
	m.buf = nil
	return out
}

func rnMessage(f []byte) Message {
	m := Message{Text: describe(f), Raw: f}
	code := f[5]
	if code < 0xA0 && len(f) >= 15 {
		code = f[8] // Antwort: Befehl steht in den Daten
	}
	// Etwa jede Minute liest der Hauptakku auch die Seriennummer der anderen.
	serial := code == 0xC2 && len(f) >= 15 && f[9] == 0x0A
	switch code {
	case 0xE0, 0xB0, 0xB1, 0xC2:
		m.Routine = code != 0xC2 || serial
	case 0xA2, 0xA8, 0xC1, 0xC3, 0xC9, 0xD1:
		if m.Write = f[5] == code; m.Write {
			m.Text = "SCHREIBBEFEHL " + m.Text
		}
	}
	if len(f) == 15 && f[5] == 0 {
		m.Text = fmt.Sprintf("Bestätigung %02X/%02X Adresse %d", f[8], f[9], f[3])
	} else if len(f) == 11 && f[5] == 0 {
		m.Text = fmt.Sprintf("Bestätigung Adresse %d", f[3])
	}
	return m
}
