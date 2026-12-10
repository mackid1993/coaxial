package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Who starts a dead tunnel again, and when (vpnmend.go). The stand-ins act like the real parts, as they were
// watched: gluetun started with HEALTH_RESTART_VPN at anything but off stops and starts its tunnel by itself
// when its check fails, whatever plays, and started with off it only reports; its control page wants this
// start's key and answers a PUT of "stopped" or "running" to /v1/vpn/status with the outcome, "already ..."
// when there is nothing to do. The launcher's own looks (watchVPN, watchProgram) and the proxy part's own
// answer to "what plays" (insideStatus) are the real ones. The clock is shortened through the variables.

// mendGluetun: the VPN program. Run as "healthcheck" it says whether the tunnel is healthy (a file in its
// folder). Started, it notes what it was handed, and restarts its tunnel by itself once a second while it is
// not healthy, unless it was told not to.
const mendGluetun = `if [ "$1" = healthcheck ]; then [ -f "$VRMEND_DIR/healthy" ]; exit $?; fi
echo "restart=$HEALTH_RESTART_VPN" >> "$VRMEND_DIR/handed"
trap 'exit 0' TERM INT
while :; do
	if [ "$HEALTH_RESTART_VPN" != off ] && [ ! -f "$VRMEND_DIR/healthy" ]; then echo restarted >> "$VRMEND_DIR/own"; fi
	sleep 1
done`

// mendControl: gluetun's control page on 127.0.0.1:8000, for the VPN's status only.
type mendControl struct {
	mu      sync.Mutex
	key     func() string
	state   string
	stops   []time.Time
	starts  []time.Time
	asked   int
	refused int
	onStart func()
	broken  func() // set: every request is handed to it and answered 500 (a control page that does not do it)
	where   string // gluetun's record of its public address, as GET /v1/publicip/ip answers ("": this gluetun has no such route, 404)
	wheres  int    // how often that record was asked for
}

