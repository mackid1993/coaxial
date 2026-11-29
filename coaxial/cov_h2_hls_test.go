package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// cvh2Cut: the server sends this much of an answer and then drops the connection ("" sends nothing at all).
func cvh2Cut(w http.ResponseWriter, raw string) bool {
	c, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return true
	}
	io.WriteString(c, raw)
	c.Close()
	return true
}

// cvh2Session: the one session kept for a provider at this address.
func cvh2Session(t *testing.T, base string) *session {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	for k, s := range sessions {
		if strings.HasPrefix(k, base+" ") {
			return s
		}
	}
	t.Fatalf("no session is kept for %s", base)
	return nil
}

func cvh2Get(t *testing.T, method, addr, form string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, addr, strings.NewReader(form))
	req.Header.Set("X-Dev", "192.0.2.1")
	if form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

// The list of pieces live playlists named stays small: past 300 the ones not named for a minute go.
func TestCovH2LivePiecesPruned(t *testing.T) {
	f := newFront(provider{Name: "CvH2", URL: "http://198.51.100.7", User: "realU", Password: "realP", Port: "18751", LiveTV: "hls"},
		player{User: "tv", Password: "easy"})
	mu.Lock()
	for i := 0; i <= 300; i++ {
		livePieces[fmt.Sprint("cvh2 old ", i)] = mono() - 100
	}
	mu.Unlock()
	f.noteLive("#EXTM3U\n#EXTINF:4,\n/cvh2new.ts\n")
	mu.Lock()
	_, old := livePieces["cvh2 old 7"]
	_, fresh := livePieces[f.base+" /cvh2new.ts"]
	delete(livePieces, f.base+" /cvh2new.ts")
	mu.Unlock()
	if old || !fresh {
		t.Errorf("old entry kept %v, new one kept %v", old, fresh)
	}
}

// The list of channels just asked for stays small as well, when a player reloads a channel's playlist.
func TestCovH2SeenPruned(t *testing.T) {
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}})
	mu.Lock()
	for i := 0; i <= 300; i++ {
		hlsSeen[fmt.Sprint("cvh2 seen ", i)] = mono() - 100
	}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		for k := range hlsSeen {
			if strings.HasPrefix(k, "cvh2 seen ") {
				delete(hlsSeen, k)
			}
		}
		mu.Unlock()
	})
	tuneIn(t, p, "192.0.2.1")
	mu.Lock()
	_, old := hlsSeen["cvh2 seen 7"]
	n := len(hlsSeen)
	mu.Unlock()
	if old || n > 300 {
		t.Errorf("old entry kept %v, %d entries in all", old, n)
	}
}

// The provider sends the channel on to this machine or to something that is no web address: refused, 403.
func TestCovH2ChannelSentHome(t *testing.T) {
	to := []string{"http://localhost/x/index.m3u8", "http://127.0.0.1/x/index.m3u8", "ftp://198.51.100.9/x/index.m3u8"}
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}, front: func(n int, w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Location", to[(n-1)%len(to)])
		w.WriteHeader(302)
		return true
	}})
	for i := range to {
		if st, body := cvh2Get(t, "GET", p.base+ownAddr, ""); st != 403 {
			t.Errorf("sent on to %s: status %d, %q; want 403", to[i], st, body)
		}
	}
	mu.Lock()
	kept := 0
	for k := range sessions {
		if strings.HasPrefix(k, p.prov.srv.URL+" ") {
			kept++
		}
	}
	mu.Unlock()
	if kept != 0 {
		t.Errorf("%d sessions kept for a channel that was refused", kept)
	}
}

// The provider drops the connection when the channel is first opened: the player gets an error, not a playlist.
func TestCovH2FirstOpenFails(t *testing.T) {
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}, front: func(n int, w http.ResponseWriter, r *http.Request) bool {
		return cvh2Cut(w, "")
	}})
	st, body := cvh2Get(t, "GET", p.base+ownAddr, "")
	if st < 500 || strings.Contains(body, "#EXTM3U") {
		t.Errorf("status %d, %q; want an error", st, body)
	}
}

