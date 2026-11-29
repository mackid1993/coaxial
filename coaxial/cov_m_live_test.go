package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// cvmPackets: n MPEG-TS packets of a stream that is not a program table.
func cvmPackets(n int) []byte {
	return bytes.Repeat(append([]byte{0x47, 0x01, 0x00, 0x10}, bytes.Repeat([]byte{0xa5}, 184)...), n)
}

// cvmReaders: the readers on the channels of this provider now.
func cvmReaders(f *front) (out []*reader) {
	mu.Lock()
	defer mu.Unlock()
	for _, ch := range channels {
		if ch.provider == f.base {
			for rd := range ch.readers {
				out = append(out, rd)
			}
		}
	}
	return
}

// A recorder asking for MPEG-TS on a provider set to HLS, with a query on its address: the query goes along to
// the provider's playlist, and the recorder is sent the provider's pieces.
func TestCovMBridgeKeepsTheQuery(t *testing.T) {
	piece := cvmPackets(2000)
	cdn := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/hlsr/tok51/index.m3u8":
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:4,\np1.ts\n")
		case "/hlsr/tok51/p1.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			http.ServeContent(w, r, "p1.ts", time.Time{}, bytes.NewReader(piece))
		default:
			return false
		}
		return true
	})
	var qmu sync.Mutex
	var queries []string
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/live/realU/realP/51.m3u8" {
			return false
		}
		qmu.Lock()
		queries = append(queries, r.URL.RawQuery)
		qmu.Unlock()
		http.Redirect(w, r, cdn.srv.URL+"/hlsr/tok51/index.m3u8", 302)
		return true
	})
	_, base := limFront(t, prov, "hls", "", advanced{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/live/tv/easy/51.ts?token=abc", nil)
	req.Header.Set("X-Dev", "192.0.2.9")
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatalf("the recorder got no answer: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("the recorder was answered %d", resp.StatusCode)
	}
	got := make([]byte, len(piece))
	if n, err := io.ReadFull(resp.Body, got); err != nil {
		t.Fatalf("the recorder was sent %d bytes of the piece, want %d: %v", n, len(piece), err)
	}
	if !bytes.Equal(got, piece) {
		t.Errorf("the piece the recorder was sent is not the provider's")
	}
	qmu.Lock()
	defer qmu.Unlock()
	if len(queries) == 0 || queries[0] != "token=abc" {
		t.Errorf("the provider's playlist was asked for with the queries %q, want token=abc", queries)
	}
}

// Two devices ask for a channel in the same moment, while the provider is still given time to see an earlier
// hang-up: one opens it, the other finds it open after the wait and joins. One provider connection.
func TestCovMSecondAskDuringTheWaitJoins(t *testing.T) {
	fp := newFakeProv(t, false, nil)
	f, base := advFront(t, fp, "ts", advanced{})
	b := captureLog(t)
	mu.Lock()
	lastDrop[f.base] = mono() + 0.3 // (a stream of this provider was let go just now)
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); delete(lastDrop, f.base); mu.Unlock() })
	var wg sync.WaitGroup
	got := make([]*http.Response, 2)
	for i, dev := range []string{"192.0.2.1", "192.0.2.2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("GET", base+"/live/tv/easy/61.ts", nil)
			req.Header.Set("X-Dev", dev)
			resp, err := devClient.Do(req)
			if err == nil && resp.StatusCode == 200 {
				_, err = io.ReadFull(resp.Body, make([]byte, 4096))
			}
			if err != nil {
				t.Errorf("%s: %v", dev, err)
				return
			}
			got[i] = resp
		}()
	}
	wg.Wait()
	for i, r := range got {
		if r == nil || r.StatusCode != 200 {
			t.Fatalf("device %d was not sent the channel: %+v", i+1, r)
		}
		defer r.Body.Close()
	}
	if n := fp.count(fp.hits, "/live/realU/realP/61.ts"); n != 1 {
		t.Errorf("the provider was asked for the channel %d times, want once", n)
	}
	if n := fp.count(fp.most, ""); n != 1 {
		t.Errorf("%d provider streams were open at once, want 1", n)
	}
	logSoon(b, func(log string) bool { return len(linesWith(log, "joined channel 61")) > 0 })
	started, joined := linesWith(b.String(), "started channel 61"), linesWith(b.String(), "joined channel 61")
	if len(started) != 1 || len(joined) != 1 {
		t.Errorf("the log has %d devices starting the channel and %d joining it, want 1 and 1", len(started), len(joined))
	}
}

