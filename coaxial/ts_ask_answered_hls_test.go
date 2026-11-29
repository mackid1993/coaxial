package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A provider answers a channel asked for as MPEG-TS with HLS: the playlist itself, a playlist under a video
// content type, or by sending the player on to the channel's playlist. A player straight at the provider plays
// it as HLS. Through Coaxial it used to get the playlist's text labelled as video, with addresses that lead
// nowhere here, and the channel did not play. It is sent to the channel's HLS address at Coaxial, and there it
// gets the provider's playlist with every address pointing back at Coaxial.
func TestTSAskAnsweredWithHLSPlays(t *testing.T) {
	const list = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:4,\nseg10.ts\n#EXTINF:4,\nseg11.ts\n"
	playlist := func(w http.ResponseWriter, kind string) bool {
		w.Header().Set("Content-Type", kind)
		io.WriteString(w, list)
		return true
	}
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/live/realU/realP/77.ts": // the playlist itself
			return playlist(w, "application/vnd.apple.mpegurl")
		case "/live/realU/realP/78.ts": // the playlist, called video
			return playlist(w, "video/mp2t")
		case "/live/realU/realP/79.ts": // sent on to the channel's playlist
			http.Redirect(w, r, "/hlsr/tok79/index.m3u8", 302)
			return true
		case "/hlsr/tok79/index.m3u8", "/live/realU/realP/77.m3u8", "/live/realU/realP/78.m3u8", "/live/realU/realP/79.m3u8":
			return playlist(w, "application/vnd.apple.mpegurl")
		}
		return false
	})
	_, base := limFront(t, prov, "ts", "", advanced{})
	for _, c := range []struct{ how, asked, want string }{
		{"the playlist itself", "/live/tv/easy/77.ts", "/live/tv/easy/77.m3u8"},
		{"the playlist, called video", "/live/tv/easy/78.ts?token=abc", "/live/tv/easy/78.m3u8?token=abc"},
		{"sent on to the playlist", "/live/tv/easy/79.ts", "/live/tv/easy/79.m3u8"},
	} {
		t.Run(c.how, func(t *testing.T) {
			req, _ := http.NewRequest("GET", base+c.asked, nil)
			req.Header.Set("X-Dev", "192.0.2.60")
			resp, err := devClient.Do(req) // (follows nothing)
			if err != nil {
				t.Fatalf("asking for the channel: %v", err)
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode != 302 || resp.Header.Get("Location") != c.want {
				t.Fatalf("the player was answered %d, Location %q, %q; want 302 to %s", resp.StatusCode, resp.Header.Get("Location"), body, c.want)
			}
			if strings.Contains(string(body), "#EXTM3U") {
				t.Errorf("the playlist's text was handed to a player that asked for MPEG-TS: %q", body)
			}
			status, text, _ := playerGet(t, base, c.want) // the player goes where it was sent
			if status != 200 || !strings.HasPrefix(string(text), "#EXTM3U") || !strings.Contains(string(text), "seg10.ts") {
				t.Fatalf("the channel's HLS: status %d, %q; want the provider's playlist", status, text)
			}
			if strings.Contains(string(text), "realU") || strings.Contains(string(text), "realP") {
				t.Errorf("the provider's login is in the playlist the player got: %q", text)
			}
		})
	}
}

// Two devices on such a channel share it. The first is on the channel's HLS; the second asks for the channel
// as MPEG-TS and is sent to that HLS at once: the provider is not asked for the channel a second time, in either
// form, so nobody is put off it where a provider allows a channel once.
func TestTSAskAnsweredWithHLSIsShared(t *testing.T) {
	const list = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:4,\nseg10.ts\n"
	for _, c := range []struct {
		how, id string
		sentOn  bool // the provider sends the channel's HLS on to a session of its own, as most do
	}{{"its HLS is a session the provider sends the player on to", "81", true}, {"its HLS is answered at the channel's own address", "82", false}} {
		t.Run(c.how, func(t *testing.T) {
			prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/live/realU/realP/" + c.id + ".m3u8":
					if c.sentOn {
						http.Redirect(w, r, "/hlsr/tok"+c.id+"/index.m3u8", 302)
						return true
					}
				case "/live/realU/realP/" + c.id + ".ts", "/hlsr/tok" + c.id + "/index.m3u8":
				default:
					return false
				}
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				io.WriteString(w, list)
				return true
			})
			_, base := limFront(t, prov, "ts", "", advanced{})
			asked := func(ending string) int { return prov.count(prov.hits, "/live/realU/realP/"+c.id+"."+ending) }
			tune := func(dev string) {
				t.Helper()
				req, _ := http.NewRequest("GET", base+"/live/tv/easy/"+c.id+".ts", nil)
				req.Header.Set("X-Dev", dev)
				resp, err := devClient.Do(req)
				if err != nil {
					t.Fatalf("%s asking for the channel: %v", dev, err)
				}
				resp.Body.Close()
				if resp.StatusCode != 302 || resp.Header.Get("Location") != "/live/tv/easy/"+c.id+".m3u8" {
					t.Fatalf("%s was answered %d, Location %q; want 302 to the channel's HLS", dev, resp.StatusCode, resp.Header.Get("Location"))
				}
				if status, text, _ := playerGet(t, base, "/live/tv/easy/"+c.id+".m3u8"); status != 200 || !strings.HasPrefix(string(text), "#EXTM3U") {
					t.Fatalf("%s at the channel's HLS: status %d, %q", dev, status, text)
				}
			}
			tune("192.0.2.70")
			if ts := asked("ts"); ts != 1 {
				t.Fatalf("after the first device the provider had been asked for the channel as MPEG-TS %d time(s), want 1", ts)
			}
			hls := asked("m3u8")
			tune("192.0.2.71")
			if ts := asked("ts"); ts != 1 {
				t.Errorf("a second device made the provider be asked for the channel as MPEG-TS again (%d times in all): the first device is on its HLS, the second is sent there at once", ts)
			}
			if c.sentOn && asked("m3u8") != hls {
				t.Errorf("a second device opened the channel's HLS at the provider again (%d times, was %d): it shares the first one's session", asked("m3u8"), hls)
			}
		})
	}
}

// A provider that answers MPEG-TS with MPEG-TS is not looked at twice: the stream starts as it always did.
func TestTSAskAnsweredWithTSIsLeftAlone(t *testing.T) {
	prov := newFakeProv(t, false, nil)
	_, base := limFront(t, prov, "ts", "", advanced{})
	resp := ask(t, base, "192.0.2.61", "/live/tv/easy/12.ts")
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Location") != "" {
		t.Fatalf("a channel that is MPEG-TS was answered %d, Location %q; want 200 and the stream", resp.StatusCode, resp.Header.Get("Location"))
	}
	if kind := resp.Header.Get("Content-Type"); kind != "video/mp2t" {
		t.Errorf("the stream is called %q, want video/mp2t", kind)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 188*10)); err != nil {
		t.Errorf("the stream brought no video: %v", err)
	}
}
