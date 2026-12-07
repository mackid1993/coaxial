package main

// The VPN test: is this VPN good enough for this provider? It runs once, when asked on the page, after the user
// has been told what it does and agreed: it fetches the provider's live list (the same fetch as "Refresh channel
// names"), picks a channel at random from it, and reads that channel through the VPN for vtSeconds, as a player
// would, measuring what a player depends on. The launcher pings the VPN server in use alongside it. Nothing is
// asked of the provider outside the VPN. It uses one of the provider's connections for its length, so it does
// not start while anything of that provider plays, and stops at once if something starts.
//
// What it measures, and why:
//   - how far the video stays ahead of real time (its own clock, PCR, against the wall clock): a player freezes
//     when delivery falls behind and its buffer runs dry. This is the one that matters most;
//   - stretches with nothing arriving: a VPN whose connections stall silently shows them as long silences;
//   - the average and peak rate against the channel's own rate: headroom to catch up after a pause;
//   - how long the first video took;
//   - lost pings and jitter to the VPN server.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// (variables for the tests)
var (
	vtSeconds = 180.0 // seconds of the channel read
	vtSettle  = 10.0  // seconds after the first video before the lead over real time counts (the opening burst)
)

const (
	vtTries    = 5    // channels tried before giving up (an event channel with nothing on, a channel off the air)
	vtAnswer   = 8.0  // seconds a channel gets to answer: one with nothing on (an event channel between events) is passed over fast
	vtFirstFor = 15.0 // seconds a channel gets to send its first video
	vtPings    = 100  // pings to the VPN server in use
)

// vtResult: what the test found, and where it is. Shared by both parts (proxy measures, launcher pings).
type vtResult struct {
	Port        string    `json:"port"`
	Provider    string    `json:"provider"`
	Step        string    `json:"step"` // scanning, streaming, done, failed, stopped
	Note        string    `json:"note,omitempty"`
	Channels    int       `json:"channels"`
	Tried       []string  `json:"tried,omitempty"` // channels that did not play
	Channel     string    `json:"channel,omitempty"`
	ChannelName string    `json:"channel_name,omitempty"`
	Elapsed     float64   `json:"elapsed"` // seconds read so far
	FirstVideo  float64   `json:"first_video_s"`
	MB          float64   `json:"mb"`
	AvgMbps     float64   `json:"avg_mbps"`
	PeakMbps    float64   `json:"peak_mbps"`
	MediaMbps   float64   `json:"media_mbps"` // the channel's own rate (bytes over its own clock)
	Silences5   int       `json:"silences_5s"`
	Silences10  int       `json:"silences_10s"`
	Longest     float64   `json:"longest_silence_s"`
	LeadKnown   bool      `json:"lead_known"`
	LowestLead  float64   `json:"lowest_lead_s"`
	Behind      int       `json:"behind"`          // times delivery fell behind real time
	BehindMost  float64   `json:"behind_most_s"`   // by how much, at most
	Rates       []float64 `json:"rates,omitempty"` // Mbit/s, one a second
	Ping        *vtPing   `json:"ping,omitempty"`
	Checks      []vtCheck `json:"checks,omitempty"`
	Verdict     string    `json:"verdict,omitempty"` // good, fair, poor
}

type vtPing struct {
	Server string  `json:"server"`
	Sent   int     `json:"sent"`
	Loss   float64 `json:"loss"`
	Median float64 `json:"median_ms"`
	Jitter float64 `json:"jitter_ms"`
	Note   string  `json:"note,omitempty"` // why there is no ping result
}

type vtCheck struct {
	Name  string `json:"name"`
	Level string `json:"level"` // good, warn, bad, info
	Text  string `json:"text"`
}

// ---------------------------------------------------------------------------
// The proxy part: the scan and the stream
// ---------------------------------------------------------------------------

var (
	vtMu  sync.Mutex
	vtNow *vtResult // the test under way or last run (vtMu)

	// vtStreaming: a test runs, from its channel-list fetch to its end. It counts as playing for the launcher
	// (playingNow), so no server move, VPN update or timed fetch runs under it, but not as playing on its own
	// provider (lastPlayedOn), which is what the test watches to give the line up.
	vtStreaming atomic.Bool
)

