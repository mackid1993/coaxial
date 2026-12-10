package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// vtChoiceRun runs one test on the stand-in provider, on the channel asked for, and returns how it ended.
func vtChoiceRun(t *testing.T, port, want string) *vtResult {
	t.Helper()
	if why, ok := vtStart(port, want); !ok {
		t.Fatalf("the test on %q did not start: %s", want, why)
	}
	var st *vtResult
	for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if st = vtState(); st != nil && (st.Step == "done" || st.Step == "failed" || st.Step == "stopped") {
			break
		}
	}
	for end := time.Now().Add(3 * time.Second); vtStreaming.Load() && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	if st == nil {
		t.Fatalf("the test on %q has no state", want)
	}
	return st
}

// (e) The channel asked for on the page is the one played: by its number, by part of its name (the first by
// number when several fit, and the result says how many), and nothing is played when none fits. A chosen channel
// that does not play fails in plain words, with no other channel tried in its place. With no channel asked for,
// one is picked at random as before, and a dead one is passed over.
func TestVPNTestPlaysTheChannelAskedFor(t *testing.T) {
	keptSecs, keptSettle := vtSeconds, vtSettle
	defer func() { vtSeconds, vtSettle = keptSecs, keptSettle }()
	vtSeconds, vtSettle = 1.5, 0.5
	var mine sync.Mutex
	asked := []string{}
	agent, listAgent := "", "none yet" // the player name the last channel read and the last list fetch were sent under
	list := `[{"stream_id":12,"name":"News Two HD"},{"stream_id":7,"name":"News One"},{"stream_id":9,"name":"Dead Sports"},{"stream_id":30,"name":"Films"}]`
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/player_api.php" && r.URL.Query().Get("action") == "get_live_streams":
			w.Header().Set("Content-Type", "application/json")
			mine.Lock()
			listAgent = r.Header.Get("User-Agent")
			io.WriteString(w, list)
			mine.Unlock()
		case strings.HasPrefix(r.URL.Path, "/live/realU/realP/"):
			mine.Lock()
			asked = append(asked, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/live/realU/realP/"), ".ts"))
			agent = r.Header.Get("User-Agent")
			mine.Unlock()
			if r.URL.Path == "/live/realU/realP/9.ts" { // a channel off the air
				http.NotFound(w, r)
				return true
			}
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(vtPackets(0, 3, 150))
			w.(http.Flusher).Flush()
			for s := 0; s < 20 && r.Context().Err() == nil; s++ {
				time.Sleep(500 * time.Millisecond)
				w.Write(vtPackets(3+float64(s)*0.5, 0.5, 25))
				w.(http.Flusher).Flush()
			}
		default:
			return false
		}
		return true
	})
	f, _ := limFront(t, prov, "ts", "", advanced{})
	mu.Lock()
	keptChannels, keptRows, keptFilms := channels, hlsRows, films
	channels, hlsRows, films = map[string]*channel{}, map[string]*hlsRow{}, map[string]*film{}
	fronts[f.port] = f
	delete(lastPlayedOn, f.port)
	keptNames := channelNames[f.port]
	mu.Unlock()
	defer func() {
		mu.Lock()
		delete(fronts, f.port)
		delete(lastPlayedOn, f.port)
		channelNames[f.port] = keptNames
		channels, hlsRows, films = keptChannels, keptRows, keptFilms
		mu.Unlock()
		vtMu.Lock()
		vtNow = nil
		vtMu.Unlock()
	}()
	played := func() string {
		mine.Lock()
		defer mine.Unlock()
		out := strings.Join(asked, ",")
		asked = asked[:0]
		return out
	}
	sentAs := func() (string, string) {
		mine.Lock()
		defer mine.Unlock()
		return agent, listAgent
	}
	// (typed as the page prints it, "#30", it is channel 30)
	if st := vtChoiceRun(t, f.port, " #30 "); st.Step != "done" || st.Channel != "30" || st.ChannelName != "Films" || st.Want != "30" || played() != "30" {
		t.Errorf("asked for channel 30 as \"#30\": %s on %q %q, asked for %q, note %q", st.Step, st.Channel, st.ChannelName, st.Want, st.Note)
	}
	// The channel is read under a player's name, as a player reads it; the list fetch is sent as it always was.
	if a, l := sentAs(); a != "TiviMate/5.1.6 (Android 12)" || l != "" {
		t.Errorf("no app name set for the provider: the channel was read as %q, the list fetched as %q; want a player's name for the channel and none for the list", a, l)
	}
	if st := vtChoiceRun(t, f.port, " news "); st.Step != "done" || st.Channel != "7" || st.Matched != 2 || st.Want != "news" || played() != "7" {
		t.Errorf("asked for \"news\", which two channels have in their names: %s on %q, %d matched; want done on 7, the first by number, of 2", st.Step, st.Channel, st.Matched)
	}
	if st := vtChoiceRun(t, f.port, "two h"); st.Step != "done" || st.Channel != "12" || st.Matched != 1 || played() != "12" {
		t.Errorf("asked for \"two h\": %s on %q, %d matched; want done on 12", st.Step, st.Channel, st.Matched)
	}
	if st := vtChoiceRun(t, f.port, "weather"); st.Step != "failed" || !strings.Contains(st.Note, "No channel of") || !strings.Contains(st.Note, `"weather"`) || st.Channel != "" || played() != "" {
		t.Errorf("asked for a channel the list does not have: %s, note %q, channel %q; want failed, said so, and nothing played", st.Step, st.Note, st.Channel)
	}
	if st := vtChoiceRun(t, f.port, strings.Repeat("\u00e9", 100)); st.Step != "failed" || !strings.Contains(st.Note, "No channel of") {
		t.Errorf("a name of 100 letters of two bytes each: %s, note %q; want taken (and no channel found)", st.Step, st.Note)
	}
	if _, ok := vtStart(f.port, strings.Repeat("\u00e9", 101)); ok {
		t.Errorf("a channel name of 101 letters of two bytes each was taken")
	}
	f.app = "MyPlayer/2.0" // an app name set for the provider wins
	defer func() { f.app = "" }()
	if st := vtChoiceRun(t, f.port, "9"); st.Step != "failed" || !strings.Contains(st.Note, "Dead Sports (#9) did not play: answered 404") || len(st.Tried) != 0 || played() != "9" {
		t.Errorf("asked for a channel that answers 404: %s, note %q, tried %v; want failed in plain words and no other channel tried", st.Step, st.Note, st.Tried)
	}
	if a, _ := sentAs(); a != "MyPlayer/2.0" {
		t.Errorf("an app name set for the provider: the channel was read as %q; want that name", a)
	}
	f.app = ""
	if _, ok := vtStart(f.port, strings.Repeat("x", 101)); ok {
		t.Errorf("a channel name of 101 letters was taken")
	}
	// None asked for: one at random, as before. With a dead channel and a live one in the list, the live one is
	// played whichever comes up first.
	mine.Lock()
	list = `[{"stream_id":7,"name":"News One"},{"stream_id":9,"name":"Dead Sports"}]`
	mine.Unlock()
	for i := 0; i < 3; i++ {
		st := vtChoiceRun(t, f.port, "")
		got := played()
		if st.Step != "done" || st.Channel != "7" || st.Want != "" || (got != "7" && got != "9,7") {
			t.Fatalf("no channel asked for: %s on %q after asking for %s; want done on 7, with 9 passed over if it came up", st.Step, st.Channel, got)
		}
		if got == "9,7" && (len(st.Tried) != 1 || !strings.Contains(st.Tried[0], "Dead Sports")) {
			t.Errorf("the dead channel was passed over as %v", st.Tried)
		}
	}
}

