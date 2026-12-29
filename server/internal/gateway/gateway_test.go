package gateway

import (
	"bytes"
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// Ein anderer Teilnehmer sendet alle 100 ms. Nur Anfragen in der ersten Haelfte
// der Pause danach kommen ohne Zusammenstoss durch.
func TestQueryUsesGaps(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var last atomic.Int64
		go func() {
			b := make([]byte, 100)
			for {
				if _, err := c.Read(b); err != nil {
					return
				}
				if time.Since(time.UnixMilli(last.Load())) < 50*time.Millisecond {
					c.Write([]byte("ANTWORT"))
				}
			}
		}()
		for {
			c.Write([]byte("SCA"))
			time.Sleep(3 * time.Millisecond)
			last.Store(time.Now().UnixMilli())
			if _, err := c.Write([]byte("N")); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	first := 0
	r := &RS485{Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, Timeout: 300 * time.Millisecond,
		Gap: func(b []byte) bool { return bytes.HasSuffix(b, []byte("SCAN")) },
		Trace: func(e Exchange) {
			if e.Attempt == 1 && e.Err == nil {
				first++
			}
		}}
	defer r.Shutdown()
	query := func() {
		r.Query(context.Background(), []byte("?"), func(b []byte) []byte {
			if i := bytes.Index(b, []byte("ANTWORT")); i >= 0 {
				return b[i : i+7]
			}
			return nil
		})
	}
	query() // danach sind die Pausen bekannt
	r.Listen(context.Background(), 250*time.Millisecond, func([]byte) {})
	first = 0
	for i := range 20 {
		time.Sleep(time.Duration(i*13%100) * time.Millisecond)
		query()
	}
	if first < 19 {
		t.Errorf("nur %d von 20 Anfragen beim ersten Versuch beantwortet", first)
	}
}

func TestKeyProof(t *testing.T) {
	// Vergleichswert: printf 'abc:2485' | openssl dgst -sha256 -hmac geheimer-schluessel
	if got := KeyProof("geheimer-schluessel", "abc", 2485); got != "de860b809656a4ce63e1ff86ef5995f65176c8fd62c855cd7881b6caf4d565b9" {
		t.Error(got)
	}
}
