package main

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A provider answers a channel asked for as MPEG-TS with HLS: the playlist itself, a playlist under a video
// content type, or by sending the player on to the channel's playlist. A player straight at the provider plays
// it as HLS. Through Coaxial it used to get the playlist's text labelled as video, with addresses that lead
// nowhere here, and the channel did not play. It is sent to the channel's HLS at Coaxial (the address the
// provider sent the ask on to, where it did; the channel's own HLS address otherwise), and there it gets the
// provider's playlist with every address pointing back at Coaxial.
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
	sentOn := "/__cdn/" + strings.Replace(prov.srv.URL, "://", "/", 1) + "/hlsr/tok79/index.m3u8" // (where the provider sent the ask)
	for _, c := range []struct{ how, asked, want string }{
		{"the playlist itself", "/live/tv/easy/77.ts", "/live/tv/easy/77.m3u8"},
		{"the playlist, called video", "/live/tv/easy/78.ts?token=abc", "/live/tv/easy/78.m3u8?token=abc"},
		{"sent on to the playlist", "/live/tv/easy/79.ts", sentOn},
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

// fxcTune: a device asks for a channel and goes where it is sent, as a player does, as long as that is at
// Coaxial. Returns where its first ask was sent, the address that answered in the end, and that answer.
func fxcTune(t *testing.T, base, dev, path string) (sent, at string, status int, body []byte) {
	t.Helper()
	for hop := 0; hop < 6; hop++ {
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Header.Set("X-Dev", dev)
		resp, err := devClient.Do(req) // (follows nothing by itself)
		if err != nil {
			t.Fatalf("%s asking for %s: %v", dev, path, err)
		}
		loc := resp.Header.Get("Location")
		if resp.StatusCode/100 != 3 || loc == "" {
			body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			return sent, path, resp.StatusCode, body
		}
		resp.Body.Close()
		from, _ := url.Parse(base + path)
		to, err := from.Parse(loc)
		if err != nil || to.Host != from.Host {
			t.Fatalf("%s was sent from %s to %q, which is not at Coaxial", dev, path, loc)
		}
		if path = to.RequestURI(); hop == 0 {
			sent = loc
		}
	}
	t.Fatalf("%s was sent on and on from %s", dev, path)
	return
}

// A provider sends a channel asked for as MPEG-TS on to a playlist of its own (a session's), and does not
// serve the channel at the address Coaxial used to guess for its HLS (the asked address ending in .m3u8): it
// refuses that one, and for the short form of the address (/user/pass/number) there is no such address at
// all. Straight at the provider the player follows the redirect and plays. Through Coaxial it was sent to the
// guessed address and got the provider's 403 or 404. It is sent to the address the provider named, through
// Coaxial: it gets that playlist, addresses pointed back and the login hidden. A second device that asks while
// the first is on it is sent to the same address, and the provider is not asked for the channel again; once
// nobody asks for that playlist any more, the next ask goes to the provider.
func TestFixTSAskSentOnToHLSUsesTheProvidersAddress(t *testing.T) {
	piece := bytes.Repeat(append([]byte{0x47}, bytes.Repeat([]byte{0x5a}, 187)...), 10)
	list := func(w http.ResponseWriter, id string) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		io.WriteString(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:4,\nseg10.ts\n#EXTINF:4,\n/hls/realU/realP/"+id+"_11.ts\n")
	}
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		p := r.URL.Path
		switch {
		case p == "/live/realU/realP/93.ts":
			http.Redirect(w, r, "/hlsr/tok93/index.m3u8?s=1", 302)
		case p == "/realU/realP/94": // the short form of a channel's address
			http.Redirect(w, r, "/hlsr/tok94/index.m3u8", 302)
		case p == "/hlsr/tok93/index.m3u8" && r.URL.RawQuery == "s=1":
			list(w, "93")
		case p == "/hlsr/tok94/index.m3u8":
			list(w, "94")
		case p == "/realU/realP/95", p == "/live/realU/realP/95.m3u8": // the short form, answered with the playlist itself
			list(w, "95")
		case p == "/live/realU/realP/93.m3u8", p == "/live/realU/realP/94.m3u8": // (this line has no HLS of its own)
			w.WriteHeader(403)
		case strings.HasSuffix(p, "/seg10.ts"), strings.HasPrefix(p, "/hls/realU/realP/"):
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(piece)
		default:
			return false // (/realU/realP/94.m3u8 and /realU/realP/95.m3u8: 404, there is no such address)
		}
		return true
	})
	f, base := limFront(t, prov, "ts", "", advanced{})
	own, _ := url.Parse(base)
	plays := func(t *testing.T, dev, asked string) string {
		t.Helper()
		sent, at, status, text := fxcTune(t, base, dev, asked)
		if status != 200 || !strings.HasPrefix(string(text), "#EXTM3U") {
			t.Fatalf("%s asked for %s, was sent to %q and answered %d, %q at %s; want the provider's playlist", dev, asked, sent, status, text, at)
		}
		if all := sent + at + string(text); strings.Contains(all, "realU") || strings.Contains(all, "realP") {
			t.Errorf("the provider's login is in what %s got: sent to %q, then at %s:\n%s", dev, sent, at, text)
		}
		from, _ := url.Parse(base + at)
		names := fxcAddresses(string(text))
		if len(names) != 2 {
			t.Fatalf("the playlist names %d addresses, want the provider's 2:\n%s", len(names), text)
		}
		for _, name := range names {
			u, err := from.Parse(name)
			if err != nil || u.Host != own.Host {
				t.Errorf("the playlist names %q, which does not lead to Coaxial (%v)", name, err)
				continue
			}
			if st, _, got := fxcGet(t, base, dev, u.RequestURI()); st != 200 || !bytes.Equal(got, piece) {
				t.Errorf("%q through Coaxial: status %d, %d bytes; want the provider's piece of %d bytes", name, st, len(got), len(piece))
			}
		}
		return sent
	}
	t.Run("sent on to a session's playlist", func(t *testing.T) {
		first := plays(t, "192.0.2.80", "/live/tv/easy/93.ts")
		second := plays(t, "192.0.2.81", "/live/tv/easy/93.ts")
		if second != first {
			t.Errorf("a second device was sent to %q, the first to %q; want the same address", second, first)
		}
		if n := prov.count(prov.hits, "/live/realU/realP/93.ts"); n != 1 {
			t.Errorf("the provider was asked for the channel as MPEG-TS %d times for two devices, want once", n)
		}
		if n := prov.count(prov.hits, "/live/realU/realP/93.m3u8"); n != 0 {
			t.Errorf("the provider was asked %d times at an address it never named (the asked one ending in .m3u8)", n)
		}
		mu.Lock() // (nobody has asked for that playlist for longer than a session counts)
		for k := range tsHLSAsked {
			if strings.HasPrefix(k, f.base+" ") {
				tsHLSAsked[k] -= hlsHeld + 1
			}
		}
		mu.Unlock()
		plays(t, "192.0.2.82", "/live/tv/easy/93.ts")
		if n := prov.count(prov.hits, "/live/realU/realP/93.ts"); n != 2 {
			t.Errorf("after the playlist was no longer asked for, the provider had been asked for the channel as MPEG-TS %d times in all, want 2: the next device asks it anew", n)
		}
	})
	t.Run("the short form of the address, sent on", func(t *testing.T) {
		plays(t, "192.0.2.83", "/tv/easy/94")
	})
	t.Run("the short form of the address, answered with the playlist itself", func(t *testing.T) {
		if sent := plays(t, "192.0.2.84", "/tv/easy/95"); sent != "/live/tv/easy/95.m3u8" {
			t.Errorf("the player was sent to %q, want the channel's HLS address /live/tv/easy/95.m3u8", sent)
		}
	})
}
