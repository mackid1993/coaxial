package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// cvsWorld: an empty program for one test (no provider, nothing playing, no names, no account answers), with
// the exit address and the ping already known so nothing is asked of the internet. Everything is put back.
func cvsWorld(t *testing.T) {
	t.Helper()
	mu.Lock()
	kFronts, kChannels, kRows, kSeen, kFilms, kNames, kAccounts := fronts, channels, hlsRows, hlsSeen, films, channelNames, accounts
	kWhere, kPing := keptValues["where"], keptValues["ping"]
	kNotes, kIP, kChanged, kPlayed := startNotes, lastIP, vpnChanged, lastPlayed
	fronts, channels, hlsRows, hlsSeen, films = map[string]*front{}, map[string]*channel{}, map[string]*hlsRow{}, map[string]float64{}, map[string]*film{}
	channelNames, accounts = map[string]*nameList{}, map[string]*accountState{}
	keptValues["where"] = &keptValue{at: mono(), value: map[string]any{"ip": "192.0.2.1"}}
	keptValues["ping"] = &keptValue{at: mono(), value: 20.0}
	startNotes, lastPlayed = nil, 0
	mu.Unlock()
	kPlayedAt := playedAt.Swap(0)
	t.Cleanup(func() { playedAt.Store(kPlayedAt) })
	kFile, kFD := namesFile, namesFD
	namesFile, namesFD = "", nil
	t.Cleanup(func() {
		time.Sleep(50 * time.Millisecond) // (what the test started in the background has looked by now)
		mu.Lock()
		fronts, channels, hlsRows, hlsSeen, films, channelNames, accounts = kFronts, kChannels, kRows, kSeen, kFilms, kNames, kAccounts
		keptValues["where"], keptValues["ping"] = kWhere, kPing
		startNotes, lastIP, vpnChanged, lastPlayed = kNotes, kIP, kChanged, kPlayed
		mu.Unlock()
		namesFile, namesFD = kFile, kFD
	})
}

// cvsProvider: a stand-in provider on the given port of this program (call cvsWorld first).
func cvsProvider(t *testing.T, at string, h http.HandlerFunc) *front {
	t.Helper()
	prov := httptest.NewUnstartedServer(h)
	prov.Listener = publicListener(t)
	prov.Start()
	t.Cleanup(prov.Close)
	f := newFront(provider{Name: "Prov" + at, URL: prov.URL, User: "u", Password: "p", Port: port(at), LiveTV: "ts"},
		player{User: "tv", Password: "easy"})
	mu.Lock()
	fronts[at] = f
	mu.Unlock()
	return f
}

// cvsFront: a provider that is never asked anything.
func cvsFront(at, name, mode string) *front {
	f := newFront(provider{Name: name, URL: "http://198.51.100.20:8080", User: "u", Password: "p", Port: port(at), LiveTV: mode},
		player{User: "tv", Password: "easy"})
	mu.Lock()
	fronts[at] = f
	mu.Unlock()
	return f
}

func cvsHas(t *testing.T, what, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("%s: %q is missing", what, p)
		}
	}
}

func cvsHasNot(t *testing.T, what, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(text, p) {
			t.Errorf("%s: %q should not be there", what, p)
		}
	}
}

// Values from a JSON answer are written and judged as the Python program did.
func TestCovSJSONValuesAsText(t *testing.T) {
	for _, c := range []struct {
		v    any
		text string
		yes  bool
	}{
		{nil, "None", false}, {true, "True", true}, {false, "False", false}, {"", "", false}, {"a", "a", true},
		{json.Number("0"), "0", false}, {json.Number("2.5"), "2.5", true}, {[]any{}, "[]", false}, {[]any{"x"}, "[x]", true},
		{map[string]any{}, "map[]", false}, {map[string]any{"k": "v"}, "map[k:v]", true}, {7, "7", true},
	} {
		if got := pyStr(c.v); got != c.text {
			t.Errorf("pyStr(%#v) = %q, want %q", c.v, got, c.text)
		}
		if got := truthy(c.v); got != c.yes {
			t.Errorf("truthy(%#v) = %v, want %v", c.v, got, c.yes)
		}
	}
	if got, want := esc(`<a href="x">&'`), `&lt;a href=&quot;x&quot;&gt;&amp;&#x27;`; got != want {
		t.Errorf("esc wrote %q, want %q", got, want)
	}
	if got := esc(nil); got != "None" {
		t.Errorf("esc(nil) = %q, want None", got)
	}
	if plural(1, "one", "many") != "one" || plural(2, "one", "many") != "many" || plural(0, "one", "many") != "many" {
		t.Errorf("plural picks the wrong word")
	}
}