// With every reader's place taken, a new channel is turned down in plain words and not left open.
func TestCovMTooManyReaders(t *testing.T) {
	fp := newFakeProv(t, false, nil)
	f, base := advFront(t, fp, "ts", advanced{})
	mu.Lock()
	full := &channel{key: "cvm full house", provider: "cvm full house", readers: map[*reader]bool{}, done: true}
	for i := 0; i < readersMax; i++ {
		full.readers[&reader{}] = true
	}
	channels[full.key] = full
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); delete(channels, full.key); mu.Unlock() })

	resp := ask(t, base, "192.0.2.1", "/live/tv/easy/62.ts")
	if text := body(resp); resp.StatusCode != 503 || text != "Too many readers at once.\n" {
		t.Errorf("the reader over the most served at once was answered %d %q", resp.StatusCode, text)
	}
	mu.Lock()
	left := 0
	for _, ch := range channels {
		if ch.provider == f.base {
			left++
		}
	}
	mu.Unlock()
	if left != 0 {
		t.Errorf("the channel opened for the reader that was turned down is still open")
	}
	eventually(t, func() bool { return fp.count(fp.open, "") == 0 }, "the provider's stream closing")
}

// cvmStalled: a provider whose channels answer nothing until the request is given up.
func cvmStalled(t *testing.T) *fakeProv {
	return newFakeProv(t, false, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/live/") {
			return false
		}
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
		return true
	})
}

// A player that hangs up before the provider sent anything gets nothing, and the log says so.
func TestCovMPlayerHangsUpBeforeAnyVideo(t *testing.T) {
	fp := cvmStalled(t)
	f, base := advFront(t, fp, "ts", advanced{})
	b := captureLog(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/live/tv/easy/63.ts", nil)
	req.Header.Set("X-Dev", "192.0.2.1")
	if resp, err := devClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatalf("the player was answered %d by a channel that sent nothing", resp.StatusCode)
	}
	logSoon(b, func(log string) bool { return len(linesWith(log, "before any video", "63")) > 0 })
	if got := linesWith(b.String(), "a reader left after 0 s, before any video: the player hung up (0 still on its channel)"); len(got) != 1 {
		t.Errorf("the log says %d times that the reader left before any video, want once:\n%s", len(got), strings.Join(linesWith(b.String(), "reader"), "\n"))
	}
	eventually(t, func() bool { return fp.count(fp.open, "") == 0 && len(cvmReaders(f)) == 0 }, "the channel being let go")
}

// On an account with one connection, a device waiting for a channel that has sent nothing yet asks for another
// channel: the first one is let go to make room, and its request is answered 504.
func TestCovMChannelLetGoBeforeItsFirstVideo(t *testing.T) {
	fp := newFakeProv(t, false, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/live/realU/realP/64.ts" {
			return false
		}
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
		return true
	})
	_, base := limFront(t, fp, "ts", "1", advanced{})
	type result struct {
		status int
		text   string
	}
	first := make(chan result, 1)
	go func() {
		req, _ := http.NewRequest("GET", base+"/live/tv/easy/64.ts", nil)
		req.Header.Set("X-Dev", "192.0.2.1")
		resp, err := devClient.Do(req)
		if err != nil {
			first <- result{-1, err.Error()}
			return
		}
		first <- result{resp.StatusCode, body(resp)}
	}()
	eventually(t, func() bool { return fp.count(fp.hits, "/live/realU/realP/64.ts") == 1 }, "the provider being asked for the first channel")
	second := ask(t, base, "192.0.2.1", "/live/tv/easy/65.ts")
	defer second.Body.Close()
	if second.StatusCode != 200 {
		t.Fatalf("the device's next channel was answered %d", second.StatusCode)
	}
	select {
	case r := <-first:
		if r.status != 504 || r.text != "" {
			t.Errorf("the request for the channel that was let go was answered %d %q, want 504 and nothing", r.status, r.text)
		}
	case <-time.After(5 * time.Second):
		t.Errorf("the request for the channel that was let go was left waiting")
	}
	if n := fp.count(fp.most, ""); n != 1 {
		t.Errorf("the next channel's video was open at the provider %d times at once, want 1", n)
	}
}

