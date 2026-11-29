package main

import (
	"context"
	"math"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The provider ends a channel two devices are on: both connections end with it and the provider is not asked
// again. Coaxial is a proxy, not a player: it does not ask in a player's place. Then each player asks again by
// itself, as it does straight at a provider: the first one back opens the channel anew, the second joins that.
func TestLiveProviderEndsEveryReaderIsLetGo(t *testing.T) {
	fd := syntheticFeed()
	fd.late = lateFor(t)
	start := time.Now()
	var asked atomic.Int32
	prov := httptest.NewServer(leadProvider(fd, start, 7, &asked)) // (the first connection is dropped in the lump at 8 s)
	defer func() { prov.CloseClientConnections(); prov.Close() }()
	f := newFront(provider{Name: "Ends", URL: prov.URL, User: "realU", Password: "realP", Port: "18634", LiveTV: "ts"},
		player{User: "tv", Password: "easy"})
	srv := httptest.NewServer(f)
	defer func() {
		whereIfFailed(t)
		srv.CloseClientConnections()
		srv.Close()
		mu.Lock()
		for _, ch := range channels {
			if ch.provider == f.base {
				ch.drop()
			}
		}
		mu.Unlock()
	}()
	url := srv.URL + "/live/tv/easy/7.ts"
	both := func(wait float64) (views [2]*leadView, ended [2]float64) {
		ctx, cancel := context.WithTimeout(context.Background(), secs(wait))
		defer cancel()
		var wg sync.WaitGroup
		for k := range views {
			views[k] = &leadView{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(secs(float64(k) * 2)) // (the second device comes 2 s after the first)
				watch(ctx, t, url, start, views[k])
				ended[k] = time.Since(start).Seconds()
			}()
		}
		wg.Wait()
		return
	}

	views, ended := both(30)
	for k, v := range views {
		who := []string{"the first device", "the device that joined 2 s later"}[k]
		if len(v.t) == 0 {
			t.Errorf("%s was sent no video before the provider ended the channel", who)
		}
		if ended[k] > 14 {
			t.Errorf("%s was still connected %.1f s in; the provider ended the channel at about 8 s", who, ended[k])
		}
	}
	if d := math.Abs(ended[0] - ended[1]); d > 1 {
		t.Errorf("the two devices were let go %.1f s apart, want together", d)
	}
	time.Sleep(1500 * time.Millisecond)
	if n := asked.Load(); n != 1 {
		t.Fatalf("the provider was asked %d times with nobody asking, want 1: a channel the provider ends is not asked for again", n)
	}

	// Both players ask again, 2 s apart, and watch for a few seconds.
	views, _ = both(7)
	for k, v := range views {
		if len(v.t) == 0 {
			t.Errorf("device %d asked again and was sent no video", k+1)
		}
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("the provider was asked %d times in all, want 2: once at first, once when the first player came back; the second player shares that", n)
	}
}