// An answer from outside that failed is not kept: the old value is gone, and it is not asked again at once.
func TestCovSKeptForgetsAFailedAnswer(t *testing.T) {
	const name = "cvs-kept"
	t.Cleanup(func() { mu.Lock(); delete(keptValues, name); mu.Unlock() })
	asks := 0
	if got := kept(name, 300, func(context.Context) (any, error) { asks++; return "one", nil }); got != "one" {
		t.Fatalf("control: the first answer was %v, want one", got)
	}
	mu.Lock()
	keptValues[name].at = -1e9 // (long ago: due again)
	mu.Unlock()
	if got := kept(name, 300, func(context.Context) (any, error) { asks++; return "junk", errors.New("no answer") }); got != nil {
		t.Errorf("a failed ask left %v as the value, want nothing", got)
	}
	if got := kept(name, 300, func(context.Context) (any, error) { asks++; return "three", nil }); got != nil || asks != 2 {
		t.Errorf("right after a failure: value %v after %d asks, want nothing and 2 asks (a failure is retried after a minute)", got, asks)
	}
}

// cvsLookup: the public address look-up answered by a stand-in (certificate checked, as for the real one).
func cvsLookup(t *testing.T, h http.HandlerFunc) (asked *atomic.Value) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	asked = &atomic.Value{}
	was := checkedTransport
	checkedTransport = &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "example.com"},
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			asked.Store(addr)
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}}
	t.Cleanup(func() { checkedTransport = was })
	return asked
}

func cvsForgetWhere() { mu.Lock(); delete(keptValues, "where"); mu.Unlock() }

// The public address look-up: a good answer is kept and its address noted; an error answer or no connection
// leaves nothing, and a new address is said in the log.
func TestCovSPublicAddressLookUp(t *testing.T) {
	cvsWorld(t)
	longQuiet(t) // (the look-up is made only once nothing has played for a quiet spell: here that was long ago)
	mu.Lock()
	wasHanded := whereHanded
	whereHanded = false // (and only where the VPN program has no record of its own to hand over)
	mu.Unlock()
	wasSocks := socksMoved.Swap(0)
	t.Cleanup(func() { mu.Lock(); whereHanded = wasHanded; mu.Unlock(); socksMoved.Store(wasSocks) })
	log := captureLog(t)
	var status atomic.Int32
	var ip atomic.Value
	status.Store(200)
	ip.Store("192.0.2.44")
	asked := cvsLookup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/json" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(int(status.Load()))
		io.WriteString(w, `{"ip":"`+ip.Load().(string)+`","city":"Testville"}`)
	})
	cvsForgetWhere()
	mu.Lock()
	lastIP = ""
	mu.Unlock()
	v := whereAmI()
	if pyStr(field(v, "ip")) != "192.0.2.44" || pyStr(field(v, "city")) != "Testville" {
		t.Fatalf("control: the look-up gave %v", v)
	}
	if a, _ := asked.Load().(string); a != "ipinfo.io:443" {
		t.Errorf("the look-up went to %q", a)
	}
	mu.Lock()
	seen := lastIP
	mu.Unlock()
	if seen != "192.0.2.44" {
		t.Errorf("the address seen was noted as %q", seen)
	}

	cvsForgetWhere()
	status.Store(500)
	if v := whereAmI(); v != nil {
		t.Errorf("the look-up answered 500 and %v was kept as the address", v)
	}
	cvsHas(t, "log", log.String(), "background: public address look-up answered 500")

	cvsForgetWhere()
	status.Store(200)
	ip.Store("192.0.2.45")
	mu.Lock()
	vpnChanged = 0
	mu.Unlock()
	whereAmI()
	mu.Lock()
	changed := vpnChanged
	mu.Unlock()
	if changed == 0 || len(linesWith(log.String(), "the VPN's public address changed")) != 1 {
		t.Errorf("another public address was seen and that was not noted (changed at %v)", changed)
	}

	cvsForgetWhere()
	was := checkedTransport
	checkedTransport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no way out")
	}}
	defer func() { checkedTransport = was }()
	if v := whereAmI(); v != nil {
		t.Errorf("the look-up could not connect and %v was kept as the address", v)
	}
	cvsHas(t, "log", log.String(), "background: public address look-up could not be reached")
}

