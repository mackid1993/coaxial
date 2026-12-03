package main

import (
	"io"
	"net"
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
