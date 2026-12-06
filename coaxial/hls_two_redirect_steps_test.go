package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A provider sends a live HLS channel on in two steps: its address, then a second address for the channel, which
// opens a new session every time it is asked and ends the one before. A player straight at the provider follows
// both once and then reloads the playlist where it really is: one session. Coaxial remembered only the first
// step and asked it again at every reload, so every reload opened a new session at the provider.
func TestFixTwoRedirectStepsOpenOneSession(t *testing.T) {
	const list = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:4,\nseg10.ts\n#EXTINF:4,\nseg11.ts\n"
	var opens atomic.Int32
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		p := r.URL.Path
		switch {
		case p == "/live/realU/realP/100.m3u8": // step one
			http.Redirect(w, r, "/lb/100.m3u8", 302)
			return true
		case p == "/lb/100.m3u8": // step two: a new session, every time it is asked
			http.Redirect(w, r, fmt.Sprintf("/hlsr/two%d/index.m3u8", opens.Add(1)), 302)
			return true
		case strings.HasPrefix(p, "/hlsr/"):
			tok := strings.Split(p, "/")[2]
			if tok != fmt.Sprintf("two%d", opens.Load()) {
				w.WriteHeader(403) // the session before the newest is over
				return true
			}
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, strings.ReplaceAll(list, "seg", tok+"_seg"))
			return true
		}
		return false
	})
	_, base := limFront(t, prov, "hls", "", advanced{})
	look := func(dev, path, how string) {
		t.Helper()
		status, text, _, _ := tsHLSGet(t, dev, base+path)
		if status != 200 || !strings.Contains(string(text), "two1_seg10.ts") {
			t.Fatalf("%s: status %d, %q; want the playlist of the first session", how, status, text)
		}
	}
	look("192.0.2.60", "/live/tv/easy/100.m3u8", "the first device's tune")
	for i := 1; i <= 5; i++ {
		time.Sleep(100 * time.Millisecond)
		look("192.0.2.60", "/__ch/live/tv/easy/100.m3u8/__index.m3u8", fmt.Sprintf("reload %d", i))
	}
	look("192.0.2.61", "/live/tv/easy/100.m3u8", "a second device's tune")
	if n := opens.Load(); n != 1 {
		t.Errorf("%d sessions were opened at the provider; a player straight at it opens 1", n)
	}
	for _, hop := range []string{"/live/realU/realP/100.m3u8", "/lb/100.m3u8"} {
		if n := prov.count(prov.hits, hop); n != 1 {
			t.Errorf("the provider was asked for %s %d times, want once", strings.ReplaceAll(hop, "realU/realP", "<login>"), n)
		}
	}
}