// A playlist on a video server that drops the connection: an error to the player. One at a server's bare name
// (no path) is asked for at "/".
func TestCovH2CDNPlaylist(t *testing.T) {
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}, playlist: func(tok, n int, w http.ResponseWriter, r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "gone.m3u8") && cvh2Cut(w, "")
	}})
	tuneIn(t, p, "192.0.2.1")
	host := strings.TrimPrefix(p.cdn.srv.URL, "http://")
	st, body := cvh2Get(t, "GET", p.base+"/__cdn/http/"+host+"/hlsr/tok1/gone.m3u8", "")
	if st < 500 || strings.Contains(body, "#EXTM3U") {
		t.Errorf("status %d, %q; want an error", st, body)
	}

	root := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/" {
			return false
		}
		io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\ncvh2a.ts\n#EXT-X-ENDLIST\n")
		return true
	})
	f := newFront(provider{Name: "CvH2", URL: "http://198.51.100.7", User: "realU", Password: "realP", Port: "18752", LiveTV: "hls"},
		player{User: "tv", Password: "easy"})
	rhost := strings.TrimPrefix(root.srv.URL, "http://")
	orig := "/__cdn/http/" + rhost
	rec := httptest.NewRecorder()
	err := playlistRequest(rec, httptest.NewRequest("GET", orig, nil), &route{f: f, uri: orig, orig: orig, client: "192.0.2.1"})
	if err != nil || rec.Code != 200 || !strings.Contains(rec.Body.String(), "/__cdn/http/"+rhost+"/cvh2a.ts") {
		t.Errorf("a playlist at a server's bare name: %v, status %d, %q", err, rec.Code, rec.Body.String())
	}
}

// A session whose list of devices is missing gets one; a piece named next to the playlist that leads to no web
// address is answered 404.
func TestCovH2SessionRepairedAndBadPiece(t *testing.T) {
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}})
	tuneIn(t, p, "192.0.2.1")
	s := cvh2Session(t, p.prov.srv.URL)
	mu.Lock()
	was := s.final
	s.who, s.final = nil, "ftp://198.51.100.9/x/index.m3u8"
	mu.Unlock()
	st, body := cvh2Get(t, "GET", p.base+"/__ch/live/tv/easy/44.m3u8/p7.ts", "")
	mu.Lock()
	at := s.who["192.0.2.1"]
	s.final = was
	mu.Unlock()
	if st != 404 || at == 0 {
		t.Errorf("status %d, %q, device noted %v; want 404 and the device on the session", st, body, at != 0)
	}
}

// A session opened again whose numbering starts far back: said as a warning, and the player gets the new playlist.
func TestCovH2NumberingWentBack(t *testing.T) {
	b := captureLog(t)
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}, playlist: func(tok, n int, w http.ResponseWriter, r *http.Request) bool {
		if tok != 2 {
			return false
		}
		io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:5\n#EXTINF:4,\np5.ts\n#EXTINF:4,\np6.ts\n")
		return true
	}})
	tuneIn(t, p, "192.0.2.1")
	p.latest.Store(77) // the provider ended the session
	st, body := cvh2Get(t, "GET", p.base+listAddr, "")
	if st != 200 || !strings.Contains(body, "#EXT-X-MEDIA-SEQUENCE:5") {
		t.Fatalf("status %d, %q; want the new session's playlist", st, body)
	}
	lines := linesWith(b.String(), "its playlist numbering went from 1000 to 5")
	if len(lines) != 1 || !(strings.Contains(lines[0], "WRN") || strings.Contains(strings.ToLower(lines[0]), "warn")) {
		t.Errorf("want one warning about the numbering, got %v", lines)
	}
}

