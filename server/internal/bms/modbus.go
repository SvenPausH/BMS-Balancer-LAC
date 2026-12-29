package bms

import (
	"context"
	"fmt"
)

// Modbus-RTU, nur die drei Lesefunktionen.
const (
	modbusCoils   = 0x01
	modbusHolding = 0x03
	modbusInput   = 0x04
)

func modbusCRC(b []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, v := range b {
		crc ^= uint16(v)
		for i := 0; i < 8; i++ {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func modbusRequest(address int, function byte, start, count int) ([]byte, error) {
	if function != modbusCoils && function != modbusHolding && function != modbusInput {
		return nil, fmt.Errorf("Modbus-Funktion %02X ist kein Lesebefehl und gesperrt", function)
	}
	f := []byte{byte(address), function, byte(start >> 8), byte(start), byte(count >> 8), byte(count)}
	crc := modbusCRC(f)
	return append(f, byte(crc), byte(crc>>8)), nil
}

// modbusAnswer sucht die Antwort oder Fehlermeldung (5 Bytes) auf eine Anfrage.
func modbusAnswer(buf []byte, address int, function byte, size int) []byte {
	for ; len(buf) >= 5; buf = buf[1:] {
		n := 0
		switch {
		case buf[0] != byte(address):
			continue
		case buf[1] == function && int(buf[2]) == size:
			n = size + 5
		case buf[1] == function|0x80:
			n = 5
		}
		if n == 0 || len(buf) < n {
			continue
		}
		if crc := modbusCRC(buf[:n-2]); buf[n-2] == byte(crc) && buf[n-1] == byte(crc>>8) {
			return buf[:n]
		}
	}
	return nil
}

// modbusRead liefert die Nutzdaten von count Registern oder Schaltern (coils).
func modbusRead(ctx context.Context, bus Bus, address int, function byte, start, count int) ([]byte, error) {
	req, err := modbusRequest(address, function, start, count)
	if err != nil {
		return nil, err
	}
	size := 2 * count
	if function == modbusCoils {
		size = (count + 7) / 8
	}
	f, err := bus.Query(ctx, req, func(buf []byte) []byte { return modbusAnswer(buf, address, function, size) })
	if err != nil {
		return nil, err
	}
	if f[1] != function {
		return nil, fmt.Errorf("BMS meldet Modbus-Fehler %02X bei Adresse %04X", f[2], start)
	}
	return f[3 : 3+size], nil
}
