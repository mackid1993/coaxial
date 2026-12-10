package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// gluetun's older and service-specific names for its selection settings are read as gluetun reads them.
func TestSelectionFromOlderNames(t *testing.T) {
	sel := selectionFrom(map[string]string{"VPN_SERVICE_PROVIDER": "CyberGhost", "REGION": "Aland", "PROTOCOL": "TCP",
		"SERVER_HOSTNAME": "h.example", "SERVER_NAME": "N1", "SERVER_NUMBER": "7", "ISP": "Alpha"})
	if sel.vpn != "openvpn" || sel.protocol != "tcp" {
		t.Errorf("type %q protocol %q, want openvpn and tcp", sel.vpn, sel.protocol)
	}
	if len(sel.countries) != 1 || sel.countries[0] != "Aland" || len(sel.regions) != 1 {
		t.Errorf("CyberGhost reads REGION as its country too: countries %v regions %v", sel.countries, sel.regions)
	}
	if len(sel.hosts) != 1 || len(sel.names) != 1 || len(sel.numbers) != 1 || len(sel.isps) != 1 {
		t.Errorf("older names: %+v", sel)
	}
	if other := selectionFrom(map[string]string{"VPN_SERVICE_PROVIDER": "nordvpn", "REGION": "Aland"}); len(other.countries) != 0 {
		t.Errorf("only CyberGhost reads REGION as a country: %v", other.countries)
	}
	if amn := selectionFrom(map[string]string{"VPN_TYPE": "amneziawg"}); !amn.accepts(serverEntry{VPN: "wireguard"}, true) {
		t.Errorf("AmneziaWG goes to WireGuard servers")
	}
	if onOf(map[string]string{"OWNED_ONLY": " "}, "OWNED_ONLY") {
		t.Errorf("a blank setting is off")
	}
}

// Every reason to move to another server, and every reason not to.
func TestBetterWhyEveryCase(t *testing.T) {
	cur := &probeResult{Name: "cur", env: "e1", Median: 30}
	for name, c := range map[string]struct {
		best, cur *probeResult
		chosen    bool
		checks    int  // full checks, all alike
		move      bool // ...after which the VPN is to move
	}{
		"nothing pinged":                    {nil, cur, true, 1, false},
		"best is losing pings":              {&probeResult{env: "e2", Loss: 10, lossy: true}, cur, true, 4, false},
		"nothing chosen yet":                {&probeResult{env: "e2", Median: 5}, cur, false, 1, true},
		"the one in use unknown, one check": {&probeResult{env: "e2", Median: 5}, nil, true, 1, false},
		"the one in use unknown, two":       {&probeResult{env: "e2", Median: 5}, nil, true, 2, true},
		"best is the one in use":            {&probeResult{env: "e1", Median: 30}, cur, true, 4, false},
		"a tie":                             {&probeResult{env: "e2", Median: 29}, cur, true, 4, false},
		"under a tenth quicker":             {&probeResult{env: "e2", Median: 27.5}, cur, true, 4, false},
		"in use losing pings, one check":    {&probeResult{env: "e2", Median: 40}, &probeResult{Name: "cur", env: "e1", Median: 30, lossy: true, Loss: 8}, true, 1, false},
		"in use losing pings, two checks":   {&probeResult{env: "e2", Median: 40}, &probeResult{Name: "cur", env: "e1", Median: 30, lossy: true, Loss: 8}, true, 2, true},
		"clearly quicker, two checks":       {&probeResult{env: "e2", Median: 20}, cur, true, 2, false},
		"clearly quicker, three checks":     {&probeResult{env: "e2", Median: 20}, cur, true, 3, true},
		"fewer lost pings, three checks":    {&probeResult{env: "e2", Median: 30}, &probeResult{Name: "cur", env: "e1", Median: 30, Loss: 3.4}, true, 3, true},
		"one stray ping is not a real gap":  {&probeResult{env: "e2", Median: 30}, &probeResult{Name: "cur", env: "e1", Median: 30, Loss: 1.7}, true, 4, false},
	} {
		b, inUse, v := newBook("fakevpn"), "", roundVerdict{}
		var got []probeResult
		for _, p := range []*probeResult{c.cur, c.best} {
			if p != nil && (len(got) == 0 || got[0].env != p.env) {
				got = append(got, *p)
			}
		}
		if c.chosen {
			inUse = "e1"
		}
		for i := 0; i < c.checks; i++ {
			v = b.round("k", got, inUse, time.Time{}, nil, time.Now(), true)
		}
		if v.ready != c.move || v.text == "" {
			t.Errorf("%s: %q (ready %v), want a move %v", name, v.text, v.ready, c.move)
		}
	}
}

