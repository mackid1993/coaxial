package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// cvgPings: every address answers in ms[ip]; calls counts the rounds each address was in.
func cvgPings(t *testing.T, ms map[string]float64) (calls func() map[string]int) {
	oldPing, oldAllow := pingIP, allowPings
	t.Cleanup(func() { pingIP, allowPings = oldPing, oldAllow })
	allowPings = func() error { return nil }
	var mu sync.Mutex
	n := map[string]int{}
	pingIP = func(_ context.Context, ip string, count int) ([]time.Duration, int, error) {
		mu.Lock()
		n[ip] += count
		mu.Unlock()
		var rtts []time.Duration
		for i := 0; i < count; i++ {
			rtts = append(rtts, time.Duration(ms[ip]*float64(time.Millisecond)))
		}
		return rtts, count, nil
	}
	return func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		for k, v := range n {
			out[k] = v
		}
		return out
	}
}

func cvgVPN(t *testing.T, vpn string) *settings {
	s := &settings{}
	if err := s.parse([]byte(`{"vpn":` + vpn + `}`)); err != nil {
		t.Fatal(err)
	}
	return s
}

func cvgAnswer(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("the answer is not JSON: %q", rec.Body.String())
	}
	return out
}

// waitUp says yes as soon as the VPN is up.
func TestCovGWaitUpSeesTheVPN(t *testing.T) {
	l := &launcher{vpn: &child{ever: true}, vpnUp: true}
	began := time.Now()
	if !l.waitUp(8*time.Second) || time.Since(began) > 4*time.Second {
		t.Errorf("a VPN that is up was not seen (after %v)", time.Since(began))
	}
}

// The status page is told why Coaxial does not choose the server, and where a move is going.
func TestCovGPickStatusWhyNot(t *testing.T) {
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	l.set = cvgVPN(t, `{"service_provider":"fakevpn","server_cities":"New York","server_names":"NY#1"}`)
	if st := l.pickStatus(); st == nil || st["possible"] != false || st["why_not"] != "named" {
		t.Errorf("a server named in the settings: %v", st)
	}
	l.set = cvgVPN(t, `{"service_provider":"fakevpn"}`)
	if st := l.pickStatus(); st == nil || st["possible"] != false || st["why_not"] != "city" {
		t.Errorf("no city picked: %v", st)
	}
	l.set = cvgVPN(t, `{"service_provider":"fakevpn","server_cities":"New York"}`)
	l.pickBusy, l.better, l.betterWhy = true, &probeResult{Name: "NY#3", Median: 4}, "it answers sooner"
	st := l.pickStatus()
	if st == nil || st["possible"] != true || st["to"] != "NY#3" || st["switching"] != true {
		t.Errorf("while moving to NY#3: %v", st)
	}
}