// A provider's API asked for a port no provider has, at an address that leads home, and at a provider whose
// first answer was a 502.
func TestCovSProviderAPIRefusalsAndSecondTry(t *testing.T) {
	cvsWorld(t)
	log := captureLog(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var r *refused
	if status, data, err := playerAPI(ctx, "18800", ""); status != 0 || data != nil || !errors.As(err, &r) || r.status != 502 {
		t.Errorf("no provider on the port: got %d %q %v, want a 502 refusal", status, data, err)
	}

	home := newFront(provider{Name: "Home", URL: "http://127.0.0.1:9", User: "u", Password: "p", Port: "18801", LiveTV: "ts"}, player{User: "tv", Password: "easy"})
	mu.Lock()
	fronts["18801"] = home
	mu.Unlock()
	began := time.Now()
	status, _, err := playerAPI(ctx, "18801", "")
	if status != 0 || !errors.As(err, &r) || r.status != 403 {
		t.Errorf("a provider address that leads home: got %d %v, want a 403 refusal", status, err)
	}
	if n := len(linesWith(log.String(), "the request was refused here", "provider=Home")); n != 2 || time.Since(began) < 500*time.Millisecond {
		t.Errorf("a failed read is tried once more after half a second: %d tries in %v", n, time.Since(began))
	}

	var hits atomic.Int32
	cvsProvider(t, "18802", func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(502)
			return
		}
		if r.URL.Query().Get("username") != "u" || r.URL.Query().Get("password") != "p" || r.URL.Query().Get("action") != "x" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `{"ok":1}`)
	})
	if status, data, err := playerAPI(ctx, "18802", "&action=x"); status != 200 || string(data) != `{"ok":1}` || err != nil || hits.Load() != 2 {
		t.Errorf("a 502, then a good answer: got %d %q %v after %d asks", status, data, err, hits.Load())
	}
}

// The account read for the status page: an error answer is shown as such and not asked again at once; after
// the wait the next good answer replaces it; an answer that is not JSON counts as a failure.
func TestCovSAccountFailuresBackOff(t *testing.T) {
	cvsWorld(t)
	longQuiet(t)
	const at = "18803"
	var hits atomic.Int32
	var mode atomic.Value
	mode.Store("403")
	cvsProvider(t, at, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch mode.Load() {
		case "403":
			w.WriteHeader(403)
		case "junk":
			io.WriteString(w, "<html>not json")
		default:
			io.WriteString(w, `{"user_info":{"auth":1,"status":"Active","exp_date":"1893456000","active_cons":"0","max_connections":"2"}}`)
		}
	})
	a := account(at, 5*time.Second)
	if a == nil || a["answer"] != 403 || hits.Load() != 1 {
		t.Fatalf("the provider answered 403: the page is given %v after %d asks", a, hits.Load())
	}
	mu.Lock()
	fails := accounts[at].fails
	mu.Unlock()
	if fails != 1 {
		t.Errorf("one failure is counted as %d", fails)
	}
	if a := account(at, 5*time.Second); a == nil || a["answer"] != 403 || hits.Load() != 1 {
		t.Errorf("right after a failure: %v after %d asks, want the 403 again and no new ask", a, hits.Load())
	}
	due := func() { mu.Lock(); accounts[at].tried = mono() - 121; mu.Unlock() } // (one failure: 2 minutes)
	due()
	mode.Store("junk")
	if a := account(at, 5*time.Second); a != nil || hits.Load() != 2 {
		t.Errorf("an answer that is not JSON: the page is given %v after %d asks, want nothing and 2 asks", a, hits.Load())
	}
	mu.Lock()
	fails = accounts[at].fails
	accounts[at].tried = mono() - 241 // (two failures: 4 minutes)
	mu.Unlock()
	if fails != 2 {
		t.Errorf("two failures are counted as %d", fails)
	}
	mode.Store("good")
	a = account(at, 5*time.Second)
	if a == nil || a["answer"] != 200 || a["status"] != "Active" || pyStr(a["auth"]) != "1" || a["exp"] != "1893456000" || a["used"] != "0" || a["max"] != "2" {
		t.Fatalf("a good answer after the wait: the page is given %v", a)
	}
	if age, ok := a["age"].(float64); !ok || age < 0 || age > 5 {
		t.Errorf("the answer's age is %v", a["age"])
	}
	mu.Lock()
	fails = accounts[at].fails
	mu.Unlock()
	if fails != 0 || hits.Load() != 3 {
		t.Errorf("after a good answer: %d failures counted, %d asks", fails, hits.Load())
	}
}

