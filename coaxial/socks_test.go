package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// socksTestServer: the SOCKS part's client handling on a port of its own, with loopback allowed (the stand-in
// servers below listen there), put back as it was after the test.
func socksTestServer(t *testing.T) string {
	t.Helper()
	was := socksAllowed
	socksAllowed = func(ip net.IP) bool { return !ip.IsUnspecified() }
	t.Cleanup(func() { socksAllowed = was })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go socksServe(c)
		}
	}()
	return ln.Addr().String()
}

// socksEcho: answers every byte it is sent, until the client hangs up.
func socksEcho(t *testing.T) *net.TCPAddr {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	return ln.Addr().(*net.TCPAddr)
}

// socksAsk greets the proxy (methods offered), sends one request and returns the reply code (0xff: the greeting
// was refused) with the connection, still open.
func socksAsk(t *testing.T, proxy string, methods []byte, cmd, atyp byte, addr []byte, port int) (byte, net.Conn) {
	t.Helper()
	c, err := net.DialTimeout("tcp", proxy, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(20 * time.Second))
	c.Write(append([]byte{5, byte(len(methods))}, methods...))
	var hello [2]byte
	if _, err := io.ReadFull(c, hello[:]); err != nil {
		t.Fatalf("no answer to the greeting: %v", err)
	}
	if hello[1] != 0 {
		return hello[1], c
	}
	req := append([]byte{5, cmd, 0, atyp}, addr...)
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	c.Write(req)
	var rep [4]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil {
		t.Fatalf("no reply to the request: %v", err)
	}
	if rep[0] != 5 || rep[2] != 0 {
		t.Fatalf("not a SOCKS5 reply: % x", rep)
	}
	rest := map[byte]int{1: 4 + 2, 4: 16 + 2}[rep[3]]
	if rest == 0 {
		t.Fatalf("reply address type %d", rep[3])
	}
	if _, err := io.ReadFull(c, make([]byte, rest)); err != nil {
		t.Fatalf("reply cut short: %v", err)
	}
	return rep[1], c
}

// SOCKS5 replies (RFC 1928, section 6), as a client reads them.
const (
	socksOK           = 0x00
	socksNotAllowed   = 0x02
	socksHostUnreach  = 0x04
	socksRefused      = 0x05
	socksAddrTypeBad  = 0x08
	socksNoMethodSeen = 0xff
)

func socksDomain(name string) []byte { return append([]byte{byte(len(name))}, name...) }

func TestSocksConnectCarriesBytesBothWays(t *testing.T) {
	proxy, echo := socksTestServer(t), socksEcho(t)
	for _, tc := range []struct {
		name string
		atyp byte
		addr []byte
	}{
		{"IPv4 address", 1, net.ParseIP("127.0.0.1").To4()},
		{"name", 3, socksDomain("127.0.0.1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, c := socksAsk(t, proxy, []byte{0}, 1, tc.atyp, tc.addr, echo.Port)
			if code != socksOK {
				t.Fatalf("reply %#x, want success", code)
			}
			msg := bytes.Repeat([]byte("coaxial "), 20000) // more than one copy buffer
			go c.Write(msg)
			got := make([]byte, len(msg))
			if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, msg) {
				t.Fatalf("echo through the proxy came back wrong (%v)", err)
			}
		})
	}
}

func TestSocksTrafficCountsAsPlayingAndNoDestinationReachesThePage(t *testing.T) {
	proxy, echo := socksTestServer(t), socksEcho(t)
	code, c := socksAsk(t, proxy, []byte{2, 0}, 1, 1, net.ParseIP("127.0.0.1").To4(), echo.Port)
	if code != socksOK {
		t.Fatalf("reply %#x", code)
	}
	c.Write([]byte("ping"))
	io.ReadFull(c, make([]byte, 4))
	if idle := socksIdle(); idle < 0 || idle > 5 {
		t.Fatalf("seconds since traffic: %v", idle)
	}
	var p []any
	for end := time.Now().Add(2 * time.Second); len(p) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		p = socksPlaying()
	}
	if len(p) == 0 || p[0].(map[string]any)["device"] != "127.0.0.1" {
		t.Fatalf("traffic a moment ago must count as playing, by device: %v", p)
	}
	w := httptest.NewRecorder()
	socksInside(w, httptest.NewRequest("GET", "/status", nil))
	var st struct{ Playing []any }
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || len(st.Playing) != 0 ||
		strings.Contains(w.Body.String(), strconv.Itoa(echo.Port)) {
		t.Fatalf("the page must get no connection list and no destination: %s", w.Body.String())
	}
}

