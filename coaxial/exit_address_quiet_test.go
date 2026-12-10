package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Rule 1: while something plays, nothing but the streams goes through the VPN tunnel. The status page's exit
// address was looked up through the tunnel whenever the last answer was 5 minutes old, playing or not: a tool
// that asked /api/status every 5 minutes through an evening of viewing made ten such look-ups, five of them
// inside long silences of the live stream and two right before a spinner. These tests stand the pieces up as
// they run: the launcher's own /api/status, the proxy part's inside socket with its real answers, gluetun's
// control page (the stand-in of the mend tests, which answers GET /v1/publicip/ip as gluetun does), and a
// stand-in for the look-up's host reached the way the proxy part reaches it: through "the tunnel". What is
// counted is what arrives at that host.

// eaRecord: gluetun's record of its public address, as its control page writes it.
func eaRecord(ip, city, country, org string) string {
	out, _ := json.Marshal(map[string]string{"public_ip": ip, "region": "Some Region", "country": country, "city": city, "hostname": "exit.example.com",
		"location": "0.0000,0.0000", "organization": org, "postal_code": "00000", "timezone": "Etc/UTC"})
	return string(out)
}

// eaRig: one Coaxial with nothing playing, started a quiet spell ago, its VPN up, the exit address not known
// and the ping measured long ago.
type eaRig struct {
	t       *testing.T
	l       *launcher
	ctl     *mendControl
	lookups *atomic.Int32 // requests that reached the look-up's host through the tunnel
	pings   *atomic.Int32 // pings sent into the tunnel
}

func eaStart(t *testing.T, quiet time.Duration, key string) *eaRig {
	t.Helper()
	cvsWorld(t)
	g := &eaRig{t: t, lookups: &atomic.Int32{}, pings: &atomic.Int32{}}
	// the look-up's host, behind the tunnel (certificate checked, as the real one's is)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.lookups.Add(1)
		io.WriteString(w, `{"ip":"198.51.100.9","city":"Lookupville","region":"Some Region","country":"ZZ","org":"AS64511 Looked Up Net"}`)
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	wasTransport, wasPing, wasSpell, wasFrom, wasSocks := checkedTransport, pingVPN, quietSpell, quietFrom, socksMoved.Swap(0)
	checkedTransport = &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "example.com"},
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr != "ipinfo.io:443" {
				t.Errorf("something else than the look-up was asked for through the tunnel: %s", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}}
	pingVPN = func() (float64, bool) { g.pings.Add(1); return 7, true }
	quietSpell, quietFrom = quiet, 0
	mu.Lock()
	wasHanded, wasLast, wasAt := whereHanded, lastPlayed, playedAt.Swap(0)
	whereHanded, lastPlayed = false, 0
	delete(keptValues, "where")
	keptValues["ping"] = &keptValue{at: mono() - 3600, value: 20.0}
	mu.Unlock()
	t.Cleanup(func() {
		time.Sleep(100 * time.Millisecond) // (a look-up started in the background has ended)
		checkedTransport, pingVPN, quietSpell, quietFrom = wasTransport, wasPing, wasSpell, wasFrom
		socksMoved.Store(wasSocks)
		mu.Lock()
		whereHanded, lastPlayed = wasHanded, wasLast
		playedAt.Store(wasAt)
		mu.Unlock()
	})
	mendSocket(t) // the proxy part's inside socket, answered by the proxy part's own code
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)}
	l.vpn, l.proxy = &child{done: make(chan struct{}), ever: true}, &child{done: make(chan struct{})}
	l.vpnUp, l.vpnUpAt, l.vpnUps, l.vpnLink, l.ctlKey = true, time.Now(), 1, 7, key
	g.l = l
	g.ctl = mendControlPage(t, func() string { return "made-up-key" })
	return g
}

// record: what gluetun's control page answers from now on ("": it has no such route).
func (g *eaRig) record(r string) { g.ctl.mu.Lock(); g.ctl.where = r; g.ctl.mu.Unlock() }

// asked: how often gluetun's record was read.
func (g *eaRig) asked() int { g.ctl.mu.Lock(); defer g.ctl.mu.Unlock(); return g.ctl.wheres }