// A new tune of a channel whose playlist stood still, and the provider refuses to open it again: the refusal is
// remembered (not asked again at once) and the player keeps the session it had.
func TestCovH2RetuneRefused(t *testing.T) {
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}, front: func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n == 1 {
			return false
		}
		w.WriteHeader(403)
		return true
	}})
	tuneIn(t, p, "192.0.2.1")
	s := cvh2Session(t, p.prov.srv.URL)
	mu.Lock()
	s.moved, s.refusedAt = mono()-1000, 0
	mu.Unlock()
	st, data, err := devGet(p.base, "192.0.2.1", ownAddr, 10*time.Second)
	mu.Lock()
	refused := s.refusedAt
	mu.Unlock()
	if err != nil || st != 200 || !strings.Contains(string(data), "#EXTINF") || refused == 0 || p.opens.Load() != 2 {
		t.Errorf("status %d, %v, refusal noted %v, opens %d; want the old playlist, the refusal noted, 2 opens", st, err, refused != 0, p.opens.Load())
	}
	// Asked again at once: the provider is not asked a third time.
	devGet(p.base, "192.0.2.1", ownAddr, 10*time.Second)
	if p.opens.Load() != 2 {
		t.Errorf("opened %d times at the provider, want 2", p.opens.Load())
	}
}

// The lists and the login: a form with a query, and answers the provider packs wrongly or breaks off.
func TestCovH2APIAnswers(t *testing.T) {
	fp := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/player_api.php" {
			return false
		}
		switch r.URL.Query().Get("action") {
		case "cvh2echo":
			fmt.Fprintf(w, `{"q":"%s"}`, r.URL.RawQuery)
		case "cvh2gz":
			w.Header().Set("Content-Encoding", "gzip")
			io.WriteString(w, `{"this":"is not packed"}`)
		case "cvh2br":
			w.Header().Set("Content-Encoding", "br")
			io.WriteString(w, `{"a":1}`)
		case "cvh2err":
			return cvh2Cut(w, "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 500\r\n\r\noops")
		case "":
			return cvh2Cut(w, "HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n{\"user_info\":{\"auth\":1},\"server_")
		default:
			return false
		}
		return true
	})
	_, base := limFront(t, fp, "ts", "", advanced{})
	st, body := cvh2Get(t, "POST", base+"/player_api.php?action=cvh2echo", "username=tv&password=easy")
	if st != 200 || !strings.Contains(body, "action=cvh2echo") || !strings.Contains(body, "username=realU") || strings.Contains(body, "easy") {
		t.Errorf("a form with a query: status %d, %q", st, body)
	}
	for _, a := range []string{"&action=cvh2gz", "&action=cvh2br", "&action=cvh2err", ""} {
		st, body := cvh2Get(t, "GET", base+"/player_api.php?username=tv&password=easy"+a, "")
		if st != 502 || strings.Contains(body, "realU") {
			t.Errorf("%q: status %d, %q; want 502", a, st, body)
		}
	}
}

// A catch-up's playlist: the provider drops the connection, or breaks the playlist off.
func TestCovH2CatchUpPlaylistFails(t *testing.T) {
	fp := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/timeshift/realU/realP/60/2026-01-01:10-00/12.m3u8":
			return cvh2Cut(w, "")
		case "/timeshift/realU/realP/60/2026-01-01:10-00/13.m3u8":
			return cvh2Cut(w, "HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n#EXTM3U\n#EXTINF:4,\n")
		}
		return false
	})
	_, base := limFront(t, fp, "hls", "", advanced{})
	for _, id := range []string{"12", "13"} {
		st, body := cvh2Get(t, "GET", base+"/timeshift/tv/easy/60/2026-01-01:10-00/"+id+".m3u8", "")
		if st < 500 || strings.Contains(body, "#EXTM3U") {
			t.Errorf("catch-up %s: status %d, %q; want an error and no playlist", id, st, body)
		}
	}
}

// cvh2Locked: a second front door for the provider, locked to the VPN's address, and a way to say how long ago
// the address changed (the wait is 90 s; within its last 5 s a tune is held, not refused).
func cvh2Locked(t *testing.T, p *realProv) (string, func(ago float64)) {
	_, base := limFront(t, p.prov, "hls", "", advanced{Locked: true, LockWait: "90"})
	mu.Lock()
	was := vpnChanged
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); vpnChanged = was; mu.Unlock() })
	return base, func(ago float64) {
		mu.Lock()
		vpnChanged = mono() - ago
		mu.Unlock()
	}
}

