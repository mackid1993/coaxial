package main

import (
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A channel is opened at the provider by one request at a time. A request that finds another one opening the
// same channel waits for it, 20 s at most, and is then answered 504: it does not wait for ever.
func TestCovLastOpenChannelGivesUpWaitingForTheOneBeforeIt(t *testing.T) {
	const key = "http://198.51.100.9 /live/u/p/1.m3u8"
	held := make(chan struct{}, 1)
	held <- struct{}{} // (another request is opening this channel)
	mu.Lock()
	locks[key] = held
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		delete(locks, key)
		mu.Unlock()
	})
	began := time.Now()
	s, d, err := openChannel(key, "http://198.51.100.9/live/u/p/1.m3u8", http.Header{}, "", nil)
	var rf *refused
	if s != nil || d != nil || !errors.As(err, &rf) || rf.status != 504 {
		t.Fatalf("a channel someone else is opening: session %v, answer %v, error %v; want a 504 refusal", s, d, err)
	}
	if took := time.Since(began).Seconds(); took < 19 || took > 23 {
		t.Errorf("gave up after %.1f s, want 20", took)
	}
}

// The relay's own reader inside the program has nothing to flush: asking it to sends no answer heading.
func TestCovLastInsideWriterFlushSendsNothing(t *testing.T) {
	w := &insideWriter{h: http.Header{}, ready: make(chan struct{})}
	var fl http.Flusher = w
	fl.Flush()
	select {
	case <-w.ready:
		t.Errorf("a flush with nothing written sent the answer's heading")
	default:
	}
	if w.sent || w.status != 0 {
		t.Errorf("a flush with nothing written set the status to %d", w.status)
	}
}

// A piece of video stops part way and the server answers the ask for the rest with the whole piece again (no
// 206): there is no way to carry on where it stopped, so the player is not sent bytes that do not fit. It gets
// less than the piece, on a broken answer, and asks again by itself.
func TestCovLastPieceStoppedAndTheRestRefused(t *testing.T) {
	const whole = 1 << 20 / 188 * 188
	var asks atomic.Int32
	_, _, base := quietHLS(t, func(path string, n int, w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(path, ".ts") {
			return false
		}
		asks.Add(1)
		w.Header().Set("Content-Type", "video/mp2t")
		if n == 1 {
			w.Header().Set("Content-Length", "1048408")
			w.Write(make([]byte, 1500*188))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return true
		}
		w.Write(make([]byte, 4096)) // (200, not 206: the Range was not honored)
		return true
	})
	_, list, _ := playerGet(t, base, "/live/tv/easy/44.m3u8")
	req, _ := http.NewRequest("GET", base+pieceOf(t, list), nil)
	req.Header.Set("X-Dev", "192.0.2.77")
	done := within(t, secs(pieceWait+6), "the piece")
	resp, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("asking for the piece: %v", err)
	}
	got, n := 0, 0
	buf := make([]byte, 64<<10)
	for err == nil {
		n, err = resp.Body.Read(buf)
		got += n
	}
	resp.Body.Close()
	done()
	if got >= whole {
		t.Errorf("the player was sent %d bytes of a %d byte piece whose rest could not be had", got, whole)
	}
	if got != 1500*188 {
		t.Errorf("the player was sent %d bytes, want the %d the server sent before it stopped", got, 1500*188)
	}
	if n := asks.Load(); n != 2 {
		t.Errorf("the server was asked for the piece %d times, want 2 (once, then once for the rest)", n)
	}
}
