package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func cvhFront(t *testing.T, base, prt, mode string) (*front, *httptest.Server) {
	f := newFront(provider{Name: "CvH" + prt, URL: base, User: "realU", Password: "realP", Port: port(prt), LiveTV: mode},
		player{User: "tv", Password: "easy"})
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func cvhURL(t *testing.T, s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func cvhDo(t *testing.T, method, addr, text string, hdr ...string) (*http.Response, string) {
	t.Helper()
	var rd io.Reader
	if text != "" {
		rd = strings.NewReader(text)
	}
	req, _ := http.NewRequest(method, addr, rd)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, addr, err)
	}
	return resp, body(resp)
}

// The small rules of the front door, each by what it answers.
func TestCovHFrontSmallRules(t *testing.T) {
	f := newFront(provider{Name: "CvH", URL: "http://198.51.100.7", User: "realU", Password: "realP", Port: "18721", LiveTV: "ts"},
		player{User: "tv", Password: "easy"})
	if got := cleanPath(""); got != "/" {
		t.Errorf("an empty path is read as %q, want /", got)
	}
	if got := cleanSlashes("/a//b///c"); got != "/a/b/c" {
		t.Errorf("doubled slashes came out as %q", got)
	}
	// (a pair with no value and a pair that cannot be read stay as written; the login next to them is swapped)
	if got := f.swapQuery("flag&x=%zz&username=tv&password=easy"); got != "flag&x=%zz&username=realU&password=realP" {
		t.Errorf("the query came out as %q", got)
	}
	// An address whose path would read as another server once the login is swapped is not given in the easy form.
	if p, ok := f.easyForm(cvhURL(t, "http://198.51.100.7//[::1/realU/realP/1.ts")); ok || p != "" {
		t.Errorf("an address that cannot be read back was given as %q", p)
	}
	for _, addr := range []string{"ftp://198.51.100.9/vod/realU/realP/1.mkv", "http://someone@198.51.100.9/vod/realU/realP/1.mkv"} {
		if p, ok := f.elsewhere(cvhURL(t, addr)); ok || p != "" {
			t.Errorf("%s was given to a player as %q", addr, p)
		}
	}
	rec := httptest.NewRecorder()
	c := &counted{ResponseWriter: rec, kind: "other"}
	if n, err := c.Write([]byte("abc")); n != 3 || err != nil || c.status != 200 || c.bytes != 3 || rec.Body.String() != "abc" {
		t.Errorf("an answer written with no status: %d bytes, %v, status %d, counted %d", n, err, c.status, c.bytes)
	}
	if got := clientOf(&http.Request{RemoteAddr: "no port here"}); got != "a player" {
		t.Errorf("a connection with no readable address is named %q", got)
	}
	closed, called := &cvhCloser{}, false
	if err := (&cancelBody{closed, func() { called = true }}).Close(); err != nil || !closed.closed || !called {
		t.Errorf("closing a carried-on piece: %v, body closed %v, request let go %v", err, closed.closed, called)
	}
}

type cvhCloser struct{ closed bool }

func (c *cvhCloser) Read([]byte) (int, error) { return 0, io.EOF }
func (c *cvhCloser) Close() error             { c.closed = true; return nil }

// A second server is remembered for its login only while there are few: past 500 the address is not given in
// the easy form, and nothing more is remembered.
func TestCovHFrontTooManyLoginServers(t *testing.T) {
	f := newFront(provider{Name: "CvH", URL: "http://198.51.100.7", User: "realU", Password: "realP", Port: "18722", LiveTV: "ts"},
		player{User: "tv", Password: "easy"})
	mu.Lock()
	was := loginServers
	loginServers = map[string]bool{}
	for i := 0; i < 500; i++ {
		loginServers[fmt.Sprint("cvh ", i)] = true
	}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); loginServers = was; mu.Unlock() })
	p, ok := f.elsewhere(cvhURL(t, "http://198.51.100.9/vod/realU/realP/1.mkv"))
	mu.Lock()
	n, known := len(loginServers), loginServers["18722 http/198.51.100.9"]
	mu.Unlock()
	if ok || known || n != 500 || strings.Contains(p, "realU") {
		t.Errorf("server 501: given as %q (ok %v), remembered %v, %d servers", p, ok, known, n)
	}
	// One that is known already still goes through.
	mu.Lock()
	loginServers["18722 http/198.51.100.10"] = true
	mu.Unlock()
	if p, ok := f.elsewhere(cvhURL(t, "http://198.51.100.10/vod/realU/realP/1.mkv")); !ok || p != "/__cdn/http/198.51.100.10/vod/tv/easy/1.mkv" {
		t.Errorf("a known server's address was given as %q (ok %v)", p, ok)
	}
	// An address on a known server with no login in it goes on as it is.
	if got := f.realForm("http", "198.51.100.10", "http://198.51.100.10/plain/x.ts?a=1"); got != "http://198.51.100.10/plain/x.ts?a=1" {
		t.Errorf("an address with no login went on as %q", got)
	}
}

