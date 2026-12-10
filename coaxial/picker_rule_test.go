package main

// The picker's rule as a user meets it, on the launcher's own round (probeRound) with stand-in pings. Each of
// these failed on the picker before the record of the servers (record.go).

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Where every server answers within a few ms, nothing is ever 15 ms closer. A server that answers in 3 ms
// against the 6 ms of the one in use, check after check, is moved to: after three checks, not before.
func TestPickMovesToAClearlyCloserServerInASmallCity(t *testing.T) {
	fakePings(t, map[string]float64{"192.0.2.1": 3, "192.0.2.2": 6, "192.0.2.3": 6.5}, nil)
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	l.pick = picked{Key: pickKey(l.set.vpnEnv()), Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	for round := 1; round <= 3; round++ {
		l.probeRound(true)
		if ready := l.betterReady(); ready != (round == 3) {
			t.Fatalf("check %d: ready to move %v (3 ms against 6 ms; want a move after the third check only)", round, ready)
		}
	}
	if l.better == nil || l.better.Name != "NY#1" {
		t.Errorf("the server to move to: %+v", l.better)
	}
}

// A server in use that loses 2 pings in 60 at every check (3%: under the 5% that makes it bad) is left for one
// that loses none, after three checks.
func TestPickLeavesASteadilyLossyServer(t *testing.T) {
	vrPings(t, func(ip string, _, ping int) (float64, bool) {
		return 5, ip == "192.0.2.2" && ping < 2
	})
	l := vrPicker(t, true)
	for round := 1; round <= 3; round++ {
		l.probeRound(true)
		if ready := l.betterReady(); ready != (round == 3) {
			t.Fatalf("check %d: ready to move %v (no loss against 3%% at every check; want a move after the third check only)", round, ready)
		}
	}
}

// The settings name a server for a while and then go back to the city: the server chosen before is used again,
// with no new pick. The choice starts in pick.json, as an older build left it, so this is the take-over too.
func TestPickKeptWhileAServerIsNamed(t *testing.T) {
	fakePings(t, map[string]float64{"192.0.2.1": 5, "192.0.2.2": 5, "192.0.2.3": 5}, nil)
	l := &launcher{dir: t.TempDir()}
	fakeServers(t, l)
	city := l.set
	os.MkdirAll(filepath.Dir(pickFile(l.dir)), 0o755)
	writeWhole(pickFile(l.dir), picked{Key: pickKey(city.vpnEnv()), Env: "SERVER_NAMES=NY#3", Name: "NY#3", Of: 3, At: "2026-01-02T03:04:05Z"})
	if got := l.pickOverride(city); got != "SERVER_NAMES=NY#3" {
		t.Fatalf("the server an older build chose is not used: %q", got)
	}
	named := &settings{}
	named.parse([]byte(`{"vpn":{"service_provider":"fakevpn","type":"wireguard","server_cities":"New York","server_names":"NY#1","gluetun_version":"builtin"}}`))
	l.mu.Lock()
	l.set = named
	l.mu.Unlock()
	if got := l.pickOverride(named); got != "" {
		t.Fatalf("a server is named in the settings and Coaxial named %q", got)
	}
	l.probeTick(quietSpell) // (the tick that used to delete the choice)
	l.mu.Lock()
	l.set = city
	l.mu.Unlock()
	if got := l.pickOverride(city); got != "SERVER_NAMES=NY#3" {
		t.Errorf("back to the city: the server chosen before is %q, want NY#3 again with no new pick", got)
	}
	l.mu.Lock()
	since := l.pick.At
	l.mu.Unlock()
	if since != "2026-01-02T03:04:05Z" {
		t.Errorf("chosen since %q, want the time the older build chose it", since)
	}
}

// "Switch now" moves to the best server of the record even where the rule says stay (the user asked), and "Check
// servers now" runs a check that is written to the record.
func TestPickButtonsWorkOnTheRecord(t *testing.T) {
	old := switchWait
	switchWait = 300 * time.Millisecond // (no VPN here: the move is tried and given up)
	defer func() { switchWait = old }()
	fakePings(t, map[string]float64{"192.0.2.1": 4.5, "192.0.2.2": 5, "192.0.2.3": 7}, nil)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), pickLoaded: true}
	fakeServers(t, l)
	l.pick = picked{Key: pickKey(l.set.vpnEnv()), Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	rec := httptest.NewRecorder()
	l.apiPick(rec, httptest.NewRequest("POST", "/api/vpn/server/pick", nil))
	waitFor(t, "the check asked for from the page", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return !l.probeAt.IsZero() && !l.probing
	})
	l.mu.Lock()
	better, ready := l.better, l.betterReady()
	l.mu.Unlock()
	if better != nil || ready {
		t.Fatalf("0.5 ms quicker was called better (%+v, ready %v)", better, ready)
	}
	rec = httptest.NewRecorder()
	l.apiSwitch(rec, httptest.NewRequest("POST", "/api/vpn/server/switch", nil))
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"ok":true`)) {
		t.Fatalf("switch now, with a server that scores better in the record: %s", rec.Body.String())
	}
	waitFor(t, "the move asked for from the page", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		_, tried := l.probeSkip["NY#1"]
		return tried && !l.pickBusy
	})
}