// A lost ping or two is not "losing pings"; three or more at 5% or more, two rounds running, is.
func TestProbeLossNeedsMoreThanAStrayPing(t *testing.T) {
	lost := 0
	oldPing, oldAllow := pingIP, allowPings
	t.Cleanup(func() { pingIP, allowPings = oldPing, oldAllow })
	pingIP = func(_ context.Context, ip string, count int) ([]time.Duration, int, error) {
		switch ip {
		case "192.0.2.9":
			return nil, 0, errors.New("unreachable")
		case "192.0.2.8":
			return nil, count, nil // sent, none answered
		}
		var rtts []time.Duration
		for i := 0; i < count-lost; i++ {
			rtts = append(rtts, 5*time.Millisecond)
		}
		return rtts, count, nil
	}
	l := &launcher{dir: t.TempDir()}
	cands := []candidate{{name: "A", env: "SERVER_NAMES=A", ips: []string{"192.0.2.1"}}, {name: "Gone", env: "SERVER_NAMES=Gone", ips: []string{"192.0.2.9"}},
		{name: "Silent", env: "SERVER_NAMES=Silent", ips: []string{"192.0.2.8"}}, {name: "NoAddress", env: "SERVER_NAMES=NoAddress"}}
	byName := func(got []probeResult) map[string]probeResult {
		m := map[string]probeResult{}
		for _, p := range got {
			m[p.Name] = p
		}
		return m
	}
	lost = 2 // 2 of 60: stray
	for round := 0; round < 2; round++ {
		if a := byName(l.probeServers(cands, probeCount))["A"]; a.lossy || a.Bad {
			t.Fatalf("2 lost of %d, round %d: lossy %v bad %v", probeCount, round, a.lossy, a.Bad)
		}
	}
	lost = 4 // 4 of 60 = 6.7%, three or more: lossy, and bad on the second round
	if a := byName(l.probeServers(cands, probeCount))["A"]; !a.lossy || a.Bad {
		t.Errorf("first lossy round: lossy %v bad %v", a.lossy, a.Bad)
	}
	got := byName(l.probeServers(cands, probeCount))
	if !got["A"].Bad {
		t.Errorf("second lossy round: not bad")
	}
	if g := got["Gone"]; g.Loss != 100 || g.Median != 999 {
		t.Errorf("a ping that fails counts as all lost: %+v", g)
	}
	if s := got["Silent"]; s.Loss != 100 {
		t.Errorf("no answer at all: %+v", s)
	}
	if _, ok := got["NoAddress"]; ok {
		t.Errorf("a server with no address to ping is left out")
	}
}

// The page shows the server in use as best while it is as good as the top one, and the top one once it is not.
func TestPickStatusShowsTheServerInUseWhenTied(t *testing.T) {
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	key := pickKey(l.set.vpnEnv())
	l.pick = picked{Key: key, Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	l.probeKey, l.probeAt = key, time.Now()
	l.probeList = []probeResult{{Name: "NY#1", env: "SERVER_NAMES=NY#1", Median: 4}, {Name: "NY#2", env: "SERVER_NAMES=NY#2", Median: 5}}
	if st := l.pickStatus(); st["best"] != "NY#2" {
		t.Errorf("tied: best %v, want the server in use", st["best"])
	}
	l.probeList[1].Median = 9
	if st := l.pickStatus(); st["best"] != "NY#1" {
		t.Errorf("4 ms slower: best %v, want NY#1", st["best"])
	}
	l.pick = picked{}
	if st := l.pickStatus(); st["best"] != "NY#1" || st["now"] != nil {
		t.Errorf("none chosen: best %v now %v", st["best"], st["now"])
	}
	l.better, l.betterWhy, l.pickBusy = &probeResult{Name: "NY#1", env: "SERVER_NAMES=NY#1", Median: 4}, "a test", true
	if st := l.pickStatus(); st["to"] != "NY#1" || st["better"] == nil {
		t.Errorf("a move under way: to %v better %v", st["to"], st["better"])
	}
	for vpn, want := range map[string]any{
		`{"service_provider":"fakevpn","type":"wireguard","server_cities":"New York","server_names":"NY#1"}`: "named",
		`{"service_provider":"fakevpn","type":"wireguard"}`:                                                  "city",
		`{"service_provider":"custom"}`:                                                                      nil,
	} {
		l.set.parse([]byte(`{"vpn":` + vpn + `}`))
		st := l.pickStatus()
		if got := any(nil); st != nil {
			got = st["why_not"]
			if got != want {
				t.Errorf("%s: why_not %v, want %v", vpn, got, want)
			}
		} else if want != nil {
			t.Errorf("%s: no status, want why_not %v", vpn, want)
		}
	}
	l.set = nil
	if l.pickStatus() != nil {
		t.Errorf("no settings: a status")
	}
}

// A pinger that reports more answers than pings sent (duplicates) never makes a negative loss.
func TestProbeLossNeverNegative(t *testing.T) {
	oldPing := pingIP
	t.Cleanup(func() { pingIP = oldPing })
	pingIP = func(_ context.Context, _ string, count int) ([]time.Duration, int, error) {
		return []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}, 2, nil
	}
	l := &launcher{dir: t.TempDir()}
	if got := l.probeServers([]candidate{{name: "A", env: "SERVER_NAMES=A", ips: []string{"192.0.2.1"}}}, 2); len(got) != 1 || got[0].Loss != 0 {
		t.Errorf("loss %+v, want 0", got)
	}
}