// play: a viewer tunes to a channel; the function given back is the viewer leaving it.
func (g *eaRig) play(id string) (leave func()) {
	ch := &channel{key: "/ts eatest " + id, readers: map[*reader]bool{{kind: "MPEG-TS", who: "192.0.2.7", id: id}: true}}
	mu.Lock()
	channels[ch.key] = ch
	mu.Unlock()
	return func() { mu.Lock(); delete(channels, ch.key); mu.Unlock() }
}

// stale: the address and the ping were learned long ago (both long due again).
func (g *eaRig) stale() {
	mu.Lock()
	for _, name := range []string{"where", "ping"} {
		if k := keptValues[name]; k != nil {
			k.at = mono() - 86400
		}
	}
	mu.Unlock()
}

// status: one ask of /api/status, as the web page and any tool make it: the "vpn" part of the answer.
func (g *eaRig) status() map[string]any {
	g.t.Helper()
	rec := httptest.NewRecorder()
	g.l.apiStatus(rec, httptest.NewRequest("GET", "/api/status", nil))
	var out struct {
		VPN map[string]any `json:"vpn"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || out.VPN == nil {
		g.t.Fatalf("/api/status answered %d %s (%v)", rec.Code, rec.Body, err)
	}
	return out.VPN
}

// polls: /api/status asked every so often for a while; the last answer.
func (g *eaRig) polls(d, every time.Duration) (last map[string]any) {
	g.t.Helper()
	for end := time.Now().Add(d); ; time.Sleep(every) {
		last = g.status()
		if !time.Now().Before(end) {
			return last
		}
	}
}

// cameUp: the launcher sees the VPN go down and come up on a new link (a restart, a move to another server),
// and does what its watch loop does then.
func (g *eaRig) cameUp() {
	g.l.sawVPN(g.l.vpn, false, 0)
	g.l.mu.Lock()
	link := g.l.vpnLink + 1
	g.l.mu.Unlock()
	if again := g.l.sawVPN(g.l.vpn, true, link); again {
		askProxy("/vpn-changed", 3*time.Second)
	}
	g.l.tellWhere()
}

// A channel plays and /api/status is asked every 2 s, with the address the page holds long stale. Nothing
// reaches the look-up's host, and the page still says where the VPN comes out: it is gluetun's own record, read
// inside the container.
func TestStatusAsksNothingThroughTheTunnelWhilePlaying(t *testing.T) {
	g := eaStart(t, 2*time.Second, "made-up-key")
	g.record(eaRecord("203.0.113.77", "Exit City", "Netherlands", "AS64500 Example VPN"))
	leave := g.play("1")
	g.l.tellWhere() // (the watch loop, right after the proxy part was started)
	g.stale()
	vpn := g.polls(8*time.Second, 2*time.Second)
	if n := g.lookups.Load(); n != 0 {
		t.Errorf("a channel plays and /api/status was asked every 2 s: %d request(s) went through the tunnel to the look-up's host", n)
	}
	if n := g.pings.Load(); n != 0 {
		t.Errorf("a channel plays and %d ping(s) went into the tunnel", n)
	}
	if vpn["ip"] != "203.0.113.77" || vpn["city"] != "Exit City" || vpn["country"] != "NL" || vpn["network"] != "AS64500 Example VPN" || vpn["address_from"] != "vpn" {
		t.Errorf("the page does not show the VPN program's own record of the address: %v", vpn)
	}
	if g.asked() != 1 {
		t.Errorf("gluetun's record was read %d times, want once for this start of the VPN", g.asked())
	}
	// With gluetun's record in hand Coaxial never looks the address up itself, however quiet it is.
	leave()
	g.stale()
	g.polls(4*time.Second, time.Second)
	if n := g.lookups.Load(); n != 0 {
		t.Errorf("gluetun's record is in hand, nothing plays, and Coaxial still looked the address up itself %d time(s)", n)
	}
	// Control: the look-up's host is reachable, so a Coaxial without that record would have been counted.
	mu.Lock()
	whereHanded = false
	mu.Unlock()
	g.stale()
	g.polls(time.Second, 200*time.Millisecond)
	if !mendWait(3*time.Second, func() bool { return g.lookups.Load() > 0 }) {
		t.Errorf("control: with no record and nothing playing for a quiet spell, no look-up reached the stand-in (the test would count nothing)")
	}
}

// Where gluetun's record cannot be read, Coaxial looks the address up itself, through the tunnel: only once
// nothing has played for a quiet spell. Not while a channel plays, not between two channels of a viewer
// changing channel, not in the first quiet spell after a start; the page shows the last answer meanwhile.
func TestOwnLookUpWaitsForAQuietSpell(t *testing.T) {
	for _, tc := range []struct {
		name, key, record string
		native            bool
	}{
		{"the user set the control page up: no key", "", eaRecord("203.0.113.77", "Exit City", "Netherlands", "AS64500 Example VPN"), false},
		{"gluetun's control page has no such route", "made-up-key", "", false},
		{"a native build: no gluetun", "made-up-key", eaRecord("203.0.113.77", "Exit City", "Netherlands", "AS64500 Example VPN"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := eaStart(t, 2*time.Second, tc.key)
			g.record(tc.record)
			wasNative := nativeVPN
			nativeVPN = tc.native
			defer func() { nativeVPN = wasNative }()
			quietFrom = mono() // Coaxial has just started, and a viewer is back on its channel already
			leave := g.play("1")
			g.l.tellWhere()
			vpn := g.polls(time.Second, 200*time.Millisecond)
			if n := g.lookups.Load(); n != 0 {
				t.Fatalf("a channel plays right after a start and the address was looked up through the tunnel %d time(s)", n)
			}
			if vpn["ip"] != "" || vpn["up"] != true {
				t.Errorf("nothing is known yet and the page says %v", vpn)
			}
			if g.asked() != 0 {
				t.Errorf("gluetun's control page gave its record %d time(s) to a Coaxial that may not or cannot ask for it", g.asked())
			}
			leave() // the viewer leaves: the first quiet spell after the start has only begun
			g.polls(time.Second, 200*time.Millisecond)
			if n := g.lookups.Load(); n != 0 {
				t.Fatalf("within the first quiet spell after a start the address was looked up %d time(s)", n)
			}
			quietFrom = 0
			g.polls(2500*time.Millisecond, 200*time.Millisecond) // nothing has played for a quiet spell (2 s here)
			if !mendWait(3*time.Second, func() bool { return g.lookups.Load() == 1 }) {
				t.Fatalf("nothing has played for a quiet spell and the page is open: %d look-ups, want 1", g.lookups.Load())
			}
			if vpn = g.polls(300*time.Millisecond, 100*time.Millisecond); vpn["ip"] != "198.51.100.9" || vpn["address_from"] != "lookup" || vpn["city"] != "Lookupville" {
				t.Errorf("the look-up answered and the page says %v", vpn)
			}

			leave = g.play("1") // a viewer tunes in; the answer grows old
			time.Sleep(300 * time.Millisecond)
			g.stale()
			before := g.lookups.Load()
			vpn = g.polls(time.Second, 200*time.Millisecond)
			if n := g.lookups.Load() - before; n != 0 {
				t.Errorf("a channel plays, the last answer is a day old, and the address was looked up %d time(s)", n)
			}
			if age, _ := vpn["address_age_s"].(float64); vpn["ip"] != "198.51.100.9" || age < 3600 {
				t.Errorf("while a channel plays the page should show the last answer and its age: %v", vpn)
			}
			leave() // the viewer changes channel: for a moment nothing plays
			g.polls(600*time.Millisecond, 100*time.Millisecond)
			leave = g.play("2")
			g.polls(time.Second, 200*time.Millisecond)
			if n := g.lookups.Load() - before; n != 0 {
				t.Errorf("between two channels of a viewer changing channel the address was looked up %d time(s)", n)
			}
			leave()
			g.polls(2500*time.Millisecond, 200*time.Millisecond)
			if !mendWait(3*time.Second, func() bool { return g.lookups.Load() > before }) {
				t.Errorf("control: nothing has played for a quiet spell and the stale address was not looked up again")
			}
		})
	}
}

// With no record of gluetun's, nothing is looked up when the VPN comes up: not in the quiet spell after a start,
// not with nothing playing, not when it comes up again and again. A viewer back after a reconnect met that
// one look-up, and four comings up in 3 s made four. The page says the address is not known yet until the
// quiet spell lets whereAmI look it up.
func TestOwnLookUpNotMadeWhenTheVPNComesUp(t *testing.T) {
	g := eaStart(t, time.Minute, "") // (no key: no record. A quiet spell far longer than the test)
	quietFrom = mono()               // Coaxial has just started: the quiet spell after the start runs
	g.cameUp()
	vpn := g.polls(time.Second, 200*time.Millisecond)
	if n := g.lookups.Load(); n != 0 {
		t.Errorf("the VPN came up inside the quiet spell after a start: %d look-up(s) through the tunnel, want 0", n)
	}
	if vpn["ip"] != "" || vpn["up"] != true {
		t.Errorf("nothing is known yet and the page says %v", vpn)
	}
	quietFrom = 0
	for i := 0; i < 4; i++ { // four comings up in 3 s, nothing playing
		g.cameUp()
		time.Sleep(750 * time.Millisecond)
	}
	if n := g.lookups.Load(); n != 0 {
		t.Errorf("the VPN came up four times in 3 s: %d look-up(s) through the tunnel, want 0", n)
	}
	leave := g.play("1")
	g.cameUp() // the VPN reconnects under a viewer whose channel is still open
	g.polls(time.Second, 200*time.Millisecond)
	if n := g.lookups.Load(); n != 0 {
		t.Errorf("the VPN came up while a channel played: %d look-up(s), want 0", n)
	}
	leave()
	// Control: once nothing has played for a quiet spell, the page's own look-up is made.
	quietSpell = time.Second
	time.Sleep(1200 * time.Millisecond)
	g.polls(time.Second, 200*time.Millisecond)
	if !mendWait(3*time.Second, func() bool { return g.lookups.Load() == 1 }) {
		t.Errorf("control: nothing has played for a quiet spell: %d look-ups, want 1", g.lookups.Load())
	}
}

// A Docker build whose gluetun has no record yet (its own look-up has not answered for whereWait) and a viewer
// between two channels when the VPN comes up: nothing is looked up through the tunnel.
func TestOwnLookUpNotMadeWhenGluetunHasNoRecordBetweenChannels(t *testing.T) {
	g := eaStart(t, time.Minute, "made-up-key")
	g.record(`{"public_ip":""}`) // (gluetun empties its record when its tunnel goes down)
	wasWait := whereWait
	whereWait = 300 * time.Millisecond
	defer func() { whereWait = wasWait }()
	leave := g.play("1")
	g.polls(500*time.Millisecond, 100*time.Millisecond)
	leave() // the viewer changes channel: for a moment nothing plays, and the VPN comes up just then
	g.cameUp()
	time.Sleep(400 * time.Millisecond)
	g.l.tellWhere() // (the watch loop's next look: gluetun's record is still empty, whereWait is over)
	leave = g.play("2")
	defer leave()
	g.polls(time.Second, 200*time.Millisecond)
	if n := g.lookups.Load(); n != 0 {
		t.Errorf("gluetun had no record for whereWait and a viewer was between two channels: %d look-up(s) through the tunnel, want 0", n)
	}
	if g.asked() == 0 {
		t.Errorf("control: gluetun's record was never read")
	}
}

// A stream that starts and ends between two looks (nobody asked what plays while it ran) still leaves a full
// quiet spell behind it: no look-up, no ping. lastPlayed was stamped only when playingNow looked.
func TestShortStreamBetweenTwoLooksLeavesAQuietSpell(t *testing.T) {
	g := eaStart(t, 4*time.Second, "") // (no key: Coaxial would look the address up itself)
	ch := &channel{key: "/ts eatest short", readers: map[*reader]bool{}, done: true}
	mu.Lock()
	channels[ch.key] = ch
	rd := ch.join(true)
	mu.Unlock()
	time.Sleep(3 * time.Second) // it plays 3 s; nobody looks
	mu.Lock()
	ch.leave(rd)
	delete(channels, ch.key)
	mu.Unlock()
	g.polls(2*time.Second, 200*time.Millisecond)
	if n, p := g.lookups.Load(), g.pings.Load(); n != 0 || p != 0 {
		t.Errorf("a stream ended a moment ago, inside the quiet spell after it: %d look-up(s) and %d ping(s) through the tunnel, want 0", n, p)
	}
	mu.Lock()
	busy := mono()-math.Max(lastPlayedAt(), quietFrom) < quietSpell.Seconds()
	mu.Unlock()
	if !busy {
		t.Errorf("the account read's gate counts the quiet spell as over a moment after a stream ended")
	}
	time.Sleep(2500 * time.Millisecond) // control: the spell is over
	g.polls(time.Second, 200*time.Millisecond)
	if !mendWait(3*time.Second, func() bool { return g.lookups.Load() > 0 && g.pings.Load() > 0 }) {
		t.Errorf("control: nothing has played for a quiet spell: %d look-ups, %d pings", g.lookups.Load(), g.pings.Load())
	}
}

// gluetun's control page that hangs holds the watch loop no more than about 2 s per read of the exit
// address, and the loop's reads never overlap.
func TestWhereReadDoesNotHoldTheWatchLoop(t *testing.T) {
	g := eaStart(t, time.Minute, "made-up-key")
	g.ctl.mu.Lock()
	g.ctl.broken = func() { time.Sleep(12 * time.Second) }
	g.ctl.mu.Unlock()
	start := time.Now()
	g.l.tellWhere()
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("a hung control page held tellWhere %.1f s, want about 2", took.Seconds())
	}
	g.ctl.mu.Lock()
	g.ctl.asked = 0
	g.ctl.mu.Unlock()
	start = time.Now()
	for i := 0; i < 3; i++ {
		g.l.tellWhereAside()
	}
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Errorf("the watch loop waited %v for the reads", took)
	}
	time.Sleep(300 * time.Millisecond)
	g.ctl.mu.Lock()
	n := g.ctl.asked
	g.ctl.mu.Unlock()
	if n != 1 {
		t.Errorf("three asks in a row while the first hangs: the page was asked %d times, want 1", n)
	}
	time.Sleep(2500 * time.Millisecond) // (the hung read has ended)
}

// A VPN that is restarted, or moved to another server, has another address. The page gets it from gluetun's
// record of the new tunnel, with a channel playing all the while and nothing sent through the tunnel.
func TestVPNRestartRefreshesTheAddressFromTheVPNProgram(t *testing.T) {
	g := eaStart(t, 2*time.Second, "made-up-key")
	g.record(eaRecord("203.0.113.77", "Exit City", "Netherlands", "AS64500 Example VPN"))
	defer g.play("1")()
	g.l.tellWhere()
	if vpn := g.status(); vpn["ip"] != "203.0.113.77" {
		t.Fatalf("control: the page says %v, want the first tunnel's address", vpn)
	}
	// The VPN is moved to another server. gluetun empties its record when the tunnel goes down and has the
	// new one a moment after it is up.
	g.record(`{"public_ip":""}`)
	g.cameUp()
	if vpn := g.status(); vpn["ip"] != "" {
		t.Errorf("the tunnel is a new one, gluetun has not looked yet, and the page says %v", vpn)
	}
	g.record(eaRecord("203.0.113.99", "Other City", "United States", "AS64501 Other VPN"))
	g.l.tellWhere() // (the watch loop's next look, a second later)
	if vpn := g.status(); vpn["ip"] != "203.0.113.99" || vpn["country"] != "US" || vpn["city"] != "Other City" || vpn["address_from"] != "vpn" {
		t.Errorf("the VPN moved to another server and the page says %v, want the new tunnel's address", vpn)
	}
	// gluetun reconnects by itself between two looks of the launcher: seen up both times, on another link.
	g.record(eaRecord("203.0.113.111", "Third City", "Canada", "AS64502 Third VPN"))
	g.l.mu.Lock()
	link := g.l.vpnLink + 1
	g.l.mu.Unlock()
	if again := g.l.sawVPN(g.l.vpn, true, link); again {
		askProxy("/vpn-changed", 3*time.Second)
	}
	g.l.tellWhere()
	if vpn := g.status(); vpn["ip"] != "203.0.113.111" || vpn["country"] != "CA" {
		t.Errorf("gluetun reconnected by itself and the page says %v, want the new tunnel's address", vpn)
	}
	// A proxy part started again on the same tunnel is handed the record too.
	g.l.mu.Lock()
	g.l.proxy = &child{done: make(chan struct{})}
	g.l.mu.Unlock()
	mu.Lock()
	whereHanded = false
	delete(keptValues, "where")
	mu.Unlock()
	g.l.tellWhere()
	if vpn := g.status(); vpn["ip"] != "203.0.113.111" || vpn["address_from"] != "vpn" {
		t.Errorf("the proxy part was started again and the page says %v", vpn)
	}
	g.polls(time.Second, 200*time.Millisecond)
	if n := g.lookups.Load(); n != 0 {
		t.Errorf("%d request(s) went through the tunnel to the look-up's host", n)
	}
}

// The status page's ping is three packets into the tunnel. It waits for the same quiet spell: "nothing plays
// at this instant" let it out between two channels of a viewer changing channel. The page shows the last ping
// and its age meanwhile.
func TestStatusPingWaitsForAQuietSpell(t *testing.T) {
	g := eaStart(t, 2*time.Second, "made-up-key")
	g.record(eaRecord("203.0.113.77", "Exit City", "Netherlands", "AS64500 Example VPN"))
	g.l.tellWhere()
	page := func() string { // the plain status page on a provider's port asks for the ping too
		rec := httptest.NewRecorder()
		statusPage(rec, httptest.NewRequest("GET", "/status", nil))
		return rec.Body.String()
	}
	quietFrom = mono() // Coaxial has just started
	g.polls(time.Second, 200*time.Millisecond)
	page()
	if n := g.pings.Load(); n != 0 {
		t.Fatalf("within the first quiet spell after a start the VPN server was pinged %d time(s)", n)
	}
	quietFrom = 0
	leave := g.play("1")
	g.polls(time.Second, 200*time.Millisecond)
	leave() // the viewer changes channel: for a moment nothing plays
	vpn := g.polls(600*time.Millisecond, 100*time.Millisecond)
	body := page()
	leave = g.play("2")
	g.polls(time.Second, 200*time.Millisecond)
	if n := g.pings.Load(); n != 0 {
		t.Errorf("between two channels of a viewer changing channel the VPN server was pinged %d time(s)", n)
	}
	if age, _ := vpn["ping_age_s"].(float64); vpn["ping_ms"] != 20.0 || age < 3000 {
		t.Errorf("meanwhile the page should show the last ping and its age: %v", vpn)
	}
	cvsHas(t, "page", body, "20 ms, measured 60 minutes ago")
	leave()
	g.polls(2500*time.Millisecond, 200*time.Millisecond)
	if !mendWait(3*time.Second, func() bool { return g.pings.Load() > 0 }) {
		t.Fatalf("control: nothing has played for a quiet spell and the VPN server was not pinged")
	}
	if vpn = g.polls(300*time.Millisecond, 100*time.Millisecond); vpn["ping_ms"] != 7.0 {
		t.Errorf("the new ping is not on the page: %v", vpn)
	}
}

// SOCKS5 mode has no channels: an app's traffic is what plays. The same wait holds there.
func TestOwnLookUpWaitsWhileSOCKSTrafficFlows(t *testing.T) {
	g := eaStart(t, 2*time.Second, "") // (no key: no record of gluetun's)
	g.l.tellWhere()
	time.Sleep(300 * time.Millisecond)
	if n := g.lookups.Load(); n != 0 {
		t.Errorf("the VPN came up: %d look-up(s), want 0 (only the page's own, in a quiet spell)", n)
	}
	g.stale()
	before := g.lookups.Load()
	for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		socksTouch() // bytes go through the SOCKS5 proxy
		g.status()
	}
	if n := g.lookups.Load() - before; n != 0 {
		t.Errorf("an app's traffic goes through the SOCKS5 proxy and the address was looked up %d time(s)", n)
	}
	g.polls(time.Second, 200*time.Millisecond) // the traffic stopped a second ago
	if n := g.lookups.Load() - before; n != 0 || g.pings.Load() != 0 {
		t.Errorf("a second after an app's traffic stopped: %d look-up(s) and %d ping(s) went into the tunnel", n, g.pings.Load())
	}
	socksMoved.Store(time.Now().Add(-time.Duration(socksBusy)*time.Second - quietSpell).UnixNano()) // ...and now a quiet spell ago
	g.polls(time.Second, 200*time.Millisecond)
	if !mendWait(3*time.Second, func() bool { return g.lookups.Load() > before }) {
		t.Errorf("control: no traffic for a quiet spell and the stale address was not looked up again")
	}
}