// What the front door refuses or answers itself, without asking any server.
func TestCovHFrontAnswersItself(t *testing.T) {
	asked := 0
	fp := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool { asked++; return false })
	_, srv := cvhFront(t, fp.srv.URL, "18723", "ts")
	mu.Lock()
	checks["cvh-home.example"] = checked{mono(), false}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); delete(checks, "cvh-home.example"); mu.Unlock() })
	for _, c := range []struct {
		method, path string
		status       int
		says         string
	}{
		{"GET", "/__cdn/http/192.168.1.5/x.ts", 403, ""},
		{"POST", "/__cdn/http/198.51.100.5/x.ts", 405, ""},
		{"GET", "/__cdn/ftp/198.51.100.5/x.ts", 404, ""},
		{"GET", "/__cdn/http/:8080/x.ts", 403, "No server named."},
		{"GET", "/__cdn/http/cvh-home.example/x.ts", 403, "home network"},
		{"GET", "/__cdu/http/198.51.100.5/x.ts", 404, ""},
	} {
		resp, text := cvhDo(t, c.method, srv.URL+c.path, "")
		if resp.StatusCode != c.status || !strings.Contains(text, c.says) {
			t.Errorf("%s %s: status %d, %q; want %d and %q", c.method, c.path, resp.StatusCode, text, c.status, c.says)
		}
	}
	if asked != 0 {
		t.Errorf("the provider was asked %d times for addresses the front door refuses", asked)
	}
	if resp, text := cvhDo(t, "GET", srv.URL+"/status", ""); (resp.StatusCode != 200 && resp.StatusCode != 503) || !strings.Contains(text, "<html") {
		t.Errorf("the status page: %d, %d bytes", resp.StatusCode, len(text))
	}
}

// A name that passes the first look and then leads to this machine when it is dialed is still refused.
func TestCovHFrontNameLeadsHomeWhenDialed(t *testing.T) {
	name := ""
	for _, n := range []string{"ip6-loopback", "ip6-localhost"} {
		if a, err := net.LookupHost(n); err == nil && len(a) > 0 {
			name = n
			break
		}
	}
	if name == "" {
		t.Skip("no name here that leads to this machine")
	}
	_, srv := cvhFront(t, "http://198.51.100.7", "18724", "ts")
	resp, text := cvhDo(t, "GET", srv.URL+"/__cdn/http/"+name+"/x.ts", "")
	if resp.StatusCode != 403 || !strings.Contains(text, "home network") {
		t.Errorf("asked fresh: %d %q, want 403 and why", resp.StatusCode, text)
	}
	mu.Lock()
	was, had := checks[name]
	checks[name] = checked{mono(), true}
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		if delete(checks, name); had {
			checks[name] = was
		}
		mu.Unlock()
	})
	if resp, _ := cvhDo(t, "GET", srv.URL+"/__cdn/http/"+name+"/x.ts", ""); resp.StatusCode != 403 {
		t.Errorf("believed good, then dialed: %d, want 403", resp.StatusCode)
	}
}

// A player that hangs up before a piece was answered (a channel change): one line at the debug level, no warning.
func TestCovHFrontPieceGivenUpIsNoWarning(t *testing.T) {
	release := make(chan struct{})
	fp := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool { <-release; return false })
	defer close(release)
	_, srv := cvhFront(t, "http://198.51.100.7", "18725", "ts")
	b := captureLog(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/__cdn/http/"+strings.TrimPrefix(fp.srv.URL, "http://")+"/cvh/piece.ts", nil)
	if resp, err := devClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatalf("the piece was answered %d", resp.StatusCode)
	}
	eventually(t, func() bool { return len(linesWith(b.String(), "provider=CvH18725", "kind=cdn", "status=0")) == 1 }, "the access line")
	if line := linesWith(b.String(), "provider=CvH18725", "kind=cdn", "status=0")[0]; !strings.Contains(line, "DBG") {
		t.Errorf("the line is not at the debug level: %s", line)
	}
}

