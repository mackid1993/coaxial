package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// cvhVia: answers for the bridge from a function (no socket).
type cvhVia func(r *http.Request) (*http.Response, error)

func (v cvhVia) RoundTrip(r *http.Request) (*http.Response, error) { return v(r) }

func cvhAnswer(r *http.Request, status int, data []byte) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), Request: r}
}

func cvhPiece(fill byte) []byte {
	return bytes.Repeat(append([]byte{0x47, 0x01, 0x00, 0x10}, bytes.Repeat([]byte{fill}, 184)...), 10)
}

// cvhBridge runs the bridge's source over via and returns what readers were handed and how it ended.
func cvhBridge(ctx context.Context, via http.RoundTripper) ([]byte, error) {
	var out []byte
	err := hlsSource("http://hls.test/p.m3u8", "", via)(ctx, &channel{id: "cvh"}, func(d []byte) bool { out = append(out, d...); return true })
	return out, err
}

func cvhStatus(err error) int {
	var rf *refused
	if errors.As(err, &rf) {
		return rf.status
	}
	return 0
}

const cvhList = "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:0\n"

// A playlist that lists qualities: the bridge reads the best one's playlist, and only on this proxy.
func TestCovHBridgeQualities(t *testing.T) {
	a, b := cvhPiece(0xa1), cvhPiece(0xb2)
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=100\nlow/v.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=900\nhi/v.m3u8\n"
	out, err := cvhBridge(context.Background(), served{"/p.m3u8": []byte(master),
		"/hi/v.m3u8":  []byte(cvhList + "#EXTINF:0.5,\n0.ts\n#EXTINF:0.5,\n1.ts\n#EXT-X-ENDLIST\n"),
		"/low/v.m3u8": []byte(cvhList + "#EXTINF:0.5,\nx.ts\n#EXT-X-ENDLIST\n"),
		"/hi/0.ts":    a, "/hi/1.ts": b, "/low/x.ts": cvhPiece(0xcc)})
	if err != nil || !bytes.Equal(out, append(append([]byte{}, a...), b...)) {
		t.Errorf("the best quality's two pieces were not what readers got: %d bytes, %v", len(out), err)
	}
	// The best quality on another server: not read (the bridge only reads this proxy's own addresses).
	elsewhere := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900\nhttp://other.test/hi/v.m3u8\n"
	out, err = cvhBridge(context.Background(), served{"/p.m3u8": []byte(elsewhere), "/hi/v.m3u8": []byte(cvhList + "#EXTINF:1,\n0.ts\n#EXT-X-ENDLIST\n"), "/hi/0.ts": a})
	if cvhStatus(err) != 502 || len(out) != 0 {
		t.Errorf("a quality on another server: %d bytes, %v; want nothing and 502", len(out), err)
	}
	// A list of qualities that only ever leads to another list of qualities is given up on.
	loop := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900\np.m3u8\n"
	out, err = cvhBridge(context.Background(), served{"/p.m3u8": []byte(loop)})
	if cvhStatus(err) != 502 || len(out) != 0 {
		t.Errorf("qualities leading to qualities: %d bytes, %v; want nothing and 502", len(out), err)
	}
}

// A piece the playlist names on another server is left out; one whose address cannot be read ends the feed.
func TestCovHBridgePieceElsewhere(t *testing.T) {
	a, b := cvhPiece(0xa1), cvhPiece(0xb2)
	out, err := cvhBridge(context.Background(), served{"/p.m3u8": []byte(cvhList + "#EXTINF:0.5,\nhttp://other.test/0.ts\n#EXTINF:0.5,\n1.ts\n#EXT-X-ENDLIST\n"), "/0.ts": a, "/1.ts": b})
	if err != nil || !bytes.Equal(out, b) {
		t.Errorf("readers got %d bytes, %v; want only the piece on this proxy", len(out), err)
	}
	out, err = cvhBridge(context.Background(), served{"/p.m3u8": []byte(cvhList + "#EXTINF:0.5,\nhttp://%zz/0.ts\n#EXTINF:0.5,\n1.ts\n#EXT-X-ENDLIST\n"), "/0.ts": a, "/1.ts": b})
	if err == nil || errors.Is(err, errNotHLS) || len(out) != 0 {
		t.Errorf("an address that cannot be read: %d bytes, %v; want the feed ended", len(out), err)
	}
}

