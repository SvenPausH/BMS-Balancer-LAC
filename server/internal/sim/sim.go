// Package sim bildet ein Gateway mit Akkus und Balancern nach, damit sich das
// Programm ohne Hardware ausprobieren und testen laesst.
package sim

import (
	"bufio"
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"bmsbalancer/internal/gateway"
)

// Gateway ist ein simulierter ESP32.
type Gateway struct {
	RS485Port, BLEPort int
	WebPort            int // Verwaltung wie in der Firmware ab 0.2.0, siehe manage.go
	Packs              int
	Key                string       // Schluessel wie in der Firmware ab 0.1.4, leer = offen
	First              int          // BMS-Adresse des ersten Akkus
	Writes             atomic.Int32 // Anfragen, die kein bekannter Lesebefehl sind
	Noisy              atomic.Bool  // Akkus reden wie am echten Bus dazwischen
	HistoryLost        atomic.Int32 // jede wievielte Antwort zum Verlauf verloren geht, 0 = keine
	HistoryNew         atomic.Int32 // so viele Eintraege kamen seit dem Start zum Verlauf hinzu
	Swapped            atomic.Int32 // vertauscht die Akkus: mit 3 tauschen Adresse 1 und 2
	NeeyFault          atomic.Int32 // 1: quittiert, speichert aber nicht; 2: antwortet beim Schreiben nicht; 3: trennt nach dem ersten Schreiben
	started            time.Time
	manage             manage
	listeners          []net.Listener
	mu                 sync.Mutex
	conns              []net.Conn
	neeySettings       map[int][]byte // geschriebene Einstellungen je Balancer
	links              int            // Bluetooth-Verbindungen, 0 = Firmware vor 0.3.0
	held               []string       // dauerhaft verbundene Balancer
	lost               map[string]bool
	drops              map[string]int // Abrisse je Balancer
	freeUntil          time.Time
	BMSFault           atomic.Int32 // einer der Fehler BMSNotSaved usw.
	bmsSettings        map[[3]byte][]byte
	bmsClock           map[int]time.Duration // Abweichung der Uhr
	restarts           map[int]time.Time     // ab wann der Akku wieder antwortet
}

// Start oeffnet die beiden Ports auf 127.0.0.1.
func Start(packs, first int) (*Gateway, error) {
	g := &Gateway{Packs: packs, First: first, started: time.Now(), links: 4}
	for i, serve := range []func(net.Conn){g.serveRS485, g.serveBLE} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			g.Close()
			return nil, err
		}
		g.listeners = append(g.listeners, l)
		port := l.Addr().(*net.TCPAddr).Port
		if i == 0 {
			g.RS485Port = port
		} else {
			g.BLEPort = port
		}
		go g.accept(l, serve)
	}
	if err := g.startManage(); err != nil {
		g.Close()
		return nil, err
	}
	return g, nil
}

// Close beendet die Simulation.
func (g *Gateway) Close() {
	for _, l := range g.listeners {
		l.Close()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.conns {
		c.Close()
	}
}

// accept laesst wie die Firmware nur einen Client gleichzeitig zu.
func (g *Gateway) accept(l net.Listener, serve func(net.Conn)) {
	var busy sync.Mutex
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		if !busy.TryLock() {
			c.Close()
			continue
		}
		g.mu.Lock()
		g.conns = append(g.conns, c)
		g.mu.Unlock()
		go func() {
			defer busy.Unlock()
			defer c.Close()
			if g.allowed(c, l.Addr().(*net.TCPAddr).Port) {
				serve(c)
			}
		}()
	}
}

func (g *Gateway) allowed(c net.Conn, port int) bool {
	g.mu.Lock()
	key := g.Key
	g.mu.Unlock()
	if key == "" {
		return true
	}
	nonce := fmt.Sprintf("%032x", rand.Uint64())
	fmt.Fprintf(c, "AUTH %s\n", nonce)
	want := "AUTH " + gateway.KeyProof(key, nonce, port) + "\n"
	got := make([]byte, len(want))
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	io.ReadFull(c, got)
	c.SetReadDeadline(time.Time{})
	if string(got) != want {
		fmt.Fprint(c, "DENIED\n")
		return false
	}
	fmt.Fprint(c, "OK\n")
	return true
}

