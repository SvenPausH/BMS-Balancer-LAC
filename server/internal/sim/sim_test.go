package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/bms"
	"bmsbalancer/internal/gateway"
)

func TestKey(t *testing.T) {
	g, err := Start(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	try := func(key string) (error, error) {
		b := &gateway.BLE{Host: "127.0.0.1", Port: g.BLEPort, Key: key}
		r := &gateway.RS485{Host: "127.0.0.1", Port: g.RS485Port, Key: key, Timeout: 300 * time.Millisecond}
		_, errB := b.Info(context.Background())
		_, errR := bms.RN{}.Read(context.Background(), r, 1)
		// Erst trennen, dann warten: Der Simulator nimmt nur einen Client an.
		b.Shutdown()
		r.Shutdown()
		time.Sleep(50 * time.Millisecond)
		return errB, errR
	}
	g.SetKey("richtiger-schluessel")
	if b, r := try("richtiger-schluessel"); b != nil || r != nil {
		t.Error(b, r)
	}
	for key, want := range map[string]string{"": "verlangt einen Schlüssel", "falscher-schluessel": "lehnt den Schlüssel ab"} {
		if b, r := try(key); b == nil || r == nil || !strings.Contains(b.Error(), want) || !strings.Contains(r.Error(), want) {
			t.Error(key, b, r)
		}
	}
}
