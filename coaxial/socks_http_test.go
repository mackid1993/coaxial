package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A plain http:// request on the SOCKS5 port is served by the HTTP proxy (goproxy) and answered as the far end
// sent it (status, length, body), and the connection stays open for the next request, as ffmpeg's playlist reloads
// need. The bytes count as traffic.
func TestSocksHTTPPlainRequestsOnAKeptConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "8")
		io.WriteString(w, "#EXTM3U\n")
	}))
	defer srv.Close()
	was := socksMoved.Load()
	t.Cleanup(func() { socksMoved.Store(was) })
	socksMoved.Store(0)
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	host := strings.TrimPrefix(srv.URL, "http://")
	for i := 1; i <= 2; i++ {
		io.WriteString(c, "GET "+srv.URL+"/live/a.m3u8 HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
		r, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil || string(b) != "#EXTM3U\n" || r.ContentLength != 8 || r.Close {
			t.Fatalf("request %d: %q %v, length %d, close %v; want the answer whole on a kept connection", i, b, err, r.ContentLength, r.Close)
		}
	}
	if idle := socksIdle(); idle < 0 || idle > 5 || len(socksPlaying()) == 0 {
		t.Fatalf("bytes through the HTTP proxy must count as traffic (idle %v)", idle)
	}
}

// A ranged request (a media server asks for its pieces with Range) gets the far end's 206, its Content-Range and
// exactly the bytes it sent.
func TestSocksHTTPRangeAnswerPassesAsSent(t *testing.T) {
	body := strings.Repeat("0123456789", 100000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "seg.ts", time.Time{}, strings.NewReader(body))
	}))
	defer srv.Close()
	px, _ := url.Parse("http://" + socksTestServer(t))
	cl := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(px)}, Timeout: 10 * time.Second}
	req, _ := http.NewRequest("GET", srv.URL+"/seg.ts", nil)
	req.Header.Set("Range", "bytes=100-")
	r, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || r.StatusCode != 206 || string(b) != body[100:] || r.Header.Get("Content-Range") == "" {
		t.Fatalf("status %d, %d bytes (%v), range %q", r.StatusCode, len(b), err, r.Header.Get("Content-Range"))
	}
}

// https:// through the http:// proxy (CONNECT): after the 200 the bytes go both ways untouched, including bytes the
// client sent in the same write as its CONNECT (a TLS hello sent at once).
func TestSocksHTTPConnectCarriesBytesBothWays(t *testing.T) {
	echo := socksEcho(t)
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	target := "127.0.0.1:" + strconv.Itoa(echo.Port)
	io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n\x16hello")
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", r, err)
	}
	early := make([]byte, 6)
	if _, err := io.ReadFull(br, early); err != nil || string(early) != "\x16hello" {
		t.Fatalf("the bytes sent with the CONNECT came back as %q (%v): the first byte must not be lost", early, err)
	}
	msg := strings.Repeat("tls ", 300000)
	go io.WriteString(c, msg)
	back := make([]byte, len(msg))
	if _, err := io.ReadFull(br, back); err != nil || string(back) != msg {
		t.Fatalf("the tunnel's bytes came back wrong (%v)", err)
	}
}

// Both kinds of HTTP proxy request go out through socksDialer, the SOCKS5 dialer (the VPN, the container refused,
// TCP's dead-peer settings), never a dialer of their own.
func TestSocksHTTPGoesOutThroughTheTunnelDialer(t *testing.T) {
	plainFar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer plainFar.Close()
	tunnelFar := socksEcho(t)
	seen := make(chan string, 8)
	was := socksDialer.Control
	t.Cleanup(func() { socksDialer.Control = was })
	socksDialer.Control = func(network, address string, rc syscall.RawConn) error {
		seen <- address
		return was(network, address, rc)
	}
	proxy := socksTestServer(t)
	px, _ := url.Parse("http://" + proxy)
	tr := &http.Transport{Proxy: http.ProxyURL(px)}
	defer tr.CloseIdleConnections()
	r, err := tr.RoundTrip(must(http.NewRequest("GET", plainFar.URL+"/", nil)))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	c, err := net.Dial("tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	target := "127.0.0.1:" + strconv.Itoa(tunnelFar.Port)
	io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	if r, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: "CONNECT"}); err != nil || r.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", r, err)
	}
	want := map[string]bool{strings.TrimPrefix(plainFar.URL, "http://"): false, target: false}
	for end := time.After(3 * time.Second); ; {
		select {
		case a := <-seen:
			if _, ok := want[a]; ok {
				want[a] = true
			}
		case <-end:
			t.Fatalf("dialed through socksDialer: %v", want)
		}
		if want[target] && want[strings.TrimPrefix(plainFar.URL, "http://")] {
			return
		}
	}
}