// A player that hangs up while its tune is held back: the provider is never asked, for a channel or a catch-up.
func TestCovH2HangsUpWhileHeld(t *testing.T) {
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}})
	base, changed := cvh2Locked(t, p)
	changed(86) // (4 s of the wait left)
	cu := "/timeshift/realU/realP/60/2026-01-01:10-00/12.m3u8"
	for _, path := range []string{ownAddr, "/timeshift/tv/easy/60/2026-01-01:10-00/12.m3u8"} {
		began := time.Now()
		if st, _, err := devGet(base, "192.0.2.1", path, 400*time.Millisecond); err == nil || time.Since(began) < 350*time.Millisecond {
			t.Errorf("%s: answered %d after %v, want it held until the player gave up", path, st, time.Since(began))
		}
	}
	time.Sleep(300 * time.Millisecond)
	if p.opens.Load() != 0 || p.prov.count(p.prov.hits, cu) != 0 {
		t.Errorf("the provider was asked: channel %d times, catch-up %d times", p.opens.Load(), p.prov.count(p.prov.hits, cu))
	}
	changed(1000) // the wait is over: the channel plays
	if st, data, err := devGet(base, "192.0.2.1", ownAddr, 10*time.Second); err != nil || st != 200 || !strings.Contains(string(data), "#EXTINF") {
		t.Errorf("after the wait: status %d, %v", st, err)
	}
}

// A session that no longer counts is let go while the player's reload is held back: the channel is opened anew.
func TestCovH2SessionGoneWhileHeld(t *testing.T) {
	p := newRealProv(t, realCfg{target: 4, gaps: []float64{6.3}})
	base, changed := cvh2Locked(t, p)
	if st, _, err := devGet(base, "192.0.2.1", ownAddr, 10*time.Second); err != nil || st != 200 {
		t.Fatalf("tune: %d, %v", st, err)
	}
	s := cvh2Session(t, p.prov.srv.URL)
	mu.Lock()
	s.used = mono() - 35 // (past the 30 s it counts as a connection)
	mu.Unlock()
	changed(89) // (1 s of the wait left)
	time.AfterFunc(300*time.Millisecond, func() {
		mu.Lock()
		for k, v := range sessions {
			if v == s {
				delete(sessions, k)
			}
		}
		mu.Unlock()
	})
	began := time.Now()
	st, data, err := devGet(base, "192.0.2.1", listAddr, 10*time.Second)
	if err != nil || st != 200 || !strings.Contains(string(data), "#EXTINF") || p.opens.Load() != 2 || time.Since(began) < 700*time.Millisecond {
		t.Errorf("status %d, %v after %v, opened %d times; want the playlist of a session opened anew after the wait", st, err, time.Since(began), p.opens.Load())
	}
	if now := cvh2Session(t, p.prov.srv.URL); now == s {
		t.Errorf("the session that was let go is still the one kept")
	}
}

// cvh2Feed: a feed whose end shows only when it is asked (Err), as it does in the instant after a request
// that was under way has come back.
type cvh2Feed struct {
	context.Context
	over *atomic.Bool
}

func (c cvh2Feed) Err() error {
	if c.over.Load() {
		return context.Canceled
	}
	return nil
}

// The feed ends in the instant the playlist's answer lands: the bridge ends with the feed's own reason and hands
// nothing on, and no piece is asked for.
func TestCovH2BridgeFeedEndsAsPlaylistLands(t *testing.T) {
	var over atomic.Bool
	var pieces atomic.Int32
	var out []byte
	via := cvhVia(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/p.m3u8" {
			pieces.Add(1)
			return cvhAnswer(r, 200, cvhPiece(0xa1)), nil
		}
		over.Store(true)
		return cvhAnswer(r, 200, []byte(cvhList+"#EXTINF:1,\n0.ts\n")), nil
	})
	err := hlsSource("http://hls.test/p.m3u8", "", via)(cvh2Feed{context.Background(), &over}, &channel{id: "cvh2"}, func(d []byte) bool { out = append(out, d...); return true })
	if !errors.Is(err, context.Canceled) || len(out) != 0 || pieces.Load() != 0 {
		t.Errorf("%d bytes handed on, %d pieces asked for, %v; want nothing and the feed's own end", len(out), pieces.Load(), err)
	}
}