// SetKey verlangt ab der naechsten Verbindung diesen Schluessel.
func (g *Gateway) SetKey(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Key = key
	for _, c := range g.conns {
		c.Close()
	}
}

func cellVoltage(pack, cell int) float64 {
	t := float64(time.Now().UnixMilli()) / 60000
	return 3.318 + 0.004*math.Sin(t+float64(pack)) + 0.0011*float64((cell*7+pack*3)%9) + rand.Float64()*0.0005
}

func (g *Gateway) serveRS485(c net.Conn) {
	r := bufio.NewReader(c)
	var bus sync.Mutex // immer nur einer sendet
	if g.Noisy.Load() && g.Packs > 1 {
		stop := make(chan struct{})
		defer close(stop)
		go g.master(c, &bus, stop)
	}
	for count := 1; ; {
		b, err := r.ReadByte()
		if err != nil {
			return
		}
		if b != 0x37 {
			continue
		}
		head := make([]byte, 7) // 45 VER ADR CID1 CID2 LEN LEN
		if _, err := readFull(r, head); err != nil {
			return
		}
		n := int(binary.BigEndian.Uint16(head[5:]) & 0xFFF)
		rest := make([]byte, n+3)
		if _, err := readFull(r, rest); err != nil {
			return
		}
		addr, cid2, cid3 := head[2], head[4], byte(0)
		if n >= 2 {
			cid3 = rest[1]
		}
		if int(addr) < g.First || int(addr) >= g.First+g.Packs {
			continue
		}
		if since, ok := g.booted(int(addr)); ok && since < 0 {
			continue
		}
		time.Sleep(30 * time.Millisecond)
		count++
		bus.Lock()
		if g.Noisy.Load() && count%3 == 0 {
			// Anfrage eines Akkus an einen anderen: Anzahl paralleler Akkus.
			c.Write(rnResponse(2, 0xE0, []byte{0xE0, 0x01, 0xC5, 0x5C}))
			if count%2 == 0 {
				bus.Unlock()
				continue // Zusammenstoss, unsere Anfrage geht verloren
			}
		}
		var info []byte
		var rtn byte
		if cid2 == 0xC1 || cid2 == 0xC3 {
			var silent bool
			if rtn, silent = g.writeBMS(addr, cid2, append(head[3:], rest[:n]...)); silent {
				bus.Unlock()
				continue
			}
		} else {
			info, rtn = g.answer(int(addr), cid2, cid3)
			if cid2 == 0xB8 {
				info, rtn = g.historyAnswer(int(addr), cid3, rest[:n])
				if lost := int(g.HistoryLost.Load()); lost > 0 && count%lost == 0 {
					bus.Unlock()
					continue
				}
			}
		}
		resp := rnResponse(addr, rtn, info)
		c.Write(resp[:len(resp)/2])
		time.Sleep(5 * time.Millisecond)
		c.Write(resp[len(resp)/2:])
		bus.Unlock()
	}
}

// master fragt wie der Hauptakku der RN150 den zweiten Akku ab.
func (g *Gateway) master(c net.Conn, bus *sync.Mutex, stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(2 * time.Second):
		}
		addr := byte(g.First + 1)
		bus.Lock()
		for _, cid2 := range []byte{0xB0, 0xB1} {
			info, _ := g.answer(int(addr), cid2, 0)
			c.Write(rnResponse(addr, cid2, nil)) // Anfrage: Befehl statt Rueckgabewert
			c.Write(rnResponse(addr, 0, info))
		}
		bus.Unlock()
	}
}

func readFull(r *bufio.Reader, b []byte) (int, error) {
	for i := range b {
		v, err := r.ReadByte()
		if err != nil {
			return i, err
		}
		b[i] = v
	}
	return len(b), nil
}

