package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func cvsInside(path string) (int, string) {
	w := httptest.NewRecorder()
	insideStatus(w, httptest.NewRequest("GET", "http://proxy"+path, nil))
	return w.Code, w.Body.String()
}

// What the launcher asks inside the container: whether a provider runs, and an address that is not known.
func TestCovSInsideHealthAndUnknown(t *testing.T) {
	cvsWorld(t)
	if code, body := cvsInside("/healthz"); code != 200 || body != "no provider is running\n" {
		t.Errorf("no provider: /healthz answered %d %q", code, body)
	}
	cvsFront("18831", "A", "ts")
	if code, body := cvsInside("/healthz"); code != 200 || body != "ok\n" {
		t.Errorf("one provider: /healthz answered %d %q", code, body)
	}
	if code, body := cvsInside("/no-such-thing"); code != 404 || body != "" {
		t.Errorf("an unknown address answered %d %q, want 404 and nothing", code, body)
	}
}

// The launcher says the VPN came back up: the address last seen is forgotten, the time is noted, and the log
// says what it means only when a provider locks its account to one address.
func TestCovSInsideVPNChanged(t *testing.T) {
	cvsWorld(t)
	log := captureLog(t)
	f := cvsFront("18832", "A", "ts")
	told := func() float64 {
		mu.Lock()
		lastIP, vpnChanged = "192.0.2.3", 0
		mu.Unlock()
		if code, body := cvsInside("/vpn-changed"); code != 200 || body != "ok\n" {
			t.Errorf("/vpn-changed answered %d %q", code, body)
		}
		mu.Lock()
		defer mu.Unlock()
		if lastIP != "" {
			t.Errorf("the address last seen is still %q", lastIP)
		}
		return vpnChanged
	}
	if at := told(); at == 0 || strings.Contains(log.String(), "the VPN reconnected") {
		t.Errorf("no provider locks its account: noted at %v, log %q", at, log.String())
	}
	mu.Lock()
	f.locked = true
	mu.Unlock()
	if at := told(); at == 0 || len(linesWith(log.String(), "INF", "the VPN reconnected; providers that lock an account to one address get new streams after a short wait")) != 1 {
		t.Errorf("a provider locks its account: noted at %v, log %q", at, log.String())
	}
}

// The status data for the web page: how many channel names a provider has and from when, and the players in
// the order of device and channel, each with its channel's name.
func TestCovSStatusDataNamesAndOrder(t *testing.T) {
	cvsWorld(t)
	const at = "18833"
	f := cvsFront(at, "A", "ts")
	now := mono()
	mu.Lock()
	accounts[at] = &accountState{tried: now, at: now, good: map[string]any{"answer": 200, "auth": json.Number("1")}}
	channelNames[at] = &nameList{saved: 1700000000, names: map[string]string{"1": "One", "2": "Two"}}
	second := &reader{who: "192.0.2.8", id: "2", port: at, kind: "MPEG-TS", came: now - 10}
	second.written.Store(1572864)
	channels["/ts a 1"] = &channel{key: "/ts a 1", provider: f.base, readers: map[*reader]bool{
		{who: "192.0.2.7", id: "1", port: at, kind: "MPEG-TS", came: now + 100}: true}}
	channels["/ts a 2"] = &channel{key: "/ts a 2", provider: f.base, readers: map[*reader]bool{second: true}}
	hlsRows["x"] = &hlsRow{first: now - 20, last: now, who: "192.0.2.6", id: "5", port: at, provider: f.base, bytes: 1048576}
	keptValues["where"] = &keptValue{at: now, value: map[string]any{"ip": "192.0.2.50", "city": "Testville", "org": "AS64500 Example Net"}}
	keptValues["ping"] = &keptValue{at: now, value: 20.4}
	mu.Unlock()
	code, body := cvsInside("/status")
	var d struct {
		Providers []map[string]any `json:"providers"`
		Playing   []map[string]any `json:"playing"`
		City      string           `json:"city"`
		Country   string           `json:"country"`
		IP        string           `json:"ip"`
		Network   string           `json:"network"`
		Ping      int              `json:"ping_ms"`
	}
	if err := json.Unmarshal([]byte(body), &d); err != nil || code != 200 || len(d.Providers) != 1 || len(d.Playing) != 3 {
		t.Fatalf("/status answered %d %q (%v)", code, body, err)
	}
	p := d.Providers[0]
	if p["name"] != "A" || p["port"] != 18833.0 || p["up"] != true || p["live_tv"] != "ts" || p["channels_open"] != 2.0 || p["connections_missing"] != true ||
		p["names"] != 2.0 || p["names_at"] != "2023-11-14T22:13:20Z" {
		t.Errorf("the provider is told as %v", p)
	}
	if d.IP != "192.0.2.50" || d.City != "Testville" || d.Country != "" || d.Network != "AS64500 Example Net" || d.Ping != 20 {
		t.Errorf("the VPN is told as %q %q %q %q, ping %d", d.IP, d.City, d.Country, d.Network, d.Ping)
	}
	want := []map[string]any{
		{"device": "192.0.2.6", "channel_id": "5", "channel_name": "", "provider": "A", "format": "HLS", "seconds": 20.0, "mb_sent": 1.0},
		{"device": "192.0.2.7", "channel_id": "1", "channel_name": "One", "provider": "A", "format": "MPEG-TS", "seconds": 0.0, "mb_sent": 0.0},
		{"device": "192.0.2.8", "channel_id": "2", "channel_name": "Two", "provider": "A", "format": "MPEG-TS", "seconds": 10.0, "mb_sent": 1.5},
	}
	for i, w := range want {
		for k, v := range w {
			if d.Playing[i][k] != v {
				t.Errorf("player %d: %s is %v, want %v (%v)", i+1, k, d.Playing[i][k], v, d.Playing[i])
			}
		}
	}
}

