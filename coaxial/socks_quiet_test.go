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

// The whole chain in SOCKS5 mode, as it runs: the watch loop (a look every 20 s) asks the SOCKS part, and the
// hourly ping round and update check wait while bytes go through the proxy in lumps with pauses between them,
// and run only once nothing has moved for a quiet spell. (Runs about three and a half minutes.)
func TestSocksWatchLoopWaitsForAQuietSpellOfTraffic(t *testing.T) {
	if testing.Short() {
		t.Skip("about 210 s")
	}
	f := newFakeRegistry(t)
	oldRegs, oldTry, oldQuiet := registries, tryProgram, quietSpell
	defer func() { registries, tryProgram, quietSpell = oldRegs, oldTry, oldQuiet }()
	registries, tryProgram = []registry{f.reg()}, func(string) error { return nil }
	quietSpell = 50 * time.Second // (five minutes, shortened)
	send, _ := socksSocket(t)
	var pings atomic.Int32
	vrPings(t, func(ip string, _, ping int) (float64, bool) {
		pings.Add(1)
		return map[string]float64{"192.0.2.1": 30, "192.0.2.2": 5, "192.0.2.3": 30}[ip], false
	})
	l := vrPicker(t, true) // (on the best server: nothing to move to)
	l.vpn, l.vpnUp = &child{ever: true}, true
	l.probeAt, l.probeInUseAt = time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour) // (a round is due)
	asked := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.asked["token"] + f.asked["manifest"]
	}
	go l.watchProgram()
	defer func() { l.mu.Lock(); l.vpn, l.vpnUp = nil, false; l.mu.Unlock() }() // (the loop then idles)

	// Bytes in lumps every 12 s (a provider's longest usual pause) for 80 s: four looks of the loop.
	for end := time.Now().Add(80 * time.Second); time.Now().Before(end); time.Sleep(12 * time.Second) {
		send()
	}
	if n, a := pings.Load(), asked(); n != 0 || a != 0 {
		t.Fatalf("bytes went through the proxy all along and %d pings were sent, the registry asked %d time(s)", n, a)
	}
	// The traffic stops. It counts as playing for socksBusy more, then the quiet spell runs: nothing before
	// socksBusy + quietSpell (80 s here).
	stopped := time.Now()
	time.Sleep(70 * time.Second)
	if n, a := pings.Load(), asked(); n != 0 || a != 0 {
		t.Fatalf("%v after the last byte, %d pings were sent and the registry asked %d time(s): the quiet spell after socksBusy was not waited for",
			time.Since(stopped).Round(time.Second), n, a)
	}
	for end := time.Now().Add(70 * time.Second); (pings.Load() == 0 || asked() == 0) && time.Now().Before(end); {
		time.Sleep(250 * time.Millisecond)
	}
	if pings.Load() == 0 || asked() == 0 {
		t.Errorf("control: nothing went through the proxy for %v and the ping round (%d pings) or update check (%d asks) never ran",
			time.Since(stopped).Round(time.Second), pings.Load(), asked())
	}
}