// A channel whose playlist is refused is asked for four times, a second apart, then given up with the answer.
func TestCovHBridgeNoPlaylist(t *testing.T) {
	var asks atomic.Int32
	began := time.Now()
	out, err := cvhBridge(context.Background(), cvhVia(func(r *http.Request) (*http.Response, error) {
		asks.Add(1)
		return cvhAnswer(r, 404, nil), nil
	}))
	if cvhStatus(err) != 404 || len(out) != 0 || asks.Load() != 4 || time.Since(began) < 2500*time.Millisecond {
		t.Errorf("ended %v after %d asks in %v; want 404 after 4 asks a second apart", err, asks.Load(), time.Since(began))
	}
	// The reader leaves while it waits to ask again: over at once.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	began = time.Now()
	if _, err := cvhBridge(ctx, served{}); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 900*time.Millisecond {
		t.Errorf("left while waiting: %v after %v", err, time.Since(began))
	}
}

// The feed ends while a playlist is being fetched: the bridge ends with the feed's own reason, whenever it lands.
func TestCovHBridgeFeedEndsMidFetch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err := cvhBridge(ctx, cvhVia(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("ended %v, want the feed's own cancel", err)
	}
	for i := 0; i < 60; i++ { // (the playlist's answer and the feed's end at the same instant)
		ctx, cancel := context.WithCancel(context.Background())
		out, err := cvhBridge(ctx, cvhVia(func(r *http.Request) (*http.Response, error) {
			cancel()
			return cvhAnswer(r, 200, []byte(cvhList+"#EXTINF:1,\n0.ts\n")), nil
		}))
		if !errors.Is(err, context.Canceled) || len(out) != 0 {
			t.Fatalf("run %d: %d bytes, %v; want nothing and the feed's own cancel", i, len(out), err)
		}
	}
}

// The reader leaves between two tries for a piece that is refused: over at once, nothing handed on.
func TestCovHBridgeLeavesBetweenPieceTries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	out, err := cvhBridge(ctx, served{"/p.m3u8": []byte(cvhList + "#EXTINF:1,\n0.ts\n")})
	if !errors.Is(err, context.DeadlineExceeded) || len(out) != 0 || time.Since(began) > 900*time.Millisecond {
		t.Errorf("%d bytes, %v after %v", len(out), err, time.Since(began))
	}
}

// A playlist that grows by many pieces at once: every one is handed on, in order. A reader that stops ends it.
func TestCovHBridgeManyPiecesAtOnce(t *testing.T) {
	var looks atomic.Int32
	list := func(n int, end bool) []byte {
		s := cvhList
		for i := 0; i < n; i++ {
			s += fmt.Sprintf("#EXTINF:0.5,\n%d.ts\n", i)
		}
		if end {
			s += "#EXT-X-ENDLIST\n"
		}
		return []byte(s)
	}
	via := cvhVia(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/p.m3u8" {
			return cvhAnswer(r, 200, list(map[bool]int{true: 4, false: 70}[looks.Add(1) == 1], looks.Load() > 1)), nil
		}
		var n int
		fmt.Sscanf(r.URL.Path, "/%d.ts", &n)
		return cvhAnswer(r, 200, cvhPiece(byte(n))), nil
	})
	out, err := cvhBridge(context.Background(), via)
	var want []byte
	for i := 1; i < 70; i++ {
		want = append(want, cvhPiece(byte(i))...)
	}
	if err != nil || !bytes.Equal(out, want) {
		t.Errorf("readers got %d bytes, %v; want pieces 1 to 69 in order (%d bytes)", len(out), err, len(want))
	}
	looks.Store(0)
	handed := 0
	err = hlsSource("http://hls.test/p.m3u8", "", via)(context.Background(), &channel{id: "cvh"}, func(d []byte) bool { handed++; return false })
	if !errors.Is(err, errStop) || handed != 1 {
		t.Errorf("a reader that stops: %v after %d handed on", err, handed)
	}
}