// The log detail levels: "everything" also writes the trace lines, and a level that is not one is "detailed".
func TestCovSLogLevelEverythingAndUnknown(t *testing.T) {
	log := captureLog(t) // (puts the level back)
	for name, want := range map[string]zerolog.Level{logEverything: zerolog.TraceLevel, logDetailed: zerolog.DebugLevel,
		logNormal: zerolog.InfoLevel, logQuiet: zerolog.WarnLevel, "": zerolog.DebugLevel, "bogus": zerolog.DebugLevel} {
		if got := zerologLevel(name); got != want {
			t.Errorf("the level %q is zerolog's %v, want %v", name, got, want)
		}
	}
	setLogLevel(logEverything)
	lg.Trace().Msg("cvs trace one")
	if currentLogLevel() != logEverything || zerolog.GlobalLevel() != zerolog.TraceLevel || len(linesWith(log.String(), "TRC", "cvs trace one")) != 1 {
		t.Errorf("at everything (set: %q) a trace line was not written: %q", currentLogLevel(), log.String())
	}
	setLogLevel("bogus")
	lg.Trace().Msg("cvs trace two")
	lg.Debug().Msg("cvs debug two")
	if currentLogLevel() != logDetailed || strings.Contains(log.String(), "cvs trace two") || !strings.Contains(log.String(), "cvs debug two") {
		t.Errorf("an unknown level set %q, want detailed without trace lines: %q", currentLogLevel(), log.String())
	}
	cvsHas(t, "log", log.String(), "log detail changed detail=everything", "log detail changed detail=detailed")
}

// Before the program exits the lines still waiting are written out, and later lines are written at once.
func TestCovSLogFlush(t *testing.T) {
	b := &syncBuf{}
	logTo(b, false)
	t.Cleanup(func() { logTo(os.Stdout, false) })
	for i := 0; i < 50; i++ {
		lg.Warn().Int("n", i).Msg("cvs flush marker")
	}
	logFlush()
	if n := len(linesWith(b.String(), "WRN coaxial: cvs flush marker")); n != 50 {
		t.Errorf("after the flush %d of 50 waiting lines were written", n)
	}
	logMu.Lock()
	sink := logSink
	logMu.Unlock()
	if sink != nil {
		t.Errorf("after the flush the ring buffer is still in use")
	}
	logFlush() // (nothing waits: nothing happens)
	lg.Warn().Msg("cvs after the flush")
	if strings.Contains(b.String(), "cvs after the flush") {
		t.Errorf("a line after the flush still went the old way")
	}
}