func (g *Gateway) answer(addr int, cid2, cid3 byte) (info []byte, rtn byte) {
	be := binary.BigEndian
	info = []byte{cid2, cid3, 0xC5, 0x5C, 1, byte(addr)}
	since, restarted := g.booted(addr)
	remaining := 17800 - 900*addr
	if restarted {
		remaining += 6000
	}
	switch {
	case cid2 == 0xB0:
		current := int16(-1250 - rand.Intn(80))
		info = be.AppendUint16(info, uint16(current))
		var sum float64
		cells := []byte{16}
		for i := 0; i < 16; i++ {
			v := cellVoltage(addr, i)
			sum += v
			cells = be.AppendUint16(cells, uint16(v*1000))
		}
		info = be.AppendUint32(info, uint32(sum*1000))
		info = be.AppendUint16(info, uint16(remaining))
		info = append(info, 5)
		info = be.AppendUint16(info, 28100)
		info = be.AppendUint16(info, 28000)
		info = be.AppendUint16(info, uint16(120+addr))
		info = append(info, byte(remaining*100/28100), 100, 1, 0)
		info = append(info, cells...)
		info = append(info, 4)
		for i := 0; i < 4; i++ {
			info = be.AppendUint16(info, uint16(2731+212+i+addr))
		}
		info = append(info, 1)
		info = be.AppendUint16(info, 2731+241)
		info = append(info, 1)
		info = be.AppendUint16(info, 2731+225)
	case cid2 == 0xB1:
		info = append(info, 16)
		info = append(info, make([]byte, 16)...)
		info = append(info, 4, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0)
		info = append(info, 0, 0, 0, 0, 0xF6, 0xFB, 0xFF, 0xFF, 0x55, 0, 0, 0)
		info = append(info, make([]byte, 16)...)
		info = append(info, 1, 0)
		if restarted && since < 6*time.Second {
			info = append(info, 0, 0, 0, 0)
			break
		}
		info = be.AppendUint16(info, 1400)
		info = be.AppendUint16(info, 1500)
	case simSettings[[2]byte{cid2, cid3}] != "":
		info = append(info, g.bmsBlock(byte(addr), cid2, cid3)...)
	case cid2 == 0xC2 && cid3 == 6:
		info = append(info, fmt.Sprintf("SIMULATION%02d", int32(addr)^g.Swapped.Load())...)
	case cid2 == 0xC2 && cid3 == 9:
		now := time.Now().Add(g.clockError(addr))
		info = append(info, byte(now.Second()), byte(now.Minute()), byte(now.Hour()), byte(now.Day()), byte(now.Month()), byte(now.Year()-2000))
	case cid2 == 0xA0 || cid2 == 0xA1 || cid2 == 0xA3 || cid2 == 0xC0 || cid2 == 0xC2 || cid2 == 0xB8 || cid2 == 0xC8 || cid2 == 0xD0 || cid2 == 0xE0:
		return nil, 0x04
	default:
		g.Writes.Add(1)
		return nil, 0x04
	}
	return append(info, 0, 0, 0, 0), 0
}

// HistorySize ist die Zahl der Eintraege im simulierten Verlauf.
const HistorySize = 60

