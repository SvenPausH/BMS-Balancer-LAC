package output

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInfluxVersions(t *testing.T) {
	var got *http.Request
	var body string
	status, answer := 204, ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r, string(b)
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	defer s.Close()
	for _, c := range []struct {
		db         Influx
		path, auth string
	}{
		{Influx{Version: "1", Database: "a b", User: "u", Password: "p"}, "/write?db=a+b&precision=ms", "Basic dTpw"},
		{Influx{Version: "1", Database: "d"}, "/write?db=d&precision=ms", ""},
		{Influx{Version: "2", Database: "b", Org: "o", Token: "t"}, "/api/v2/write?bucket=b&org=o&precision=ms", "Token t"},
		{Influx{Version: "3", Database: "d", Token: "t"}, "/api/v3/write_lp?db=d&precision=millisecond", "Bearer t"},
	} {
		c.db.URL = s.URL
		if err := c.db.Write(context.Background(), c.db.Client(), []byte("x v=1 1\n")); err != nil {
			t.Fatal(err)
		}
		if got.URL.String() != c.path || got.Header.Get("Authorization") != c.auth || body != "x v=1 1\n" {
			t.Errorf("%s: %s %q %q", c.db.Version, got.URL, got.Header.Get("Authorization"), body)
		}
	}
	db := Influx{Version: "1", Database: "d", URL: s.URL}
	status, answer = 400, `{"error":"field type conflict"}`
	if err := db.Write(context.Background(), db.Client(), nil); !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "conflict") {
		t.Error(err)
	}
	status = 401
	if err := db.Write(context.Background(), db.Client(), nil); errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "Anmeldung") {
		t.Error(err)
	}
}

func TestLine(t *testing.T) {
	line := NewPoint("m").Tag("name", "Akku 1, links=A").Tag("leer", " ").Float("v", 3.25).Int("n", 2).Bool("b", true).
		Text("s", `a "b" \`).Line(time.UnixMilli(1700000000123))
	want := `m,name=Akku\ 1\,\ links\=A,leer=- v=3.25,n=2i,b=1i,s="a \"b\" \\" 1700000000123` + "\n"
	if line != want {
		t.Errorf("%s\n%s", line, want)
	}
}

func TestMQTTRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	received := make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		b := make([]byte, 200)
		n, _ := c.Read(b)
		received <- string(b[:n])
		c.Write([]byte{0x20, 2, 0, 4})
	}()
	m := MQTT{Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, User: "u", Password: "geheim", ClientID: "id", Will: Message{"t/status", []byte("offline"), true}}
	_, err = m.Dial(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Passwort falsch") || strings.Contains(err.Error(), "geheim") {
		t.Error(err)
	}
	want := "\x10\x2c\x00\x04MQTT\x04\xe6\x00\x5a\x00\x02id\x00\x08t/status\x00\x07offline\x00\x01u\x00\x06geheim"
	if got := <-received; got != want {
		t.Errorf("%q\n%q", got, want)
	}
}
