package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A ping round nobody asked for gives way as soon as anything starts to play (rule 1): its pings stop, and what
// it measured is not kept (unanswered pings cut short are not loss). On Dec 7 a round of 257 servers, 60 pings
// each, ran for 24 s across two channel changes. The page's button still runs a round through playback.
func TestProbeRoundGivesWayToPlayback(t *testing.T) {
	fakePings(t, nil, nil) // (no gluetun firewall to open in a test; pingIP is replaced below)
	var stopped, pinged atomic.Int32
	oldPing, oldMay, oldCheck := pingIP, roundMayGoOn, roundCheck
	t.Cleanup(func() { pingIP, roundMayGoOn, roundCheck = oldPing, oldMay, oldCheck })
	pingIP = func(ctx context.Context, ip string, count int) ([]time.Duration, int, error) {
		pinged.Add(1)
		select {
		case <-ctx.Done(): // (a real round: 60 pings, about 21 s)
			stopped.Add(1)
			return nil, 0, ctx.Err()
		case <-time.After(5 * time.Second):
			return []time.Duration{5 * time.Millisecond}, count, nil
		}
	}
	roundCheck = 20 * time.Millisecond
	var checks atomic.Int32
	roundMayGoOn = func() bool { return checks.Add(1) < 3 } // something starts to play about 40 ms in

	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	began := time.Now()
	l.probeTick(quietSpell) // a round is due and nothing has played for a quiet spell
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the round went on for %v after something started to play", took)
	}
	l.mu.Lock()
	at, list, halted := l.probeAt, l.probeList, l.probeHalted
	l.mu.Unlock()
	if pinged.Load() == 0 || stopped.Load() != pinged.Load() {
		t.Errorf("%d servers pinged, %d stopped; want every one stopped", pinged.Load(), stopped.Load())
	}
	if !at.IsZero() || list != nil || !halted {
		t.Errorf("a round cut short was kept: at %v, %d servers listed, halted %v", at, len(list), halted)
	}

	// The page's button: playing does not stop it.
	pinged.Store(0)
	stopped.Store(0)
	pingIP = func(ctx context.Context, ip string, count int) ([]time.Duration, int, error) {
		pinged.Add(1)
		return []time.Duration{5 * time.Millisecond}, count, nil
	}
	roundMayGoOn = func() bool { return false } // something plays all along
	l.mu.Lock()
	l.probeAsked = true
	l.mu.Unlock()
	l.probeTick(0)
	l.mu.Lock()
	at, n := l.probeAt, len(l.probeList)
	l.mu.Unlock()
	if at.IsZero() || n == 0 || pinged.Load() == 0 {
		t.Errorf("the page asked for a round while something plays: pinged %d, kept %v (%d servers)", pinged.Load(), !at.IsZero(), n)
	}
}
