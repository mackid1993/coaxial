package main

import (
	"bytes"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// relay-proxy branch: a provider that answers a live channel with a 302 to a stream server. The player must
// get the stream server's bytes unchanged from the first byte, never see the 302, and the connection to the
// stream server must end when the player hangs up.
func TestProxyLiveFollowsRedirectAndEnds(t *testing.T) {
	var open, asked atomic.Int64
	pkt := func(i int) []byte {
		p := make([]byte, 188)
		p[0] = 0x47
		for j := 1; j < 188; j++ {
			p[j] = byte(i + j)
		}
		return p
	}
	stream := newFakeProv(t, true, func(_ *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		open.Add(1)
		defer open.Add(-1)
		w.Header().Set("Content-Type", "video/mp2t")
		w.WriteHeader(200)
		for i := 0; ; i++ {
			if _, err := w.Write(pkt(i)); err != nil {
				return true
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return true
			case <-time.After(time.Millisecond):
			}
		}
	})
	prov := newFakeProv(t, true, func(_ *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/live/realU/realP/7.ts" {
			asked.Add(1)
			http.Redirect(w, r, stream.srv.URL+"/play/token/7.ts", http.StatusFound)
			return true
		}
		return false
	})
	_, addr := advFront(t, prov, "ts", advanced{})
	req, _ := http.NewRequest("GET", addr+"/live/tv/easy/7.ts", nil)
	req.Header.Set("X-Dev", "192.0.2.10")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("player got %d (Location %q), want 200 with video", resp.StatusCode, resp.Header.Get("Location"))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "video/mp2t" {
		t.Fatalf("content type %q", ct)
	}
	got := make([]byte, 188*200)
	if _, err := io.ReadFull(resp.Body, got); err != nil {
		t.Fatal(err)
	}
	var want []byte
	for i := 0; i < 200; i++ {
		want = append(want, pkt(i)...)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("the player's bytes differ from the stream server's")
	}
	if open.Load() != 1 || asked.Load() != 1 {
		t.Fatalf("stream connections open %d, provider asked %d; want 1 and 1", open.Load(), asked.Load())
	}
	mu.Lock()
	playing := len(playingRows())
	mu.Unlock()
	if playing != 1 {
		t.Fatalf("%d entries on the status page's list, want 1", playing)
	}
	resp.Body.Close()
	deadline := time.Now().Add(3 * time.Second)
	for open.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if open.Load() != 0 {
		t.Fatal("the stream server's connection stayed open after the player hung up")
	}
	for time.Now().Before(deadline) {
		mu.Lock()
		n := allReaders()
		mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the stream's entry stayed after the player hung up")
}

// playingRows: the readers the status page lists (mu held).
func playingRows() (out []string) {
	for _, c := range channels {
		for rd := range c.readers {
			out = append(out, rd.who)
		}
	}
	return
}
