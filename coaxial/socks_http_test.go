package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// gluetunStandIn: a stand-in for gluetun's HTTP proxy on loopback, put in gluetunHTTP for the test. serve runs for
// each connection the SOCKS5 port hands it.
func gluetunStandIn(t *testing.T, serve func(net.Conn)) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	was := gluetunHTTP
	gluetunHTTP = ln.Addr().String()
	t.Cleanup(func() { gluetunHTTP = was })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); serve(c) }()
		}
	}()
}

// An HTTP client on the SOCKS5 port is handed to gluetun's HTTP proxy byte for byte (the first byte, read to tell
// it from SOCKS5, included), and what gluetun answers comes back as sent: a chunked answer stays chunked and the
// connection stays open for the next request, as ffmpeg's playlist reloads need. The bytes count as traffic.
func TestSocksHTTPGoesToGluetunUnchanged(t *testing.T) {
	got := make(chan string, 2)
	gluetunStandIn(t, func(c net.Conn) {
		br := bufio.NewReader(c)
		for {
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			got <- req.Method + " " + req.RequestURI
			io.WriteString(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n8\r\n#EXTM3U\n\r\n0\r\n\r\n")
		}
	})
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
	for i := 0; i < 2; i++ {
		io.WriteString(c, "GET http://192.0.2.1:8001/live/a.m3u8 HTTP/1.1\r\nHost: 192.0.2.1:8001\r\n\r\n")
		if r := <-got; r != "GET http://192.0.2.1:8001/live/a.m3u8" {
			t.Fatalf("request %d reached gluetun as %q", i+1, r)
		}
		r, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		b, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil || string(b) != "#EXTM3U\n" || len(r.TransferEncoding) != 1 || r.TransferEncoding[0] != "chunked" || r.Close {
			t.Fatalf("request %d: %q %v, transfer %v, close %v; want it chunked on a kept connection", i+1, b, err, r.TransferEncoding, r.Close)
		}
	}
	if idle := socksIdle(); idle < 0 || idle > 5 || len(socksPlaying()) == 0 {
		t.Fatalf("bytes through the HTTP proxy must count as traffic (idle %v)", idle)
	}
}

// https:// through the http:// proxy (CONNECT) is gluetun's too: after its 200 the bytes go both ways untouched.
func TestSocksHTTPConnectGoesToGluetun(t *testing.T) {
	gluetunStandIn(t, func(c net.Conn) {
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil || req.Method != "CONNECT" || req.Host != "example.com:443" {
			return
		}
		io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		io.Copy(c, br) // (an echo stands in for the far end)
	})
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", r, err)
	}
	msg := strings.Repeat("tls ", 30000)
	go io.WriteString(c, msg)
	back := make([]byte, len(msg))
	if _, err := io.ReadFull(br, back); err != nil || string(back) != msg {
		t.Fatalf("the tunnel's bytes came back wrong (%v)", err)
	}
}

// gluetun's HTTP proxy not up yet (the VPN still starting): the client is told so, with a 502, not left waiting.
func TestSocksHTTPGluetunNotUp(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	was := gluetunHTTP
	gluetunHTTP = dead
	t.Cleanup(func() { gluetunHTTP = was })
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "GET http://192.0.2.1/ HTTP/1.1\r\nHost: 192.0.2.1\r\n\r\n")
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 502 || !strings.Contains(string(b), "gluetun") {
		t.Fatalf("%d %q", r.StatusCode, b)
	}
}

// In SOCKS5 mode the launcher turns gluetun's HTTP proxy on, inside the container only and without forwarding
// headers; in IPTV mode it is left as the settings have it.
func TestSocksModeTurnsOnGluetunsHTTPProxy(t *testing.T) {
	was := socksPort
	t.Cleanup(func() { socksPort = was })
	s := &settings{}
	if err := s.parse([]byte(`{"player":{},"ui":{"port":8195},"vpn":{"service_provider":"mullvad","type":"wireguard"}}`)); err != nil {
		t.Fatal(err)
	}
	has := func(env []string, kv string) bool {
		for _, e := range env {
			if e == kv {
				return true
			}
		}
		return false
	}
	socksPort = 1080
	env, _, _ := (&launcher{dir: "/config"}).gluetunEnv(s)
	for _, kv := range []string{"HTTPPROXY=on", "HTTPPROXY_LISTENING_ADDRESS=127.0.0.1:8888", "HTTPPROXY_STEALTH=on", "HTTPPROXY_LOG=off"} {
		if !has(env, kv) {
			t.Errorf("SOCKS5 mode: gluetun's environment lacks %s", kv)
		}
	}
	socksPort = 0
	env, _, _ = (&launcher{dir: "/config"}).gluetunEnv(s)
	if has(env, "HTTPPROXY=on") {
		t.Error("IPTV mode must not turn gluetun's HTTP proxy on")
	}
}
