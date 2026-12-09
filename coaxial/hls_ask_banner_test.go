package main

import (
	"io"
	"net/http"
	"testing"
)

// A player that asks a provider set to MPEG-TS for a live channel as HLS on its own is set to the wrong format.
// It still gets what the provider has, and the status answer names it (the page shows it in a banner) so the
// user can set it to MPEG-TS. A player Coaxial itself sent to a channel's HLS, because the provider answers that
// channel with HLS, is not named: nothing is wrong with it.
func TestHLSAskOnTSProviderIsNamed(t *testing.T) {
	const list = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:4,\nseg10.ts\n"
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/live/realU/realP/91.m3u8", "/live/realU/realP/92.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, list)
			return true
		case "/live/realU/realP/92.ts": // this channel only exists as HLS at the provider
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, list)
			return true
		}
		return false
	})
	_, base := limFront(t, prov, "ts", "", advanced{})
	ask := func(dev, path string) int {
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Header.Set("X-Dev", dev)
		resp, err := devClient.Do(req)
		if err != nil {
			t.Fatalf("asking %s: %v", path, err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	asked := func(dev string) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		for _, a := range statusDataAsks() {
			if m := a.(map[string]any); m["device"] == dev {
				return m
			}
		}
		return nil
	}

	// A player asking for channel 91 as HLS on its own: it plays, and it is named.
	if st := ask("192.0.2.71", "/live/tv/easy/91.m3u8"); st != 200 {
		t.Fatalf("the player's HLS ask was answered %d; it should still get the provider's playlist", st)
	}
	if a := asked("192.0.2.71"); a == nil || a["channel_id"] != "91" {
		t.Errorf("the player that asked for HLS itself is not named in the status answer: %v", a)
	}

	// A player asking for channel 92 as MPEG-TS, sent on to its HLS by Coaxial because the provider has only HLS
	// for it: it is not named, before or after it follows that redirect.
	if st := ask("192.0.2.72", "/live/tv/easy/92.ts"); st != 302 {
		t.Fatalf("an MPEG-TS ask the provider answers with HLS was answered %d, want 302 to the channel's HLS", st)
	}
	if st := ask("192.0.2.72", "/live/tv/easy/92.m3u8"); st != 200 {
		t.Fatalf("the channel's HLS, where Coaxial sent the player, was answered %d", st)
	}
	if a := asked("192.0.2.72"); a != nil {
		t.Errorf("a player Coaxial sent to the provider's HLS is named as asking for HLS itself: %v", a)
	}

	// A day after its last ask the player is no longer named.
	mu.Lock()
	hlsAsks["192.0.2.71"].at -= hlsAskKept + 1
	mu.Unlock()
	if a := asked("192.0.2.71"); a != nil {
		t.Errorf("a player is still named a day after its last HLS ask: %v", a)
	}
}
