package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

var fxcURIAttr = regexp.MustCompile(`URI="([^"]*)"`)

// fxcAddresses: every address a playlist names: its address lines, and what its tags carry in URI="...".
func fxcAddresses(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "#"):
			for _, m := range fxcURIAttr.FindAllStringSubmatch(line, -1) {
				out = append(out, m[1])
			}
		default:
			out = append(out, line)
		}
	}
	return out
}

// fxcGet: one ask by a device, as it is answered (no redirect followed), read whole.
func fxcGet(t *testing.T, base, dev, path string, hdr ...string) (int, http.Header, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+path, nil)
	req.Header.Set("X-Dev", dev)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s: reading the answer: %v", path, err)
	}
	return resp.StatusCode, resp.Header, data
}

// A provider answers with an HLS playlist at an address that does not end in .m3u8: the php form of a channel's
// address, a catch-up asked for as MPEG-TS, a playlist its server calls plain text, a playlist asked for with a
// Range the way players built on FFmpeg ask for everything. Straight at the provider the player plays it.
// Through Coaxial it got the playlist as the provider wrote it: pieces named on the provider's servers, outside
// the VPN, and the provider's own login in their addresses. It gets the playlist with every address leading to
// Coaxial and no login in it, and what those addresses bring is the provider's pieces.
func TestFixPlaylistAtAnyAddressIsPointedBack(t *testing.T) {
	piece := bytes.Repeat(append([]byte{0x47}, bytes.Repeat([]byte{0x5a}, 187)...), 10)
	var cdnURL string
	cdn := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/x/98_2.ts", "/x/170_8.ts", "/x/171_2.ts", "/x/172_2.ts", "/x/key.bin":
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(piece)
			return true
		}
		return false
	})
	cdnURL = cdn.srv.URL
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/streaming/clients_live.php" && q.Get("stream") == "170": // the php form of a channel
			w.Header().Set("Content-Type", "application/x-mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:7\n#EXTINF:10,\n/hls/realU/realP/170_7.ts\n#EXTINF:10,\n"+cdnURL+"/x/170_8.ts\n")
		case r.URL.Path == "/timeshift/realU/realP/60/2026-01-01:10-00/98.ts": // catch-up asked for as MPEG-TS
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXT-X-KEY:METHOD=AES-128,URI=\""+cdnURL+"/x/key.bin\"\n#EXTINF:10,\n/hls/realU/realP/98_1.ts\n#EXTINF:10,\n"+cdnURL+"/x/98_2.ts\n#EXT-X-ENDLIST\n")
		case r.URL.Path == "/streaming/clients_live.php" && q.Get("stream") == "171": // a playlist called plain text
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:10,\n/hls/realU/realP/171_1.ts\n#EXTINF:10,\n"+cdnURL+"/x/171_2.ts\n")
		case r.URL.Path == "/streaming/clients_live.php" && q.Get("stream") == "172": // asked with a Range, answered 206
			list := "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:10,\n/hls/realU/realP/172_1.ts\n#EXTINF:10,\n" + cdnURL + "/x/172_2.ts\n"
			w.Header().Set("Content-Type", "text/plain")
			if r.Header.Get("Range") == "bytes=0-" {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(list)-1, len(list)))
				w.Header().Set("Content-Length", fmt.Sprint(len(list)))
				w.WriteHeader(206)
			}
			io.WriteString(w, list)
		case strings.HasPrefix(r.URL.Path, "/hls/realU/realP/"):
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(piece)
		default:
			return false
		}
		return true
	})
	_, base := limFront(t, prov, "hls", "", advanced{})
	own, _ := url.Parse(base)
	for _, c := range []struct {
		how, asked string
		hdr        []string
		names      int
	}{
		{"the php form of a channel's address", "/streaming/clients_live.php?username=tv&password=easy&stream=170&extension=m3u8", nil, 2},
		{"catch-up asked for as MPEG-TS", "/timeshift/tv/easy/60/2026-01-01:10-00/98.ts", nil, 3},
		{"a playlist called plain text", "/streaming/clients_live.php?username=tv&password=easy&stream=171&extension=m3u8", nil, 2},
		{"a playlist asked for with a Range", "/streaming/clients_live.php?username=tv&password=easy&stream=172&extension=m3u8", []string{"Range", "bytes=0-"}, 2},
	} {
		t.Run(c.how, func(t *testing.T) {
			status, h, text := fxcGet(t, base, "192.0.2.60", c.asked, c.hdr...)
			if status != 200 || !strings.HasPrefix(string(text), "#EXTM3U") {
				t.Fatalf("the player was answered %d, %q; want 200 and the provider's playlist", status, text)
			}
			if n := h.Get("Content-Length"); n != "" && n != fmt.Sprint(len(text)) {
				t.Errorf("Content-Length says %s, the playlist is %d bytes", n, len(text))
			}
			if h.Get("Content-Range") != "" {
				t.Errorf("the whole playlist carries Content-Range %q", h.Get("Content-Range"))
			}
			if strings.Contains(string(text), "realU") || strings.Contains(string(text), "realP") {
				t.Errorf("the provider's login is in the playlist the player got:\n%s", text)
			}
			at, _ := url.Parse(base + c.asked)
			names := fxcAddresses(string(text))
			if len(names) != c.names {
				t.Fatalf("the playlist names %d addresses, want the provider's %d:\n%s", len(names), c.names, text)
			}
			for _, name := range names {
				u, err := at.Parse(name) // (where a player goes for it)
				if err != nil {
					t.Fatalf("the address %q: %v", name, err)
				}
				if u.Host != own.Host {
					t.Errorf("the playlist names %q: the player goes to %s, which is not Coaxial (outside the VPN)", name, u.Host)
					continue
				}
				if st, _, got := fxcGet(t, base, "192.0.2.60", u.RequestURI()); st != 200 || !bytes.Equal(got, piece) {
					t.Errorf("%q through Coaxial: status %d, %d bytes; want the provider's piece of %d bytes", name, st, len(got), len(piece))
				}
			}
		})
	}
}