// vtStart starts a test of the provider at port. ok=false: why not, in words.
func vtStart(port string) (string, bool) {
	mu.Lock()
	f := fronts[port]
	mu.Unlock()
	if f == nil {
		return "There is no such provider.", false
	}
	if vtPlaying(port) {
		return "Something is playing or recording on " + f.name + ". Stop it first: the test needs a free line.", false
	}
	vtMu.Lock()
	defer vtMu.Unlock()
	if vtNow != nil && (vtNow.Step == "scanning" || vtNow.Step == "streaming") {
		return "A test is already running.", false
	}
	vtNow = &vtResult{Port: port, Provider: f.name, Step: "scanning"}
	vtStreaming.Store(true)
	go func(t *vtResult) { defer vtStreaming.Store(false); vtRun(f, t) }(vtNow)
	return "", true
}

// vtState: a copy of the test under way or last run (nil: none since the start).
func vtState() *vtResult {
	vtMu.Lock()
	defer vtMu.Unlock()
	if vtNow == nil {
		return nil
	}
	c := *vtNow
	c.Rates = append([]float64(nil), vtNow.Rates...)
	c.Tried = append([]string(nil), vtNow.Tried...)
	return &c
}

// vtPlaying: something of the provider at port plays or records (or did a moment ago).
func vtPlaying(port string) bool {
	playingNow()
	mu.Lock()
	defer mu.Unlock()
	last := lastPlayedOn[port]
	return last > 0 && mono()-last < 3
}

// vtSet changes the test's state. (The page reads it while the test runs.)
func vtSet(_ *vtResult, do func()) {
	vtMu.Lock()
	do()
	vtMu.Unlock()
}

func vtRun(f *front, t *vtResult) {
	lg.Info().Str("provider", f.name).Msgf("VPN test for %s: fetching the channel list", f.name)
	select {
	case <-fetchNames(f.port):
	case <-time.After(100 * time.Second):
	}
	mu.Lock()
	var ids []string
	names := map[string]string{}
	if n := channelNames[f.port]; n != nil {
		for id, name := range n.names {
			ids = append(ids, id)
			names[id] = name
		}
	}
	mu.Unlock()
	sort.Strings(ids) // (then shuffled: the same list rolls differently each time)
	rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	vtSet(t, func() { t.Channels = len(ids) })
	if len(ids) == 0 {
		vtSet(t, func() { t.Step, t.Note = "failed", "The provider did not hand over its channel list through the VPN." })
		lg.Warn().Str("provider", f.name).Msg("VPN test: no channel list")
		return
	}
	for i := 0; i < vtTries && i < len(ids); i++ {
		id := ids[i]
		vtSet(t, func() { t.Step, t.Channel, t.ChannelName = "streaming", id, names[id] })
		why := vtStream(f, t, id)
		switch why {
		case "":
			vtSet(t, func() { t.Step = "done" })
			lg.Info().Str("provider", f.name).Str("channel", id).Msgf("VPN test for %s done on channel %s", f.name, id)
			return
		case "stopped":
			vtSet(t, func() {
				t.Step, t.Note = "stopped", "Something started playing on this provider, so the test stopped to give it the line."
			})
			return
		}
		vtSet(t, func() { t.Tried = append(t.Tried, fmt.Sprintf("%s (%s)", or(names[id], id), why)) })
	}
	vtSet(t, func() {
		t.Step, t.Note = "failed", fmt.Sprintf("None of the %d channels tried played. Run the test again: it picks other channels.", len(t.Tried))
	})
}

