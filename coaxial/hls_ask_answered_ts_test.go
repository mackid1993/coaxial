package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// fxbAns: what one ask got.
type fxbAns struct {
	status    int
	loc, kind string
	h         http.Header
	body      []byte
	took      time.Duration
}

// fxbGet: one ask by device dev, as a player makes it, following nothing. Up to want bytes of the answer are
// read, then it is let go. No answer within the limit fails the test.
func fxbGet(t *testing.T, base, dev, path string, limit time.Duration, want int) fxbAns {
	t.Helper()
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+path, nil)
	req.Header.Set("X-Dev", dev)
	resp, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("%s: no answer in %.1f s: %v", path, time.Since(began).Seconds(), err)
	}
	defer resp.Body.Close()
	a := fxbAns{status: resp.StatusCode, loc: resp.Header.Get("Location"), kind: resp.Header.Get("Content-Type"), h: resp.Header}
	a.took = time.Since(began)
	if want > 0 {
		a.body = make([]byte, want)
		n, _ := io.ReadFull(resp.Body, a.body)
		a.body = a.body[:n]
	}
	return a
}

// fxbIsTS: data is whole MPEG-TS packets from its first byte on.
func fxbIsTS(data []byte) bool {
	if len(data) < 188*2 {
		return false
	}
	for i := 0; i+188 <= len(data); i += 188 {
		if data[i] != 0x47 {
			return false
		}
	}
	return true
}

// A provider answers a channel or a catch-up asked for as HLS with MPEG-TS: the stream itself, or by sending
// the player on to the channel's MPEG-TS address. A player straight at the provider plays that. Through Coaxial
// the answer was read whole as if it were a playlist, up to 4 MB, and the player was answered 502. It is sent to
// the same channel's MPEG-TS address at Coaxial instead, at once, and gets the provider's MPEG-TS there.
func TestFixHLSAskAnsweredWithTS(t *testing.T) {
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/live/realU/realP/90.m3u8": // the stream itself
			fp.stream(w, r, "ch90", true, 0)
			return true
		case "/live/realU/realP/91.m3u8": // sent on to the channel's MPEG-TS
			http.Redirect(w, r, "/live/realU/realP/91.ts", 302)
			return true
		case "/timeshift/realU/realP/60/2026-01-01:10-00/92.m3u8", "/timeshift/realU/realP/60/2026-01-01:10-00/92.ts":
			fp.stream(w, r, "cu92", true, 6<<20) // a catch-up: a file of MPEG-TS
			return true
		}
		return false
	})
	f, base := limFront(t, prov, "ts", "", advanced{})
	for _, c := range []struct{ how, dev, asked, want string }{
		{"the stream itself", "192.0.2.60", "/live/tv/easy/90.m3u8", "/live/tv/easy/90.ts"},
		{"sent on by redirect", "192.0.2.61", "/live/tv/easy/91.m3u8?token=abc", "/live/tv/easy/91.ts?token=abc"},
		{"a catch-up", "192.0.2.62", "/timeshift/tv/easy/60/2026-01-01:10-00/92.m3u8", "/timeshift/tv/easy/60/2026-01-01:10-00/92.ts"},
	} {
		t.Run(c.how, func(t *testing.T) {
			began := time.Now()
			a := fxbGet(t, base, c.dev, c.asked, 20*time.Second, 0)
			// (a channel the provider sends on is first given its folder here, as every such channel is)
			for hop := 0; hop < 2 && a.status == 302 && strings.HasPrefix(a.loc, "/__ch/"); hop++ {
				a = fxbGet(t, base, c.dev, a.loc, 20*time.Second, 0)
			}
			took := time.Since(began)
			if a.status != 302 || a.loc != c.want {
				t.Fatalf("the player was answered %d, Location %q, after %.1f s; want 302 to %s", a.status, a.loc, took.Seconds(), c.want)
			}
			if took > time.Second {
				t.Errorf("the player was answered after %.1f s; want within a second", took.Seconds())
			}
			v := fxbGet(t, base, c.dev, a.loc, 20*time.Second, 188*40) // the player goes where it was sent
			if v.status != 200 || !fxbIsTS(v.body) {
				t.Fatalf("at the MPEG-TS address: status %d, %d bytes, MPEG-TS %v; want 200 and the provider's MPEG-TS",
					v.status, len(v.body), fxbIsTS(v.body))
			}
			mu.Lock()
			defer mu.Unlock()
			for k := range sessions {
				if rest, mine := strings.CutPrefix(k, f.base+" "); mine && strings.Contains(rest, "/9") {
					t.Errorf("an HLS session is still kept for a channel that is MPEG-TS: %q", rest)
				}
			}
		})
	}
}

// The same on a provider set to HLS, for the relay's own reader: a device asks for the channel as MPEG-TS, which
// is made from the channel's HLS, and there is no HLS to make it from. It is told so at once, in words, where it
// used to wait through four tries for a 502.
func TestFixHLSAskAnsweredWithTSBridgeRefusesAtOnce(t *testing.T) {
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/live/realU/realP/90.m3u8" {
			fp.stream(w, r, "ch90", true, 0)
			return true
		}
		return false
	})
	_, base := limFront(t, prov, "hls", "", advanced{})
	a := fxbGet(t, base, "192.0.2.63", "/live/tv/easy/90.ts", 30*time.Second, 512)
	if a.status != 502 || !strings.Contains(string(a.body), "MPEG-TS") {
		t.Errorf("the device was answered %d, %q; want 502 and why", a.status, a.body)
	}
	if a.took > 2*time.Second {
		t.Errorf("the device was answered after %.1f s; want at once", a.took.Seconds())
	}
}