// historyAnswer liefert die Anzahl der Eintraege (B8/01) oder einen Eintrag (B8/02).
func (g *Gateway) historyAnswer(addr int, cid3 byte, req []byte) (info []byte, rtn byte) {
	be := binary.BigEndian
	info = []byte{0xB8, cid3, 0xC5, 0x5C}
	if cid3 == 1 && len(req) == 4 {
		return append(be.AppendUint16(info, HistorySize), 0, 0, 0, 0), 0
	}
	if cid3 != 2 || len(req) != 10 || be.Uint32(req[6:]) != 0xC5000001 {
		return nil, 0x05
	}
	i := int(be.Uint16(req[4:]))
	if i < 1 || i > HistorySize {
		return nil, 0x06
	}
	addr ^= int(g.Swapped.Load())
	i -= int(g.HistoryNew.Load())
	t := g.started.Add(-time.Duration(i) * 47 * time.Minute)
	info = append(info, byte(addr))
	info = be.AppendUint32(info, uint32(t.Second()<<26|t.Minute()<<20|t.Hour()<<15|t.Day()<<10|int(t.Month())<<6|(t.Year()-2000)))
	info = be.AppendUint16(info, uint16(int16(-1250+40*i)))
	info = be.AppendUint32(info, uint32(53100-10*i))
	info = be.AppendUint16(info, uint16(17800-900*addr+30*i))
	info = be.AppendUint16(info, 28100)
	info = be.AppendUint16(info, uint16(3325-i/10))
	info = be.AppendUint16(info, uint16(3310-i/10))
	alarm, protect := make([]byte, 4), make([]byte, 4)
	if i%20 == 3 {
		alarm[0] = 1 // Zelle Ueberspannung
	}
	if i%20 == 2 {
		alarm[0], protect[0] = 1, 1
	}
	info = append(append(info, alarm...), protect...)
	info = append(info, make([]byte, 6)...)
	info = append(info, 16)
	for c := 0; c < 16; c++ {
		info = be.AppendUint16(info, uint16(3310-i/10+c))
	}
	for _, temps := range [][]uint16{{212, 213, 214, 215}, {241}, {225}} {
		info = append(info, byte(len(temps)))
		for _, v := range temps {
			info = be.AppendUint16(info, 2731+v)
		}
	}
	return append(info, make([]byte, 44)...), 0
}

func rnResponse(addr, rtn byte, info []byte) []byte {
	n := len(info)
	l := uint16((16-(n>>8+n>>4&15+n&15)&15)&15)<<12 | uint16(n)
	f := []byte{0x37, 0x45, 0x11, addr, 0x46, rtn, byte(l >> 8), byte(l)}
	f = append(f, info...)
	if rtn == 0 && n > 8 {
		binary.BigEndian.PutUint32(f[len(f)-4:], crc32(f[4:len(f)-4]))
	}
	var sum uint16
	for _, v := range f[2:] {
		sum += uint16(v)
	}
	f = binary.BigEndian.AppendUint16(f, -sum)
	return append(f, 0x0D)
}

// crc32 wie im STM32: ganze Woerter, niederwertiges Byte zuerst.
func crc32(b []byte) uint32 {
	b = append([]byte(nil), b...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	c := ^uint32(0)
	for i := 0; i < len(b); i += 4 {
		for k := 3; k >= 0; k-- {
			for bit := 7; bit >= 0; bit-- {
				in := uint32(b[i+k]) >> bit & 1
				top := c >> 31
				c <<= 1
				if top != in {
					c ^= 0x04C11DB7
				}
			}
		}
	}
	return c
}

// Restart laesst das BMS neu starten: Es schweigt, meldet dann kurz ungueltige
// Daten und Stromgrenzen von 0 und schaetzt seinen Ladestand neu.
func (g *Gateway) Restart(addr int, silent time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.restarts == nil {
		g.restarts = map[int]time.Time{}
	}
	g.restarts[addr] = time.Now().Add(silent)
}

// booted sagt, wie lange der letzte Neustart her ist; negativ heisst: noch still.
func (g *Gateway) booted(addr int) (since time.Duration, restarted bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	t, ok := g.restarts[addr]
	return time.Since(t), ok
}

func (g *Gateway) clockError(addr int) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if d, ok := g.bmsClock[addr]; ok {
		return d
	}
	return time.Duration(70-addr) * time.Minute
}

func (g *Gateway) bmsBlock(addr, cid2, cid3 byte) []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	if b := g.bmsSettings[[3]byte{addr, cid2, cid3}]; b != nil {
		return b
	}
	return unhex(simSettings[[2]byte{cid2, cid3}])
}

// Fehler fuer BMSFault.
const (
	BMSNotSaved = 1 // bestaetigt, speichert aber nicht
	BMSSilent   = 2 // speichert, antwortet aber nicht
	BMSLost     = 3 // der naechste Befehl geht verloren
	BMSGarbage  = 4 // speichert etwas anderes
	BMSOther    = 5 // veraendert zusaetzlich einen anderen Block
	BMSRefuse   = 6 // lehnt ab
)

