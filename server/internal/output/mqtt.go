package output

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"
)

// MQTT beschreibt einen Broker (Protokoll 3.1.1).
type MQTT struct {
	Host     string
	Port     int
	TLS      bool
	Insecure bool // Zertifikat nicht pruefen, z. B. beim Cerbo GX
	User     string
	Password string
	ClientID string
	Will     Message // meldet der Broker, wenn die Verbindung abreisst
}

// Message ist eine Nachricht mit QoS 0.
type Message struct {
	Topic   string
	Payload []byte
	Retain  bool
}

// Conn ist eine Verbindung zum Broker. Sie wird nur von einem Ablauf benutzt.
type Conn struct {
	c net.Conn
	r *bufio.Reader
}

const (
	mqttTimeout   = 10 * time.Second
	mqttKeepAlive = 90 // Sekunden; Ping muss oefter kommen
)

var mqttRefused = map[byte]string{
	1: "Protokollversion nicht unterstützt", 2: "Client-Kennung abgelehnt", 3: "Broker nicht bereit",
	4: "Benutzer oder Passwort falsch", 5: "Benutzer, Passwort oder Berechtigung falsch",
}

func mqttString(b []byte, s string) []byte {
	b = append(b, byte(len(s)>>8), byte(len(s)))
	return append(b, s...)
}

func mqttPacket(kind byte, body []byte) []byte {
	b := []byte{kind}
	for n := len(body); ; {
		digit := byte(n % 128)
		if n /= 128; n > 0 {
			b = append(b, digit|0x80)
			continue
		}
		b = append(b, digit)
		break
	}
	return append(b, body...)
}

// explain macht aus Zertifikatsfehlern einen Hinweis.
func explain(err error) error {
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return fmt.Errorf("Zertifikat ist nicht vertrauenswürdig. Ist es selbst signiert, die Option dafür ankreuzen (%w)", cert.Err)
	}
	return err
}

// Dial verbindet und meldet sich an.
func (m MQTT) Dial(ctx context.Context) (*Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, mqttTimeout)
	defer cancel()
	address := net.JoinHostPort(m.Host, strconv.Itoa(m.Port))
	var c net.Conn
	var err error
	if m.TLS {
		d := tls.Dialer{Config: &tls.Config{ServerName: m.Host, InsecureSkipVerify: m.Insecure}}
		c, err = d.DialContext(ctx, "tcp", address)
	} else {
		c, err = new(net.Dialer).DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, fmt.Errorf("MQTT-Broker nicht erreichbar: %w", explain(err))
	}
	conn := &Conn{c, bufio.NewReader(c)}
	if err := conn.login(m); err != nil {
		c.Close()
		return nil, err
	}
	return conn, nil
}

func (c *Conn) login(m MQTT) error {
	flags := byte(0x02) // neue Sitzung
	payload := mqttString(nil, m.ClientID)
	if m.Will.Topic != "" {
		flags |= 0x04
		if m.Will.Retain {
			flags |= 0x20
		}
		payload = mqttString(payload, m.Will.Topic)
		payload = mqttString(payload, string(m.Will.Payload))
	}
	if m.User != "" {
		flags |= 0x80
		payload = mqttString(payload, m.User)
		if m.Password != "" {
			flags |= 0x40
			payload = mqttString(payload, m.Password)
		}
	}
	body := append(mqttString(nil, "MQTT"), 4, flags, 0, mqttKeepAlive)
	if err := c.write(mqttPacket(0x10, append(body, payload...))); err != nil {
		return err
	}
	kind, answer, err := c.read()
	if err != nil {
		return fmt.Errorf("MQTT-Anmeldung: %w", err)
	}
	if kind != 0x20 || len(answer) != 2 {
		return errors.New("MQTT-Anmeldung: unerwartete Antwort, ist das ein MQTT-Broker?")
	}
	if code := answer[1]; code != 0 {
		text := mqttRefused[code]
		if text == "" {
			text = "Code " + strconv.Itoa(int(code))
		}
		return errors.New("MQTT-Anmeldung abgelehnt: " + text)
	}
	return nil
}

func (c *Conn) write(b []byte) error {
	c.c.SetWriteDeadline(time.Now().Add(mqttTimeout))
	if _, err := c.c.Write(b); err != nil {
		return fmt.Errorf("MQTT-Verbindung verloren: %w", err)
	}
	return nil
}

func (c *Conn) read() (kind byte, body []byte, err error) {
	c.c.SetReadDeadline(time.Now().Add(mqttTimeout))
	if kind, err = c.r.ReadByte(); err != nil {
		return 0, nil, err
	}
	n := 0
	for shift := 0; ; shift += 7 {
		digit, err := c.r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		n |= int(digit&0x7F) << shift
		if digit&0x80 == 0 {
			break
		}
		if shift == 21 {
			return 0, nil, errors.New("Länge ungültig")
		}
	}
	if n > 1<<16 {
		return 0, nil, errors.New("Nachricht zu lang")
	}
	body = make([]byte, n)
	_, err = io.ReadFull(c.r, body)
	return kind & 0xF0, body, err
}

// Publish sendet alle Nachrichten und wartet mit einem Ping, bis der Broker
// sie verarbeitet hat. Ohne Nachrichten haelt es nur die Verbindung.
func (c *Conn) Publish(messages []Message) error {
	for _, m := range messages {
		kind := byte(0x30)
		if m.Retain {
			kind |= 1
		}
		if err := c.write(mqttPacket(kind, append(mqttString(nil, m.Topic), m.Payload...))); err != nil {
			return err
		}
	}
	if err := c.write([]byte{0xC0, 0}); err != nil {
		return err
	}
	for {
		kind, _, err := c.read()
		if err != nil {
			return fmt.Errorf("MQTT-Verbindung verloren: %w", err)
		}
		if kind == 0xD0 {
			return nil
		}
	}
}

// Close meldet sich ordentlich ab.
func (c *Conn) Close() {
	c.write([]byte{0xE0, 0})
	c.c.Close()
}