// The channel typed on the page travels with the start: the launcher hands it to the proxy part as it was
// typed, spaces and signs included.
func TestVPNTestLauncherPassesTheChannelOn(t *testing.T) {
	ln, err := net.Listen("unix", insideSocket)
	if err != nil {
		t.Skip("the proxy part's socket is in use here")
	}
	var mine sync.Mutex
	var port, channel string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vpn-test/start":
			mine.Lock()
			port, channel = r.URL.Query().Get("port"), r.URL.Query().Get("channel")
			mine.Unlock()
			io.WriteString(w, `{"ok":true}`)
		default:
			io.WriteString(w, `{"step":"done","port":"18001"}`)
		}
	})}
	go srv.Serve(ln)
	defer func() { srv.Close(); os.Remove(insideSocket) }()
	l := &launcher{dir: t.TempDir()}
	w := httptest.NewRecorder()
	l.apiVPNTest(w, httptest.NewRequest("POST", "/api/vpntest?port=18001&channel=+News+%26+Sport+2+", nil))
	mine.Lock()
	gotPort, gotChannel := port, channel
	mine.Unlock()
	if w.Code != 200 || gotPort != "18001" || gotChannel != "News & Sport 2" {
		t.Errorf("a test asked for on channel \"News & Sport 2\": answer %d, the proxy part was handed port %q, channel %q", w.Code, gotPort, gotChannel)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		l.mu.Lock()
		busy := l.vtBusy
		l.mu.Unlock()
		if !busy {
			break
		}
	}
	w = httptest.NewRecorder()
	l.apiVPNTest(w, httptest.NewRequest("POST", "/api/vpntest?port=18001&channel="+strings.Repeat("x", 101), nil))
	if w.Code != 400 {
		t.Errorf("a channel name of 101 letters: answer %d; want 400", w.Code)
	}
	w = httptest.NewRecorder() // (the limit counts letters, as the page's field does, not bytes)
	l.apiVPNTest(w, httptest.NewRequest("POST", "/api/vpntest?port=18001&channel="+strings.Repeat("%C3%A9", 100), nil))
	mine.Lock()
	gotChannel = channel
	mine.Unlock()
	if w.Code != 200 || gotChannel != strings.Repeat("\u00e9", 100) {
		t.Errorf("a channel name of 100 letters of two bytes each: answer %d, %d letters handed on; want 200 and all 100", w.Code, len([]rune(gotChannel)))
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		l.mu.Lock()
		busy := l.vtBusy
		l.mu.Unlock()
		if !busy {
			break
		}
	}
}

