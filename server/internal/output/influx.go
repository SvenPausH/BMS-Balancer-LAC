// Package output schickt Messwerte an InfluxDB und MQTT.
package output

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Influx beschreibt eine InfluxDB der Version 1, 2 oder 3.
type Influx struct {
	Version  string // "1", "2" oder "3"
	URL      string // ohne Pfad der Schnittstelle, z. B. http://192.168.1.10:8086
	Database string // Datenbank, bei Version 2 der Bucket
	Org      string // nur Version 2
	User     string // nur Version 1
	Password string // nur Version 1
	Token    string // Version 2 und 3
	Insecure bool   // Zertifikat nicht pruefen
}

// ErrRejected bedeutet: Die Datenbank lehnt genau diese Daten ab. Noch einmal
// senden hilft nicht.
var ErrRejected = errors.New("InfluxDB lehnt Daten ab")

// Client liefert einen HTTP-Client fuer diese Datenbank.
func (i Influx) Client() *http.Client {
	return &http.Client{
		Timeout: 15 * time.Second,
		// Ohne Proxy: die Datenbank steht im eigenen Netz.
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: i.Insecure}, MaxIdleConns: 2, IdleConnTimeout: 90 * time.Second},
		// Eine Umleitung wuerde die Zugangsdaten woandershin tragen.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (i Influx) request(ctx context.Context, lines []byte) (*http.Request, error) {
	q := url.Values{}
	path := ""
	switch i.Version {
	case "1":
		path = "/write"
		q.Set("db", i.Database)
		q.Set("precision", "ms")
	case "2":
		path = "/api/v2/write"
		q.Set("bucket", i.Database)
		q.Set("org", i.Org)
		q.Set("precision", "ms")
	case "3":
		path = "/api/v3/write_lp"
		q.Set("db", i.Database)
		q.Set("precision", "millisecond")
	default:
		return nil, fmt.Errorf("InfluxDB-Version %q ist unbekannt", i.Version)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(i.URL, "/")+path+"?"+q.Encode(), bytes.NewReader(lines))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	switch {
	case i.Version == "1" && i.User != "":
		req.SetBasicAuth(i.User, i.Password)
	case i.Version == "2" && i.Token != "":
		req.Header.Set("Authorization", "Token "+i.Token)
	case i.Version == "3" && i.Token != "":
		req.Header.Set("Authorization", "Bearer "+i.Token)
	}
	return req, nil
}

// Write schreibt Zeilen im Line Protocol mit Zeitstempeln in Millisekunden.
func (i Influx) Write(ctx context.Context, client *http.Client, lines []byte) error {
	req, err := i.request(ctx, lines)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // ohne die lange Adresse
		}
		return fmt.Errorf("InfluxDB nicht erreichbar: %w", explain(err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 == 2 {
		return nil
	}
	text := influxMessage(body)
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("InfluxDB: Anmeldung abgelehnt (%s)", text)
	case http.StatusNotFound:
		if i.Version == "1" {
			return fmt.Errorf("InfluxDB: Datenbank %q nicht gefunden (%s)", i.Database, text)
		}
		return fmt.Errorf("InfluxDB: nicht gefunden (%s). Stimmen Version, Bucket und Organisation?", text)
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %s", ErrRejected, text)
	}
	return fmt.Errorf("InfluxDB antwortet mit %s (%s)", resp.Status, text)
}

// influxMessage holt den Fehlertext; jede Version verpackt ihn anders.
func influxMessage(body []byte) string {
	var m struct {
		Error   string          `json:"error"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	text := strings.TrimSpace(string(body))
	if json.Unmarshal(body, &m) == nil && m.Error+m.Message != "" {
		text = m.Error + m.Message
		if len(m.Data) > 0 && string(m.Data) != "null" {
			text += " " + string(m.Data)
		}
	}
	if text == "" {
		return "ohne Begründung"
	}
	if r := []rune(text); len(r) > 300 {
		text = string(r[:300]) + " …"
	}
	return text
}

// Point baut eine Zeile im Line Protocol.
type Point struct {
	tags, fields strings.Builder
}

var (
	tagEscape    = strings.NewReplacer(`\`, `\\`, ",", `\,`, "=", `\=`, " ", `\ `, "\n", `\ `, "\r", "")
	stringEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ", "\r", "")
)

// NewPoint beginnt einen Messpunkt.
func NewPoint(measurement string) *Point {
	p := &Point{}
	p.tags.WriteString(measurement)
	return p
}

// Tag haengt ein Merkmal an. InfluxDB 3 legt die Merkmale einer Tabelle beim
// ersten Schreiben fest, deshalb steht fuer leere Werte "-".
func (p *Point) Tag(key, value string) *Point {
	if value = strings.TrimSpace(value); value == "" {
		value = "-"
	}
	p.tags.WriteString("," + key + "=" + tagEscape.Replace(value))
	return p
}

func (p *Point) field(key, value string) *Point {
	if p.fields.Len() > 0 {
		p.fields.WriteByte(',')
	}
	p.fields.WriteString(key + "=" + value)
	return p
}

// Float haengt eine Kommazahl an.
func (p *Point) Float(key string, v float64) *Point {
	return p.field(key, strconv.FormatFloat(v, 'f', -1, 64))
}

// Int haengt eine ganze Zahl an.
func (p *Point) Int(key string, v int) *Point { return p.field(key, strconv.Itoa(v)+"i") }

// Bool haengt 0 oder 1 an, damit Grafana es zeichnen kann.
func (p *Point) Bool(key string, v bool) *Point {
	if v {
		return p.Int(key, 1)
	}
	return p.Int(key, 0)
}

// Text haengt einen Text an.
func (p *Point) Text(key, v string) *Point {
	return p.field(key, `"`+stringEscape.Replace(v)+`"`)
}

// Line liefert die fertige Zeile.
func (p *Point) Line(at time.Time) string {
	return p.tags.String() + " " + p.fields.String() + " " + strconv.FormatInt(at.UnixMilli(), 10) + "\n"
}