// cvsGate: a log that takes nothing until it is opened.
type cvsGate struct {
	open chan struct{}
	to   *syncBuf
}

func (g *cvsGate) Write(p []byte) (int, error) { <-g.open; return g.to.Write(p) }

// A log that stands still never holds the program up: lines are dropped and counted, and within a minute one
// line says how many were left out. (The real wait is the point: up to a minute and a few seconds.)
func TestCovSLogSaysWhenLinesWereLeftOut(t *testing.T) {
	g := &cvsGate{open: make(chan struct{}), to: &syncBuf{}}
	logTo(g, false)
	t.Cleanup(func() { logTo(os.Stdout, false) })
	began := time.Now()
	for i := 0; i < 20000; i++ {
		lg.Warn().Msg("cvs flood")
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("20000 lines to a log that stands still took %v", took)
	}
	close(g.open)
	said := func() []string {
		return linesWith(g.to.String(), "WRN coaxial: the log fell behind and some lines were left out lines=")
	}
	counted := false
	for end := time.Now().Add(75 * time.Second); time.Now().Before(end) && len(said()) == 0; time.Sleep(50 * time.Millisecond) {
		counted = counted || dropped.Load() > 0
	}
	if !counted && len(said()) == 0 {
		t.Fatalf("no line was counted as dropped")
	}
	if len(said()) == 0 {
		t.Fatalf("lines were dropped and the log did not say so within 75 s")
	}
	if n := len(linesWith(g.to.String(), "cvs flood")); n == 0 || n >= 20000 {
		t.Errorf("%d of the 20000 lines were written: some should be, not all", n)
	}
}

// One stream's notes for the log: a stream nobody described is a "stream", a second ask of it is a "re-ask",
// and why it ended is told in words, never with the error's own text.
func TestCovSStreamNotes(t *testing.T) {
	s := newStreamStats(nil)
	if s.a == nil || s.a.kind != "stream" || s.opened == 0 || s.since != s.opened {
		t.Fatalf("a stream nobody described is noted as %+v", s)
	}
	if again := s.asking(true); again.kind != "re-ask" || s.a.kind != "stream" || again == s.a {
		t.Errorf("a second ask is a %q (the first is now a %q)", again.kind, s.a.kind)
	}
	if first := s.asking(false); first.kind != "stream" {
		t.Errorf("a first ask is a %q", first.kind)
	}
	for _, c := range []struct {
		err  error
		want string
	}{{nil, "the provider closed it"}, {timeoutError{}, "the provider sent nothing for too long"},
		{io.ErrUnexpectedEOF, "the provider broke the connection off"}, {errors.New("http://u:p@192.0.2.9/secret"), "OSError"}} {
		if got := endReason(c.err); got != c.want {
			t.Errorf("a stream that ended with %v: %q, want %q", c.err, got, c.want)
		}
	}
}

// A player's request for a live channel as MPEG-TS is named in the log as a stream with its channel number.
func TestCovSAskForLiveStream(t *testing.T) {
	f := newFront(provider{Name: "A", URL: "http://198.51.100.20:8080", User: "u", Password: "p", Port: "18834", LiveTV: "ts"},
		player{User: "tv", Password: "easy"})
	for path, id := range map[string]string{"/live/tv/easy/123.ts": "123", "/tv/easy/55": "55", "/tv/easy/7.ts": "7"} {
		a := f.askFor(&url.URL{Path: path}, "192.0.2.7")
		if a.kind != "stream" || a.id != id || a.device != "192.0.2.7" || a.provider != "A" || a.idName != "" {
			t.Errorf("%s is named %+v, want the stream %s", path, a, id)
		}
	}
}

// A build without a version stamp calls itself "dev"; a stamp is shown without the space around it.
func TestCovSVersionWithoutAStamp(t *testing.T) {
	was := versionFile
	t.Cleanup(func() { versionFile = was })
	versionFile = " \n"
	if got := buildVersion(); got != "dev" {
		t.Errorf("no stamp: the version is %q, want dev", got)
	}
	versionFile = "v2030.01.02.0304\n"
	if got := buildVersion(); got != "v2030.01.02.0304" {
		t.Errorf("the stamp is shown as %q", got)
	}
}