// writeBMS verarbeitet C1/C3. msg reicht von CID1 bis
// einschliesslich der festen Bytes C5 00 00 01.
func (g *Gateway) writeBMS(addr, cid2 byte, msg []byte) (rtn byte, silent bool) {
	g.Writes.Add(1)
	fault := g.BMSFault.Load()
	switch fault {
	case BMSLost:
		g.BMSFault.Store(0)
		return 0, true
	case BMSRefuse:
		return 0x06, false
	}
	end := len(msg) - 4
	if end < 9 || binary.BigEndian.Uint32(msg[end:]) != 0xC5000001 || msg[4] != cid2 || msg[6] != 0xC5 || msg[7] != 0x5C || msg[8] != addr {
		return 0x02, false
	}
	key := [3]byte{addr, cid2 - 1, msg[5]}
	data := append([]byte(nil), msg[9:end]...)
	old := g.bmsBlock(addr, key[1], key[2])
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bmsSettings == nil {
		g.bmsSettings, g.bmsClock = map[[3]byte][]byte{}, map[int]time.Duration{}
	}
	switch {
	case fault == BMSNotSaved:
	case key[1] == 0xC2 && key[2] == 9 && len(data) == 6:
		t := time.Date(2000+int(data[0]), time.Month(data[1]), int(data[2]), int(data[3]), int(data[4]), int(data[5]), 0, time.Local)
		g.bmsClock[int(addr)] = time.Until(t)
	case len(old) == 0 || len(old) != len(data):
		return 0x06, false
	default:
		if fault == BMSGarbage {
			data[len(data)-1]++
		}
		g.bmsSettings[key] = data
	}
	if fault == BMSOther {
		g.bmsSettings[[3]byte{addr, 0xC0, 3}] = []byte{1, 2, 3, 4}
	}
	return 0, fault == BMSSilent
}

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// Inject sendet Daten an den RS485-Client, als redete ein anderes Programm am Bus.
func (g *Gateway) Inject(b []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.conns {
		if c.LocalAddr().(*net.TCPAddr).Port == g.RS485Port {
			c.Write(b)
		}
	}
}

// MAC liefert die Adresse des simulierten Balancers i (ab 1).
func MAC(i int) string { return fmt.Sprintf("3c:a5:51:00:00:%02x", i) }

// SetLinks aendert die Zahl der Bluetooth-Verbindungen, 0 = Firmware vor 0.3.0.
func (g *Gateway) SetLinks(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.links = n
}

// Held liefert die Balancer, die der ESP32 gerade fuer sich haelt.
func (g *Gateway) Held() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []string{}
	for _, mac := range g.held {
		if strings.HasPrefix(mac, "3c:a5:51:") && !g.lost[mac] && time.Now().After(g.freeUntil) {
			out = append(out, mac)
		}
	}
	return out
}

// Lose laesst die Dauerverbindung abreissen oder wieder entstehen.
func (g *Gateway) Lose(mac string, lost bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lost == nil {
		g.lost = map[string]bool{}
	}
	if lost && !g.lost[mac] {
		if g.drops == nil {
			g.drops = map[string]int{}
		}
		g.drops[mac]++
	}
	g.lost[mac] = lost
}

func (g *Gateway) linkInfo() string {
	held := g.Held()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.links == 0 {
		return ""
	}
	states, lost := "", ""
	for _, mac := range g.held {
		lost += fmt.Sprintf(",%d:520", g.drops[mac])
		if slices.Contains(held, mac) {
			states += "1"
		} else {
			states += "0"
		}
	}
	if states == "" {
		states = "-"
	}
	return fmt.Sprintf(" maxlinks=%d links=%s free=%d drops=0 lost=%s", g.links, states, max(0, int(time.Until(g.freeUntil).Seconds()+.999)), cmp.Or(strings.TrimPrefix(lost, ","), "-"))
}