// vtStream reads channel id through the VPN for vtSeconds and measures it. "": it played; "stopped": something
// started on the provider; else why the channel did not play (try another).
func vtStream(f *front, t *vtResult, id string) string {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url := f.base + "/live/" + f.user + "/" + f.pass + "/" + id + ".ts"
	began := time.Now()
	r, err := fetch(ctx, url, f.agent(agentOf("")), opts{wait: vtAnswer,
		ask: &askLog{kind: "VPN test stream", id: id, provider: f.name, background: true}})
	if err != nil {
		return "no answer"
	}
	defer r.Body.Close()
	if r.StatusCode != 200 && r.StatusCode != 206 {
		return "answered " + strconv.Itoa(r.StatusCode)
	}
	// Once it has answered, the channel gets what a player gives it between lumps (vtAnswer was for the answer
	// only: kept as the wait for data, it cut a channel off after a normal 8 s gap and called that its end).
	setWait(r, 31)
	// Something of this provider starts playing: the line is given up within a second, read or no read.
	var stopped atomic.Bool
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if vtPlaying(f.port) {
					stopped.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	var m vtMeter
	buf := make([]byte, 65536)
	for {
		el := time.Since(began).Seconds()
		if el >= vtSeconds {
			break
		}
		wait := math.Min(30, vtSeconds-el+0.2)
		if m.bytes == 0 {
			wait = math.Min(wait, math.Max(0.5, vtFirstFor-el))
		}
		n, err := readWithDeadline(r.Body, buf, secs(wait))
		now := time.Since(began).Seconds()
		if stopped.Load() {
			return "stopped"
		}
		if n > 0 {
			if m.bytes == 0 && n >= 564 && !looksTS(buf[:n]) {
				return "not MPEG-TS"
			}
			m.add(now, buf[:n])
			if m.jumped { // (a 24/7 channel moving to its next file: its clock cannot be measured against across it)
				return "its clock restarted"
			}
		}
		if m.bytes == 0 && now >= vtFirstFor {
			return "no video in 15 s"
		}
		if err != nil {
			if m.bytes == 0 {
				return "ended before any video"
			}
			now = math.Min(now, vtSeconds)
			vtSet(t, func() {
				m.fill(t, now)
				switch {
				case now >= vtSeconds-0.5: // (the test's time ran out during a read: nothing to say)
				case now-m.lastAt >= 29:
					t.Note = fmt.Sprintf("Nothing arrived for %.0f s, so the test gave up on the connection after %.0f s. A stall that long freezes any player.", now-m.lastAt, now)
				default:
					t.Note = fmt.Sprintf("The provider ended the channel after %.0f s; the results cover that much.", now)
				}
			})
			return ""
		}
		vtSet(t, func() { m.fill(t, now) })
	}
	vtSet(t, func() { m.fill(t, math.Min(time.Since(began).Seconds(), vtSeconds)) })
	return ""
}

func looksTS(b []byte) bool {
	for i := 0; i+376 < len(b) && i < 188; i++ {
		if b[i] == 0x47 && b[i+188] == 0x47 && b[i+376] == 0x47 {
			return true
		}
	}
	return false
}

// vtMeter: one channel read, measured as it arrives.
type vtMeter struct {
	bytes      int64
	first      float64 // seconds to the first byte
	lastAt     float64 // when bytes last arrived
	secs       []int64 // bytes per second
	silences5  int
	silences10 int
	longest    float64
	carry      []byte
	pcrPID     int
	pcr0, pcrL float64 // the first and the last PCR (seconds), -1: none
	media      float64 // seconds of the channel's own clock delivered
	pcrWall    float64 // wall time of the first PCR
	leadKnown  bool
	lowest     float64
	behind     int
	behindMost float64
	isBehind   bool
	jumped     bool // the clock jumped back, or ahead by more than 5 s (a new file on a 24/7 channel)
}

func (m *vtMeter) add(at float64, b []byte) {
	if m.bytes == 0 {
		m.first, m.pcrPID, m.pcr0, m.pcrL = at, -1, -1, -1
	} else if gap := at - m.lastAt; gap >= 5 {
		m.silences5++
		if gap >= 10 {
			m.silences10++
		}
	}
	if gap := at - m.lastAt; m.bytes > 0 && gap > m.longest {
		m.longest = gap
	}
	m.lastAt = at
	m.bytes += int64(len(b))
	sec := int(at)
	for len(m.secs) <= sec {
		m.secs = append(m.secs, 0)
	}
	m.secs[sec] += int64(len(b))
	// the channel's clock: the PCR of the first stream that carries one
	data := append(m.carry, b...)
	i := 0
	for ; i+188 <= len(data); i += 188 {
		if data[i] != 0x47 {
			j := i + 1
			for j+188 <= len(data) && !(data[j] == 0x47 && (j+188 >= len(data) || data[j+188] == 0x47)) {
				j++
			}
			i = j - 188
			continue
		}
		p := data[i : i+188]
		if p[3]&0x20 == 0 || p[4] < 7 || p[5]&0x10 == 0 {
			continue
		}
		pid := int(p[1]&0x1f)<<8 | int(p[2])
		if m.pcrPID >= 0 && pid != m.pcrPID {
			continue
		}
		m.pcrPID = pid
		v := float64(int64(p[6])<<25|int64(p[7])<<17|int64(p[8])<<9|int64(p[9])<<1|int64(p[10])>>7) / 90000
		switch {
		case m.pcr0 < 0:
			m.pcr0, m.pcrWall = v, at
		case v-m.pcrL > 0 && v-m.pcrL < 5:
			m.media += v - m.pcrL
		case v-m.pcrL < -1 || v-m.pcrL >= 5:
			m.jumped = true
		}
		m.pcrL = v
		if at-m.pcrWall >= vtSettle { // (after the opening burst has settled)
			lead := m.media - (at - m.pcrWall)
			if !m.leadKnown || lead < m.lowest {
				m.lowest, m.leadKnown = lead, true
			}
			if lead < 0 && !m.isBehind {
				m.behind++
			}
			m.isBehind = lead < 0
			if -lead > m.behindMost {
				m.behindMost = -lead
			}
		}
	}
	m.carry = append([]byte(nil), data[min(i, len(data)):]...)
}

// fill copies the measurements into t. (vtMu held)
func (m *vtMeter) fill(t *vtResult, now float64) {
	t.Elapsed = math.Round(now*10) / 10
	t.FirstVideo = math.Round(m.first*10) / 10
	t.MB = math.Round(float64(m.bytes)/1048576*10) / 10
	if now > 0 {
		t.AvgMbps = math.Round(float64(m.bytes)*8/1e6/now*10) / 10
	}
	peak := int64(0)
	t.Rates = t.Rates[:0]
	for _, b := range m.secs {
		peak = max(peak, b)
		t.Rates = append(t.Rates, math.Round(float64(b)*8/1e6*10)/10)
	}
	t.PeakMbps = math.Round(float64(peak)*8/1e6*10) / 10
	if m.media > 5 {
		t.MediaMbps = math.Round(float64(m.bytes)*8/1e6/m.media*10) / 10
	}
	t.Silences5, t.Silences10 = m.silences5, m.silences10
	longest := m.longest
	if gap := now - m.lastAt; m.bytes > 0 && gap >= 1 { // (a silence still going on)
		longest = math.Max(longest, gap)
		if gap >= 5 {
			t.Silences5++
		}
		if gap >= 10 {
			t.Silences10++
		}
	}
	t.Longest = math.Round(longest*10) / 10
	t.LeadKnown, t.LowestLead = m.leadKnown, math.Round(m.lowest*10)/10
	t.Behind, t.BehindMost = m.behind, math.Round(m.behindMost*10)/10
}

// ---------------------------------------------------------------------------
// The launcher: the page's buttons, the pings, and the verdict
// ---------------------------------------------------------------------------

var (
	vtPingMu  sync.Mutex
	vtPingNow *vtPing // the pings of the test under way or last run
	vtPingGen int     // which test's pings vtPingNow is (an older run finishing late is not kept)
)

// vtLaunch: the launcher's side of a test. From the press to the test's end it holds the pinger (l.probing), so
// no server check pings alongside the test's own pings, and l.vtBusy, so no server move or VPN update is made
// from the page. While a server check or a move is under way when the test is asked for, the test waits for it
// (vtWaiting) and starts right after.
type vtLaunch struct {
	waiting string // what the test waits for, in words ("": not waiting)
	port    string
	failed  string // why it could not start ("": it did, or it waits)
}

// apiVPNTest: POST starts a test of ?port=, GET reports the test under way or last run, with its verdict.
func (l *launcher) apiVPNTest(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "POST":
		port := r.URL.Query().Get("port")
		if _, err := strconv.Atoi(port); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false})
			return
		}
		l.mu.Lock()
		if l.vtBusy {
			l.mu.Unlock()
			writeJSON(w, 409, map[string]any{"ok": false, "message": "A test is already running."})
			return
		}
		l.vtBusy, l.vtState = true, &vtLaunch{port: port}
		why := l.vtBlocked()
		l.vtState.waiting = why
		l.mu.Unlock()
		if why == "" {
			if msg, ok := l.vtBegin(port); !ok {
				l.vtEnd()
				writeJSON(w, 409, map[string]any{"ok": false, "message": msg})
				return
			}
		} else {
			go l.vtWait(port)
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	case "GET":
		l.mu.Lock()
		st := l.vtState
		var cp vtLaunch
		if st != nil {
			cp = *st
		}
		l.mu.Unlock()
		if st != nil && cp.waiting != "" {
			writeJSON(w, 200, map[string]any{"ok": true, "test": vtResult{Port: cp.port, Step: "pending", Note: cp.waiting}})
			return
		}
		if st != nil && cp.failed != "" {
			writeJSON(w, 200, map[string]any{"ok": true, "test": vtResult{Port: cp.port, Step: "failed", Note: cp.failed}})
			return
		}
		data, ok := askProxy("/vpn-test/state", 10*time.Second)
		var t vtResult
		if !ok || json.Unmarshal(data, &t) != nil || t.Step == "" {
			writeJSON(w, 200, map[string]any{"ok": true, "test": nil})
			return
		}
		vtPingMu.Lock()
		if vtPingNow != nil {
			p := *vtPingNow
			t.Ping = &p
		}
		vtPingMu.Unlock()
		if t.Step == "done" {
			t.Checks, t.Verdict = vtVerdict(&t)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "test": t})
	default:
		writeJSON(w, 405, map[string]any{"ok": false})
	}
}

