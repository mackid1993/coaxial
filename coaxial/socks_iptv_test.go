package main

import (
	"io"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// socksStandIn: a far end on loopback that runs serve for each connection, until the test ends.
func socksStandIn(t *testing.T, serve func(net.Conn)) *net.TCPAddr {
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
			go func() { defer c.Close(); serve(c) }()
		}
	}()
	return ln.Addr().(*net.TCPAddr)
}

func socksShortQuiet(t *testing.T, d time.Duration) {
	was := socksQuiet
	socksQuiet = d
	t.Cleanup(func() { socksQuiet = was })
}

// A tunnel is never cut for a silence: a far end that pauses longer than any timer the HTTP proxy uses (a live
// stream between lumps, a keep-alive connection waiting for its next request) keeps its connection, and its next
// bytes still arrive.
func TestSocksQuietFarEndIsKept(t *testing.T) {
	socksShortQuiet(t, 200*time.Millisecond)
	far := socksStandIn(t, func(c net.Conn) {
		c.Write([]byte("a"))
		time.Sleep(1 * time.Second) // (five times socksQuiet)
		c.Write([]byte("b"))
	})
	proxy := socksTestServer(t)
	code, c := socksAsk(t, proxy, []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), far.Port)
	if code != socksOK {
		t.Fatalf("reply %#x", code)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if got, err := io.ReadAll(c); string(got) != "ab" || err != nil {
		t.Fatalf("got %q (%v): a pause in the far end's bytes must not end the tunnel", got, err)
	}
}

// Both ends of a tunnel get TCP_USER_TIMEOUT and the keepalive timings, so a dead peer is found by TCP in about
// 25 s (idle) or 30 s (unacknowledged bytes) instead of minutes, while a live idle one stays.
func TestSocksTunnelSocketOptions(t *testing.T) {
	ln, err := socksListen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	was := socksAllowed
	socksAllowed = func(ip net.IP) bool { return !ip.IsUnspecified() }
	t.Cleanup(func() { socksAllowed = was })
	go func() {
		if c, err := ln.Accept(); err == nil {
			go socksServe(c)
		}
	}()
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	far := socksStandIn(t, func(c net.Conn) { <-hold })
	code, c := socksAsk(t, ln.Addr().String(), []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), far.Port)
	if code != socksOK {
		t.Fatalf("reply %#x", code)
	}
	_ = c
	var ends [2]net.Conn
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		socksMu.Lock()
		for sc := range socksOpen {
			if sc.to != "" && strings.HasSuffix(sc.to, ":"+strconv.Itoa(far.Port)) {
				ends = sc.ends
			}
		}
		socksMu.Unlock()
		if ends[0] != nil {
			break
		}
	}
	if ends[0] == nil {
		t.Fatal("tunnel not found")
	}
	for i, name := range []string{"client side", "far side"} {
		rc, err := ends[i].(*net.TCPConn).SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var ut, idle, intvl, cnt, ka int
		rc.Control(func(fd uintptr) {
			ut, _ = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout)
			idle, _ = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPIDLE)
			intvl, _ = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPINTVL)
			cnt, _ = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPCNT)
			ka, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_KEEPALIVE)
		})
		if ut != 30000 || ka != 1 || idle != 10 || intvl != 5 || cnt != 3 {
			t.Errorf("%s: TCP_USER_TIMEOUT=%d keepalive=%d idle=%d interval=%d count=%d; want 30000 1 10 5 3", name, ut, ka, idle, intvl, cnt)
		}
	}
}

// When the VPN comes back up on a new link, every tunnel is closed at once, so the app connects again instead of
// waiting on a connection whose address is gone.
func TestSocksVPNChangedClosesTunnels(t *testing.T) {
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	far := socksStandIn(t, func(c net.Conn) { c.Write([]byte("a")); <-hold })
	proxy := socksTestServer(t)
	code, c := socksAsk(t, proxy, []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), far.Port)
	if code != socksOK {
		t.Fatalf("reply %#x", code)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	socksInside(httptest.NewRecorder(), httptest.NewRequest("GET", "/vpn-changed", nil))
	if rest, err := io.ReadAll(c); err != nil || len(rest) != 0 || time.Since(began) > 2*time.Second {
		t.Fatalf("the tunnel was not closed on /vpn-changed: %q %v after %v", rest, err, time.Since(began))
	}
}

// A client that sends its request and then half-closes (shuts its sending side, RFC 793) must still get the
// whole answer. The proxy used to close both connections as soon as either side ended, so the answer was lost.
func TestSocksHalfCloseStillGetsTheAnswer(t *testing.T) {
	far := socksStandIn(t, func(c net.Conn) {
		if req, _ := io.ReadAll(c); string(req) != "request" { // (to the end: the client's half-close)
			return
		}
		time.Sleep(100 * time.Millisecond)
		c.Write([]byte("the answer"))
	})
	proxy := socksTestServer(t)
	code, c := socksAsk(t, proxy, []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), far.Port)
	if code != socksOK {
		t.Fatalf("reply %#x", code)
	}
	c.Write([]byte("request"))
	c.(*net.TCPConn).CloseWrite()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if got, err := io.ReadAll(c); string(got) != "the answer" || err != nil {
		t.Fatalf("after a half-close the answer came back as %q (%v)", got, err)
	}
}

// The client hanging up ends both connections at once (nothing waits on the far end for socksQuiet).
func TestSocksClientGoneLetsGoOfTheFarEnd(t *testing.T) {
	ended := make(chan struct{})
	far := socksStandIn(t, func(c net.Conn) {
		io.Copy(io.Discard, c)
		close(ended)
	})
	proxy := socksTestServer(t)
	code, c := socksAsk(t, proxy, []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), far.Port)
	if code != socksOK {
		t.Fatalf("reply %#x", code)
	}
	c.Write([]byte("x"))
	c.Close()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the far end was still held 3 s after the client hung up")
	}
}
