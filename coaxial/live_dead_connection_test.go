package main

import (
	"context"
	"sync"
	"testing"
	"time"
)

// A player alone on a channel whose provider connection answered and then sends no video gives the connection up
// after its own wait for bytes, hangs up and asks again within a moment. Straight at the provider that second
// ask is a new connection, and it plays. Through Coaxial the channel was kept for the 0.4 s a tuning player gets
// (leave: a channel with no video yet counted as "in its first seconds" for good), the second ask was put back
// on the same dead connection, waited there and was answered 504 when that connection was closed.
//
// A connection the provider has not answered yet is another matter: slow and dead cannot be told apart, and the
// player that asks again is kept on the ask in flight, as before.
//
// One stand-in provider, five channels side by side, so the whole test takes the longest player's wait (20 s)
// plus the 3 s the second ask is watched: about 23 s. The players that must be kept on their connection come
// one after another (at 0, 3 and 5 s), each clear of the moments another channel is opened anew: a channel
// opened at a provider ends that provider's channels nobody reads at that moment (a channel change), and a
// player between its hang-up and its second ask reads nothing.
//   - answered, then nothing; the player waits 20 s (the longest wait players were seen to have, and shorter
//     than liveQuiet, so nothing but leave gives the connection up);
//   - answered, then nothing; the player waits 8 s (the shortest);
//   - never answered; the player (from 3 s) waits 8 s: its second ask is on the same connection, the provider
//     asked once;
//   - slow but alive: the provider answers each connection 10 s after it was asked for. A player (from 5 s)
//     that waits 8 s and asks again 0.1 s later has video about 10 s after its first ask, from the one
//     connection. (Given a new connection at each ask, it never plays: every connection is given up 2 s before
//     its answer.)
//   - a provider that answers after 3 s. A player that hangs up after 2 s and asks again at once is on the same
//     tune: the provider is asked once, and the video comes when it answers.
func TestLiveDeadConnectionIsNotHandedBackToAPlayerThatAsksAgain(t *testing.T) {
	p := newTSRealProv(t, 1, 0)
	feed := rpBuild(50, 1000, 27)
	lumps := rpLumps(14, 6, 12, 18, 24, 30)
	cases := []struct {
		what, id, dev string
		plan          rpConn
		from, wait    float64 // when the player comes, and its own wait for bytes
		again         bool    // the second ask must be a new provider connection, with video
	}{
		{"a connection that answered and then sent nothing, given up after 20 s", "71", "192.0.2.151", rpConn{noBytes: true}, 0, 20, true},
		{"a connection that answered and then sent nothing, given up after 8 s", "72", "192.0.2.152", rpConn{noBytes: true}, 0, 8, true},
		{"a connection that was never answered, given up after 8 s", "73", "192.0.2.153", rpConn{noHead: true}, 3, 8, false},
	}
	const slowFrom = 5.0 // when the player of the slow provider comes
	for _, c := range cases {
		p.add(c.id, &rpChannel{feed: feed, lumps: lumps, back: 8, conns: []rpConn{c.plan}})
	}
	p.add("74", &rpChannel{feed: feed, lumps: lumps, back: 8, conns: []rpConn{{headAt: 3}}})
	p.add("75", &rpChannel{feed: feed, lumps: lumps, back: 8, conns: []rpConn{{headAt: slowFrom + 10}, {headAt: slowFrom + 18.1}}})
	base := rpFront(t, p, "ts", "")
	var wg sync.WaitGroup
	for _, c := range cases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := "/live/tv/easy/" + c.id + ".ts"
			time.Sleep(time.Until(p.start.Add(secs(c.from))))
			ctx1, hangUp := context.WithTimeout(context.Background(), secs(c.wait))
			defer hangUp()
			first := rpRead(ctx1, p, base, c.dev, path, 0, 0)
			rpWaitAll(first)
			if n := len(first.bytes()); n != 0 {
				t.Errorf("%s: the first connection got %d bytes, want none (the stand-in is quiet)", c.what, n)
				return
			}
			time.Sleep(100 * time.Millisecond) // (the player asks again within a moment of hanging up)
			ctx2, stop := context.WithCancel(context.Background())
			defer stop()
			again := rpRead(ctx2, p, base, c.dev, path, 0, 0)
			time.Sleep(3 * time.Second)
			asked, got := p.asked(c.id), len(again.bytes())
			again.mu.Lock()
			status := again.status
			again.mu.Unlock()
			stop()
			rpWaitAll(again)
			t.Logf("%s: 3 s after the player asked again the provider had been asked %d time(s), and the player had status %d (0: no answer yet) and %d bytes",
				c.what, asked, status, got)
			if !c.again {
				if asked != 1 {
					t.Errorf("%s: 3 s after the player asked again the provider had been asked %d times, want once: an ask the provider has not answered yet is kept for the player that asks again", c.what, asked)
				}
				return
			}
			if asked != 2 {
				t.Errorf("%s: 3 s after the player asked again the provider had been asked %d time(s), want 2: the second ask was put back on the connection that had sent nothing", c.what, asked)
			}
			if status != 200 || got == 0 {
				t.Errorf("%s: 3 s after the player asked again it had status %d and %d bytes, want 200 with video", c.what, status, got)
			}
		}()
	}
	wg.Add(1)
	go func() { // the same tune carrying on is not a dead connection
		defer wg.Done()
		const path, dev = "/live/tv/easy/74.ts", "192.0.2.154"
		ctx1, hangUp := context.WithTimeout(context.Background(), 2*time.Second)
		defer hangUp()
		rpWaitAll(rpRead(ctx1, p, base, dev, path, 0, 0))
		time.Sleep(100 * time.Millisecond)
		ctx2, stop := context.WithCancel(context.Background())
		defer stop()
		again := rpRead(ctx2, p, base, dev, path, 0, 0)
		time.Sleep(time.Until(p.start.Add(5 * time.Second))) // (the provider answers at 3 s)
		asked, got := p.asked("74"), len(again.bytes())
		stop()
		rpWaitAll(again)
		if asked != 1 {
			t.Errorf("a player that hung up 2 s into a tune and asked again at once had the provider asked %d times, want once: a provider slow to answer is still the same tune", asked)
		}
		if got == 0 {
			t.Errorf("a player that hung up 2 s into a tune and asked again at once had no video 2 s after the provider answered")
		}
	}()
	wg.Add(1)
	go func() { // slow but alive: every connection is answered 10 s after it was asked for
		defer wg.Done()
		const path, dev = "/live/tv/easy/75.ts", "192.0.2.155"
		time.Sleep(time.Until(p.start.Add(secs(slowFrom))))
		video := -1.0
		for ask := 1; ask <= 2 && video < 0; ask++ { // (two asks show it: the second is the same connection or a new one)
			ctx, hangUp := context.WithTimeout(context.Background(), 8*time.Second)
			rd := rpRead(ctx, p, base, dev, path, 0, 0)
			for ctx.Err() == nil && video < 0 {
				time.Sleep(20 * time.Millisecond)
				rd.mu.Lock()
				if len(rd.t) > 0 {
					video = rd.t[0] - slowFrom
				}
				rd.mu.Unlock()
			}
			hangUp()
			rpWaitAll(rd)
			time.Sleep(100 * time.Millisecond)
		}
		asked := p.asked("75")
		t.Logf("a provider that answers each connection after 10 s, a player that waits 8 s and asks again: first video %.1f s after its first ask (-1: none in two asks), the provider asked %d time(s)", video, asked)
		if asked != 1 {
			t.Errorf("a provider that answers after 10 s was asked %d times by a player that waits 8 s and asks again, want once: the ask in flight was given up before its answer", asked)
		}
		if video < 0 || video > 12 {
			t.Errorf("a provider that answers after 10 s: the player that waits 8 s and asks again had its first video after %.1f s (-1: none in two asks), want after about 10 s", video)
		}
	}()
	wg.Wait()
}