// What is not a playlist goes through exactly as before: a movie of a few MB, whole and by Range, an error page,
// and a body shorter than the mark looked for, all byte for byte. A large body is passed on as it arrives: its
// first bytes reach the player while the provider has not sent the rest.
func TestFixPassThroughIsStillByteForByte(t *testing.T) {
	// (a movie whose first bytes look like the start of a playlist's first line, and are not one)
	movie := append([]byte("#EXTM3 no playlist"), make([]byte, 3<<20)...)
	for i := 18; i < len(movie); i++ {
		movie[i] = byte(i*7 + i>>9)
	}
	const page = "<html><body>No such film.</body></html>\n"
	first := bytes.Repeat([]byte{0x47, 1, 2, 3}, 16<<10)
	rest := bytes.Repeat([]byte{9, 8, 7, 6}, 64<<10)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/movie/realU/realP/5.mkv":
			w.Header().Set("Content-Type", "video/x-matroska")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(movie))
		case "/movie/realU/realP/6.mkv":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(404)
			io.WriteString(w, page)
		case "/movie/realU/realP/7.mkv":
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "#EX")
		case "/movie/realU/realP/8.mkv": // the start, then nothing until the test has seen the start arrive
			w.Header().Set("Content-Type", "video/x-matroska")
			w.Header().Set("Content-Length", fmt.Sprint(len(first)+len(rest)))
			w.Write(first)
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
				return true
			}
			w.Write(rest)
		default:
			return false
		}
		return true
	})
	_, base := limFront(t, prov, "ts", "", advanced{})
	const dev = "192.0.2.62"

	status, h, got := fxcGet(t, base, dev, "/movie/tv/easy/5.mkv")
	if status != 200 || !bytes.Equal(got, movie) || h.Get("Content-Type") != "video/x-matroska" || h.Get("Content-Length") != fmt.Sprint(len(movie)) {
		t.Errorf("the whole movie: status %d, type %q, length %q, %d bytes, the same bytes: %v; want the provider's %d bytes as sent",
			status, h.Get("Content-Type"), h.Get("Content-Length"), len(got), bytes.Equal(got, movie), len(movie))
	}
	status, h, got = fxcGet(t, base, dev, "/movie/tv/easy/5.mkv", "Range", "bytes=0-")
	if want := fmt.Sprintf("bytes 0-%d/%d", len(movie)-1, len(movie)); status != 206 || !bytes.Equal(got, movie) || h.Get("Content-Range") != want {
		t.Errorf("the movie from its start by Range: status %d, Content-Range %q, %d bytes, the same bytes: %v; want 206, %q", status, h.Get("Content-Range"), len(got), bytes.Equal(got, movie), want)
	}
	status, h, got = fxcGet(t, base, dev, "/movie/tv/easy/5.mkv", "Range", "bytes=1000-2000999")
	if want := fmt.Sprintf("bytes 1000-2000999/%d", len(movie)); status != 206 || !bytes.Equal(got, movie[1000:2001000]) || h.Get("Content-Range") != want {
		t.Errorf("a part of the movie: status %d, Content-Range %q, %d bytes, the same bytes: %v; want 206, %q", status, h.Get("Content-Range"), len(got), bytes.Equal(got, movie[1000:2001000]), want)
	}
	if status, h, got = fxcGet(t, base, dev, "/movie/tv/easy/6.mkv"); status != 404 || string(got) != page || h.Get("Content-Type") != "text/html" {
		t.Errorf("the provider's error page: status %d, type %q, %q; want 404 and %q", status, h.Get("Content-Type"), got, page)
	}
	if status, _, got = fxcGet(t, base, dev, "/movie/tv/easy/7.mkv"); status != 200 || string(got) != "#EX" {
		t.Errorf("a body of three bytes: status %d, %q; want 200 and %q", status, got, "#EX")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stuck := time.AfterFunc(10*time.Second, cancel) // (held back whole, the start never comes: the ask is given up)
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/movie/tv/easy/8.mkv", nil)
	req.Header.Set("X-Dev", dev)
	resp, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("a large body: no answer while the provider had sent only its start: %v", err)
	}
	defer resp.Body.Close()
	start := make([]byte, len(first))
	if _, err := io.ReadFull(resp.Body, start); err != nil || !bytes.Equal(start, first) {
		t.Fatalf("a large body: its start did not reach the player while the provider had sent only that (%v): it is held back, not passed on as it arrives", err)
	}
	stuck.Stop()
	close(release)
	end, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Equal(end, rest) {
		t.Errorf("a large body: the rest came as %d bytes (%v), want the provider's %d", len(end), err, len(rest))
	}
}
