package main

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// relay-proxy branch: two players on one channel share one provider connection. The second joins the channel
// the ReverseProxy opened and starts on a PAT; when the first hangs up the second keeps playing, and the
// provider connection ends when the second hangs up.
func TestProxyLiveSharedChannel(t *testing.T) {
	var conns, open atomic.Int64
	pkt := func(i int) []byte {
		p := make([]byte, 188)
		p[0] = 0x47
		if i%20 == 0 { // a PAT
			p[1], p[2], p[3] = 0x40, 0x00, 0x10
			for j := 4; j < 188; j++ {
				p[j] = 0xff
			}
			return p
		}
		p[1], p[2], p[3] = 0x01, 0x00, 0x10
		for j := 4; j < 188; j++ {
			p[j] = byte(i + j)
		}
		return p
	}
	prov := newFakeProv(t, true, func(_ *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/live/realU/realP/7.ts" {
			return false
		}
		conns.Add(1)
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
	_, addr := advFront(t, prov, "ts", advanced{})
	play := func(dev string) (*http.Response, error) {
		req, _ := http.NewRequest("GET", addr+"/live/tv/easy/7.ts", nil)
		req.Header.Set("X-Dev", dev)
		return http.DefaultClient.Do(req)
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(); {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	first, err := play("192.0.2.10")
	if err != nil || first.StatusCode != 200 {
		t.Fatalf("first player: %v %v", err, first)
	}
	buf := make([]byte, 188*50)
	if _, err := io.ReadFull(first.Body, buf); err != nil {
		t.Fatal(err)
	}
	second, err := play("192.0.2.11")
	if err != nil || second.StatusCode != 200 {
		t.Fatalf("second player: %v %v", err, second)
	}
	head := make([]byte, 188)
	if _, err := io.ReadFull(second.Body, head); err != nil {
		t.Fatal(err)
	}
	if head[0] != 0x47 || head[1] != 0x40 || head[2] != 0x00 {
		t.Fatalf("second player starts on % x, want a PAT", head[:4])
	}
	if n := conns.Load(); n != 1 {
		t.Fatalf("provider connections: %d, want 1 shared", n)
	}
	first.Body.Close()
	time.Sleep(300 * time.Millisecond)
	if _, err := io.ReadFull(second.Body, buf); err != nil {
		t.Fatalf("second player after the first left: %v", err)
	}
	if conns.Load() != 1 || open.Load() != 1 {
		t.Fatalf("after the first left: %d connections, %d open; want 1 and 1", conns.Load(), open.Load())
	}
	second.Body.Close()
	waitFor("the provider connection to close", func() bool { return open.Load() == 0 })
	if n := conns.Load(); n != 1 {
		t.Fatalf("provider connections: %d, want 1", n)
	}
}