// The page's two buttons: only a POST does anything, and each case gets its own answer.
func TestCovGPickButtons(t *testing.T) {
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	rec := httptest.NewRecorder()
	l.apiPick(rec, httptest.NewRequest("GET", "/api/pick", nil))
	if rec.Code != 405 || cvgAnswer(t, rec)["ok"] != false {
		t.Errorf("a GET of check now: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	l.apiSwitch(rec, httptest.NewRequest("GET", "/api/switch", nil))
	if rec.Code != 405 || cvgAnswer(t, rec)["ok"] != false {
		t.Errorf("a GET of switch now: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	l.apiSwitch(rec, httptest.NewRequest("POST", "/api/switch", nil))
	if a := cvgAnswer(t, rec); rec.Code != 200 || a["ok"] != false || !strings.Contains(a["message"].(string), "no better server") {
		t.Errorf("switch now with no better server: %d %s", rec.Code, rec.Body.String())
	}
	l.pickBusy, l.better = true, &probeResult{Name: "NY#3"}
	rec = httptest.NewRecorder()
	l.apiSwitch(rec, httptest.NewRequest("POST", "/api/switch", nil))
	if a := cvgAnswer(t, rec); rec.Code != 200 || a["ok"] != true || !strings.Contains(a["message"].(string), "Already moving") {
		t.Errorf("switch now during a move: %d %s", rec.Code, rec.Body.String())
	}
	l.mu.Lock()
	l.pickBusy = false // (no settings: the move it starts ends at once)
	l.mu.Unlock()
	rec = httptest.NewRecorder()
	l.apiSwitch(rec, httptest.NewRequest("POST", "/api/switch", nil))
	if a := cvgAnswer(t, rec); rec.Code != 200 || a["ok"] != true || a["message"] != nil {
		t.Errorf("switch now with a better server: %d %s", rec.Code, rec.Body.String())
	}
	time.Sleep(100 * time.Millisecond)
	l.mu.Lock()
	busy, try := l.pickBusy, l.pickTry
	l.mu.Unlock()
	if busy || try != "" {
		t.Errorf("with no settings a move was left running (busy %v, trying %q)", busy, try)
	}
}

// A name that is no address is an error with nothing sent; a real ping either answers or says why it could not.
func TestCovGPingIP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if rtts, sent, err := pingIP(ctx, "not a host", 2); err == nil || sent != 0 || rtts != nil {
		t.Errorf("a name that is no address: %v, %d, %v", rtts, sent, err)
	}
	rtts, sent, err := pingIP(ctx, "127.0.0.1", 2)
	if err != nil {
		if sent != 0 || rtts != nil {
			t.Errorf("a ping that could not be sent still reported %d sent, %v", sent, rtts)
		}
		t.Logf("pings cannot be sent here: %v", err)
	} else if sent != 2 || len(rtts) > sent {
		t.Errorf("2 pings to this machine: %d sent, %d answered", sent, len(rtts))
	}
}

func cvgWayOut() string {
	data, _ := os.ReadFile("/proc/net/route")
	for _, line := range strings.Split(string(data), "\n")[1:] {
		if f := strings.Fields(line); len(f) > 2 && f[1] == "00000000" {
			return f[0]
		}
	}
	return ""
}

// The container's way out is the interface of the default route.
func TestCovGOutsideInterface(t *testing.T) {
	want := cvgWayOut()
	if got := outsideInterface(); got != want {
		t.Fatalf("the way out: %q, want %q", got, want)
	}
	if want != "" {
		if _, err := net.InterfaceByName(want); err != nil {
			t.Errorf("the way out %q is no interface here: %v", want, err)
		}
	}
}

// allowPings adds its one rule to the firewall whose OUTPUT drops, once, and says when there is none.
func TestCovGAllowPings(t *testing.T) {
	dev := cvgWayOut()
	if dev == "" {
		t.Skip("no default route here")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.txt")
	t.Setenv("PATH", dir)
	t.Setenv("CVG_LOG", log)
	if err := allowPings(); err == nil || !strings.Contains(err.Error(), "firewall was not found") {
		t.Fatalf("with no iptables at all: %v", err)
	}
	script := func(name, policy string) {
		os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"$0 $*\" >> \"$CVG_LOG\"\ncase \"$1\" in\n-S) echo \"-P OUTPUT "+policy+"\"; exit 0;;\n-C) exit ${CVG_HAS:-1};;\n-A) exit 0;;\nesac\nexit 1\n"), 0o755)
	}
	script("iptables", "ACCEPT") // (not the one gluetun's firewall is in)
	script("iptables-legacy", "DROP")
	if err := allowPings(); err != nil {
		t.Fatalf("with gluetun's firewall in iptables-legacy: %v", err)
	}
	calls, _ := os.ReadFile(log)
	rule := "OUTPUT -o " + dev + " -p icmp --icmp-type echo-request -m mark --mark 0xca6c -j ACCEPT"
	if !strings.Contains(string(calls), "iptables-legacy -A "+rule) || strings.Contains(string(calls), "iptables -A") || strings.Contains(string(calls), "iptables -C") {
		t.Errorf("the rule was not added where gluetun's firewall is, or elsewhere too:\n%s", calls)
	}
	os.Remove(log)
	t.Setenv("CVG_HAS", "0") // the rule is there already
	if err := allowPings(); err != nil {
		t.Fatal(err)
	}
	calls, _ = os.ReadFile(log)
	if !strings.Contains(string(calls), "iptables-legacy -C "+rule) || strings.Contains(string(calls), " -A ") {
		t.Errorf("a rule already there was added again, or not looked for:\n%s", calls)
	}
}

// A server with no address is left out; more answers than pings counted as sent is no loss, not a negative one.
func TestCovGProbeServersOddAnswers(t *testing.T) {
	oldPing := pingIP
	t.Cleanup(func() { pingIP = oldPing })
	pingIP = func(context.Context, string, int) ([]time.Duration, int, error) {
		return []time.Duration{5 * time.Millisecond, 6 * time.Millisecond, 7 * time.Millisecond}, 2, nil
	}
	l := &launcher{dir: t.TempDir()}
	got := l.probeServers([]candidate{{name: "A", env: "SERVER_NAMES=A"}, {name: "B", env: "SERVER_NAMES=B", ips: []string{"192.0.2.2"}}}, 2)
	if len(got) != 1 || got[0].Name != "B" || got[0].Loss != 0 || got[0].Median != 6 {
		t.Errorf("got %+v, want B alone with no loss and a median of 6 ms", got)
	}
}

// A round does not start without settings, while another runs, without a city, or (the one in use alone) with
// no server in use: nothing is pinged.
func TestCovGProbeRoundNotStarted(t *testing.T) {
	calls := cvgPings(t, map[string]float64{"192.0.2.1": 6, "192.0.2.2": 5, "192.0.2.3": 7})
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	l.probeRound(true) // no settings
	fakeServers(t, l)
	l.probing = true
	l.probeRound(true) // another round runs
	if !l.probing {
		t.Errorf("a round that did not start ended the one running")
	}
	l.probing = false
	l.probeRound(false) // the one in use alone, and none is in use
	city := l.set
	l.set = cvgVPN(t, `{"service_provider":"fakevpn","type":"wireguard","gluetun_version":"builtin"}`)
	l.probeRound(true) // no city
	if n := calls(); len(n) != 0 || l.probeList != nil || l.probing {
		t.Fatalf("pinged %v, list %v, running %v; want nothing", n, l.probeList, l.probing)
	}
	l.set = city
	l.probeRound(true) // control
	if n := calls(); len(n) != 3 || len(l.probeList) != 3 {
		t.Errorf("control: a full round pinged %v", n)
	}
}

// A server that would not connect is left out for an hour, and then offered again.
func TestCovGProbeSkipRunsOut(t *testing.T) {
	cvgPings(t, map[string]float64{"192.0.2.1": 20, "192.0.2.2": 5, "192.0.2.3": 10})
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	l.probeSkip = map[string]time.Time{"NY#2": time.Now()}
	l.probeRound(true)
	if l.better == nil || l.better.Name != "NY#3" {
		t.Fatalf("with NY#2 left out: %+v, want NY#3", l.better)
	}
	l.probeSkip["NY#2"] = time.Now().Add(-probeSkipFor - time.Minute)
	l.probeRound(true)
	if _, left := l.probeSkip["NY#2"]; left || l.better == nil || l.better.Name != "NY#2" {
		t.Errorf("an hour later: still left out %v, better %+v, want NY#2", left, l.better)
	}
}

// When the firewall cannot be opened for pings, the log says so and nothing is pinged.
func TestCovGProbeRoundFirewallClosed(t *testing.T) {
	calls := cvgPings(t, map[string]float64{"192.0.2.1": 6})
	allowPings = func() error { return errors.New("cvg no firewall") }
	b := captureLog(t)
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	l.probeRound(true)
	if got := linesWith(b.String(), "the servers cannot be pinged: cvg no firewall"); len(got) != 1 {
		t.Errorf("the log says it %d times, want once:\n%s", len(got), b.String())
	}
	if n := calls(); len(n) != 0 || l.probeList != nil || !l.probeAt.IsZero() {
		t.Errorf("pinged %v, list %v", n, l.probeList)
	}
}

// A move does not start while another runs, nor when the settings no longer leave the server to Coaxial.
func TestCovGSwitchNotStarted(t *testing.T) {
	l := &launcher{dir: t.TempDir(), pickLoaded: true, quit: make(chan int, 4)}
	fakeServers(t, l)
	l.better, l.pickBusy = &probeResult{Name: "NY#1", env: "SERVER_NAMES=NY#1"}, true
	l.switchServer(true)
	if !l.pickBusy || l.pickTry != "" || l.vpnKey != "" {
		t.Errorf("a second move started beside the first (busy %v, trying %q)", l.pickBusy, l.pickTry)
	}
	l.pickBusy = false
	l.set = cvgVPN(t, `{"service_provider":"fakevpn","type":"wireguard","gluetun_version":"builtin"}`)
	l.switchServer(true)
	if l.pickBusy || l.pickTry != "" || l.vpnKey != "" || l.pick.Env != "" {
		t.Errorf("with no city in the settings a move was made (busy %v, trying %q, chosen %q)", l.pickBusy, l.pickTry, l.pick.Env)
	}
}

// The tick: nothing without settings; the server in use alone is pinged when its hour is up and the full round's
// is not; and a server chosen earlier is not used once the settings name no city, but stays in the record under
// the settings it was chosen for.
func TestCovGProbeTick(t *testing.T) {
	l := &launcher{dir: t.TempDir(), pickLoaded: true, probeAsked: true}
	l.probeTick(time.Hour)
	if l.probeAsked || !l.probeAt.IsZero() || !l.probeInUseAt.IsZero() {
		t.Errorf("with no settings: asked %v, pinged at %v", l.probeAsked, l.probeAt)
	}

	calls := cvgPings(t, map[string]float64{"192.0.2.1": 6, "192.0.2.2": 5, "192.0.2.3": 7})
	l = vrPicker(t, true)
	l.probeRound(true)
	before := calls()
	l.probeInUseAt = time.Now().Add(-probeInUse - time.Minute)
	full := l.probeAt
	l.probeTick(quietSpell)
	after := calls()
	if after["192.0.2.2"]-before["192.0.2.2"] != probeInUseN || after["192.0.2.1"] != before["192.0.2.1"] || after["192.0.2.3"] != before["192.0.2.3"] {
		t.Errorf("pings before %v, after %v; want %d more to the server in use and none to the others", before, after, probeInUseN)
	}
	if time.Since(l.probeInUseAt) > time.Minute || !l.probeAt.Equal(full) || len(l.probeList) != 3 {
		t.Errorf("in use pinged at %v, full round at %v (was %v), %d in the list", l.probeInUseAt, l.probeAt, full, len(l.probeList))
	}

	file := pickFile(l.dir) // (one left by an older build: it is no longer what holds the choice)
	os.MkdirAll(filepath.Dir(file), 0o755)
	writeWhole(file, l.pick)
	key := l.pick.Key
	recSaveChoice(l)
	l.set = cvgVPN(t, `{"service_provider":"fakevpn","type":"wireguard","gluetun_version":"builtin"}`)
	l.probeAsked = true
	l.probeTick(0)
	if l.pick.Env != "" || l.probeList != nil || l.probeKey != "" {
		t.Errorf("no city any more: chosen %q, list %v", l.pick.Env, l.probeList)
	}
	if kept := recSavedChoice(l.dir, "fakevpn", key); kept != "SERVER_NAMES=NY#2" { // (it used to be deleted here)
		t.Errorf("no city any more: the record holds %q for the settings before, want the server chosen for them kept", kept)
	}
}