// What the playlist code works out, by what it gives back.
func TestCovHPlaylistSmallRules(t *testing.T) {
	if _, err := readPlaylist("#EXTM3U\n#EXT-X-TARGETDURATION:1.2.3\n#EXTINF:1,\n0.ts\n"); err == nil {
		t.Errorf("a target duration that is no number was taken")
	}
	if got := (&hlsRow{}).format(); got != "HLS" {
		t.Errorf("a live row is called %q", got)
	}
	if got := (&hlsRow{catchUp: true}).format(); got != "HLS catch-up" {
		t.Errorf("a catch-up row is called %q", got)
	}
	if got := cdnAddress(cvhURL(t, "http://someone:secret@198.51.100.1")); got != "/__cdn/http/someone:secret@198.51.100.1/" {
		t.Errorf("an address with a login in its server name and no path came out as %q", got)
	}
	for in, want := range map[string]string{"/__cdn/HTTP/198.51.100.1": "http://198.51.100.1/", "/__cdn/https/198.51.100.1/a/b.ts?x=1": "https://198.51.100.1/a/b.ts?x=1", "/other": ""} {
		if got := realAddress(in); got != want {
			t.Errorf("the real address behind %s is given as %q, want %q", in, got, want)
		}
	}
	if s := (&session{}); s.stood(mono()) {
		t.Errorf("a session never read counts as standing still")
	}
	if s := (&session{hasSeq: true, moved: mono() - 1000, target: 4}); !s.stood(mono()) {
		t.Errorf("a session that last moved 1000 s ago does not count as standing still")
	}
	// Addresses nothing could reach refuse the whole playlist, rather than pass a login through.
	if _, err := rewritePlaylist("#EXTM3U\na.ts\n", "http://%zz/", nil); err == nil {
		t.Errorf("a playlist from an address that cannot be read was rewritten")
	}
	if _, err := rewritePlaylist("#EXTM3U\n#EXTINF:1,\nhttp://[bad/a.ts\n", "http://198.51.100.1/p.m3u8", nil); err == nil {
		t.Errorf("a piece address that cannot be read was let through")
	}
	if _, err := rewritePlaylist("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"http://[bad/k\"\n#EXTINF:1,\na.ts\n", "http://198.51.100.1/p.m3u8", nil); err == nil {
		t.Errorf("a key address that cannot be read was let through")
	}
	rec := httptest.NewRecorder()
	if err := servePlaylist(rec, 200, http.Header{}, []byte("#EXTM3U\n#EXTINF:1,\nhttp://[bad/a.ts\n"), "http://198.51.100.1/p.m3u8", nil, nil, nil); err == nil || rec.Body.Len() != 0 {
		t.Errorf("a playlist that cannot be rewritten was passed on: %v, %q", err, rec.Body.String())
	}
	// Where the player reached this proxy.
	if got := askedAt(nil); got != "" {
		t.Errorf("no request: %q", got)
	}
	if got := askedAt(&http.Request{Host: "bad host/"}); got != "" {
		t.Errorf("a host that is no address: %q", got)
	}
	if got := askedAt(&http.Request{Host: "192.0.2.7:8095", TLS: &tls.ConnectionState{}}); got != "https://192.0.2.7:8095" {
		t.Errorf("reached over https: %q", got)
	}
	if got := askedAt(&http.Request{Host: "192.0.2.7:8095", Header: http.Header{"X-Forwarded-Proto": {"HTTPS"}}}); got != "https://192.0.2.7:8095" {
		t.Errorf("reached through an https server in front: %q", got)
	}
	full := fullAddresses("#EXTM3U\n#EXT-X-KEY:METHOD=NONE,URI=\"/__cdn/http/198.51.100.1/k\"\n/__cdn/http/198.51.100.1/a.ts\n#EXT-X-ENDLIST\n", "http://192.0.2.7:8095")
	if !strings.Contains(full, `URI="http://192.0.2.7:8095/__cdn/http/198.51.100.1/k"`) || !strings.Contains(full, "\nhttp://192.0.2.7:8095/__cdn/http/198.51.100.1/a.ts\n") {
		t.Errorf("a complete playlist's addresses were not written in full:\n%s", full)
	}
	// Packed playlists: what does not unpack whole is left as it came.
	if got := unpack(http.Header{"Content-Encoding": {"gzip"}}, []byte("#EXTM3U not packed")); string(got) != "#EXTM3U not packed" {
		t.Errorf("a playlist said to be packed that is not came out as %q", got)
	}
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	z.Write(make([]byte, 5<<20))
	z.Close()
	if got := unpack(http.Header{"Content-Encoding": {"gzip"}}, packed.Bytes()); !bytes.Equal(got, packed.Bytes()) {
		t.Errorf("a playlist that unpacks to more than 4 MB came out as %d bytes, want it left as it came (%d)", len(got), packed.Len())
	}
	// A password with a quote and a backslash, as JSON writes it.
	if re := regexp.MustCompile("^" + jsonForms(`p"a\b`) + "$"); !re.MatchString(`p\"a\\b`) || re.MatchString(`p"a\b`) {
		t.Errorf("the pattern %s does not match the password as JSON writes it", re)
	}
}