// A provider that answers a channel with a status that is neither video nor an error: the player gets 502.
func TestCovMProviderAnswersNoVideoAndNoError(t *testing.T) {
	fp := newFakeProv(t, false, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/live/realU/realP/66.ts" {
			return false
		}
		w.WriteHeader(204)
		return true
	})
	_, base := advFront(t, fp, "ts", advanced{})
	b := captureLog(t)
	resp := ask(t, base, "192.0.2.1", "/live/tv/easy/66.ts")
	if text := body(resp); resp.StatusCode != 502 || text != "" {
		t.Errorf("the player was answered %d %q, want 502 and nothing", resp.StatusCode, text)
	}
	logSoon(b, func(log string) bool { return len(linesWith(log, "a channel could not be opened", "66")) > 0 })
	if got := linesWith(b.String(), "a channel could not be opened; the player is told why", "204"); len(got) != 1 {
		t.Errorf("the log names the provider's 204 %d times, want once", len(got))
	}
}

// cvmTwoLumps: a provider that sends a channel's first video, then more only when told to.
func cvmTwoLumps(t *testing.T, more chan struct{}) *fakeProv {
	return newFakeProv(t, false, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/live/") {
			return false
		}
		w.Header().Set("Content-Type", "video/mp2t")
		w.Write(cvmPackets(100))
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				return true
			case <-more:
				if _, err := w.Write(cvmPackets(100)); err != nil {
					return true
				}
				w.(http.Flusher).Flush()
			}
		}
	})
}

// A reader that is disconnected for being too slow while it waits for the next video: its connection is cut
// at once, and the channel, with nobody left on it, is let go.
func TestCovMDroppedReaderIsCutWhileItWaits(t *testing.T) {
	fp := cvmTwoLumps(t, make(chan struct{}))
	f, base := advFront(t, fp, "ts", advanced{})
	resp := ask(t, base, "192.0.2.1", "/live/tv/easy/67.ts")
	if resp.StatusCode != 200 {
		t.Fatalf("the player was answered %d", resp.StatusCode)
	}
	rest := make(chan int, 1)
	go func() { n, _ := io.Copy(io.Discard, resp.Body); rest <- int(n) }()
	var rds []*reader
	eventually(t, func() bool { // (all of the first lump has gone out: the reader waits for more)
		rds = cvmReaders(f)
		return len(rds) == 1 && rds[0].written.Load() == int64(100*188)
	}, "the first video going out")
	mu.Lock()
	rds[0].end(true)
	mu.Unlock()
	select {
	case n := <-rest:
		if n+4096 != 100*188 {
			t.Errorf("the player read %d bytes in all, want the %d sent before it was cut", n+4096, 100*188)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("the dropped reader's connection was left open")
	}
	eventually(t, func() bool { return fp.count(fp.open, "") == 0 && len(cvmReaders(f)) == 0 }, "the channel being let go")
}

// cvmBrokenLine: a player's connection on which no send gets through, while the player has not hung up.
type cvmBrokenLine struct {
	h      http.Header
	status int
}

func (w *cvmBrokenLine) Header() http.Header       { return w.h }
func (w *cvmBrokenLine) WriteHeader(s int)         { w.status = s }
func (w *cvmBrokenLine) Write([]byte) (int, error) { return 0, errors.New("the line is broken") }

// A send that fails while the player's request still stands: the reader leaves, the channel is let go, and
// the log says the line to the player broke (not that the player hung up).
func TestCovMLineToThePlayerBreaks(t *testing.T) {
	fp := newFakeProv(t, false, nil)
	f, _ := advFront(t, fp, "ts", advanced{})
	b := captureLog(t)
	w := &cvmBrokenLine{h: http.Header{}}
	r := httptest.NewRequest("GET", "/live/tv/easy/68.ts", nil)
	over := make(chan struct{})
	go func() {
		defer close(over)
		live(w, r, &route{f: f, uri: "/live/realU/realP/68.ts", orig: "/live/tv/easy/68.ts", client: "192.0.2.1"}, "/ts")
	}()
	select {
	case <-over:
	case <-time.After(5 * time.Second):
		t.Fatalf("the reader stayed on after a send to it failed")
	}
	if w.status != 200 || w.h.Get("Content-Type") != "video/mp2t" {
		t.Errorf("the answer began with %d %q, want 200 video/mp2t", w.status, w.h.Get("Content-Type"))
	}
	if got := linesWith(b.String(), "192.0.2.1 left channel 68 after", "0.0 MB sent: the line to the player broke (0 still on it)"); len(got) != 1 {
		t.Errorf("the log says %d times that the line to the player broke, want once:\n%s", len(got), strings.Join(linesWith(b.String(), "channel 68"), "\n"))
	}
	eventually(t, func() bool { return len(cvmReaders(f)) == 0 && fp.count(fp.open, "") == 0 }, "the channel being let go")
}