// Channel names: a second fetch is not started while one runs, and a provider that does not hand its list over
// leaves the names as they were, says so in the log, and the button on the page is told "not fetched".
func TestCovSNamesNotFetched(t *testing.T) {
	cvsWorld(t)
	log := captureLog(t)
	const at = "18804"
	var lists atomic.Int32
	cvsProvider(t, at, func(w http.ResponseWriter, r *http.Request) {
		lists.Add(1)
		w.WriteHeader(500)
	})
	old := map[string]string{"1": "One"}
	mu.Lock()
	channelNames[at] = &nameList{busy: true, names: old, saved: 1700000000}
	mu.Unlock()
	select {
	case <-fetchNames(at):
	case <-time.After(3 * time.Second):
		t.Fatalf("a fetch asked for while one runs did not come back at once")
	}
	mu.Lock()
	busy := channelNames[at].busy
	channelNames[at].busy = false
	mu.Unlock()
	if lists.Load() != 0 || !busy {
		t.Errorf("a fetch was running and the provider was asked %d more time(s) (still marked running: %v)", lists.Load(), busy)
	}

	w := httptest.NewRecorder()
	insideStatus(w, httptest.NewRequest("GET", "http://proxy/names-refresh?port="+at, nil))
	if w.Code != 502 || w.Body.String() != "not fetched\n" {
		t.Errorf("the provider gave no list and the button got %d %q, want 502 not fetched", w.Code, w.Body.String())
	}
	mu.Lock()
	n := channelNames[at]
	mu.Unlock()
	if lists.Load() != 1 || n.names["1"] != "One" || n.saved != 1700000000 || n.at == 0 || n.busy {
		t.Errorf("after a failed fetch (%d asks) the names are %+v", lists.Load(), n)
	}
	cvsHas(t, "log", log.String(), "WRN coaxial: a provider's channel names could not be fetched")
	cvsHasNot(t, "log", log.String(), "were fetched again")
}