// A film's playlist: its target duration is noted, and its pieces count as the film's.
func TestCovHFilmPartsNoted(t *testing.T) {
	f := newFront(provider{Name: "CvH", URL: "http://198.51.100.7", User: "realU", Password: "realP", Port: "18741", LiveTV: "hls"},
		player{User: "tv", Password: "easy"})
	s := &session{what: what{"vod", "9"}}
	s.notePart([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:7\n#EXTINF:7,\nseg1.ts\n#EXT-X-ENDLIST\n"), "http://198.51.100.8/film/v.m3u8", f)
	if s.target != 7 || !s.pieces["/__cdn/http/198.51.100.8/film/seg1.ts"] {
		t.Errorf("target %v, pieces %v", s.target, s.pieces)
	}
	// With the movie speed set, what the playlist names is read at that speed.
	sp := &speed{rate: 1000}
	rec := httptest.NewRecorder()
	if err := servePlaylist(rec, 200, http.Header{}, []byte("#EXTM3U\n#EXTINF:7,\ncvhfilm1.ts\n#EXT-X-ENDLIST\n"), "http://198.51.100.8/film/v.m3u8", f, sp, nil); err != nil {
		t.Fatal(err)
	}
	found := false
	mu.Lock()
	for k, part := range filmParts {
		if strings.Contains(k, "cvhfilm1.ts") {
			found = found || part.p == sp
			delete(filmParts, k)
		}
	}
	mu.Unlock()
	if !found || !strings.Contains(rec.Body.String(), "/__cdn/http/198.51.100.8/film/cvhfilm1.ts") {
		t.Errorf("the film's piece was not noted for its speed (found %v), playlist:\n%s", found, rec.Body.String())
	}
}

// A playlist with a number and no target duration: nothing is said about how long it stood still.
func TestCovHPlaylistMoveNoTarget(t *testing.T) {
	b := captureLog(t)
	setLogLevel("everything")
	s := &session{what: what{"ch", "cvhNoTarget"}}
	s.note([]byte("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:1\n"))
	s.note([]byte("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:2\n"))
	if s.seq != 2 || !s.hasSeq || s.moved <= 0 {
		t.Errorf("seq %d, read %v, moved %v", s.seq, s.hasSeq, s.moved)
	}
	if lines := linesWith(b.String(), "cvhNoTarget"); len(lines) != 0 {
		t.Errorf("a move was logged with no target duration known: %v", lines)
	}
	s.target = 4
	s.note([]byte("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:3\n"))
	if lines := linesWith(b.String(), "cvhNoTarget", "a live playlist moved on"); len(lines) != 1 {
		t.Errorf("with the target known the move is logged once at the everything level, got %v", lines)
	}
}

// Fetching a playlist on a video server: what is refused before or while following its redirects.
func TestCovHFetchSharedRefusals(t *testing.T) {
	fp := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/cvh/loop.m3u8":
			http.Redirect(w, r, "/cvh/loop.m3u8", 302)
		default:
			return false
		}
		return true
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, _, err := fetchShared(ctx, "ftp://198.51.100.1/a.m3u8", http.Header{}, 5, nil, false); cvhStatus(err) != 403 {
		t.Errorf("an ftp address: %v, want 403", err)
	}
	if _, _, err := fetchShared(ctx, fp.srv.URL+"/cvh/loop.m3u8", http.Header{}, 5, nil, false); cvhStatus(err) != 502 || fp.count(fp.hits, "/cvh/loop.m3u8") != 10 {
		t.Errorf("a redirect to itself: %v after %d asks, want 502 after 10", err, fp.count(fp.hits, "/cvh/loop.m3u8"))
	}
	// A server whose name gets no answer and was never looked up before: the error is the look-up's own.
	lctx, lcancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer lcancel()
	if resp, _, err := fetchShared(lctx, "http://cvh-nowhere.invalid/a.m3u8", http.Header{}, 5, nil, false); err == nil || cvhStatus(err) != 0 || resp != nil {
		t.Errorf("a name that leads nowhere: %v, %v", resp, err)
	}
	mu.Lock()
	_, kept := led["cvh-nowhere.invalid"]
	mu.Unlock()
	if kept {
		t.Errorf("a look-up that failed was kept as an answer")
	}
}

// The lists of names looked up are emptied once they hold more than 2000.
func TestCovHNameListsEmptied(t *testing.T) {
	big := func() map[string]checked {
		m := map[string]checked{}
		for i := 0; i <= 2000; i++ {
			m[fmt.Sprint("cvh", i, ".example")] = checked{mono(), true}
		}
		return m
	}
	mu.Lock()
	wasChecks, wasLed := checks, led
	checks, led = big(), big()
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); checks, led = wasChecks, wasLed; mu.Unlock() })
	if !nameOK(context.Background(), "198.51.100.77") {
		t.Errorf("an outside address was refused")
	}
	if home, err := ledHome(context.Background(), "198.51.100.78"); home || err != nil {
		t.Errorf("an outside address: home %v, %v", home, err)
	}
	mu.Lock()
	c, l := len(checks), len(led)
	_, c1 := checks["198.51.100.77"]
	_, l1 := led["198.51.100.78"]
	mu.Unlock()
	if c != 1 || l != 1 || !c1 || !l1 {
		t.Errorf("after the look-ups the lists hold %d and %d names, want only the new one each", c, l)
	}
}