// hold verarbeitet HOLD und FREE wie die Firmware ab 0.3.0.
func (g *Gateway) hold(cmd, arg string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.links == 0 {
		return "ERR unbekannter Befehl"
	}
	if cmd == "FREE" {
		s, _ := strconv.Atoi(arg)
		g.freeUntil = time.Now().Add(time.Duration(s) * time.Second)
		return "OK"
	}
	list := strings.Fields(arg)
	if len(list) > g.links {
		return "ERR Liste"
	}
	g.held = nil
	for _, item := range list {
		mac, _, _ := strings.Cut(item, "/")
		g.held = append(g.held, mac)
	}
	return fmt.Sprintf("HOLDING %d", len(list))
}

func (g *Gateway) serveBLE(c net.Conn) {
	r := bufio.NewReader(c)
	connected := 0
	var busyUntil time.Time // wie bei der Firmware bis 0.1.2: die Trennung dauert noch an
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch cmd {
		case "INFO":
			fmt.Fprintf(c, "INFO fw=%s uptime=%d heap=181000 minheap=172000 rssi=-58 reset=1%s%s\n", g.firmware(), int(time.Since(g.started).Seconds()), g.infoExtra(), g.linkInfo())
		case "HOLD", "FREE":
			fmt.Fprintln(c, g.hold(cmd, arg))
		case "SCAN":
			time.Sleep(300 * time.Millisecond)
			for i := 1; i <= g.Packs; i++ {
				fmt.Fprintf(c, "DEV %s 0 %d GW-24S4EB\n", MAC(i), -60-3*i)
			}
			fmt.Fprint(c, "DEV 11:22:33:44:55:66 1 -80 <b>Fernseher</b>\nSCANEND\n")
		case "CONN":
			connected = 0
			for i := 1; i <= g.Packs; i++ {
				if strings.HasPrefix(arg, MAC(i)) {
					connected = i
				}
			}
			held := connected > 0 && slices.Contains(g.Held(), MAC(connected))
			g.mu.Lock()
			full, free := g.links > 0 && len(g.held) >= g.links, time.Now().Before(g.freeUntil)
			g.mu.Unlock()
			if !held && (full || free || time.Now().Before(busyUntil)) {
				connected = 0
			}
			if connected == 0 {
				fmt.Fprint(c, "ERR nicht erreichbar\n")
			} else {
				fmt.Fprint(c, "CONNECTED\n")
			}
		case "DISC":
			if connected > 0 && !slices.Contains(g.Held(), MAC(connected)) {
				busyUntil = time.Now().Add(time.Second)
			}
			connected = 0
			fmt.Fprint(c, "DISCONNECTED\n")
		case "TX":
			req, err := hex.DecodeString(arg)
			if err != nil || len(req) != 20 || connected == 0 {
				fmt.Fprint(c, "ERR nicht verbunden\n")
				continue
			}
			var f []byte
			if req[3] == 1 {
				f = g.neeyFrame(connected, req[4])
			} else {
				g.Writes.Add(1)
				fault := g.NeeyFault.Load()
				if fault == 2 || !g.writeNeey(connected, req, fault != 1) {
					continue
				}
				if fault == 3 {
					connected = 0
					fmt.Fprint(c, "DISCONNECTED\n")
					continue
				}
				f = make([]byte, 20)
				copy(f, []byte{0x55, 0xAA, 0x11, 0, 5, req[5], 20})
				f = finish(f)
			}
			for len(f) > 0 {
				n := min(20, len(f))
				fmt.Fprintf(c, "RX %x\n", f[:n])
				f = f[n:]
			}
		}
	}
}

// neeyRegisters nennt je Register die Stelle im Einstellungsrahmen und die Laenge.
var neeyRegisters = map[byte][2]int{0x01: {8, 1}, 0x02: {9, 4}, 0x03: {13, 4}, 0x04: {17, 4}, 0x0D: {21, 1},
	0x14: {22, 1}, 0x15: {23, 1}, 0x16: {24, 4}, 0x17: {28, 4}, 0x1A: {33, 4}}

