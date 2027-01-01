package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"bmsbalancer/internal/bms"
)

// startBMS ist ein Gateway mit genau einem BMS, das feste Antworten gibt.
func startBMS(t *testing.T, answers map[string]string) (port int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				b := make([]byte, 256)
				for {
					n, err := c.Read(b)
					if err != nil {
						return
					}
					for req, answer := range answers {
						want, _ := hex.DecodeString(req)
						if bytes.Contains(b[:n], want) {
							f, _ := hex.DecodeString(answer)
							c.Write(f)
						}
					}
				}
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

// Ein ausgewaehltes BMS wird gefunden, abgefragt und richtig weitergegeben.
func TestChosenDriver(t *testing.T) {
	port := startBMS(t, map[string]string{
		"dda50300fffd77": "dd03001d0618000001f201f400002c7c00000000000080640304030b8b0b8a0b84fa8d77",
		"dda50400fffc77": "dd0400080f450f3d0f370f3dfec677",
	})
	a, err := New(filepath.Join(t.TempDir(), "config.json"), port, port)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	if code := call(t, h, "PUT", "/api/config", `{"gateway":"127.0.0.1","rs485_timeout":100,"bms_seconds":1}`, nil); code != 200 {
		t.Fatal(code)
	}
	var fail struct{ Error string }
	if code := call(t, h, "POST", "/api/find-bms?driver=gibtsnicht", "", &fail); code != 400 || !strings.Contains(fail.Error, "unbekannt") {
		t.Error(code, fail)
	}
	if code := call(t, h, "POST", "/api/find-bms?driver=jk", "", &fail); code != 400 || !strings.Contains(fail.Error, "115200") {
		t.Error(code, fail)
	}
	var f Found
	if code := call(t, h, "POST", "/api/find-bms?driver=jbd", "", &f); code != 200 || f.Driver != "jbd" || len(f.Packs) != 1 {
		t.Fatal(code, f)
	}
	if code := call(t, h, "PUT", "/api/config", `{"gateway":"127.0.0.1","rs485_timeout":100,"bms_seconds":1,"driver":"jbd","addresses":[1]}`, nil); code != 200 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "Messwerte", func() bool { return len(a.Snapshot().Packs) == 1 })
	s := a.Snapshot()
	if s.Packs[0].Voltage != 15.6 || len(s.Packs[0].Cells) != 4 || len(s.Drivers) != len(bms.Drivers) || !s.Drivers[0].Tested || s.Drivers[2].Tested {
		t.Errorf("%+v", s)
	}
}

// Pylontech: vom Bus bis zur Anmeldung in Home Assistant.
func TestPylontechToHomeAssistant(t *testing.T) {
	hexOf := func(s string) string { return hex.EncodeToString([]byte(s)) }
	port := startBMS(t, map[string]string{
		hexOf("~20024642E00202FD33\r"): hexOf("~20024600F07A11020F0D450D440D450D440D450D440D3E0D450D4A0D4A0D4B0D4A0D4A0D4A0D4A050BC30BC30BC30BCD0BCD0000C725FFFF04FFFF000200CA58012110E27A\r"),
		hexOf("~20024644E00202FD31\r"): hexOf("~20024600C04000020F0000000000000000000000000000000500000000000000000006000000F178\r"),
	})
	a, err := New(filepath.Join(t.TempDir(), "config.json"), port, port)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	if code := call(t, h, "PUT", "/api/config", `{"gateway":"127.0.0.1","rs485_timeout":100,"bms_seconds":1}`, nil); code != 200 {
		t.Fatal(code)
	}
	var f Found
	if code := call(t, h, "POST", "/api/find-bms?driver=pylontech", "", &f); code != 200 || !slices.Equal(f.Addresses, []int{2}) {
		t.Fatal(code, f)
	}
	if code := call(t, h, "PUT", "/api/config", `{"gateway":"127.0.0.1","rs485_timeout":100,"bms_seconds":1,"driver":"pylontech","addresses":[2]}`, nil); code != 200 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "Messwerte", func() bool { return len(a.Snapshot().Packs) == 1 })
	s := a.Snapshot()
	s.Config.MQTT = MQTTConfig{Enabled: true, HomeAssistant: true, Topic: "bms"}
	m := haDevices{}.messages(s)
	if len(m) != 1 || m[0].Topic != "homeassistant/device/bms_pack_2/config" {
		t.Fatalf("%+v", m)
	}
	for _, want := range []string{`"Pylontech über RS485 (US2000, US3000, US5000)"`, `"cell_15"`, `"temp_bms"`, `"temp_zellen_4"`, `"soc"`, `"full_ah"`, `"discharge_mos"`} {
		if !strings.Contains(string(m[0].Payload), want) {
			t.Errorf("%s fehlt in Home Assistant", want)
		}
	}
	if s.Packs[0].SOC != 70 || s.Packs[0].Full != 74 {
		t.Errorf("%+v", s.Packs[0])
	}
}

