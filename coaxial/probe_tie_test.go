package main

import (
	"testing"
	"time"
)

// Servers that differ only by a round's noise never replace the one in use, nor show as better than it.
func TestProbeTiesKeepTheServerInUse(t *testing.T) {
	cur := &probeResult{Name: "cur", env: "SERVER_NAMES=cur", Median: 5.4}
	for _, c := range []struct {
		best   *probeResult
		better bool
	}{
		{&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 4.1}, false},          // 1.3 ms quicker: a tie
		{&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 4.1, Loss: 1}, false}, // the same loss step
		{&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 3.0}, true},           // 2.4 ms quicker: ahead in this check, which moves nothing by itself
		{&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 25, Loss: 0}, false},  // slower
	} {
		v := newBook("fakevpn").round("k", []probeResult{*cur, *c.best}, cur.env, time.Time{}, nil, time.Now(), true)
		if (v.better != nil) != c.better || v.ready {
			t.Errorf("best %+v: better %v (%q), ready %v; want better %v and no move on one check", *c.best, v.better != nil, v.text, v.ready, c.better)
		}
	}
	if asGood(cur, &probeResult{Median: 3.0}) {
		t.Errorf("2.4 ms slower is not a tie")
	}
	if !asGood(cur, &probeResult{Median: 4.0}) {
		t.Errorf("1.4 ms slower is a tie")
	}
	lossy, other, b := probeResult{Name: "cur", env: "SERVER_NAMES=cur", Median: 5, Loss: 6, lossy: true}, probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 5}, newBook("fakevpn")
	b.round("k", []probeResult{lossy, other}, lossy.env, time.Time{}, nil, time.Now(), true)
	if v := b.round("k", []probeResult{lossy, other}, lossy.env, time.Time{}, nil, time.Now(), true); !v.ready || v.better == nil {
		t.Errorf("the server in use losing pings two rounds running must be left: %q", v.text)
	}
}

// Ranking: least loss first (in steps of 2%), then the quickest.
func TestProbeRankLossThenPing(t *testing.T) {
	list := []probeResult{{Name: "slow", Median: 9}, {Name: "lossy", Median: 3, Loss: 4}, {Name: "fast", Median: 4, Loss: 1}, {Name: "bad", Median: 1, Bad: true}}
	rankProbes(list)
	got := ""
	for _, p := range list {
		got += p.Name + " "
	}
	if got != "fast slow lossy bad " {
		t.Errorf("order %q", got)
	}
}