func TestSocksPlayingIsRecentTrafficOnly(t *testing.T) {
	was := socksMoved.Load()
	t.Cleanup(func() { socksMoved.Store(was) })
	socksMoved.Store(0)
	if socksIdle() != -1 || len(socksPlaying()) != 0 {
		t.Fatal("no traffic since the start: nothing plays, idle -1")
	}
	socksMoved.Store(time.Now().Add(-(socksBusy + 10) * time.Second).UnixNano())
	if len(socksPlaying()) != 0 {
		t.Fatal("traffic older than socksBusy must not count as playing")
	}
	socksMoved.Store(time.Now().Add(-5 * time.Second).UnixNano())
	if p := socksPlaying(); len(p) == 0 {
		t.Fatal("traffic 5 s ago must count as playing")
	}
	// What the launcher reads (quietNow, videoMovedWithin): video_s is the seconds since the last byte.
	w := httptest.NewRecorder()
	socksInside(w, httptest.NewRequest("GET", "/playing", nil))
	var in struct {
		Playing []any
		Video   float64 `json:"video_s"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &in); err != nil || len(in.Playing) == 0 || in.Video < 4 || in.Video > 30 {
		t.Fatalf("/playing: %s", w.Body.String())
	}
	for path, want := range map[string]int{"/healthz": 200, "/names-refresh": 404} {
		w := httptest.NewRecorder()
		socksInside(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatalf("%s answered %d, want %d", path, w.Code, want)
		}
	}
}

func TestSocksRefusals(t *testing.T) {
	proxy := socksTestServer(t)
	echo := socksEcho(t)
	if code, _ := socksAsk(t, proxy, []byte{2}, 1, 1, net.ParseIP("127.0.0.1").To4(), echo.Port); code != socksNoMethodSeen {
		t.Fatalf("a client offering only a login: %#x, want 0xff", code)
	}
	if code, _ := socksAsk(t, proxy, []byte{0}, 2, 1, net.ParseIP("127.0.0.1").To4(), echo.Port); code != socksNotAllowed {
		t.Fatalf("BIND: %#x, want not allowed (CONNECT only)", code)
	}
	if code, _ := socksAsk(t, proxy, []byte{0}, 3, 1, net.ParseIP("127.0.0.1").To4(), echo.Port); code != socksNotAllowed {
		t.Fatalf("UDP ASSOCIATE: %#x, want not allowed (CONNECT only)", code)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	shut := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if code, _ := socksAsk(t, proxy, []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), shut); code != socksRefused {
		t.Fatalf("a closed port: %#x, want connection refused", code)
	}
	if code, _ := socksAsk(t, proxy, []byte{0}, 1, 3, socksDomain("no-such-host.invalid"), 80); code != socksHostUnreach {
		t.Fatalf("a name that does not resolve: %#x, want host unreachable", code)
	}
	// An address type SOCKS5 does not have: refused before any address is read.
	c, _ := net.Dial("tcp", proxy)
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte{5, 1, 0, 5, 1, 0, 9})
	rep := make([]byte, 4)
	if _, err := io.ReadFull(c, rep[2:]); err != nil || rep[3] != 0 {
		t.Fatalf("greeting: % x %v", rep[2:], err)
	}
	if _, err := io.ReadFull(c, rep[:2]); err != nil || rep[1] != socksAddrTypeBad {
		t.Fatalf("address type 9: % x %v", rep[:2], err)
	}
	// Not SOCKS5 at all (a SOCKS4 greeting): the connection is closed without an answer.
	c4, _ := net.Dial("tcp", proxy)
	defer c4.Close()
	c4.SetDeadline(time.Now().Add(5 * time.Second))
	c4.Write([]byte{4, 1, 0, 80, 127, 0, 0, 1, 0})
	if n, err := c4.Read(make([]byte, 8)); n != 0 || err == nil {
		t.Fatalf("a SOCKS4 greeting got %d bytes (%v)", n, err)
	}
}

func TestSocksNeverReachesTheContainerItself(t *testing.T) {
	echo := socksEcho(t)
	proxy := socksTestServer(t)
	socksAllowed = func(ip net.IP) bool { return !ip.IsLoopback() && !ip.IsUnspecified() } // (the real rule)
	for _, tc := range []struct {
		atyp byte
		addr []byte
	}{{1, net.ParseIP("127.0.0.1").To4()}, {3, socksDomain("localhost")}, {1, net.IPv4zero.To4()}} {
		if code, c := socksAsk(t, proxy, []byte{0}, 1, tc.atyp, tc.addr, echo.Port); code == socksOK {
			c.Write([]byte("x"))
			t.Fatalf("% x: connected; the container itself must never be reached", tc.addr)
		}
	}
}

func TestSocksFromEnv(t *testing.T) {
	for _, tc := range []struct {
		mode, port string
		want       int
	}{
		{"", "", 0}, {"iptv", "2080", 0}, {"bogus", "", 0},
		{"socks5", "", 1080}, {" SOCKS5 ", "2080", 2080}, {"socks", "", 1080},
		{"socks5", "53", 1080}, {"socks5", "8000", 1080}, {"socks5", "abc", 1080}, {"socks5", "70000", 1080},
	} {
		t.Setenv("COAXIAL_MODE", tc.mode)
		t.Setenv("COAXIAL_SOCKS_PORT", tc.port)
		if got := socksFromEnv(); got != tc.want {
			t.Errorf("COAXIAL_MODE=%q COAXIAL_SOCKS_PORT=%q: %d, want %d", tc.mode, tc.port, got, tc.want)
		}
	}
}

func TestSocksModeSettings(t *testing.T) {
	was := socksPort
	t.Cleanup(func() { socksPort = was })
	s := &settings{}
	if err := s.parse([]byte(`{"player":{},"providers":[{"name":"x","port":"bad","advanced":{"locked_to_address":true}}],
		"ui":{"port":8195,"log_level":"normal"},"vpn":{"service_provider":"mullvad","type":"wireguard"}}`)); err != nil {
		t.Fatal(err)
	}
	socksPort = 0
	if len(s.validate()) == 0 || len(s.missingConnections()) == 0 || !s.addressLocked() {
		t.Fatal("IPTV mode: the player login and the provider must still be checked")
	}
	socksPort = 1080
	if errs := append(s.validate(), s.missingConnections()...); len(errs) != 0 {
		t.Fatalf("SOCKS5 mode asks for no player login or providers: %v", errs)
	}
	if s.addressLocked() {
		t.Fatal("SOCKS5 mode: no provider locks the VPN server")
	}
	key, input := proxyFor(s)
	if key != "socks 1080" || strings.Contains(input, `"providers":[{`) || !strings.Contains(input, `"log_level":"normal"`) {
		t.Fatalf("what the SOCKS part is started with: %q %q", key, input)
	}
	s.UI.LogLevel = "quiet"
	if k2, _ := proxyFor(s); k2 != key {
		t.Fatal("a change of the log detail alone must not start the SOCKS part again")
	}
	s.UI.Port = "1080"
	if errs := s.validate(); len(errs) != 1 || errs[0].Field != "ui.port" {
		t.Fatalf("the page on the SOCKS5 port: %v", errs)
	}
}

func TestRunSocksServesUntilStopped(t *testing.T) {
	was := socksAllowed
	socksAllowed = func(ip net.IP) bool { return !ip.IsUnspecified() }
	t.Cleanup(func() { socksAllowed = was })
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	t.Setenv("COAXIAL_SOCKS_PORT", strconv.Itoa(port))
	stop, done := make(chan struct{}), make(chan int, 1)
	go func() { done <- runSocks(strings.NewReader(`{"ui":{"log_level":"detailed"}}`), stop) }()
	echo := socksEcho(t)
	var c net.Conn
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if c, _ = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); c != nil {
			break
		}
	}
	if c == nil {
		t.Fatal("the SOCKS part did not open its port")
	}
	c.Close()
	code, conn := socksAsk(t, "127.0.0.1:"+strconv.Itoa(port), []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), echo.Port)
	if code != socksOK {
		t.Fatalf("reply %#x", code)
	}
	close(stop)
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("ended with %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("an open connection must be let go when the part stops (%v)", err)
	}
}

func TestRunSocksPortTaken(t *testing.T) {
	ln, _ := net.Listen("tcp", ":0")
	defer ln.Close()
	t.Setenv("COAXIAL_SOCKS_PORT", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	if code := runSocks(strings.NewReader(""), make(chan struct{})); code != 1 {
		t.Fatalf("a port in use: ended with %d, want 1", code)
	}
}

// An app whose proxy is set as http://, https:// or socks4:// (the port speaks socks5:// only) is told why: the log
// says it at the normal level once a minute per device, not per request.
func TestSocksWrongProtocolIsExplained(t *testing.T) {
	log := captureLog(t)
	proxy := socksTestServer(t)
	socksWarnMu.Lock()
	socksWarned = map[string]*struct {
		at      time.Time
		refused int
	}{}
	socksWarnMu.Unlock()
	ask := func(req string) string {
		c, err := net.Dial("tcp", proxy)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		c.Write([]byte(req))
		got, _ := io.ReadAll(c)
		return string(got)
	}
	wait := func(n int, parts ...string) []string {
		var lines []string
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if lines = linesWith(log.String(), parts...); len(lines) >= n {
				break
			}
		}
		return lines
	}
	for i := 0; i < 3; i++ {
		ask("\x04\x01\x00\x50\x7f\x00\x00\x01\x00")
	}
	if lines := wait(1, "WRN", "sent SOCKS4", "not socks4://"); len(lines) != 1 {
		t.Fatalf("three SOCKS4 requests in a minute must give one warning, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	socksWarnMu.Lock()
	socksWarned["127.0.0.1"].at = time.Now().Add(-2 * socksWarnEvery)
	socksWarnMu.Unlock()
	ask("\x04\x01\x00\x50\x7f\x00\x00\x01\x00")
	if lines := wait(1, "WRN", "(3 requests refused in the last minute)"); len(lines) != 1 {
		t.Fatalf("the next warning must count the requests refused since the last one:\n%s", log.String())
	}
	socksWarnMu.Lock()
	socksWarned = map[string]*struct {
		at      time.Time
		refused int
	}{}
	socksWarnMu.Unlock()
	if got := ask("\x16\x03\x01\x00\x05hello"); got != "" {
		t.Fatalf("a TLS hello got %q, want the connection closed", got)
	}
	if lines := wait(1, "WRN", "sent an HTTPS proxy request", "not https://"); len(lines) != 1 {
		t.Fatalf("an https:// proxy setting must be named in the log:\n%s", log.String())
	}
	socksWarnMu.Lock()
	socksWarned = map[string]*struct {
		at      time.Time
		refused int
	}{}
	socksWarnMu.Unlock()
	if got := ask("GET http://example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n"); got != "" {
		t.Fatalf("an HTTP proxy request got %q, want the connection closed", got)
	}
	if lines := wait(1, "WRN", "sent an HTTP proxy request", "socks5://", "not http://"); len(lines) != 1 {
		t.Fatalf("an http:// proxy setting must be named in the log:\n%s", log.String())
	}
}