func must(r *http.Request, err error) *http.Request {
	if err != nil {
		panic(err)
	}
	return r
}

// The HTTP proxy never reaches the container itself (gluetun's name service and control page listen on loopback),
// by a plain request or by CONNECT, the same rule as SOCKS5.
func TestSocksHTTPNeverReachesTheContainerItself(t *testing.T) {
	hit := make(chan struct{}, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit <- struct{}{} }))
	defer srv.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go socksServe(c) // (socksAllowed as shipped: no loopback)
		}
	}()
	ask := func(req string) int {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(20 * time.Second))
		io.WriteString(c, req)
		r, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: strings.Fields(req)[0]})
		if err != nil {
			return 0
		}
		return r.StatusCode
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	if code := ask("GET " + srv.URL + "/ HTTP/1.1\r\nHost: " + host + "\r\n\r\n"); code == 200 {
		t.Fatalf("a plain request reached loopback (%d)", code)
	}
	if code := ask("CONNECT " + host + " HTTP/1.1\r\nHost: " + host + "\r\n\r\n"); code == 200 {
		t.Fatalf("a CONNECT reached loopback (%d)", code)
	}
	select {
	case <-hit:
		t.Fatal("the server on loopback was reached")
	default:
	}
}

// A far end that ends its answer short of its stated length: the client sees the answer cut and the connection
// closed (never a short answer on a connection that looks fine), and the log says so as a warning.
func TestSocksHTTPCutAnswerClosesTheClient(t *testing.T) {
	log := captureLog(t)
	far := socksStandIn(t, func(c net.Conn) {
		br := bufio.NewReader(c)
		if _, err := http.ReadRequest(br); err != nil {
			return
		}
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\n"+strings.Repeat("x", 400))
	})
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	u := "http://127.0.0.1:" + strconv.Itoa(far.Port) + "/seg.ts"
	io.WriteString(c, "GET "+u+" HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r.Body)
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(b) != 400 {
		t.Fatalf("got %d bytes (%v); want the 400 sent and the answer seen as cut", len(b), err)
	}
	if _, err := br.ReadByte(); err == nil {
		t.Fatal("the connection stayed open after a cut answer")
	}
	var lines []string
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if lines = linesWith(log.String(), "WRN", "an answer was cut off"); len(lines) > 0 {
			break
		}
	}
	if len(lines) == 0 {
		t.Fatalf("a cut answer must be a warning in the log:\n%s", log.String())
	}
}

// The log never holds a request's path (a provider address carries the login in it), at any detail level.
func TestSocksHTTPLogNeverHoldsTheLogin(t *testing.T) {
	log := captureLog(t)
	setLogLevel(logEverything)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere/secretuser/secretpass/1.m3u8", http.StatusFound)
	}))
	defer srv.Close()
	px, _ := url.Parse("http://" + socksTestServer(t))
	tr := &http.Transport{Proxy: http.ProxyURL(px)}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("GET", srv.URL+"/live/secretuser/secretpass/1.m3u8", nil)
	r, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, r.Body)
	r.Body.Close()
	time.Sleep(200 * time.Millisecond)
	if out := log.String(); strings.Contains(out, "secretuser") || strings.Contains(out, "secretpass") {
		t.Fatalf("the login reached the log:\n%s", out)
	}
	if !strings.Contains(log.String(), "answered 302") {
		t.Fatalf("each request must have its answer line at the everything level:\n%s", log.String())
	}
}