// The names file: nothing is written when there is no file; a file that cannot be written is said in the log
// and left as it was; a missing or damaged file loads nothing.
func TestCovSNamesFileTroubles(t *testing.T) {
	cvsWorld(t)
	log := captureLog(t)
	const at = "18805"
	cvsFront(at, "Names", "ts")
	mu.Lock()
	channelNames[at] = &nameList{names: map[string]string{"1": "One"}, saved: 1700000000}
	mu.Unlock()
	dir := t.TempDir()
	file := filepath.Join(dir, "names.json")

	saveNames() // (no file is set)
	if list, _ := os.ReadDir(dir); len(list) != 0 || strings.Contains(log.String(), "could not be kept") {
		t.Errorf("no names file is set and something was written or complained about: %v", list)
	}
	namesFile = file
	saveNames()
	data, _ := os.ReadFile(file)
	var in map[string]savedNames
	if json.Unmarshal(data, &in) != nil || in[at].Provider != "Names" || in[at].Names["1"] != "One" || in[at].Saved != 1700000000 {
		t.Fatalf("control: the names file holds %q", data)
	}

	// the file handed over open, but not for writing
	fd, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	namesFD = fd
	mu.Lock()
	channelNames[at].names = map[string]string{"1": "Uno"}
	mu.Unlock()
	saveNames()
	if after, _ := os.ReadFile(file); string(after) != string(data) {
		t.Errorf("a names file that cannot be written was changed to %q", after)
	}
	if n := len(linesWith(log.String(), "WRN", "the channel names could not be kept in their file", "the next start will not have them")); n != 1 {
		t.Errorf("a names file that cannot be written: %d log lines say so, want 1", n)
	}

	// a file in a folder that is not there
	namesFD, namesFile = nil, filepath.Join(dir, "gone", "names.json")
	saveNames()
	if n := len(linesWith(log.String(), "WRN", "the channel names could not be kept in their file")); n != 2 {
		t.Errorf("a names file in a missing folder: %d log lines in all, want 2", n)
	}
	loaded := func() *nameList {
		mu.Lock()
		delete(channelNames, at)
		mu.Unlock()
		loadNames()
		mu.Lock()
		defer mu.Unlock()
		return channelNames[at]
	}
	if n := loaded(); n != nil {
		t.Errorf("a names file that is not there gave the names %+v", n)
	}
	namesFile = filepath.Join(dir, "bad.json")
	os.WriteFile(namesFile, []byte("{not json"), 0o644)
	if n := loaded(); n != nil {
		t.Errorf("a damaged names file gave the names %+v", n)
	}
	namesFile = file
	if n := loaded(); n == nil || n.names["1"] != "One" || n.saved != 1700000000 {
		t.Errorf("control: the good names file gave %+v", n)
	}
}

// Which provider's names are due: one never fetched, or one whose names are a day old, unless a fetch runs or
// was tried a moment ago.
func TestCovSNamesDue(t *testing.T) {
	cvsWorld(t)
	cvsFront("18806", "A", "ts")
	cvsFront("18807", "B", "ts")
	now := time.Now().Unix()
	b := &nameList{saved: now - namesEvery - 1, names: map[string]string{"1": "One"}}
	mu.Lock()
	channelNames["18806"] = &nameList{saved: now, names: map[string]string{"1": "One"}}
	channelNames["18807"] = b
	mu.Unlock()
	set := func(f func()) string { mu.Lock(); f(); mu.Unlock(); return namesDue(now) }
	if got := namesDue(now); got != "18807" {
		t.Errorf("names a day old: %q is due, want 18807", got)
	}
	if got := set(func() { b.busy = true }); got != "" {
		t.Errorf("its fetch runs and %q is due", got)
	}
	if got := set(func() { b.busy, b.at = false, mono() }); got != "" {
		t.Errorf("its fetch was tried a moment ago and %q is due", got)
	}
	if got := set(func() { b.at = mono() - namesIdle - 1 }); got != "18807" {
		t.Errorf("its fetch was tried long ago: %q is due, want 18807", got)
	}
	if got := set(func() { delete(channelNames, "18806") }); got != "18806" {
		t.Errorf("names never fetched: %q is due, want 18806", got)
	}
}

func cvsPage(t *testing.T, host string) (int, string) {
	t.Helper()
	r := httptest.NewRequest("GET", "http://proxy/", nil)
	r.Host = host
	w := httptest.NewRecorder()
	statusPage(w, r)
	if cc, ct := w.Header().Get("Cache-Control"), w.Header().Get("Content-Type"); cc != "no-store" || ct != "text/html; charset=utf-8" {
		t.Errorf("the status page came as %q, Cache-Control %q", ct, cc)
	}
	body := w.Body.String()
	if !strings.HasPrefix(body, "<!doctype html>") || !strings.HasSuffix(body, "<footer>Coaxial</footer></main></body></html>") {
		t.Errorf("the status page is not a whole page")
	}
	if strings.Contains(body, "Ping to the VPN server") && !regexp.MustCompile(`<dt>Ping to the VPN server</dt><dd>\d+ ms</dd>`).MatchString(body) {
		t.Errorf("the ping is not written as a number of ms")
	}
	return w.Code, body
}

