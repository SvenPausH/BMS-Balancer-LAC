package bms

import (
	"fmt"
	"sync"
	"time"
)

// Overhearer liest mit, was die Akkus am Bus untereinander reden. Bei
// mehreren RN150 fragt der Hauptakku die anderen regelmaessig ab (B0 und B1).
// Diese Antworten sind genauso brauchbar wie eigene Abfragen.
type Overhearer struct {
	mu      sync.Mutex
	buf     []byte
	pending map[int]pendingPack // Messwerte, zu denen die Warnungen noch fehlen
	counts  map[string]int
	garbled int
}

type pendingPack struct {
	pack Pack
	at   time.Time
}

const (
	overhearKeep = 512 // laengste erwartete Nachricht, mehr wird nicht aufgehoben
	pairWithin   = 5 * time.Second
)

// Feed nimmt empfangene Bytes auf und liefert Akkus, deren Messwerte und
// Warnungen vollstaendig mitgelesen wurden.
func (o *Overhearer) Feed(b []byte) []Pack {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.pending == nil {
		o.pending, o.counts = map[int]pendingPack{}, map[string]int{}
	}
	o.buf = append(o.buf, b...)
	var done []Pack
	for {
		f, skipped, rest := nextFrame(o.buf)
		if f == nil {
			break
		}
		o.garbled += skipped
		o.counts[describe(f)]++
		done = append(done, o.use(f)...)
		o.buf = rest
	}
	if drop := len(o.buf) - overhearKeep; drop > 0 {
		o.garbled += drop
		o.buf = append([]byte(nil), o.buf[drop:]...)
	}
	return done
}

func (o *Overhearer) use(f []byte) []Pack {
	if f[5] != 0 || len(f) < 19 || f[9] != 0 {
		return nil
	}
	data, err := rnPayload(f, f[8], 0)
	if err != nil {
		return nil
	}
	switch f[8] {
	case 0xB0:
		packs, err := rnAnalog(data)
		if err != nil {
			return nil
		}
		for _, p := range packs {
			o.pending[p.Address] = pendingPack{p, time.Now()}
		}
	case 0xB1:
		var packs []Pack
		for address, p := range o.pending {
			if time.Since(p.at) > pairWithin {
				delete(o.pending, address)
			} else {
				packs = append(packs, p.pack)
			}
		}
		if rnWarnings(data, packs) != nil {
			return nil
		}
		var done []Pack
		for _, p := range packs {
			if p.ChargeMOS != nil { // fuer diesen Akku waren Warnungen dabei
				done = append(done, p)
				delete(o.pending, p.Address)
			}
		}
		return done
	}
	return nil
}

// Summary liefert die Zaehler seit dem letzten Aufruf und setzt sie zurueck.
func (o *Overhearer) Summary() (counts map[string]int, garbled int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	counts, garbled = o.counts, o.garbled
	o.counts, o.garbled = map[string]int{}, 0
	return counts, garbled
}

func describe(f []byte) string {
	if f[5] < 0xA0 {
		if len(f) >= 19 {
			return fmt.Sprintf("Antwort %02X/%02X Adresse %d", f[8], f[9], f[3])
		}
		return fmt.Sprintf("Fehlerantwort %02X Adresse %d", f[5], f[3])
	}
	cid3 := byte(0)
	if len(f) >= 15 {
		cid3 = f[9]
	}
	return fmt.Sprintf("Anfrage %02X/%02X Adresse %d", f[5], cid3, f[3])
}