// What goes on to the provider as it is, and what comes back when the provider cannot be asked properly.
func TestCovHFrontPassedOn(t *testing.T) {
	fp := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/cvh/form":
			b, _ := io.ReadAll(r.Body)
			io.WriteString(w, r.Method+" "+string(b))
		case "/cvh/packed":
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(404)
			io.WriteString(w, "not packed, /movie/realU/realP/1.mkv was not found")
		case "/cvh/cut":
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(404)
			io.WriteString(w, "short page")
			w.(http.Flusher).Flush()
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
		default:
			return false
		}
		return true
	})
	_, srv := cvhFront(t, fp.srv.URL, "18726", "ts")
	if resp, text := cvhDo(t, "POST", srv.URL+"/cvh/form", "a=1&b=2"); resp.StatusCode != 200 || text != "POST a=1&b=2" {
		t.Errorf("a request with a body reached the provider as %q (%d)", text, resp.StatusCode)
	}
	// An error page said to be packed that is not: its status goes on, the page is left out.
	resp, text := cvhDo(t, "GET", srv.URL+"/cvh/packed", "", "Accept-Encoding", "gzip")
	if resp.StatusCode != 404 || text != "" || resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("a badly packed error page: %d, %q, Content-Encoding %q; want 404 and no page", resp.StatusCode, text, resp.Header.Get("Content-Encoding"))
	}
	// An error page that breaks off: the player sees a broken answer, not a short page given as whole.
	req, _ := http.NewRequest("GET", srv.URL+"/cvh/cut", nil)
	if resp, err := devClient.Do(req); err == nil {
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil {
			t.Errorf("a broken error page was given as a whole answer: %d %q", resp.StatusCode, b)
		}
	}
	// A provider address with a login written into its server name is never asked.
	f := newFront(provider{Name: "CvH", URL: "http://someone:secret@" + strings.TrimPrefix(fp.srv.URL, "http://"), User: "realU", Password: "realP", Port: "18727", LiveTV: "ts"},
		player{User: "tv", Password: "easy"})
	before := fp.count(fp.hits, "/cvh/form")
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest("GET", "/cvh/form", nil))
	if rec.Code != 502 || fp.count(fp.hits, "/cvh/form") != before {
		t.Errorf("status %d, provider asked %d more times; want 502 and never asked", rec.Code, fp.count(fp.hits, "/cvh/form")-before)
	}
}

// The settings are sorted into what starts and what the status page says about the rest.
func TestCovHCheckProviders(t *testing.T) {
	b := captureLog(t)
	s := &settings{}
	if err := s.parse([]byte(`{"player":{"user":"live","password":"easy"},"providers":[{"name":"CvhA","url":"http://198.51.100.7","user":"u","password":"p","port":18731,"live_tv":"ts"}]}`)); err != nil {
		t.Fatal(err)
	}
	good, notes := checkProviders(s)
	if p := notes["problems"].([]any); len(good) != 0 || len(p) != 1 || !strings.Contains(fmt.Sprint(p[0]), "player username") || len(notes["providers"].([]any)) != 0 {
		t.Errorf("a bad player login: %d providers start, notes %v", len(good), notes)
	}
	if len(linesWith(b.String(), "PROXY SETTINGS PROBLEM", "player username")) != 1 {
		t.Errorf("the log does not say why nothing starts:\n%s", b.String())
	}
	if err := s.parse([]byte(`{"player":{"user":"tv","password":"easy"},"providers":[{"name":"CvhBad","url":"nowhere","user":"u","password":"p","port":18732,"live_tv":"ts"},` +
		`{"name":"CvhGood","url":"http://198.51.100.7","user":"u","password":"p","port":18733,"live_tv":"ts"}]}`)); err != nil {
		t.Fatal(err)
	}
	good, notes = checkProviders(s)
	list := notes["providers"].([]any)
	if len(good) != 1 || good[0].Name != "CvhGood" || len(list) != 2 || list[0].(map[string]any)["ok"] != false || list[0].(map[string]any)["why"] == "" || list[1].(map[string]any)["ok"] != true {
		t.Errorf("one bad provider of two: %d start, notes %v", len(good), notes)
	}
	if len(linesWith(b.String(), "PROVIDER CvhBad SKIPPED")) != 1 {
		t.Errorf("the log does not name the provider left out:\n%s", b.String())
	}
}

func cvhFreePort(t *testing.T) string {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	return p
}

// The proxy part with settings it cannot read stops with code 2 and says why.
func TestCovHProxyUnreadableSettings(t *testing.T) {
	b := captureLog(t)
	stop := make(chan struct{})
	defer close(stop)
	if code := runProxy(strings.NewReader(`{"player":`), stop); code != 2 {
		t.Errorf("code %d, want 2", code)
	}
	if len(linesWith(b.String(), "the proxy part could not read its settings")) != 1 {
		t.Errorf("the log does not say so:\n%s", b.String())
	}
}

