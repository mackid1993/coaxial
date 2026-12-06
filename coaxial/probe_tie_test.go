package main

import "testing"

// Servers that differ only by a round's noise never replace the one in use, nor show as better than it.
func TestProbeTiesKeepTheServerInUse(t *testing.T) {
	cur := &probeResult{Name: "cur", env: "SERVER_NAMES=cur", Median: 5.4}
	for _, c := range []struct {
		best *probeResult
		move bool
	}{
		{&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 4.1}, false},          // 1.3 ms quicker: a tie
		{&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 4.1, Loss: 1}, false}, // the same loss step
		{&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 3.0}, false},          // quicker, but not by 15 ms
		{&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 25, Loss: 0}, false},  // slower
	} {
		if why := betterWhy(c.best, cur, true); (why != "") != c.move {
			t.Errorf("best %+v: why %q, want a move %v", *c.best, why, c.move)
		}
	}
	if asGood(cur, &probeResult{Median: 3.0}) {
		t.Errorf("2.4 ms slower is not a tie")
	}
	if !asGood(cur, &probeResult{Median: 4.0}) {
		t.Errorf("1.4 ms slower is a tie")
	}
	lossy := &probeResult{Name: "cur", env: "SERVER_NAMES=cur", Median: 5, Loss: 6, Bad: true}
	if why := betterWhy(&probeResult{Name: "b", env: "SERVER_NAMES=b", Median: 5}, lossy, true); why == "" {
		t.Errorf("the server in use losing pings two rounds running must be left")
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