// cvsCard: one provider's part of the status page.
func cvsCard(t *testing.T, body, name string) string {
	t.Helper()
	for _, part := range strings.Split(body, `<div class="provider">`)[1:] {
		part, _, _ = strings.Cut(part, `<div class="card">`)
		if strings.Contains(part, `<span class="name">`+name+`</span>`) {
			return part
		}
	}
	t.Errorf("the status page has no provider %s", name)
	return ""
}

// The status page with problems in the settings: it answers 503, lists the problems and the providers left out
// (their text made safe for a page), and says the address is not known when the look-up gave nothing.
func TestCovSStatusPageNotWorking(t *testing.T) {
	cvsWorld(t)
	mu.Lock()
	startNotes = map[string]any{
		"problems":  []any{`the settings have <bad> "text"`, "a second problem"},
		"providers": []any{map[string]any{"ok": false, "name": "Left & Out", "why": "no <address>"}},
	}
	keptValues["where"] = &keptValue{at: mono()} // (asked a moment ago, no answer)
	mu.Unlock()
	code, body := cvsPage(t, "")
	if code != 503 {
		t.Errorf("problems in the settings: the page answered %d, want 503", code)
	}
	cvsHas(t, "page", body, `<header class="down">`, "The proxy is NOT working yet.", `<li>the settings have &lt;bad&gt; &quot;text&quot;</li>`,
		"<li>a second problem</li>", "These providers were left out", "<li><b>Left &amp; Out</b>: no &lt;address&gt;</li>",
		"The address the internet sees is not known yet.", "<h2>Your providers</h2>None loaded.", "<h2>Playing right now</h2>Nothing.<p")
	cvsHasNot(t, "page", body, "No provider is set up", "The proxy is working", "The internet sees you as", "Type this into your player", "add an Xtream login")

	mu.Lock()
	startNotes = nil // (no settings at all)
	mu.Unlock()
	code, body = cvsPage(t, "tv.example")
	if code != 503 {
		t.Errorf("no provider: the page answered %d, want 503", code)
	}
	cvsHas(t, "page", body, "The proxy is NOT working yet.<ul><li>No provider is set up.", "None loaded.")
	cvsHasNot(t, "page", body, "These providers were left out")
}

