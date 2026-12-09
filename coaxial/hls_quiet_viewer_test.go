package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// qvProv: a provider whose live channels are HLS (sent on to a session playlist with 4 s pieces) and MPEG-TS
// (the stand-in's own), with catch-up files. slow: the session playlist takes this long to answer.
func qvProv(t *testing.T, slow *atomic.Int64) *fakeProv {
	var seq atomic.Int64
	return newFakeProv(t, true, func(_ *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/live/realU/realP/") && strings.HasSuffix(p, ".m3u8"):
			w.Header().Set("Access-Control-Allow-Origin", "*")
			http.Redirect(w, r, "/hlsr/tok"+channelID(p)+"/index.m3u8", 302)
		case strings.HasPrefix(p, "/hlsr/") && strings.HasSuffix(p, ".m3u8"):
			if slow != nil && slow.Load() > 0 {
				select {
				case <-time.After(time.Duration(slow.Load())):
				case <-r.Context().Done():
					return true
				}
			}
			n := seq.Add(1)
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:4,\np%d.ts\n#EXTINF:4,\np%d.ts\n", n, n, n+1)
		case strings.HasPrefix(p, "/timeshift/realU/realP/"):
			w.Header().Set("Content-Type", "video/mp2t")
			w.Header().Set("Content-Length", "188000")
			if r.Method == "GET" {
				w.Write(make([]byte, 188000))
			}
		default:
			return false
		}
		return true
	})
}

func qvDo(t *testing.T, method, base, dev, path string, hdr ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, nil)
	req.Header.Set("X-Dev", dev)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s %s: %v", method, dev, path, err)
	}
	return resp
}

// qvAge: this provider's HLS sessions were played on for watched seconds, then nothing was asked of them for
// secs seconds.
func qvAge(f *front, secs float64, watched ...float64) {
	mu.Lock()
	for k, s := range sessions {
		if strings.HasPrefix(k, f.base+" ") {
			s.used -= secs
			s.opened -= secs
			for _, w := range watched {
				s.opened -= w
			}
			for d := range s.who {
				s.who[d] -= secs
			}
		}
	}
	mu.Unlock()
}

const qvList = "/__ch/live/tv/easy/7.m3u8/__index.m3u8"
const qvCatchUp = "/timeshift/tv/easy/60/2026-01-01:10-00/7.ts"

// Another device's HEAD and GET of catch-up of a channel on which only a left HLS
// session (nobody asked for 13 s) remains.
func TestHeadAndGetAgreeOnALeftHLSSession(t *testing.T) {
	prov := qvProv(t, nil)
	f, base := limFront(t, prov, "ts", "5", advanced{OnePerChannel: true})
	const a, b = "192.0.2.201", "192.0.2.202"
	if st, _, _, _ := tsHLSGet(t, a, base+"/live/tv/easy/7.m3u8"); st != 200 {
		t.Fatalf("tune: %d", st)
	}
	qvAge(f, 13)
	h := qvDo(t, "HEAD", base, b, qvCatchUp)
	h.Body.Close()
	g := qvDo(t, "GET", base, b, qvCatchUp)
	g.Body.Close()
	if h.StatusCode != g.StatusCode || g.StatusCode != 200 {
		t.Errorf("another device's HEAD of catch-up of a channel only a left HLS session is on: %d; its GET right after: %d", h.StatusCode, g.StatusCode)
	}
}

// A real HLS viewer whose player asked nothing for 13 s (paused with a full buffer, or its network
// stood still), and another device that asks for the channel in another form meanwhile.
func TestQuietHLSViewerKeepsItsChannel(t *testing.T) {
	for _, c := range []struct{ mode, other string }{{"hls", qvCatchUp}, {"ts", "/live/tv/easy/7.ts"}} {
		prov := qvProv(t, nil)
		f, base := limFront(t, prov, c.mode, "5", advanced{OnePerChannel: true})
		const a, b = "192.0.2.211", "192.0.2.212"
		if st, _, _, _ := tsHLSGet(t, a, base+"/live/tv/easy/7.m3u8"); st != 200 {
			t.Fatalf("tune: %d", st)
		}
		for i := 0; i < 3; i++ { // it plays: reloads, and reads a piece
			r := qvDo(t, "GET", base, a, qvList)
			if r.StatusCode != 200 {
				t.Fatalf("reload: %d", r.StatusCode)
			}
			r.Body.Close()
			time.Sleep(100 * time.Millisecond)
		}
		qvAge(f, 13, 60) // (it watched for a minute first)
		o := qvDo(t, "GET", base, b, c.other)
		ost := o.StatusCode
		o.Body.Close() // (the catch-up read is short; the live one is left by the test's cleanup)
		var keep *http.Response
		if c.other != qvCatchUp {
			keep = ask(t, base, b, c.other) // (the other device stays on it)
			defer keep.Body.Close()
		}
		r := qvDo(t, "GET", base, a, qvList)
		text := body(r)
		t.Logf("provider set to %s: the other device's ask of %s: %d; the viewer's next reload: %d %q", c.mode, c.other, ost, r.StatusCode, strings.SplitN(text, "\n", 2)[0])
		if ost == 200 && r.StatusCode != 200 {
			t.Errorf("provider set to %s: the viewer's session was ended for another device (%d) and its own next reload was answered %d", c.mode, ost, r.StatusCode)
		}
	}
}

// A HEAD of a live channel's HLS address from a player in a web page is answered here, and still carries
// the header that lets the page read it, as the redirect its GET gets does.
func TestHEADOfLivePlaylistFromAWebPage(t *testing.T) {
	prov := qvProv(t, nil)
	_, base := limFront(t, prov, "hls", "", advanced{})
	r := qvDo(t, "HEAD", base, "192.0.2.231", "/live/tv/easy/7.m3u8", "Origin", "http://page.example")
	r.Body.Close()
	if r.StatusCode != 200 || r.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("HEAD from a web page: %d, Access-Control-Allow-Origin %q, want 200 and \"*\"", r.StatusCode, r.Header.Get("Access-Control-Allow-Origin"))
	}
}
