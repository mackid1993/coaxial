package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// The ping round runs every 3 hours whether or not anything plays (its pings leave outside the tunnel), and
// no more often than that: a VPN provider sees no scan. The page's button still runs a round at any time.
func TestPingRoundRunsEveryThreeHoursPlayingOrNot(t *testing.T) {
	fakePings(t, map[string]float64{"192.0.2.1": 4, "192.0.2.2": 30, "192.0.2.3": 25}, nil)
	var pings atomic.Int32
	answer := pingIP
	pingIP = func(ctx context.Context, ip string, count int) ([]time.Duration, int, error) {
		pings.Add(1)
		return answer(ctx, ip, count)
	}
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	l.pick = picked{Key: pickKey(l.set.vpnEnv()), Env: "SERVER_NAMES=NY#1", Name: "NY#1"} // (on the best one: nothing to move to)

	l.probeTick(0) // something plays: the first round after a start runs
	if pings.Load() == 0 {
		t.Errorf("the first round after a start did not run while something plays")
	}
	pings.Store(0)
	for _, ago := range []time.Duration{0, time.Hour, 2*time.Hour + 50*time.Minute} {
		l.mu.Lock()
		l.probeAt, l.probeInUseAt = time.Now().Add(-ago), time.Now().Add(-ago)
		l.mu.Unlock()
		l.probeTick(time.Hour) // (nothing has played for an hour: not what decides it)
		if n := pings.Load(); n != 0 {
			t.Errorf("the last round was %v ago and %d servers were pinged: rounds come every %v", ago, n, probeEvery)
		}
	}
	l.mu.Lock()
	l.probeAt, l.probeInUseAt = time.Now().Add(-probeEvery), time.Now().Add(-probeEvery)
	l.mu.Unlock()
	l.probeTick(0) // a round is due and something plays
	if pings.Load() == 0 {
		t.Errorf("a round is due and something plays, and no server was pinged")
	}
	pings.Store(0)
	l.mu.Lock()
	l.probeAsked, l.probeAt = true, time.Now() // (the page's button, with no round due)
	l.mu.Unlock()
	l.probeTick(0)
	if pings.Load() == 0 {
		t.Errorf("the page asked for a round while something plays and no server was pinged")
	}
}