// The status page with providers loaded: 200, where the VPN comes out, and for each provider what its account
// answered, how old that answer is, and the address to type into a player.
func TestCovSStatusPageProviders(t *testing.T) {
	cvsWorld(t)
	p := func(name, at, mode string, missing bool) any {
		return map[string]any{"ok": true, "name": name, "port": json.Number(at), "mode": mode, "connections_missing": missing}
	}
	one := json.Number("1")
	now := mono()
	mu.Lock()
	startNotes = map[string]any{"problems": []any{}, "providers": []any{
		p("Alpha", "18811", "ts", false), p("Bravo", "18812", "hls", true), p("Charlie", "18813", "ts", false),
		p("Delta", "18814", "ts", false), p("Echo", "18815", "ts", false), p("Foxtrot", "18816", "ts", false),
		map[string]any{"ok": false, "name": "Golf", "why": "its port is taken"}}}
	accounts["18811"] = &accountState{tried: now, at: now, good: map[string]any{"answer": 200, "auth": one, "status": "Active",
		"exp": "1893456000", "used": one, "max": json.Number("2")}}
	accounts["18812"] = &accountState{tried: now, at: now - 60, good: map[string]any{"answer": 200, "auth": one, "status": "Expired",
		"exp": nil, "used": nil, "max": "3"}}
	accounts["18813"] = &accountState{tried: now, at: now - 600, good: map[string]any{"answer": 200, "auth": "0", "status": "Active", "exp": "soon"}}
	accounts["18814"] = &accountState{tried: now, at: now, good: map[string]any{"answer": 200, "auth": one}}
	accounts["18815"] = &accountState{tried: now, fails: 1, last: map[string]any{"answer": 403}}
	accounts["18816"] = &accountState{tried: now}
	keptValues["where"] = &keptValue{at: now, value: map[string]any{"ip": "192.0.2.50", "city": "Testville", "region": "", "country": "ZZ", "org": "AS64500 Example <Net>"}}
	mu.Unlock()
	code, body := cvsPage(t, "tv.example:8080")
	if code != 200 {
		t.Errorf("six providers loaded: the page answered %d, want 200", code)
	}
	cvsHas(t, "page", body, `<header class="">`, "The proxy is working.<small>6 providers are loaded.</small>", "<li><b>Golf</b>: its port is taken</li>",
		"<dt>The internet sees you as</dt><dd>192.0.2.50</dd><dt>Location</dt><dd>Testville, ZZ</dd><dt>Network</dt><dd>AS64500 Example &lt;Net&gt;</dd>",
		"This should be your VPN, not your home.", "add an Xtream login with that address")
	cvsHasNot(t, "page", body, "NOT working", "None loaded.", "not known yet")

	a := cvsCard(t, body, "Alpha")
	cvsHas(t, "Alpha", a, `<span class="pill good">Active</span><span class="pill">MPEG-TS</span>`, "<code>http://tv.example:18811</code>",
		"<span>Expires <b>2030-01-01</b></span>", "<span>In use <b>1 of 2</b></span>", "<span>Checked <b>just now</b></span>")
	cvsHasNot(t, "Alpha", a, "Enter how many connections you bought")
	b := cvsCard(t, body, "Bravo")
	cvsHas(t, "Bravo", b, `<span class="pill warn">Expired</span><span class="pill warn">Enter how many connections you bought</span><span class="pill">HLS</span>`,
		"<code>http://tv.example:18812</code>", "<span>No end date</span>", "<span>In use <b>? of 3</b></span>")
	if !regexp.MustCompile(`<span>Checked <b>6\d s ago</b></span>`).MatchString(b) {
		t.Errorf("Bravo: an answer a minute old is not shown as about 60 s ago: %s", b)
	}
	c := cvsCard(t, body, "Charlie")
	cvsHas(t, "Charlie", c, `<span class="pill bad">login refused by the provider</span>`, "<span>Checked <b>10 min ago</b></span>")
	cvsHasNot(t, "Charlie", c, "Expires", "No end date", "In use", "Active")
	cvsHas(t, "Delta", cvsCard(t, body, "Delta"), `<span class="pill">answered</span><span class="pill">MPEG-TS</span>`, "<span>No end date</span>")
	e := cvsCard(t, body, "Echo")
	cvsHas(t, "Echo", e, `<span class="pill bad">the provider answered 403</span>`, `<div class="facts"></div>`)
	f := cvsCard(t, body, "Foxtrot")
	cvsHas(t, "Foxtrot", f, `<span class="pill warn">no answer from the provider</span>`, `<div class="facts"></div>`)
}

