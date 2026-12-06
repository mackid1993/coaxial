package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"
)

// A video server sets a cookie with the playlist and wants it back with each piece. A player straight at the
// server sends it. Through Coaxial the cookie came with the server's own Path and Domain, which do not match the
// /__cdn/ addresses the player asks here, so the player kept it to itself and the piece was refused.
func TestFixPieceServerGetsItsCookieBack(t *testing.T) {
	const list = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:10\n#EXTINF:4,\nseg10.ts\n#EXTINF:4,\nseg11.ts\n"
	attrs := map[string]string{"110": "", "111": "; Path=/hls/s111/", "112": "; Path=/; Domain=video.example.test; HttpOnly"}
	cdn := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // hls / s<id> / name
		if len(p) != 3 || p[0] != "hls" {
			return false
		}
		id := strings.TrimPrefix(p[1], "s")
		if p[2] == "index.m3u8" {
			w.Header().Set("Set-Cookie", "sess=abc"+id+attrs[id])
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, list)
			return true
		}
		if c, err := r.Cookie("sess"); err != nil || c.Value != "abc"+id {
			w.WriteHeader(403)
			return true
		}
		w.Header().Set("Set-Cookie", "piece=1; Path=/hls/; Domain=video.example.test") // (one set with a piece)
		w.Header().Set("Content-Type", "video/mp2t")
		w.Write(bytes.Repeat([]byte{0x47}, 1880))
		return true
	})
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		for id := range attrs {
			if r.URL.Path == "/live/realU/realP/"+id+".m3u8" {
				http.Redirect(w, r, cdn.srv.URL+"/hls/s"+id+"/index.m3u8", 302)
				return true
			}
		}
		return false
	})
	_, base := limFront(t, prov, "hls", "", advanced{})
	for _, c := range []struct{ how, id string }{
		{"a cookie with no Path", "110"},
		{"a cookie with a Path of its own folder", "111"},
		{"a cookie with a Domain", "112"},
	} {
		t.Run(c.how, func(t *testing.T) {
			jar, _ := cookiejar.New(nil) // a player that keeps cookies
			player := &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
			get := func(u string) (*http.Response, []byte) {
				t.Helper()
				req, _ := http.NewRequest("GET", u, nil)
				req.Header.Set("X-Dev", "192.0.2.60")
				resp, err := player.Do(req)
				if err != nil {
					t.Fatalf("no answer: %v", err)
				}
				defer resp.Body.Close()
				data, _ := io.ReadAll(resp.Body)
				return resp, data
			}
			resp, text := get(base + "/live/tv/easy/" + c.id + ".m3u8")
			if resp.StatusCode != 200 || !strings.HasPrefix(string(text), "#EXTM3U") {
				t.Fatalf("the playlist: status %d, %q", resp.StatusCode, text)
			}
			set := resp.Header.Get("Set-Cookie")
			if !strings.HasPrefix(set, "sess=abc"+c.id) || strings.Contains(strings.ToLower(set), "domain=") {
				t.Errorf("the cookie the player was given: %q; want the server's cookie, with no Domain", set)
			}
			if c.id == "112" && !strings.Contains(set, "HttpOnly") {
				t.Errorf("the cookie lost what else the server said of it: %q", set)
			}
			_, names := tsHLSList(string(text))
			if len(names) == 0 {
				t.Fatalf("the playlist names no piece: %q", text)
			}
			u, _ := resp.Request.URL.Parse(names[0])
			piece, data := get(u.String())
			if piece.StatusCode != 200 || len(data) != 1880 {
				t.Fatalf("the first piece (%s) was answered %d, %d bytes; want 200 and the piece: the server did not get its cookie back (the player was given %q)",
					u.Path, piece.StatusCode, len(data), set)
			}
			// (a cookie set with a piece is kept to that server's addresses here the same way)
			if got, want := piece.Header.Get("Set-Cookie"), "piece=1; Path=/__cdn/http/"+cdn.srv.Listener.Addr().String()+"/hls/"; got != want {
				t.Errorf("the cookie set with a piece was given as %q, want %q", got, want)
			}
		})
	}
}
