package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// A provider set to MPEG-TS, and a player that asks it for a live channel as HLS. The proxy makes no playlist
// of its own: the player is handed the provider's HLS for that channel, as on a provider set to HLS. The
// channel's own address is asked once, however often the player reloads; every reload is answered from the
// provider's session playlist, with its numbering and its pieces as the provider named them (their addresses
// lead to the proxy, under /__cdn/); and the channel is never asked for as MPEG-TS for it.
func TestTSProviderHLSRequestGetsTheProvidersOwnHLS(t *testing.T) {
	var opens, lists, asTS atomic.Int32
	piece := bytes.Repeat(append([]byte{0x47}, bytes.Repeat([]byte{0x5a}, 187)...), 400)
	// (the provider's video server: one session, whose playlist moves on by one piece each time it is asked)
	cdn := newFakeProv(t, true, func(_ *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/hlsp/tok1/") {
			return false
		}
		if strings.HasSuffix(r.URL.Path, "/index.m3u8") {
			n := int(lists.Add(1))
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:4,\nq%d.ts\n#EXTINF:4,\nq%d.ts\n", 700+n, 700+n, 701+n)
			return true
		}
		w.Header().Set("Content-Type", "video/mp2t")
		w.Write(piece)
		return true
	})
	prov := newFakeProv(t, true, func(_ *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/live/realU/realP/44.m3u8" { // every ask here opens a session
			http.Redirect(w, r, fmt.Sprintf("%s/hlsp/tok%d/index.m3u8", cdn.srv.URL, opens.Add(1)), 302)
			return true
		}
		if strings.HasPrefix(r.URL.Path, "/live/") && strings.HasSuffix(r.URL.Path, ".ts") {
			asTS.Add(1) // (and answered as any live channel is)
		}
		return false
	})
	f, base := limFront(t, prov, "ts", "", advanced{})
	const dev = "192.0.2.44"
	status, data, _, at := tsHLSGet(t, dev, base+"/live/tv/easy/44.m3u8")
	last := 0
	for reload := 0; reload < 5; reload++ {
		if reload > 0 {
			status, data, _, _ = tsHLSGet(t, dev, at)
		}
		seq, names := tsHLSList(string(data))
		// (the playlist the provider wrote last is the one this ask was answered from)
		wrote := 700 + int(lists.Load())
		if status != 200 || seq != wrote || len(names) != 2 {
			t.Fatalf("playlist %d: status %d, MEDIA-SEQUENCE %d with %d pieces; want the provider's own playlist, which begins at %d and names 2\n%s",
				reload+1, status, seq, len(names), wrote, data)
		}
		for i, name := range names {
			if want := fmt.Sprintf("/hlsp/tok1/q%d.ts", seq+i); !strings.HasPrefix(name, "/__cdn/") || !strings.HasSuffix(name, want) {
				t.Fatalf("playlist %d names piece %d as %q; want the provider's piece %s, at an address of the proxy under /__cdn/", reload+1, seq+i, name, want)
			}
		}
		if seq < last {
			t.Fatalf("playlist %d begins at %d; the one before it began at %d", reload+1, seq, last)
		}
		last = seq
		if reload == 0 { // a piece, at the address a player works out from the playlist's
			listAt, _ := url.Parse(at)
			u, err := listAt.Parse(names[0])
			if err != nil {
				t.Fatalf("the piece's address %q: %v", names[0], err)
			}
			if st, got, _, _ := tsHLSGet(t, dev, u.String()); st != 200 || !bytes.Equal(got, piece) {
				t.Errorf("the first piece: status %d, %d bytes; want the provider's %d bytes", st, len(got), len(piece))
			}
		}
	}
	if n := opens.Load(); n != 1 {
		t.Errorf("the provider's address for the channel was asked %d times over the tune and 4 reloads, want once", n)
	}
	if n := lists.Load(); n < 4 {
		t.Errorf("the provider's session playlist was asked %d times for 5 playlists handed to the player; each reload is answered from the provider", n)
	}
	mu.Lock()
	shared := 0
	for _, ch := range channels {
		if ch.provider == f.base {
			shared++
		}
	}
	mu.Unlock()
	if n := asTS.Load(); n != 0 || shared != 0 {
		t.Errorf("the provider was asked for a live channel as MPEG-TS %d times and %d shared MPEG-TS channels are open; an HLS request opens none", n, shared)
	}
}