// The status page with one provider and players on it: the summary lines, and one table row per player with
// the channel's name, the provider's name, the format, the time and the data sent.
func TestCovSStatusPagePlaying(t *testing.T) {
	cvsWorld(t)
	const at = "18821"
	now := mono()
	rd := func(who, id, port, kind string, came float64, written int64) *reader {
		r := &reader{who: who, id: id, port: port, kind: kind, came: came}
		r.written.Store(written)
		return r
	}
	mu.Lock()
	startNotes = map[string]any{"providers": []any{map[string]any{"ok": true, "name": "Solo", "port": at, "mode": "ts"}}}
	accounts[at] = &accountState{tried: now}
	keptValues["where"] = &keptValue{at: now, value: map[string]any{"ip": "192.0.2.50"}}
	hlsSeen[at+"/7"], hlsSeen[at+"/old"] = now, now-31
	channels["/ts x 1"] = &channel{key: "/ts x 1", provider: "http://prov.example:8080", readers: map[*reader]bool{
		rd("192.0.2.7", "1", at, "MPEG-TS", now-75, 3*1048576):  true,
		rd("192.0.2.8", "2", "18899", "MPEG-TS", now-5, 524288): true}}
	channels["/hls x 3"] = &channel{key: "/hls x 3", provider: "http://prov.example:8080", readers: map[*reader]bool{
		rd("192.0.2.6", "3", at, "MPEG-TS from HLS", now-3700, 0): true}}
	hlsRows["a"] = &hlsRow{first: now - 10, last: now, who: "192.0.2.9", id: "7", port: at, provider: "http://prov.example:8080"}
	hlsRows["b"] = &hlsRow{first: now - 100, last: now - 40, who: "192.0.2.10", id: "8", port: at, provider: "http://prov.example:8080"}
	hlsRows["c"] = &hlsRow{first: now - 100, last: now - 40, who: "192.0.2.11", id: "9", port: at, provider: "http://prov.example:8080", catchUp: true}
	channelNames[at] = &nameList{names: map[string]string{"1": "News <One>"}}
	mu.Unlock()
	code, body := cvsPage(t, "tv.example")
	if code != 200 {
		t.Errorf("one provider loaded: the page answered %d, want 200", code)
	}
	cvsHas(t, "page", body, "<small>1 provider is loaded.</small>", "<dt>Location</dt><dd></dd>",
		"<b>1</b> channel as HLS<br><b>1</b> channel as MPEG-TS, shared by <b>2</b> readers<br><b>1</b> MPEG-TS reader being fed from HLS<table")
	cvsHasNot(t, "page", body, "<dt>Network</dt>", "192.0.2.10", "Nothing.")
	mu.Lock()
	_, oldSeen := hlsSeen[at+"/old"]
	mu.Unlock()
	if oldSeen {
		t.Errorf("a channel last asked for 31 s ago is still counted")
	}
	_, table, _ := strings.Cut(body, "<h2>Playing right now</h2>")
	table, _, _ = strings.Cut(table, "</table>")
	rows := strings.Split(table, "<tr>")[1:]
	if len(rows) != 5 {
		t.Fatalf("the table has %d rows, want 5: %s", len(rows), table)
	}
	cells := func(row string) []string {
		var out []string
		for _, c := range strings.Split(row, "</td>") {
			if i := strings.LastIndex(c, ">"); i >= 0 && strings.Contains(c, "<td") {
				out = append(out, c[i+1:])
			}
		}
		return out
	}
	want := [][]string{ // (in the order of device and channel number)
		{"192.0.2.11", "9", "Solo", "HLS catch-up", "1m 00s", "-"},
		{"192.0.2.6", "3", "Solo", "MPEG-TS from HLS", `1h 01m \d\ds`, "0.0 MB"},
		{"192.0.2.7", "News &lt;One&gt;", "Solo", "MPEG-TS", `1m 1\ds`, "3.0 MB"},
		{"192.0.2.8", "2", "prov.example", "MPEG-TS", `\ds`, "0.5 MB"},
		{"192.0.2.9", "7", "Solo", "HLS", "10s", "-"},
	}
	for i, w := range want {
		got := cells(rows[i])
		ok := len(got) == len(w)
		for j := 0; ok && j < len(w); j++ {
			if j == 4 {
				ok = regexp.MustCompile("^" + w[j] + "$").MatchString(got[j])
			} else {
				ok = got[j] == w[j]
			}
		}
		if !ok {
			t.Errorf("row %d of the table is %q, want %q", i+1, got, w)
		}
	}

	// the summary line for two channels each way, straight from the table's writer
	mu.Lock()
	hlsSeen[at+"/8"] = mono()
	channels["/ts x 2"] = &channel{key: "/ts x 2", provider: "http://prov.example:8080", readers: map[*reader]bool{}}
	for r := range channels["/ts x 1"].readers {
		if r.who == "192.0.2.8" {
			delete(channels["/ts x 1"].readers, r)
		}
	}
	channels["/hls x 3"].readers[rd("192.0.2.5", "3", at, "MPEG-TS from HLS", now, 0)] = true
	mu.Unlock()
	cvsHas(t, "summary", playing(map[string]string{at: "Solo"}),
		"<b>2</b> channels as HLS<br><b>2</b> channels as MPEG-TS, shared by <b>1</b> reader<br><b>2</b> MPEG-TS readers being fed from HLS<table")
}