// (f) The VPN server in use is pinged when it is named in the settings: its addresses come from the service's
// server list. Where the settings give the server's own address, that is pinged. Where neither tells which
// server the tunnel is on, the check says why in plain words. A server Coaxial chose is pinged as before.
func TestVPNTestPingsAServerNamedInTheSettings(t *testing.T) {
	fakePings(t, map[string]float64{"192.0.2.1": 4, "192.0.2.2": 9, "192.0.2.3": 25, "192.0.2.77": 12}, nil)
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	set := func(vpn string) {
		l.set = &settings{}
		if err := l.set.parse([]byte(`{"vpn":{` + vpn + `,"gluetun_version":"builtin"}}`)); err != nil {
			t.Fatalf("settings: %v", err)
		}
	}
	set(`"service_provider":"fakevpn","type":"wireguard","server_names":"NY#2"`)
	if p := l.pingInUse(10); p.Server != "NY#2" || p.Sent != 10 || p.Loss != 0 || p.Median < 8.5 || p.Median > 9.5 || p.Note != "" {
		t.Errorf("a server named in the settings: %+v; want NY#2 pinged at its address in the list, about 9 ms", p)
	}
	set(`"service_provider":"fakevpn","type":"wireguard","server_cities":"New York","server_names":"NY#3"`)
	if p := l.pingInUse(10); p.Server != "NY#3" || p.Sent != 10 || p.Note != "" {
		t.Errorf("a server named in the settings along with its city: %+v; want NY#3 pinged", p)
	}
	set(`"service_provider":"fakevpn","type":"wireguard","server_names":"NY#1,NY#2"`)
	if p := l.pingInUse(10); p.Sent != 0 || !strings.Contains(p.Note, "name 2 VPN servers") {
		t.Errorf("two servers named: %+v; want not pinged, and said why", p)
	}
	set(`"service_provider":"fakevpn","type":"wireguard","server_names":"LA#9"`)
	if p := l.pingInUse(10); p.Sent != 0 || !strings.Contains(p.Note, "is not in the server list") {
		t.Errorf("a named server the list does not have: %+v; want not pinged, and said why", p)
	}
	set(`"service_provider":"fakevpn","type":"wireguard","server_names":"LA#9","wireguard_endpoint_ip":"192.0.2.77"`)
	if p := l.pingInUse(10); p.Sent != 10 || p.Median < 11.5 || p.Median > 12.5 || p.Note != "" {
		t.Errorf("a named server the list does not have, with the server's address in the settings: %+v; want that address pinged, about 12 ms", p)
	}
	set(`"service_provider":"custom","type":"wireguard","wireguard_endpoint_ip":"192.0.2.77"`)
	if p := l.pingInUse(10); p.Sent != 10 || p.Median < 11.5 || p.Median > 12.5 || p.Server == "" {
		t.Errorf("your own server, its address in the settings: %+v; want that address pinged, about 12 ms", p)
	}
	set(`"service_provider":"custom","type":"wireguard","wireguard_endpoint_ip":"2001:db8::7"`)
	if p := l.pingInUse(10); p.Sent != 0 || !strings.Contains(p.Note, "is an IPv6 address, and Coaxial pings IPv4 addresses only") {
		t.Errorf("your own server at an IPv6 address: %+v; want not pinged, and the true reason", p)
	}
	set(`"service_provider":"fakevpn","type":"wireguard","server_countries":"Somewhere"`)
	if p := l.pingInUse(10); p.Sent != 0 || !strings.Contains(p.Note, "no VPN server and no city") {
		t.Errorf("no server and no city named: %+v; want not pinged, and said why", p)
	}
	// Coaxial's own choice, as before.
	set(`"service_provider":"fakevpn","type":"wireguard","server_cities":"New York"`)
	if p := l.pingInUse(10); p.Sent != 0 || !strings.Contains(p.Note, "No VPN server has been chosen") {
		t.Errorf("a city with no server chosen yet: %+v; want not pinged, and said why", p)
	}
	l.pick = picked{Key: pickKey(l.set.vpnEnv()), Env: "SERVER_NAMES=NY#1", Name: "NY#1"}
	if p := l.pingInUse(10); p.Server != "NY#1" || p.Sent != 10 || p.Median > 4.5 {
		t.Errorf("the server Coaxial chose: %+v; want NY#1 pinged, about 4 ms", p)
	}
}