// Sessions and locks nobody used for long are forgotten; playlists that are none are not kept as sessions.
func TestCovHSessionsKeptAndForgotten(t *testing.T) {
	f := newFront(provider{Name: "CvH", URL: "http://198.51.100.7", User: "realU", Password: "realP", Port: "18742", LiveTV: "hls"},
		player{User: "tv", Password: "easy"})
	mu.Lock()
	sessions["cvh idle"] = &session{used: mono() - 1000}
	sessions["cvh fresh"] = &session{used: mono()}
	locks["cvh idle"] = make(chan struct{}, 1)
	forgetIdle()
	_, idle := sessions["cvh idle"]
	_, fresh := sessions["cvh fresh"]
	_, lock := locks["cvh idle"]
	delete(sessions, "cvh fresh")
	mu.Unlock()
	if idle || !fresh || lock {
		t.Errorf("idle session kept %v, fresh one kept %v, idle lock kept %v", idle, fresh, lock)
	}
	bad := []byte("#EXTM3U\n#EXTINF:1,\nhttp://[bad/a.ts\n")
	f.keepDirect("cvh key", "http://198.51.100.7/p.m3u8", "192.0.2.9", what{"ch", "5"}, []byte("<html>no playlist</html>"))
	f.keepDirect("cvh key", "http://198.51.100.7/p.m3u8", "192.0.2.9", what{"ch", "5"}, bad)
	f.keepLive("cvh key", "http://198.51.100.7/p.m3u8", "192.0.2.9", "5", "cvh seen", what{"ch", "5"}, bad)
	mu.Lock()
	_, d := sessions["cvh key direct"]
	_, l := sessions["cvh key live"]
	mu.Unlock()
	if d || l {
		t.Errorf("an answer that is no playlist was kept as a session (catch-up %v, live %v)", d, l)
	}
	// A live playlist the provider answered itself is counted, and the list of channels just seen stays small.
	mu.Lock()
	for i := 0; i <= 300; i++ {
		hlsSeen[fmt.Sprint("cvh seen ", i)] = mono() - 100
	}
	mu.Unlock()
	f.keepLive("cvh key", "http://198.51.100.7/p.m3u8", "192.0.2.9", "5", "cvh seen new", what{"ch", "5"}, []byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4,\na.ts\n"))
	mu.Lock()
	s := sessions["cvh key live"]
	_, old := hlsSeen["cvh seen 7"]
	_, seen := hlsSeen["cvh seen new"]
	row := hlsRows["192.0.2.9 http://198.51.100.7 5"]
	delete(sessions, "cvh key live")
	delete(hlsSeen, "cvh seen new")
	delete(hlsRows, "192.0.2.9 http://198.51.100.7 5")
	mu.Unlock()
	if s == nil || s.who["192.0.2.9"] == 0 || !s.pieces["/a.ts"] || old || !seen || row == nil {
		t.Errorf("session %+v, old entries kept %v, new one kept %v, row %v", s, old, seen, row)
	}
}

type cvhBadBody struct{}

func (cvhBadBody) Read([]byte) (int, error) { return 0, errors.New("the player's connection broke") }

type cvhBadWriter struct{}

func (cvhBadWriter) Write([]byte) (int, error) { return 0, errors.New("the player is gone") }

type cvhZeros struct{}

func (cvhZeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// The login answer and the lists, piece by piece.
func TestCovHAPISmallRules(t *testing.T) {
	f := newFront(provider{Name: "CvH", URL: "http://198.51.100.7", User: "realU", Password: "realP", Port: "18743", LiveTV: "ts"},
		player{User: "tv", Password: "easy"})
	// A form whose body cannot be read, and a request that names no host: answered 400, the provider not asked.
	req := httptest.NewRequest("POST", "/player_api.php", cvhBadBody{})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("a form that cannot be read: %d, want 400", rec.Code)
	}
	req = httptest.NewRequest("GET", "/player_api.php?username=tv&password=easy", nil)
	req.Host = ""
	rec = httptest.NewRecorder()
	f.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("a request with no host: %d, want 400", rec.Code)
	}
	// server_info that is no object names no server: passed on as it came.
	text := `{"user_info":{"auth":1},"server_info":5,"more":1}`
	if rd, err := playerServer(strings.NewReader(text), "192.0.2.7:8095"); err != nil {
		t.Error(err)
	} else if got, _ := io.ReadAll(rd); string(got) != text {
		t.Errorf("came out as %s", got)
	}
	// The words alone, earlier in the answer, are not taken for it.
	rd, err := playerServer(strings.NewReader(`{"message":"server_info","server_info":{"url":"provider.example","port":"80"}}`), "192.0.2.7:8095")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(rd); !strings.Contains(string(got), `"url":"192.0.2.7"`) || !strings.Contains(string(got), `"port":"8095"`) || !strings.Contains(string(got), `"message":"server_info"`) {
		t.Errorf("came out as %s", got)
	}
	// A login answer that never names a server and never ends is given up at 64 MB.
	if _, err := playerServer(io.LimitReader(cvhZeros{}, 70<<20), "192.0.2.7:8095"); cvhStatus(err) != 502 {
		t.Errorf("an endless login answer: %v, want 502", err)
	}
	// A player that is gone: the list stops being passed on.
	if err := apiStream(cvhBadWriter{}, strings.NewReader(`[{"icon":"http://img.example/a.png"}]`), []byte(`"http://192.0.2.7:8095/__cdn/`), nil, false); err == nil || !strings.Contains(err.Error(), "the player is gone") {
		t.Errorf("writing to a player that is gone: %v", err)
	}
}