// The proxy part with no provider to start says so, takes over when the VPN came up and the names file the
// launcher handed it open, and ends with code 0 when told to stop.
func TestCovHProxyNothingToStart(t *testing.T) {
	b := captureLog(t)
	names, err := os.CreateTemp(t.TempDir(), "names-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer names.Close()
	mu.Lock()
	wasFronts, wasVPN := fronts, vpnChanged
	fronts = map[string]*front{}
	mu.Unlock()
	// The proxy part makes a file of its own from the number it is handed, so it is handed a number of its own
	// (a copy of the descriptor), and that file is closed here. Handed the test's own number, two files owned
	// one descriptor: the second was left to the collector, which closed the number later, when another test's
	// connection had it ("bad file descriptor", now and then).
	handed, err := syscall.Dup(int(names.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	wasFile, wasFD := namesFile, namesFD
	t.Cleanup(func() {
		mu.Lock()
		fronts, vpnChanged = wasFronts, wasVPN
		mu.Unlock()
		if namesFD != nil && namesFD != wasFD {
			namesFD.Close()
		} else {
			syscall.Close(handed) // (the proxy part never took it)
		}
		namesFile, namesFD = wasFile, wasFD
	})
	t.Setenv("COAXIAL_VPN_UP_AT", strconv.FormatInt(time.Now().Add(-100*time.Second).Unix(), 10))
	t.Setenv("COAXIAL_NAMES_FD", strconv.Itoa(handed))
	t.Setenv("COAXIAL_NAMES_FILE", "")
	stop, done := make(chan struct{}), make(chan int, 1)
	go func() {
		done <- runProxy(strings.NewReader(`{"player":{"user":"tv","password":"easy"},"providers":[]}`), stop)
	}()
	eventually(t, func() bool { return len(linesWith(b.String(), "NO PROVIDERS STARTED")) == 1 }, "saying that nothing started")
	time.Sleep(100 * time.Millisecond)
	close(stop)
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("code %d, want 0", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy part did not stop")
	}
	mu.Lock()
	ago := mono() - vpnChanged
	mu.Unlock()
	if ago < 99 || ago > 110 {
		t.Errorf("the VPN is taken to have come up %.0f s ago, want about 100", ago)
	}
	if namesFD == nil || int(namesFD.Fd()) != handed {
		t.Errorf("the names file handed over open was not taken")
	}
}

// A provider whose port is still held for a moment starts once it is let go; one whose port stays held is left
// out and named; and stopping ends every channel that is playing.
func TestCovHProxyPortsAndStop(t *testing.T) {
	b := captureLog(t)
	fp := newFakeProv(t, true, nil)
	late, never := cvhFreePort(t), cvhFreePort(t)
	lnLate, err := net.Listen("tcp", ":"+late)
	if err != nil {
		t.Fatal(err)
	}
	lnNever, err := net.Listen("tcp", ":"+never)
	if err != nil {
		t.Fatal(err)
	}
	defer lnNever.Close()
	time.AfterFunc(400*time.Millisecond, func() { lnLate.Close() })
	conf := `{"player":{"user":"tv","password":"easy"},"providers":[` +
		`{"name":"CvhLate","url":"` + fp.srv.URL + `","user":"one","password":"p","port":` + late + `,"connections":2,"live_tv":"ts"},` +
		`{"name":"CvhNever","url":"` + fp.srv.URL + `","user":"two","password":"p","port":` + never + `,"live_tv":"ts"}]}`
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { runProxy(strings.NewReader(conf), stop); close(done) }()
	stopped := false
	end := func() {
		if !stopped {
			stopped = true
			close(stop)
			<-done
		}
		mu.Lock()
		delete(fronts, late)
		delete(accounts, late)
		mu.Unlock()
	}
	defer end()
	for until := time.Now().Add(9 * time.Second); len(linesWith(b.String(), "ready, for")) == 0 && time.Now().Before(until); {
		time.Sleep(50 * time.Millisecond)
	}
	if len(linesWith(b.String(), "PROVIDER CvhNever NOT STARTED", "port "+never)) != 1 {
		t.Errorf("the provider whose port stayed held was not named as left out:\n%s", b.String())
	}
	resp := ask(t, "http://127.0.0.1:"+late, "tv1", "/live/tv/easy/7.ts")
	if resp.StatusCode != 200 {
		t.Fatalf("the provider whose port was let go answers %d", resp.StatusCode)
	}
	end()
	if !ended(resp) {
		t.Errorf("the channel went on playing after the proxy part stopped")
	}
}