// A channel that goes quiet for 20 s or more and whose connection then ends is a read that ended on a stall: the
// result says so and it is a problem. One the provider ends 11 s into a pause (healthy providers pause 12 to
// 17 s) is a channel the provider ended, judged on its numbers.
func TestVPNTestAReadThatEndsOnAStallIsAProblem(t *testing.T) {
	keptSecs, keptSettle := vtSeconds, vtSettle
	defer func() { vtSeconds, vtSettle = keptSecs, keptSettle }()
	vtSeconds, vtSettle = 40, 1
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/player_api.php" && r.URL.Query().Get("action") == "get_live_streams":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `[{"stream_id":4,"name":"Stalls"},{"stream_id":5,"name":"Ends"}]`)
		case r.URL.Path == "/live/realU/realP/4.ts" || r.URL.Path == "/live/realU/realP/5.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(vtPackets(0, 6, 300)) // 6 s at once, 3 s at real-time pace...
			w.(http.Flusher).Flush()
			for s := 0; s < 6 && r.Context().Err() == nil; s++ {
				time.Sleep(500 * time.Millisecond)
				w.Write(vtPackets(6+float64(s)*0.5, 0.5, 25))
				w.(http.Flusher).Flush()
			}
			quiet := 21 * time.Second // ...then nothing for 21 s (or 11 s), and the connection ends
			if r.URL.Path == "/live/realU/realP/5.ts" {
				quiet = 11 * time.Second
			}
			select {
			case <-time.After(quiet):
			case <-r.Context().Done():
			}
		default:
			return false
		}
		return true
	})
	f, _ := limFront(t, prov, "ts", "", advanced{})
	mu.Lock()
	keptChannels, keptRows, keptFilms := channels, hlsRows, films
	channels, hlsRows, films = map[string]*channel{}, map[string]*hlsRow{}, map[string]*film{}
	fronts[f.port] = f
	delete(lastPlayedOn, f.port)
	keptNames := channelNames[f.port]
	mu.Unlock()
	defer func() {
		mu.Lock()
		delete(fronts, f.port)
		delete(lastPlayedOn, f.port)
		channelNames[f.port] = keptNames
		channels, hlsRows, films = keptChannels, keptRows, keptFilms
		mu.Unlock()
		vtMu.Lock()
		vtNow = nil
		vtMu.Unlock()
	}()
	st := vtChoiceRun(t, f.port, "4")
	if st.Step != "done" || !st.GaveUp || st.Longest < 20.5 || !strings.Contains(st.Note, "Nothing arrived for 21 s and then the connection ended") {
		t.Fatalf("a channel that went quiet for 21 s and then ended: %s, gave up %v, longest silence %.1f s, note %q; want done, marked as ended on a stall", st.Step, st.GaveUp, st.Longest, st.Note)
	}
	checks, verdict := vtVerdict(st)
	if verdict != "poor" || checks[0].Level != "bad" || !strings.Contains(checks[0].Text, "and the read ended there") || checks[1].Level != "bad" {
		t.Errorf("a read that ended on a stall: verdict %q, %v, %v; want poor, the lead and the silences a problem", verdict, checks[0], checks[1])
	}
	st = vtChoiceRun(t, f.port, "5")
	if st.Step != "done" || st.GaveUp || st.Longest < 10.5 || st.Longest > 12 || !strings.Contains(st.Note, "The provider ended the channel after") {
		t.Fatalf("a channel the provider ended 11 s into a pause: %s, gave up %v, longest silence %.1f s, note %q; want done, not a stall", st.Step, st.GaveUp, st.Longest, st.Note)
	}
	checks, verdict = vtVerdict(st)
	for _, c := range checks {
		if strings.Contains(c.Text, "Most players give up") || strings.Contains(c.Text, "the read ended") {
			t.Errorf("a channel the provider ended 11 s into a pause: %s says %q", c.Name, c.Text)
		}
	}
	if st.BehindMost > 5 && verdict != "poor" || st.BehindMost <= 2 && verdict != "good" {
		t.Errorf("a channel the provider ended 11 s into a pause, %.1f s behind at the most: verdict %q, %v; want it judged on its numbers", st.BehindMost, verdict, checks[:2])
	}
}