func (g *Gateway) writeNeey(pack int, req []byte, keep bool) bool {
	reg, ok := neeyRegisters[req[5]]
	if want := finish(append([]byte(nil), req...)); !ok || req[4] != 5 || want[18] != req[18] || req[19] != 0xFF {
		return false
	}
	f := g.neeyFrame(pack, 4)
	if keep {
		copy(f[reg[0]:], req[8:8+reg[1]])
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.neeySettings == nil {
		g.neeySettings = map[int][]byte{}
	}
	g.neeySettings[pack] = finish(f)
	return true
}

// finish setzt Pruefsumme und Endzeichen.
func finish(f []byte) []byte {
	var sum byte
	for _, v := range f[:len(f)-2] {
		sum += v
	}
	f[len(f)-2], f[len(f)-1] = sum, 0xFF
	return f
}

func (g *Gateway) neeyFrame(pack int, cmd byte) []byte {
	if cmd == 4 {
		g.mu.Lock()
		saved := append([]byte(nil), g.neeySettings[pack]...)
		g.mu.Unlock()
		if len(saved) > 0 {
			return saved
		}
	}
	le := binary.LittleEndian
	n := 100
	if cmd == 2 {
		n = 300
	}
	f := make([]byte, n)
	copy(f, []byte{0x55, 0xAA, 0x11, 0x01, cmd, 0})
	le.PutUint16(f[6:], uint16(n))
	put := func(at int, v float64) { le.PutUint32(f[at:], math.Float32bits(float32(v))) }
	switch cmd {
	case 1:
		copy(f[8:], "GW-24S4EB")
		copy(f[24:], "HW-2.8.0ZH-1.2.3V1.0.0")
		copy(f[48:], "20220531")
		le.PutUint32(f[56:], 5)
		le.PutUint32(f[60:], 692481)
	case 2:
		var sum float64
		for i := 0; i < 16; i++ {
			v := cellVoltage(pack, i)
			sum += v
			put(9+4*i, v)
			put(105+4*i, 0.15+0.002*float64(i%5))
		}
		put(201, sum)
		f[216] = 6
		if pack%2 == 1 {
			f[216] = 5
			put(217, 2.1)
		}
		le.PutUint32(f[254:], uint32(356*3600+time.Since(g.started).Seconds()))
		put(221, 27.4)
		put(225, 27.9)
	case 4:
		f[8] = 16
		put(9, 0.005)
		put(13, 4)
		put(17, 3.3)
		f[21], f[22], f[23] = 1, 1, 2
		le.PutUint32(f[24:], 280)
		put(28, 3.4)
		if pack%2 == 0 { // neuere Geraete kennen auch die Stoppdifferenz
			put(33, 0.003)
		}
	}
	return finish(f)
}

// simSettings sind uebliche Einstellungen eines RN150.
var simSettings = map[[2]byte]string{
	{0xC0, 0x01}: "0DDE0E4203E80D4803E80ED803E80D480032FF3860",
	{0xC0, 0x02}: "0A2809C403E80A8C03E8092E03E80A8C00320064",
	{0xC0, 0x03}: "132403E8",
	{0xC0, 0x04}: "0000DDE00000E4200BB80000D48003E8FF3860",
	{0xC0, 0x05}: "0000A28000009C400BB80000A8C003E80064",
	{0xC0, 0x06}: "38A43A9803E8753003FF38",
	{0xC0, 0x07}: "C568C3740BB8B1E000327530030064",
	{0xC0, 0x08}: "FFFF63C000467530030064",
	{0xC0, 0x09}: "0C9E0CD000640C9E07D00ADC0AAA00640ADC07D0",
	{0xC0, 0x0A}: "0CD00D0200640CD007D009E209B0006409E207D0",
	{0xC0, 0x0B}: "0CD00D0200640CD007D009E209B0006409E207D0",
	{0xC0, 0x0C}: "0E2E0E9200640E2E07D00E2E0E9200640E2E07D0",
	{0xC0, 0x0D}: "0ADC0B4000640ADC07D00ADC0B4000640ADC07D0",
	{0xC0, 0x0E}: "050008",
	{0xC2, 0x02}: "00810E423E806000C8",
	{0xC2, 0x03}: "00C80BB805A0001E0A28",
	{0xC2, 0x04}: "0D48001E0014",
	{0xC2, 0x05}: "FF00002580000025800007A120",
	{0xC2, 0x40}: "07000201000A010005022801C000000578FA24000000000000000000000000",
}