// The gluetun program's own HTTP proxy is never turned on (it would take 127.0.0.1:8888, and its timeouts close a
// kept connection after 3 s idle): the SOCKS part serves HTTP itself.
func TestSocksModeLeavesGluetunsOwnHTTPProxyOff(t *testing.T) {
	was := socksPort
	t.Cleanup(func() { socksPort = was })
	s := &settings{}
	if err := s.parse([]byte(`{"player":{},"ui":{"port":8195},"vpn":{"service_provider":"mullvad","type":"wireguard"}}`)); err != nil {
		t.Fatal(err)
	}
	socksPort = 1080
	env, _, _ := (&launcher{dir: "/config"}).gluetunEnv(s)
	for _, e := range env {
		if strings.HasPrefix(e, "HTTPPROXY=on") || strings.HasPrefix(e, "HTTPPROXY_LISTENING_ADDRESS=") {
			t.Errorf("gluetun's environment has %s", e)
		}
	}
}

// A player keeps its connection between playlist reloads, idle for longer than the gluetun program's 3 s, and its
// next request goes out on that same connection (no "Error reading HTTP response: End of file").
func TestHTTPProxyKeepsAnIdleConnectionForTheNextReload(t *testing.T) {
	if testing.Short() {
		t.Skip("waits 5 s")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		io.WriteString(w, "#EXTM3U\n")
	}))
	defer srv.Close()
	px, _ := url.Parse("http://" + socksTestServer(t))
	tr := &http.Transport{Proxy: http.ProxyURL(px)}
	defer tr.CloseIdleConnections()
	for i := 1; i <= 2; i++ {
		reused := false
		req, _ := http.NewRequest("GET", srv.URL+"/playlist.m3u8", nil)
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(g httptrace.GotConnInfo) { reused = g.Reused }}))
		r, err := tr.RoundTrip(req) // (no retry on a closed kept connection, unlike http.Client)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil || string(b) != "#EXTM3U\n" {
			t.Fatalf("request %d: %q %v", i, b, err)
		}
		if i == 2 && !reused {
			t.Fatal("after 5 s idle the kept connection was closed: a player's next reload would fail")
		}
		if i == 1 {
			time.Sleep(5 * time.Second)
		}
	}
}

// The VPN coming back on a new link closes HTTP clients too, so they connect again at once.
func TestSocksVPNChangedClosesHTTPClients(t *testing.T) {
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	far := socksStandIn(t, func(c net.Conn) { <-hold })
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	target := "127.0.0.1:" + strconv.Itoa(far.Port)
	io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	br := bufio.NewReader(c)
	if r, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"}); err != nil || r.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", r, err)
	}
	began := time.Now()
	if n := socksCloseAll(); n == 0 {
		t.Fatal("the HTTP client was not among the open connections")
	}
	if _, err := br.ReadByte(); err == nil || time.Since(began) > 2*time.Second {
		t.Fatalf("the HTTP client was not closed (%v after %v)", err, time.Since(began))
	}
}

// A client that hangs up in the middle of an answer (a probe that has read enough, a seek) is not a cut answer:
// no warning, only a debug line.
func TestSocksHTTPClientHangingUpIsNotAWarning(t *testing.T) {
	log := captureLog(t)
	setLogLevel(logEverything)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "50000000")
		for i := 0; i < 5000; i++ {
			if _, err := w.Write(make([]byte, 10000)); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	host := strings.TrimPrefix(srv.URL, "http://")
	io.WriteString(c, "GET "+srv.URL+"/seg.ts HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
	io.ReadFull(c, make([]byte, 200000))
	c.Close()
	var lines []string
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if lines = linesWith(log.String(), "hung up before the end"); len(lines) > 0 {
			break
		}
	}
	if len(lines) == 0 || len(linesWith(log.String(), "WRN", "cut off")) != 0 {
		t.Fatalf("a client hanging up must be a debug line, not a warning:\n%s", log.String())
	}
}