func mendControlPage(t *testing.T, key func() string) *mendControl {
	ln, err := net.Listen("tcp", "127.0.0.1:8000")
	if err != nil {
		t.Skip("port 8000 is in use here")
	}
	c := &mendControl{key: key, state: "running"}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.asked++
		if broken := c.broken; broken != nil {
			c.mu.Unlock()
			broken()
			w.WriteHeader(500)
			return
		}
		if r.URL.Path != "/v1/vpn/status" && (r.URL.Path != "/v1/publicip/ip" || c.where == "") {
			c.mu.Unlock()
			w.WriteHeader(404)
			return
		}
		if k := c.key(); k == "" || r.Header.Get("X-API-Key") != k {
			c.refused++
			c.mu.Unlock()
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/v1/publicip/ip" { // (as gluetun: the record of its last look-up, one line of JSON)
			where := c.where
			c.wheres++
			c.mu.Unlock()
			if r.Method != "GET" {
				w.WriteHeader(405)
				return
			}
			io.WriteString(w, where+"\n")
			return
		}
		var in struct {
			Status string `json:"status"`
		}
		if r.Method != "PUT" || json.Unmarshal(body, &in) != nil || in.Status != "stopped" && in.Status != "running" {
			c.mu.Unlock()
			w.WriteHeader(400)
			return
		}
		outcome, started := "already "+c.state, false
		if in.Status != c.state {
			c.state, outcome = in.Status, in.Status
			if in.Status == "stopped" {
				c.stops = append(c.stops, time.Now())
			} else {
				c.starts, started = append(c.starts, time.Now()), true
			}
		}
		do := c.onStart
		c.mu.Unlock()
		if started && do != nil {
			do()
		}
		io.WriteString(w, `{"outcome":"`+outcome+`"}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	return c
}

// restarts: when the VPN was stopped and when it was started, so far.
func (c *mendControl) restarts() (stops, starts []time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Time(nil), c.stops...), append([]time.Time(nil), c.starts...)
}

func (c *mendControl) requests() (asked, refused int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked, c.refused
}

// mendClock shortens the clock for a test: the bounds, and how often the launcher looks.
func mendClock(t *testing.T, after, first, quiet time.Duration, gaps ...time.Duration) {
	oa, of, oq, og, or, ot, ow, ol, om := mendAfter, mendFirst, mendQuiet, mendGaps, mendReset, mendRetry, watchEvery, lookAgain, tunnelMade
	t.Cleanup(func() {
		mendAfter, mendFirst, mendQuiet, mendGaps, mendReset, mendRetry, watchEvery, lookAgain, tunnelMade = oa, of, oq, og, or, ot, ow, ol, om
	})
	mendAfter, mendFirst, mendQuiet, mendGaps = after, first, quiet, gaps
	tunnelMade = func() bool { return true } // (the stand-in makes no interface: as WireGuard, there from the start)
	mendRetry, watchEvery, lookAgain = 100*time.Millisecond, 250*time.Millisecond, 200*time.Millisecond
}

type mendRig struct {
	t   *testing.T
	l   *launcher
	dir string
	ctl *mendControl
	log *syncBuf
}

// mendStart starts the VPN stand-in as the launcher starts gluetun (what it is handed comes from gluetunEnv and
// startVPN), with the control page and both of the launcher's watch loops. The tunnel is not healthy yet.
func mendStart(t *testing.T, extra map[string]string) *mendRig {
	t.Helper()
	g := &mendRig{t: t, log: captureLog(t), dir: t.TempDir()}
	t.Setenv("VRMEND_DIR", g.dir)
	useProgram(t, cvlScript(t, mendGluetun))
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)}
	g.l = l
	mendNoProxy(l)
	l.set = &settings{}
	l.set.parse([]byte(`{"vpn":{"service_provider":"custom","type":"wireguard","gluetun_version":"latest"}}`))
	for k, v := range extra {
		if l.set.VPN.Extra == nil {
			l.set.VPN.Extra = map[string]string{}
		}
		l.set.VPN.Extra[k] = v
	}
	g.ctl = mendControlPage(t, func() string { l.mu.Lock(); defer l.mu.Unlock(); return l.ctlKey })
	env, key, names := l.gluetunEnv(l.set)
	l.work.Lock()
	l.startVPN(env, names, "latest")
	l.work.Unlock()
	l.mu.Lock()
	c := l.vpn
	l.vpnKey = key
	l.mu.Unlock()
	if c == nil {
		t.Fatal("the VPN stand-in did not start")
	}
	t.Cleanup(func() { // (the watch loops left running find no VPN and idle)
		l.mu.Lock()
		cur := l.vpn
		l.vpn, l.vpnUp = nil, false
		if cur != nil {
			cur.stopped = true
		}
		l.mu.Unlock()
		if cur != nil {
			cur.cmd.Process.Kill()
		}
	})
	if !mendWait(5*time.Second, func() bool { return len(g.handed()) > 0 }) {
		t.Fatal("the VPN stand-in did not note what it was handed")
	}
	go l.watchVPN()
	go l.watchProgram()
	return g
}

// mendSocket is vrSocket, once the socket is free: a test before this one closed its own a moment ago, and the
// system lets go of the name only when the last read on it has ended. (Without the wait this test is skipped
// now and then, as if the socket were in use.)
func mendSocket(t *testing.T) (play, crash func()) {
	mendWait(3*time.Second, func() bool {
		ln, err := net.Listen("unix", insideSocket)
		if err == nil {
			ln.Close()
		}
		return err == nil
	})
	return vrSocket(t)
}

// mendNoSocket: nothing answers on the proxy part's socket, as in the real system while a VPN program has not
// been up since it was started (the launcher stops the proxy part before it starts a VPN program and starts it
// only once that VPN is up). A test before this one closed its own a moment ago: see mendSocket.
func mendNoSocket(t *testing.T) {
	free := func() bool {
		ln, err := net.Listen("unix", insideSocket)
		if err == nil {
			ln.Close()
		}
		return err == nil
	}
	if !mendWait(3*time.Second, free) {
		t.Skip("the proxy part's socket is in use here")
	}
}

// mendNoProxy: should a launcher of these tests ever start its proxy part (none of them is meant to), the
// stand-in of proxyrestart_vpn_realistic_test.go runs and waits, not this test program with all its tests.
func mendNoProxy(l *launcher) { os.WriteFile(filepath.Join(l.dir, "vr-proxy"), []byte("run\n"), 0o644) }

func mendWait(limit time.Duration, ok func() bool) bool {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

func (g *mendRig) lines(file string) []string {
	data, _ := os.ReadFile(filepath.Join(g.dir, file))
	return strings.Fields(string(data))
}

// handed: HEALTH_RESTART_VPN as each start of the VPN program was handed it.
func (g *mendRig) handed() []string { return g.lines("handed") }

// own: how often the VPN program restarted its tunnel by itself.
func (g *mendRig) own() int { return len(g.lines("own")) }

func (g *mendRig) healthy(on bool) {
	if on {
		os.WriteFile(filepath.Join(g.dir, "healthy"), nil, 0o644)
	} else {
		os.Remove(filepath.Join(g.dir, "healthy"))
	}
}

func (g *mendRig) up() bool {
	g.l.mu.Lock()
	defer g.l.mu.Unlock()
	return g.l.vpnUp
}

// wasUp: the VPN had come up before (as after hours of running), without waiting for a look to say so.
func (g *mendRig) wasUp() {
	g.l.mu.Lock()
	g.l.vpn.ever = true
	g.l.mu.Unlock()
}

// comeUpThenFail: the tunnel comes up (the launcher sees it), then its health check starts to fail. It returns
// when the launcher called it down.
func (g *mendRig) comeUpThenFail() time.Time {
	g.t.Helper()
	g.healthy(true)
	if !mendWait(15*time.Second, g.up) {
		g.t.Fatal("a healthy tunnel was not called up in 15 s")
	}
	g.healthy(false)
	if !mendWait(25*time.Second, func() bool { return !g.up() }) {
		g.t.Fatal("a health check that fails did not bring the VPN down in 25 s")
	}
	return time.Now()
}

// mendVideo keeps video reaching a player (every 200 ms) until stop is called; stop gives back when the last did.
func mendVideo(t *testing.T) (stop func() time.Time) {
	done, ended := make(chan struct{}), make(chan time.Time, 1)
	var once sync.Once
	var last time.Time
	stop = func() time.Time {
		once.Do(func() { close(done); last = <-ended })
		return last
	}
	t.Cleanup(func() { stop(); videoAt.Store(0) })
	videoAt.Store(time.Now().UnixNano())
	go func() {
		at := time.Now()
		for {
			select {
			case <-done:
				ended <- at
				return
			case <-time.After(200 * time.Millisecond):
			}
			at = time.Now()
			videoAt.Store(at.UnixNano())
		}
	}()
	return stop
}

// The headline. gluetun's health check fails for a long time (a name server that does not answer; a machine too
// busy to run the check) while the tunnel carries a channel to a player. Nobody may stop that tunnel: not
// gluetun, which is handed HEALTH_RESTART_VPN=off, and not Coaxial, which looks at the video. Here the check
// fails for 12 s with the bound at 1 s and the gaps at 1 s: as 18 minutes at the shipped 90 s. Control: the
// video stops, and the same tunnel is restarted, no sooner than mendQuiet after the last video. (About 28 s.)
func TestVRMendNeverRestartsATunnelThatCarriesVideo(t *testing.T) {
	if testing.Short() {
		t.Skip("about 28 s")
	}
	mendClock(t, time.Second, time.Second, 2*time.Second, time.Second)
	play, _ := mendSocket(t)
	play()
	stopVideo := mendVideo(t)
	g := mendStart(t, nil)
	g.comeUpThenFail()
	time.Sleep(12 * time.Second)
	stops, starts := g.ctl.restarts()
	if got := g.handed(); len(got) != 1 || got[0] != "restart=off" {
		t.Errorf("gluetun was handed %v; want one start, with HEALTH_RESTART_VPN=off: left at its default it restarts the tunnel under what plays", got)
	}
	if n := g.own(); n != 0 {
		t.Errorf("gluetun restarted its tunnel by itself %d times in 12 s of failed checks while video went through it", n)
	}
	if len(stops) != 0 || len(starts) != 0 {
		t.Fatalf("the health check failed for 12 s while video went through the tunnel, and Coaxial stopped the VPN %d times and started it %d times", len(stops), len(starts))
	}
	if n := len(linesWith(g.log.String(), "video is still flowing: left alone")); n != 1 {
		t.Errorf("the log says %d times that the VPN was left alone while video flowed; want once per spell\n%s", n, g.log)
	}
	// Control: the video stops. A dead tunnel stops it within seconds; then, and only then, the VPN is restarted.
	last := stopVideo()
	if !mendWait(15*time.Second, func() bool { s, _ := g.ctl.restarts(); return len(s) > 0 }) {
		t.Fatalf("control: no video for 15 s and the VPN still called down, and it was not restarted\n%s", g.log)
	}
	stops, _ = g.ctl.restarts()
	if since := stops[0].Sub(last); since < mendQuiet {
		t.Errorf("control: the VPN was restarted %v after the last video; want no sooner than %v", since.Round(10*time.Millisecond), mendQuiet)
	}
}

// A dead tunnel on a build that works, no server named, nothing playing: it used to be gluetun that restarted
// it. Now Coaxial does, once the health check has called it down for mendAfter (4 s here) and not before, the
// mild way: gluetun's control page stops and starts the VPN, the program is the same one, and the VPN comes
// back up. Once up it is left alone. (About 22 s.)
func TestVRMendRestartsADeadTunnelAndItComesBack(t *testing.T) {
	if testing.Short() {
		t.Skip("about 22 s")
	}
	mendClock(t, 4*time.Second, time.Second, time.Second, 2*time.Second)
	mendSocket(t)
	g := mendStart(t, nil)
	g.ctl.mu.Lock()
	g.ctl.onStart = func() { g.healthy(true) } // (the tunnel started again connects)
	g.ctl.mu.Unlock()
	down := g.comeUpThenFail()
	if !mendWait(mendAfter+12*time.Second, func() bool { _, s := g.ctl.restarts(); return len(s) > 0 }) {
		t.Fatalf("the VPN has been down for %v with nothing playing and was not restarted\n%s", time.Since(down).Round(time.Second), g.log)
	}
	stops, starts := g.ctl.restarts()
	if len(stops) != 1 || len(starts) != 1 || starts[0].Before(stops[0]) {
		t.Fatalf("the control page was told to stop %d times and to start %d times; want one stop, then one start", len(stops), len(starts))
	}
	// (watchProgram notes the VPN down at its first look after the launcher called it down: never before)
	if after := stops[0].Sub(down); after < mendAfter-100*time.Millisecond {
		t.Errorf("the VPN was restarted %v after it was called down; want no sooner than %v", after.Round(10*time.Millisecond), mendAfter)
	}
	if !mendWait(10*time.Second, g.up) {
		t.Fatalf("the VPN was restarted and connects again, and the launcher does not call it up")
	}
	time.Sleep(3 * time.Second)
	stops, starts = g.ctl.restarts()
	if len(stops) != 1 || len(starts) != 1 {
		t.Errorf("the VPN is back up, and it was stopped %d times and started %d times in all; want once", len(stops), len(starts))
	}
	if got := g.handed(); len(got) != 1 {
		t.Errorf("the VPN program was started %d times; the restart must keep the program that runs", len(got))
	}
	if _, refused := g.ctl.requests(); refused != 0 {
		t.Errorf("the control page refused %d requests: they did not carry this start's key", refused)
	}
	if n := len(linesWith(g.log.String(), "and no video is moving: restarting it")); n != 1 {
		t.Errorf("the log says %d times that the VPN is restarted; want once\n%s", n, g.log)
	}
}

// A player is connected and its provider has gone quiet for a while, as they do (15 to 17 s between lumps),
// when the health check starts to fail. Video moved a moment ago: the tunnel may be fine, and it is left. Only
// once no video has reached a player for mendQuiet (6 s here, 30 s as shipped) is the VPN restarted. (About 24 s.)
func TestVRMendWaitsOutAProviderSilence(t *testing.T) {
	if testing.Short() {
		t.Skip("about 24 s")
	}
	mendClock(t, time.Second, time.Second, 6*time.Second, 2*time.Second)
	play, _ := mendSocket(t)
	play() // (the player stays connected throughout)
	stopVideo := mendVideo(t)
	g := mendStart(t, nil)
	g.comeUpThenFail()
	time.Sleep(2 * time.Second) // (down for longer than mendAfter, video still arriving)
	last := stopVideo()
	time.Sleep(time.Until(last.Add(3 * time.Second))) // half the silence allowed: video moved 3 s ago
	if stops, _ := g.ctl.restarts(); len(stops) != 0 {
		t.Fatalf("the VPN was restarted %v after video last reached a connected player; a provider's pause is longer than that", stops[0].Sub(last).Round(10*time.Millisecond))
	}
	if !mendWait(time.Until(last.Add(mendQuiet+12*time.Second)), func() bool { s, _ := g.ctl.restarts(); return len(s) > 0 }) {
		t.Fatalf("no video for %v with the VPN called down, and it was not restarted\n%s", time.Since(last).Round(time.Second), g.log)
	}
	stops, _ := g.ctl.restarts()
	if since := stops[0].Sub(last); since < mendQuiet {
		t.Errorf("the VPN was restarted %v after the last video; want no sooner than %v", since.Round(10*time.Millisecond), mendQuiet)
	}
}

// The proxy part does not answer (it is being started again, or hangs): what plays is not known, and that
// counts as playing (rule 1). The VPN called down is left alone for 10 s with the bound at 1 s. Control: the
// proxy part answers again, with nothing playing, and the VPN is restarted. (About 13 s.)
func TestVRMendLeavesTheVPNWhenTheProxyPartDoesNotAnswer(t *testing.T) {
	if testing.Short() {
		t.Skip("about 13 s")
	}
	mendNoSocket(t)
	mendClock(t, time.Second, time.Second, time.Second, time.Second)
	g := mendStart(t, nil)
	g.wasUp()
	time.Sleep(10 * time.Second)
	if stops, starts := g.ctl.restarts(); len(stops) != 0 || len(starts) != 0 {
		t.Fatalf("the proxy part did not answer, so what plays was not known, and the VPN was stopped %d times and started %d times", len(stops), len(starts))
	}
	if n := len(linesWith(g.log.String(), "the proxy part does not answer, so what plays is not known: left alone")); n != 1 {
		t.Errorf("the log says %d times that the VPN was left alone because the proxy part does not answer; want once\n%s", n, g.log)
	}
	mendSocket(t)
	if !mendWait(12*time.Second, func() bool { _, s := g.ctl.restarts(); return len(s) > 0 }) {
		t.Fatalf("control: the proxy part answers again with nothing playing, and the VPN called down was not restarted\n%s", g.log)
	}
}

// A tunnel that does not come back however often it is restarted (the VPN service is down): the restarts
// follow the gaps (2 s, 4 s, then 6 s here; 1, 2, then 5 minutes as shipped) and never turn into a loop. Over
// 22 s that is at most five. (About 23 s.)
func TestVRMendBacksOffBetweenRestarts(t *testing.T) {
	if testing.Short() {
		t.Skip("about 23 s")
	}
	gaps := []time.Duration{2 * time.Second, 4 * time.Second, 6 * time.Second}
	mendClock(t, time.Second, time.Second, time.Second, gaps...)
	mendSocket(t)
	g := mendStart(t, nil)
	g.wasUp()
	time.Sleep(22 * time.Second)
	stops, starts := g.ctl.restarts()
	if len(stops) < 3 || len(stops) > 5 || len(starts) != len(stops) {
		t.Fatalf("a tunnel that never came back was stopped %d times and started %d times in 22 s; want 3 to 5 restarts (after 1 s, then 2 s, 4 s, 6 s and 6 s apart)", len(stops), len(starts))
	}
	for i := 1; i < len(stops); i++ {
		want := gaps[min(i, len(gaps))-1]
		if got := stops[i].Sub(stops[i-1]); got < want {
			t.Errorf("restart %d came %v after the one before; want no sooner than %v", i+1, got.Round(10*time.Millisecond), want)
		}
	}
	if got := g.handed(); len(got) != 1 {
		t.Errorf("the VPN program was started %d times; the restarts must keep the program that runs", len(got))
	}
	// After the VPN has stayed up for mendReset, the next trouble starts at the first gap again; before, not.
	m := &mending{n: 3, last: time.Now()}
	m.sawUp()
	if m.n != 3 || m.gap() != gaps[2] {
		t.Errorf("a VPN just back up forgot its restarts (%d, next gap %v)", m.n, m.gap())
	}
	m.upAt = time.Now().Add(-mendReset)
	m.sawUp()
	if m.n != 0 || m.gap() != 0 {
		t.Errorf("after the VPN stayed up for %v the restarts are still counted (%d, next gap %v)", mendReset, m.n, m.gap())
	}
}

// A tunnel that has not been up since the VPN program was started. Made (WireGuard's interface is there at
// once) but failing its checks, a server that does not answer: gluetun tried again after 6 s, and Coaxial does
// after mendFirst (1 s here, 30 s as shipped). Not made yet (OpenVPN still connecting): that is not cut short,
// and waits the whole mendAfter (5 s here, 90 s as shipped). No proxy part runs, as in the real system before a
// VPN was up: nobody is asked what plays. (About 12 s.)
func TestVRMendABadFirstServerIsTriedAgainSooner(t *testing.T) {
	if testing.Short() {
		t.Skip("about 12 s")
	}
	mendClock(t, 5*time.Second, time.Second, time.Second, 30*time.Second)
	mendNoSocket(t)
	var made sync.Mutex
	isMade := false
	tunnelMade = func() bool { made.Lock(); defer made.Unlock(); return isMade }
	g := mendStart(t, nil) // (never up: the health check fails from the start)
	began := time.Now()
	if !mendWait(20*time.Second, func() bool { s, _ := g.ctl.restarts(); return len(s) > 0 }) {
		t.Fatalf("a VPN that never came up was not restarted in 20 s\n%s", g.log)
	}
	stops, _ := g.ctl.restarts()
	if after := stops[0].Sub(began); after < mendAfter {
		t.Errorf("a VPN still connecting (no interface yet) was restarted after %v; want no sooner than %v", after.Round(10*time.Millisecond), mendAfter)
	}
	// The same with the interface there: after mendFirst. (The 30 s gap is over for this second look.)
	g.l.mu.Lock()
	c := g.l.vpn
	g.l.mu.Unlock()
	m := &mending{}
	made.Lock()
	isMade = true
	made.Unlock()
	g.l.mend(m, mendFirst-10*time.Millisecond)
	if n, _ := g.ctl.restarts(); len(n) != 1 || m.n != 0 {
		t.Fatalf("a tunnel made but never up was restarted before %v", mendFirst)
	}
	g.l.mend(m, mendFirst)
	if n, _ := g.ctl.restarts(); len(n) != 2 || m.n != 1 {
		t.Errorf("a tunnel made but never up for %v was not restarted (stops %d)", mendFirst, len(n))
	}
	g.l.mu.Lock()
	c.ever = true
	g.l.mu.Unlock()
	m = &mending{}
	g.l.mend(m, mendAfter-10*time.Millisecond)
	if n, _ := g.ctl.restarts(); len(n) != 2 || m.n != 0 {
		t.Errorf("a VPN that had been up was restarted before %v", mendAfter)
	}
}

// A tunnel that has not been up since its VPN program was started (the container's start, a save of the VPN
// settings, a server dropped, a build undone: every start of gluetun), on a server that does not answer. The
// launcher starts the proxy part only once the VPN is up, so nothing listens on the proxy part's socket and
// nothing can play. gluetun, handed HEALTH_RESTART_VPN=off, no longer tries again by itself: Coaxial must, without
// asking a proxy part that is not there. (Read as "what plays is not known", the VPN was left down for good.)
// Its time down is counted from the start of this VPN program, not from before there was one. (About 3 s; 12 s
// where it fails.)
func TestVRMendATunnelThatNeverCameUpIsRestarted(t *testing.T) {
	mendNoSocket(t)
	mendClock(t, 2*time.Second, time.Second, time.Second, 30*time.Second)
	g := mendStart(t, nil) // (never healthy)
	g.l.mu.Lock()
	g.l.proxyKey = "would-run" // the launcher has a proxy part to run, and starts it once the VPN is up
	g.l.mu.Unlock()
	var proxyRan atomic.Bool
	seen := func() {
		g.l.mu.Lock()
		defer g.l.mu.Unlock()
		if g.l.proxy != nil {
			proxyRan.Store(true)
		}
	}
	restarted := mendWait(10*time.Second, func() bool { seen(); _, s := g.ctl.restarts(); return len(s) > 0 })
	if proxyRan.Load() || g.up() {
		t.Fatalf("the proxy part ran (%v) or the VPN came up (%v) on a tunnel that is never healthy: this test shows nothing", proxyRan.Load(), g.up())
	}
	if !restarted {
		asked, _ := g.ctl.requests()
		t.Fatalf("a tunnel that never came up was left as it is for 10 s (5 minutes at the shipped bounds): nobody restarts it, not gluetun (handed %v) and not Coaxial (control page asked %d times)\n%s", g.handed(), asked, g.log)
	}
	if got := g.handed(); len(got) != 1 || got[0] != "restart=off" {
		t.Errorf("the VPN program was started %v; want one start, handed HEALTH_RESTART_VPN=off, restarted through the control page", got)
	}
	// Counted from the program's start: one started a moment ago is not restarted for a VPN that was down
	// long before it, and is once it has itself run for mendFirst. (The 30 s gap keeps the rig's own looks out.)
	g.l.mu.Lock()
	key := g.l.ctlKey
	g.l.mu.Unlock()
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)}
	l.vpn, l.vpnEnv, l.ctlKey = &child{done: make(chan struct{}), at: time.Now()}, []string{"HEALTH_RESTART_VPN=off"}, key
	before, _ := g.ctl.restarts()
	m := &mending{}
	l.mend(m, time.Hour)
	if stops, _ := g.ctl.restarts(); len(stops) != len(before) || m.n != 0 {
		t.Errorf("a VPN program started a moment ago was restarted because the VPN before it had been down for an hour")
	}
	l.vpn.at = time.Now().Add(-mendFirst)
	l.mend(m, time.Hour)
	if stops, _ := g.ctl.restarts(); len(stops) != len(before)+1 || m.n != 1 {
		t.Errorf("a VPN program that ran for %v without coming up was not restarted (stops %d, were %d)", mendFirst, len(stops), len(before))
	}
}

// The last way out in mend: gluetun's control page did not take the "stopped" (so the tunnel was not stopped),
// and the launcher stops and starts the VPN program instead. A viewer tuned in while the control page was being
// asked (the stop alone may take 10 s), and video reaches it through the tunnel from then on: the look right
// before the program is stopped must see that video, and leave the VPN. (It looked only at "still down", and cut
// the viewer.) (About 8 s.)
func TestVRMendFallbackLooksAtVideoAgain(t *testing.T) {
	mendClock(t, 3*time.Second, 3*time.Second, time.Second, 30*time.Second) // (3 s: the page is set to refuse first)
	play, _ := mendSocket(t)
	g := mendStart(t, nil)
	var once sync.Once
	g.ctl.mu.Lock()
	g.ctl.broken = func() {
		once.Do(func() { // a viewer tunes in while the control page is asked; video reaches it from now on
			play()
			mendVideo(t)
		})
		time.Sleep(300 * time.Millisecond)
	}
	g.ctl.mu.Unlock()
	g.wasUp() // (had been up for hours)
	if !mendWait(15*time.Second, func() bool { asked, _ := g.ctl.requests(); return asked > 0 }) {
		t.Fatalf("the control page was never asked: this test shows nothing\n%s", g.log)
	}
	time.Sleep(4 * time.Second)
	if n := len(linesWith(g.log.String(), "gluetun's control page could not restart the VPN")); n != 1 {
		t.Errorf("the log says %d times that the control page could not restart the VPN; want once\n%s", n, g.log)
	}
	if n := len(g.handed()); n != 1 {
		t.Fatalf("video reached a player from the moment the control page was asked, the page refused the stop (the tunnel was never stopped), and the launcher stopped the VPN program all the same (started %d times)\n%s", n, g.log)
	}
}

// The user set HEALTH_RESTART_VPN to on under vpn.extra: gluetun is handed that, restarts its tunnel by itself
// as it always did, and Coaxial does none of its own: two restarting the same tunnel would fight. (About 9 s.)
func TestVRMendLeftToGluetunWhenTheUserSaysSo(t *testing.T) {
	if testing.Short() {
		t.Skip("about 9 s")
	}
	mendClock(t, time.Second, time.Second, time.Second, time.Second)
	mendSocket(t)
	g := mendStart(t, map[string]string{"HEALTH_RESTART_VPN": "on"})
	g.wasUp()
	time.Sleep(8 * time.Second)
	if got := g.handed(); len(got) != 1 || got[0] != "restart=on" {
		t.Errorf("gluetun was handed %v; want one start with the user's HEALTH_RESTART_VPN=on", got)
	}
	if g.own() == 0 {
		t.Errorf("the stand-in for gluetun, told to restart its tunnel itself, did not")
	}
	if asked, _ := g.ctl.requests(); asked != 0 {
		t.Errorf("the restart was left to gluetun, and Coaxial asked its control page %d times", asked)
	}
	if n := len(linesWith(g.log.String(), "restarting it is left to gluetun")); n != 1 {
		t.Errorf("the log says %d times that the restart is left to gluetun; want once\n%s", n, g.log)
	}
}

// gluetun's control page was set otherwise in the container's environment, so Coaxial has no key for it
// (ctlKey empty). gluetun is still told not to restart its tunnel under what plays, and the launcher stops and
// starts the VPN program itself, behind the same look: not while video goes through, and once it has stopped
// for mendQuiet. The control page is never asked. (About 16 s.)
func TestVRMendWithoutTheControlPageStartsTheProgramAgain(t *testing.T) {
	if testing.Short() {
		t.Skip("about 16 s")
	}
	t.Setenv("HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE", `{"auth":"none"}`)
	mendClock(t, time.Second, time.Second, 2*time.Second, 3*time.Second)
	play, _ := mendSocket(t)
	play()
	stopVideo := mendVideo(t)
	g := mendStart(t, nil)
	g.wasUp()
	g.l.mu.Lock()
	key := g.l.ctlKey
	g.l.mu.Unlock()
	if key != "" {
		t.Fatalf("a key was made up for a control page set otherwise")
	}
	time.Sleep(6 * time.Second)
	if got := g.handed(); len(got) != 1 || got[0] != "restart=off" {
		t.Fatalf("with video going through a VPN called down for 6 s, the VPN program was started %v; want one start, handed HEALTH_RESTART_VPN=off", got)
	}
	last := stopVideo()
	time.Sleep(time.Until(last.Add(mendQuiet - 500*time.Millisecond)))
	if got := g.handed(); len(got) != 1 {
		t.Fatalf("the VPN program was started again before %v had passed without video", mendQuiet)
	}
	if !mendWait(15*time.Second, func() bool { return len(g.handed()) == 2 }) {
		t.Fatalf("no video and the VPN called down, and the VPN program was not started again (started %d times)\n%s", len(g.handed()), g.log)
	}
	time.Sleep(2 * time.Second) // (inside the first gap: not a third time)
	if got := g.handed(); len(got) != 2 || got[1] != "restart=off" {
		t.Errorf("the VPN program was started %v; want twice, both handed HEALTH_RESTART_VPN=off", got)
	}
	if asked, _ := g.ctl.requests(); asked != 0 {
		t.Errorf("a control page that is not Coaxial's to use was asked %d times", asked)
	}
	if n := len(linesWith(g.log.String(), "starting the VPN program again (gluetun's control page is not Coaxial's to use)")); n != 1 {
		t.Errorf("the log says %d times that the VPN program is started again; want once\n%s", n, g.log)
	}
}

// The other two things watchProgram does with a VPN that stays down still happen, after the restart: a build
// the VPN never connected with here is undone after updateWait (6 s here, 2 minutes as shipped), with the
// restart tried first at mendFirst. No proxy part runs, as in the real system on a build the VPN never came up
// with. (About 10 s.)
func TestVRMendThenABuildThatNeverConnectedIsStillUndone(t *testing.T) {
	if testing.Short() {
		t.Skip("about 10 s")
	}
	mendClock(t, 2*time.Second, 2*time.Second, time.Second, 30*time.Second)
	mendNoSocket(t)
	l, _, vpn, good, bad := rcUndoer(t)
	mendNoProxy(l)
	updateWait = 6 * time.Second
	ctl := mendControlPage(t, func() string { return "made-up-key" })
	l.mu.Lock()
	l.vpnEnv, l.ctlKey = []string{"HEALTH_RESTART_VPN=off"}, "made-up-key"
	l.mu.Unlock()
	began := time.Now()
	go l.watchProgram()
	bin := binDir(l.dir)
	if !mendWait(20*time.Second, func() bool { return rcStopped(vpn) }) {
		t.Fatalf("the VPN never connected on a newer build and it was not undone in 20 s")
	}
	undone := time.Since(began)
	stops, starts := ctl.restarts()
	if len(stops) != 1 || len(starts) != 1 {
		t.Errorf("before the build was undone the VPN was restarted %d times (started %d); want once, at %v", len(stops), len(starts), mendFirst)
	} else if at := stops[0].Sub(began); at < mendFirst {
		t.Errorf("the VPN was restarted %v after it was first seen down; want no sooner than %v", at.Round(10*time.Millisecond), mendFirst)
	}
	if undone < updateWait {
		t.Errorf("the build was undone after %v; want no sooner than %v", undone.Round(10*time.Millisecond), updateWait)
	}
	running := func() string { l.mu.Lock(); defer l.mu.Unlock(); return l.prog.Digest }
	if !mendWait(10*time.Second, func() bool { return running() == good }) || skipped(bin) != bad { // (the start follows the stop)
		t.Errorf("after the undo the VPN runs %s and %q is left alone; want %s running and %s left alone", short(running()), short(skipped(bin)), short(good), short(bad))
	}
}

// ... and a server Coaxial chose that no longer connects is dropped after dropAfter (6 s here, 2 minutes as
// shipped), with the restart on that same server tried first at mendAfter. (About 10 s.)
func TestVRMendThenAChosenServerIsStillDropped(t *testing.T) {
	if testing.Short() {
		t.Skip("about 10 s")
	}
	mendClock(t, 2*time.Second, 2*time.Second, time.Second, 30*time.Second)
	old := dropAfter
	dropAfter = 6 * time.Second
	defer func() { dropAfter = old }()
	mendSocket(t)
	useProgram(t, cvlScript(t, "exec sleep 30"))
	l := vrPicker(t, true)
	mendNoProxy(l)
	vpn := vrRunningVPN(t, l, "")
	os.MkdirAll(filepath.Dir(pickFile(l.dir)), 0o755)
	writeWhole(pickFile(l.dir), l.pick)
	ctl := mendControlPage(t, func() string { return "made-up-key" })
	l.mu.Lock()
	l.vpnKey += "picked " + l.pick.Env + "\n" // (as apply started it: on the server chosen)
	l.vpnUp = false                           // the health check calls it down
	l.vpnEnv, l.ctlKey = []string{"HEALTH_RESTART_VPN=off"}, "made-up-key"
	l.mu.Unlock()
	t.Cleanup(func() { // (the watch loop left running finds no VPN and idles)
		l.mu.Lock()
		cur := l.vpn
		l.vpn, l.vpnUp = nil, false
		if cur != nil {
			cur.stopped = true
		}
		l.mu.Unlock()
		if cur != nil {
			cur.cmd.Process.Kill()
		}
	})
	began := time.Now()
	go l.watchProgram()
	chosen := func() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.pick.Env != "" }
	if !mendWait(20*time.Second, func() bool { return !chosen() }) {
		t.Fatalf("the VPN was down on the chosen server for 20 s and the choice was kept")
	}
	dropped := time.Since(began)
	stops, starts := ctl.restarts()
	if len(stops) != 1 || len(starts) != 1 {
		t.Errorf("before the choice was dropped the VPN was restarted %d times (started %d); want once, at %v", len(stops), len(starts), mendAfter)
	} else if at := stops[0].Sub(began); at < mendAfter {
		t.Errorf("the VPN was restarted %v after it was first seen down; want no sooner than %v", at.Round(10*time.Millisecond), mendAfter)
	}
	if dropped < dropAfter {
		t.Errorf("the choice was dropped after %v; want no sooner than %v", dropped.Round(10*time.Millisecond), dropAfter)
	}
	if !mendWait(10*time.Second, func() bool { return rcStopped(vpn) }) {
		t.Errorf("the choice was dropped and the VPN on the server chosen was not stopped")
	}
	if _, err := os.Stat(pickFile(l.dir)); err == nil {
		t.Errorf("the choice was dropped but pick.json is still there")
	}
}

// A VPN test, a server move by the picker, and a change being applied (settings saved, an update installed)
// each stop and start the VPN themselves: a restart must not cut across them. Each one blocks it, and so does a
// VPN that came up meanwhile. With none of them, the same look restarts the VPN, with this start's key.
func TestVRMendStandsBackForOtherWork(t *testing.T) {
	mendClock(t, time.Second, time.Second, time.Second, time.Second)
	mendSocket(t)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)}
	l.vpn, l.vpnEnv, l.ctlKey = &child{done: make(chan struct{}), ever: true}, []string{"HEALTH_RESTART_VPN=off"}, "made-up-key"
	ctl := mendControlPage(t, func() string { return "made-up-key" })
	try := func() int {
		l.mend(&mending{}, mendAfter)
		stops, _ := ctl.restarts()
		return len(stops)
	}
	l.vtBusy = true
	if try() != 0 {
		t.Errorf("the VPN was restarted while a VPN test ran")
	}
	l.vtBusy, l.pickBusy = false, true
	if try() != 0 {
		t.Errorf("the VPN was restarted while the picker tried servers")
	}
	l.pickBusy = false
	l.work.Lock()
	if try() != 0 {
		t.Errorf("the VPN was restarted while another change was being applied")
	}
	l.work.Unlock()
	l.vpnUp = true
	if try() != 0 {
		t.Errorf("a VPN that is up was restarted")
	}
	l.vpnUp = false
	if n := try(); n != 1 {
		t.Fatalf("control: down, nothing playing and nothing else in progress, and the VPN was restarted %d times; want once", n)
	}
	if asked, refused := ctl.requests(); asked != 2 || refused != 0 {
		t.Errorf("the control page was asked %d times and refused %d; want a stop and a start, both with this start's key", asked, refused)
	}
}