func TestInfluxUnknownCapacity(t *testing.T) {
	line := func(p bms.Pack) string {
		p.Cells = []float64{3.3}
		return influxLines(State{Packs: []PackState{{Pack: p, Updated: time.Now()}}}, fresh{})[0]
	}
	on := true
	if l := line(bms.Pack{BalancerActive: &on}); strings.Contains(l, "_ah=") || !strings.Contains(l, "balancer_active=1i") {
		t.Error(l)
	}
	if l := line(bms.Pack{Remaining: 50}); strings.Contains(l, "full_ah=") || !strings.Contains(l, "remaining_ah=50") {
		t.Error(l)
	}
	if l := line(bms.Pack{Full: 100}); !strings.Contains(l, "remaining_ah=0") || !strings.Contains(l, "full_ah=100") || strings.Contains(l, "balancer_active") {
		t.Error(l)
	}
}

// Eine Console meldet alle Akkus auf einmal; jeder wird ein eigenes Geraet.
func TestPylontechConsoleToHomeAssistant(t *testing.T) {
	pwr := "Power Volt Curr Tempr Tlow Thigh Vlow Vhigh Base.St Volt.St Curr.St Temp.St Coulomb Time B.V.St B.T.St MosTempr M.T.St\r\n"
	answers := map[string]string{}
	add := func(command, body string) {
		answers[hex.EncodeToString([]byte(command+"\n"))] = hex.EncodeToString([]byte(command + "\r\n@\r\n" + body + "Command completed successfully\r\n$$\r\n\r\npylon>"))
	}
	for n := 1; n <= 16; n++ {
		if n > 2 {
			pwr += fmt.Sprintf("%d - - - - - - - Absent - - - - - - - - -\r\n", n)
			continue
		}
		pwr += fmt.Sprintf("%d 49423 -5000 21600 19300 19700 3294 3295 Dischg Normal Normal Normal 60%% 2026-10-12 19:36:03 Normal Normal 21500 Normal\r\n", n)
		bat := "Battery Volt Curr Tempr Base State Volt. State Curr. State Temp. State SOC Coulomb BAL\r\n"
		for c := range 15 {
			bat += fmt.Sprintf("%d 3294 0 19700 Idle Normal Normal Normal 60%% 60020 mAH N\r\n", c)
		}
		add(fmt.Sprint("bat ", n), bat)
		add(fmt.Sprint("stat ", n), "CYCLE Times     :       12\r\n")
	}
	add("pwr", pwr)
	port := startBMS(t, answers)
	a, err := New(filepath.Join(t.TempDir(), "config.json"), port, port)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	if code := call(t, h, "PUT", "/api/config", `{"gateway":"127.0.0.1","rs485_timeout":300,"bms_seconds":1}`, nil); code != 200 {
		t.Fatal(code)
	}
	var f Found
	if code := call(t, h, "POST", "/api/find-bms?driver=pylontech-console", "", &f); code != 200 || !slices.Equal(f.Addresses, []int{255}) || !slices.Equal(f.Packs, []int{1, 2}) {
		t.Fatal(code, f)
	}
	if code := call(t, h, "PUT", "/api/config", `{"gateway":"127.0.0.1","rs485_timeout":300,"bms_seconds":1,"driver":"pylontech-console","addresses":[255]}`, nil); code != 200 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "Messwerte", func() bool { return len(a.Snapshot().Packs) == 2 })
	s := a.Snapshot()
	if p := s.Packs[1]; p.Address != 2 || p.Current != -5 || p.Cycles != 12 || len(p.Cells) != 15 || len(s.BMSErrors) != 0 {
		t.Errorf("%+v %v", p, s.BMSErrors)
	}
	s.Config.MQTT = MQTTConfig{Enabled: true, HomeAssistant: true, Topic: "bms"}
	var topics []string
	for _, m := range (haDevices{}).messages(s) {
		topics = append(topics, m.Topic)
		if !strings.Contains(string(m.Payload), `"temp_mosfet"`) {
			t.Error(string(m.Payload))
		}
	}
	slices.Sort(topics)
	t.Log(topics)
	if len(topics) != 2 || topics[0] != "homeassistant/device/bms_pack_1/config" || topics[1] != "homeassistant/device/bms_pack_2/config" {
		t.Error(topics)
	}
}
