package gateway

import (
	"net"
	"syscall"
	"time"
)

const tcpUserTimeout = 0x12 // fehlt im Paket syscall

// limitSilence beendet eine Verbindung, deren Gegenstelle den Empfang nicht
// mehr bestaetigt. Ohne das versucht Linux es rund 15 Minuten lang, und so
// lange saehe ein ESP32 ohne Strom aus wie ein BMS, das nicht antwortet. Ein
// BMS, das wirklich nur schweigt, ist nicht betroffen: Der ESP32 bestaetigt den
// Empfang trotzdem.
func limitSilence(c net.Conn, d time.Duration) {
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		return
	}
	if raw, err := tcp.SyscallConn(); err == nil {
		raw.Control(func(fd uintptr) {
			syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout, int(d.Milliseconds()))
		})
	}
}
