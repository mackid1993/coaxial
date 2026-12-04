package main

import (
	"io"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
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

// A tunnel is never cut for a silence: a far end that pauses longer than any timer the HTTP proxy uses (a live
// stream between lumps, a keep-alive connection waiting for its next request) keeps its connection, and its next
// bytes still arrive.
func TestSocksQuietFarEndIsKept(t *testing.T) {
	far := socksStandIn(t, func(c net.Conn) {
		c.Write([]byte("a"))
		time.Sleep(1 * time.Second)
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

// Both ends of a tunnel get the keepalive timings, so a dead peer is found by TCP in about 25 s instead of
// minutes, while a live idle one stays. The connection out also gets TCP_USER_TIMEOUT (30 s of unacknowledged
// bytes); the client's connection must not, or a client that pauses its reading loses its tunnel.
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
		wantUT := []int{0, 30000}[i]
		if ut != wantUT || ka != 1 || idle != 10 || intvl != 5 || cnt != 3 {
			t.Errorf("%s: TCP_USER_TIMEOUT=%d keepalive=%d idle=%d interval=%d count=%d; want %d 1 10 5 3", name, ut, ka, idle, intvl, cnt, wantUT)
		}
	}
}

// A client that stops reading for longer than socksUserTimeout (a paused player whose buffers are full) keeps its
// tunnel and gets the rest of the bytes when it reads again. Linux applies TCP_USER_TIMEOUT while the peer's
// window is closed, so with that option on the client's connection the proxy cut the tunnel after the limit.
func TestSocksPausedReaderKeepsTunnel(t *testing.T) {
	was := socksUserTimeout
	socksUserTimeout = time.Second
	t.Cleanup(func() { socksUserTimeout = was })
	ln, err := socksListen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	wasAllowed := socksAllowed
	socksAllowed = func(ip net.IP) bool { return !ip.IsUnspecified() }
	t.Cleanup(func() { socksAllowed = wasAllowed })
	go func() {
		if c, err := ln.Accept(); err == nil {
			go socksServe(c)
		}
	}()
	const total = 256 << 20 // far more than every buffer on the way holds, so the client's window closes
	var sent atomic.Int64
	far := socksStandIn(t, func(c net.Conn) {
		chunk := make([]byte, 64<<10)
		for sent.Load() < total {
			n, err := c.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
		c.Close()
	})
	code, c := socksAsk(t, ln.Addr().String(), []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), far.Port)
	if code != socksOK {
		t.Fatalf("reply %#x", code)
	}
	time.Sleep(4 * socksUserTimeout) // the reader pauses well past the limit
	if n := sent.Load(); n >= total {
		t.Fatalf("the far end sent all %d bytes during the pause: the client's window never closed, so the test proves nothing", n)
	}
	c.SetDeadline(time.Now().Add(20 * time.Second))
	got, err := io.Copy(io.Discard, c)
	if err != nil || got != total {
		t.Fatalf("after a %v pause the client got %d of %d bytes (%v): the tunnel was cut", 4*socksUserTimeout, got, total, err)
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

// The client hanging up ends both connections at once (nothing waits on the far end).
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