// vtBlocked: what a test must wait for before it starts, in words ("": nothing). (l.mu held)
func (l *launcher) vtBlocked() string {
	switch {
	case l.pickBusy:
		return "Waiting for the VPN to finish moving to another server."
	case l.probing:
		return "Waiting for the server check to finish."
	}
	return ""
}

// vtWait: the test waits while a server check or a move runs, then starts (or says why it could not).
func (l *launcher) vtWait(port string) {
	for end := time.Now().Add(10 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
		l.mu.Lock()
		why := l.vtBlocked()
		if l.vtState != nil {
			l.vtState.waiting = or(why, l.vtState.waiting)
		}
		l.mu.Unlock()
		if why == "" {
			break
		}
		if time.Now().After(end) {
			l.vtFail("The server check or move did not finish within 10 minutes, so the test did not start.")
			return
		}
	}
	if msg, ok := l.vtBegin(port); !ok {
		l.vtFail(msg)
	}
}

// vtBegin takes the pinger and starts the test in the proxy part; the pings run alongside, and the launcher lets
// go when the test ends.
func (l *launcher) vtBegin(port string) (string, bool) {
	l.mu.Lock()
	if l.vtBlocked() != "" { // (taken again in the meantime)
		l.mu.Unlock()
		return "A server check started at the same moment. Run the test again.", false
	}
	l.probing = true
	if l.vtState != nil {
		l.vtState.waiting = ""
	}
	l.mu.Unlock()
	data, ok := askProxy("/vpn-test/start?port="+port, 10*time.Second)
	if !ok {
		l.mu.Lock()
		l.probing = false
		l.mu.Unlock()
		if msg := string(data); msg != "" {
			return msg, false
		}
		return "The proxy part is not running.", false
	}
	vtPingMu.Lock()
	vtPingGen++
	gen := vtPingGen
	vtPingNow = &vtPing{Note: "pinging"}
	vtPingMu.Unlock()
	go func() {
		p := l.pingInUse(vtPings)
		vtPingMu.Lock()
		if gen == vtPingGen {
			vtPingNow = p
		}
		vtPingMu.Unlock()
		// The pinger and the page's buttons are let go once the test itself has ended.
		for end := time.Now().Add(15 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			data, ok := askProxy("/vpn-test/state", 10*time.Second)
			var t vtResult
			if !ok || json.Unmarshal(data, &t) != nil || (t.Step != "scanning" && t.Step != "streaming") {
				break
			}
		}
		l.mu.Lock()
		l.probing = false
		l.mu.Unlock()
		l.vtEnd()
	}()
	return "", true
}

