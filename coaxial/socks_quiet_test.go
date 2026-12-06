package main

import (
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// socksSocket serves the launcher's inside socket with the SOCKS part's own answer (socksInside), as in SOCKS5
// mode, and gives a client connection through a real SOCKS5 proxy to an echo server. send pushes bytes through
// it and waits for them to come back; idleFor makes the last byte that long ago, the connection still open.
func socksSocket(t *testing.T) (send func(), idleFor func(time.Duration)) {
	t.Helper()
	ln, err := net.Listen("unix", insideSocket)
	if err != nil {
		t.Skip("the proxy part's socket is in use here")
	}
	srv := &http.Server{Handler: http.HandlerFunc(socksInside)}
	go srv.Serve(ln)
	was := socksMoved.Load()
	socksMoved.Store(0)
	t.Cleanup(func() { srv.Close(); socksMoved.Store(was) })
	proxy, echo := socksTestServer(t), socksEcho(t)
	code, c := socksAsk(t, proxy, []byte{0}, 1, 1, net.ParseIP("127.0.0.1").To4(), echo.Port)
	if code != socksOK {
		t.Fatalf("reply %#x, want success", code)
	}
	send = func() {
		c.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := c.Write([]byte("lump")); err != nil {
			t.Fatalf("write through the proxy: %v", err)
		}
		if _, err := c.Read(make([]byte, 4)); err != nil {
			t.Fatalf("echo through the proxy: %v", err)
		}
	}
	idleFor = func(d time.Duration) { socksMoved.Store(time.Now().Add(-d).UnixNano()) }
	return send, idleFor
}

// SOCKS5 mode counts traffic, not connections, as something playing. The launcher's own looks (nothingPlaying,
// quietNow) and the server move that uses them must see bytes going through the proxy as playing, an open
// connection with nothing moving for socksBusy as idle, and a byte on that same connection as playing again.
func TestSocksTrafficHoldsAServerMoveAndSilenceLetsItGo(t *testing.T) {
	oldWait := switchWait
	switchWait = 300 * time.Millisecond // (the stand-in VPN never comes up: the move is given up at once)
	defer func() { switchWait = oldWait }()
	send, idleFor := socksSocket(t)
	vrPings(t, func(ip string, _, ping int) (float64, bool) {
		return map[string]float64{"192.0.2.1": 6, "192.0.2.2": 5, "192.0.2.3": 7}[ip], false
	})
	l := vrPicker(t, false)
	moved := func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.probeSkip) > 0 || l.vpnKey != ""
	}

	if nothingPlaying() || quietNow() {
		t.Fatal("a client connecting through the proxy a moment ago must count as playing")
	}
	idleFor(socksBusy*time.Second + time.Second)
	if !nothingPlaying() || !quietNow() {
		t.Fatal("nothing through the proxy for longer than socksBusy must count as idle")
	}
	send()
	if nothingPlaying() || quietNow() {
		t.Fatal("bytes through the proxy a moment ago must count as playing")
	}
	l.probeRound(true)
	if !l.betterReady() {
		t.Fatal("no first choice is ready after a round")
	}
	l.switchServer(false)
	if moved() {
		t.Fatal("the VPN was moved by itself while bytes were going through the proxy")
	}
	idleFor(socksBusy*time.Second - 5*time.Second)
	if nothingPlaying() || quietNow() {
		t.Fatalf("traffic %d s ago (inside socksBusy, a provider's pause between lumps) must still count as playing", socksBusy-5)
	}
	l.switchServer(false)
	if moved() {
		t.Fatal("the VPN was moved by itself within socksBusy of the last byte")
	}
	idleFor(socksBusy*time.Second + time.Second) // the connection stays open, nothing moves on it
	if !nothingPlaying() || !quietNow() {
		t.Fatal("an open connection with nothing moving for longer than socksBusy must count as idle")
	}
	send() // the same connection carries bytes again
	if nothingPlaying() || quietNow() {
		t.Fatal("a byte on a connection that was idle must count as playing again")
	}
	idleFor(socksBusy*time.Second + time.Second)
	l.switchServer(false)
	if !moved() {
		t.Error("control: nothing went through the proxy for longer than socksBusy and the VPN was not moved")
	}
}

// The whole chain in SOCKS5 mode, as it runs: the watch loop (a look every 20 s) runs the ping round and the
// update check while bytes go through the proxy, once each, and not again within the 3 hours they wait.
// (Runs about a minute and a half.)
func TestSocksWatchLoopTimedWorkRunsOnItsOwnTimer(t *testing.T) {
	if testing.Short() {
		t.Skip("about 90 s")
	}
	f := newFakeRegistry(t)
	oldRegs, oldTry := registries, tryProgram
	defer func() { registries, tryProgram = oldRegs, oldTry }()
	registries, tryProgram = []registry{f.reg()}, func(string) error { return nil }
	send, _ := socksSocket(t)
	var pings atomic.Int32
	vrPings(t, func(ip string, _, ping int) (float64, bool) {
		pings.Add(1)
		return map[string]float64{"192.0.2.1": 30, "192.0.2.2": 5, "192.0.2.3": 30}[ip], false
	})
	l := vrPicker(t, true) // (on the best server: nothing to move to)
	l.vpn, l.vpnUp = &child{ever: true}, true
	l.probeAt, l.probeInUseAt = time.Now().Add(-4*time.Hour), time.Now().Add(-4*time.Hour) // (a round is due)
	asked := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.asked["token"] + f.asked["manifest"]
	}
	go l.watchProgram()
	defer func() { l.mu.Lock(); l.vpn, l.vpnUp = nil, false; l.mu.Unlock() }() // (the loop then idles)

	// Bytes in lumps every 12 s (a provider's longest usual pause) for 84 s: four looks of the loop.
	var n, a int
	for end, k := time.Now().Add(84*time.Second), 0; time.Now().Before(end); k++ {
		send()
		time.Sleep(12 * time.Second)
		if k == 3 {
			n, a = int(pings.Load()), asked()
			if n == 0 || a == 0 {
				t.Fatalf("bytes go through the proxy and the ping round (%d pings) or the update check (%d asks) did not run: they run playing or not", n, a)
			}
		}
	}
	if m, b := int(pings.Load()), asked(); m != n || b != a {
		t.Errorf("within a minute the ping round sent %d more pings and the registry was asked %d more time(s): both wait 3 hours", m-n, b-a)
	}
}
