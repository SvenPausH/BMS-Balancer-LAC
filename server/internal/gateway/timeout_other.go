//go:build !linux

package gateway

import (
	"net"
	"time"
)

func limitSilence(net.Conn, time.Duration) {}