func (l *launcher) vtFail(why string) {
	l.mu.Lock()
	if l.vtState != nil {
		l.vtState.waiting, l.vtState.failed = "", why
	}
	l.vtBusy = false
	l.mu.Unlock()
}

func (l *launcher) vtEnd() {
	l.mu.Lock()
	l.vtBusy = false
	if l.vtState != nil && l.vtState.failed == "" {
		l.vtState = nil // (the proxy part's state tells the rest)
	}
	l.mu.Unlock()
}

// pingInUse pings the VPN server in use count times, from outside the tunnel as the server check does.
func (l *launcher) pingInUse(count int) *vtPing {
	l.mu.Lock()
	s := l.set
	pick := l.pick
	l.mu.Unlock()
	if s == nil {
		return &vtPing{Note: "The VPN is not set up."}
	}
	env := s.vpnEnv()
	key := pickKey(env)
	if key == "" || pick.Key != key || pick.Env == "" {
		return &vtPing{Note: "The VPN server is named in the settings, so Coaxial does not know its address to ping."}
	}
	l.optionsNow()
	optionsMu.Lock()
	list := optionsServers[strings.ToLower(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"]))]
	optionsMu.Unlock()
	var one []candidate
	for _, c := range candidatesFrom(list, env) {
		if c.env == pick.Env {
			one = append(one, c)
		}
	}
	if len(one) == 0 {
		return &vtPing{Note: "The VPN server in use is not in the server list."}
	}
	if err := allowPings(); err != nil {
		return &vtPing{Note: "The VPN server cannot be pinged: " + plain(err)}
	}
	// (Never alongside the server check: the test holds the pinger, see vtBegin. Both pinging the server in use
	// at once goes past what a VPN service answers, NordVPN drops pings sent faster than about 4 a second, and
	// its drops read as lost pings.)
	got := l.probeServers(one, count)
	if len(got) == 0 {
		return &vtPing{Note: "The VPN server did not answer."}
	}
	return &vtPing{Server: got[0].Name, Sent: count, Loss: got[0].Loss, Median: got[0].Median, Jitter: got[0].Jitter}
}

// vtVerdict: plain-words checks and an overall verdict for a finished test.
func vtVerdict(t *vtResult) ([]vtCheck, string) {
	var c []vtCheck
	add := func(name, level, text string) { c = append(c, vtCheck{name, level, text}) }
	// 1. Video ahead of real time: what a player's buffer lives on.
	switch {
	case !t.LeadKnown:
		// (Every MPEG-TS channel carries a clock: this is a test that ended before 10 s of it had settled.)
		add("Video kept ahead of real time", "info", fmt.Sprintf("The channel was read for only %.0f s, too short to judge this.", t.Elapsed))
	case t.Behind > 0:
		add("Video kept ahead of real time", "bad", fmt.Sprintf(
			"Delivery fell behind real time %d time(s), by up to %.1f s. A player with a small buffer would have frozen there.", t.Behind, t.BehindMost))
	case t.LowestLead < 3:
		add("Video kept ahead of real time", "warn", fmt.Sprintf(
			"Video never fell behind real time, but was only %.1f s ahead at its lowest point. Players with a small buffer may stutter.", t.LowestLead))
	default:
		add("Video kept ahead of real time", "good", fmt.Sprintf(
			"Video never fell behind real time: it was %.1f s ahead at its lowest point, and more the rest of the time.", t.LowestLead))
	}
	// 2. Silences. Providers send live TV in lumps, with healthy pauses of 15 s and more; a silence matters only
	// when it drained what the player had in hand, which the line above measures.
	switch {
	case t.LeadKnown && t.Behind == 0:
		add("Silences", "good", fmt.Sprintf(
			"The longest stretch with nothing arriving was %.0f s. Video stayed ahead of real time through it, so a player does not notice.", t.Longest))
	case t.LeadKnown:
		add("Silences", "bad", fmt.Sprintf(
			"The longest stretch with nothing arriving was %.0f s (%d of 10 s or more), long enough to drain the video in hand.", t.Longest, t.Silences10))
	case t.Longest >= 30:
		add("Silences", "bad", fmt.Sprintf("The longest stretch with nothing arriving was %.0f s. Connections that go quiet that long freeze players.", t.Longest))
	case t.Longest >= 20:
		add("Silences", "warn", fmt.Sprintf("The longest stretch with nothing arriving was %.0f s, on the long side.", t.Longest))
	default:
		add("Silences", "good", fmt.Sprintf("The longest stretch with nothing arriving was %.0f s.", t.Longest))
	}
	// 3. Headroom: how much faster than the channel's own rate the VPN delivered at its best.
	if t.MediaMbps > 0 {
		head := t.PeakMbps / t.MediaMbps
		level, more := "good", ""
		switch {
		case head < 1.5:
			level, more = "bad", " Little room to catch up after a pause."
		case head < 3:
			level, more = "warn", " Some room to catch up after a pause, not much."
		}
		add("Speed", level, fmt.Sprintf("The channel needs %.1f Mbit/s; the VPN delivered %.1f Mbit/s on average and up to %.0f Mbit/s.%s",
			t.MediaMbps, t.AvgMbps, t.PeakMbps, more))
	} else {
		add("Speed", "info", fmt.Sprintf("The VPN delivered %.1f Mbit/s on average and up to %.0f Mbit/s.", t.AvgMbps, t.PeakMbps))
	}
	// 4. First video.
	switch {
	case t.FirstVideo > 5:
		add("Time to first video", "bad", fmt.Sprintf("The channel took %.1f s to send its first video. Tuning will feel slow.", t.FirstVideo))
	case t.FirstVideo > 2:
		add("Time to first video", "warn", fmt.Sprintf("The channel took %.1f s to send its first video.", t.FirstVideo))
	default:
		add("Time to first video", "good", fmt.Sprintf("The channel sent its first video in %.1f s.", t.FirstVideo))
	}
	// 5. The VPN server itself.
	switch p := t.Ping; {
	case p == nil || p.Note != "" || p.Sent == 0:
		note := "Not measured."
		if p != nil && p.Note != "" && p.Note != "pinging" {
			note = p.Note
		}
		add("VPN server", "info", note)
	case p.Loss >= 100:
		add("VPN server", "bad", fmt.Sprintf("%s did not answer any of %d pings, so it cannot be tested accurately.",
			or(p.Server, "The server in use"), p.Sent))
	default:
		level := "good"
		switch {
		case p.Loss >= 5 || p.Jitter > 30:
			level = "bad"
		case p.Loss >= 2 || p.Jitter > 10: // (one ping in a hundred is noise)
			level = "warn"
		}
		add("VPN server", level, fmt.Sprintf("%s: %.0f%% of %d pings lost, %.0f ms answer time, %.1f ms jitter.",
			or(p.Server, "the server in use"), p.Loss, p.Sent, p.Median, p.Jitter))
	}
	if p := t.Ping; p != nil && p.Sent > 0 && p.Loss >= 100 {
		return c, "failed"
	}
	verdict := "good"
	for _, x := range c {
		if x.Level == "bad" {
			verdict = "poor"
			break
		}
		if x.Level == "warn" {
			verdict = "fair"
		}
	}
	return c, verdict
}
