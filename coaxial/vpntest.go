package main

// The VPN test: is this VPN good enough for this provider? It runs once, when asked on the page, after the user
// has been told what it does and agreed: it fetches the provider's live list (the same fetch as "Refresh channel
// names"), takes the channel asked for on the page or, with none asked for, one at random, and reads that channel
// through the VPN for vtSeconds, as a player would, measuring what a player depends on. The launcher pings the VPN server in use alongside it. Nothing is
// asked of the provider outside the VPN. It uses one of the provider's connections for its length, so it does
// not start while anything of that provider plays, and stops at once if something starts.
//
// What it measures, and why:
//   - how far the video stays ahead of real time (its own clock, PCR, against the wall clock): a player freezes
//     when delivery falls behind and its buffer runs dry. This is the one that matters most. How far ahead a
//     channel starts is the provider's doing (an opening burst, or none on a channel nobody was watching), so
//     a small lead is not marked down: falling behind real time is (see vtVerdict);
//   - stretches with nothing arriving: a VPN whose connections stall silently shows them as long silences;
//   - the average and peak rate against the channel's own rate (marked only when the channel arrived slower
//     than it plays: a channel sent evenly never arrives faster than that, on any VPN);
//   - how long the first video took (mostly the provider's and the channel's doing: reported, not judged);
//   - lost pings and jitter to the VPN server.
//
// The test reads through the VPN only, so it cannot tell the VPN from the provider with certainty: the page
// says what arrived and what that usually means.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// (variables for the tests)
var (
	vtSeconds = 180.0 // seconds of the channel read
	vtSettle  = 10.0  // seconds after the first video before the lead over real time counts (the opening burst)
)

const (
	vtTries    = 5    // channels tried before giving up, when the channel is picked at random (an event channel with nothing on, a channel off the air)
	vtAnswer   = 8.0  // seconds a channel gets to answer: one with nothing on (an event channel between events) is passed over fast
	vtFirstFor = 15.0 // seconds a channel gets to send its first video
	vtPings    = 100  // pings to the VPN server in use
	vtSlack    = 2.0  // seconds behind real time that are timing slack: a channel with no head start sits at about zero, one part a second late is not a weak spot, and a player that holds a couple of seconds before it starts does not pause
	vtFroze    = 5.0  // seconds behind real time from which it is a problem, not a weak spot
	vtQuiet    = 20.0 // seconds of nothing from which it is a problem: most players give up on a connection after about 20 s without video (healthy providers pause 12 to 17 s). Compared with the silence as it is printed, in whole seconds
	vtSlow     = 0.97 // the share of its own pace under which a channel arrived slower than it plays
	vtThin     = 3.0  // seconds ahead at the lowest point under which a run is told as having little or no head start
	vtWantMax  = 100  // the longest channel number or name taken from the page, in characters

	// vtPlayer: the player name the test's channel read is sent under when the provider has no app name set. The
	// test reads as a player would, and a request with no player name can be refused or treated differently by a provider.
	vtPlayer = "TiviMate/5.1.6 (Android 12)"
)

// vtResult: what the test found, and where it is. Shared by both parts (proxy measures, launcher pings).
type vtResult struct {
	Port        string    `json:"port"`
	Provider    string    `json:"provider"`
	Step        string    `json:"step"` // scanning, streaming, done, failed, stopped
	Note        string    `json:"note,omitempty"`
	Channels    int       `json:"channels"`
	Tried       []string  `json:"tried,omitempty"`   // channels that did not play
	Want        string    `json:"want,omitempty"`    // the channel asked for on the page: a number or part of a name ("": one at random)
	Matched     int       `json:"matched,omitempty"` // how many channels the name asked for fits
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
	LowestLead  float64   `json:"lowest_lead_s"`   // (below 0: behind real time)
	Behind      int       `json:"behind"`          // times delivery fell behind real time by more than vtSlack
	BehindMost  float64   `json:"behind_most_s"`   // by how much, at most
	Pace        float64   `json:"pace"`            // video delivered over the time it took, from the first clock mark (1: as fast as it plays; 0: not known)
	GaveUp      bool      `json:"gave_up"`         // the read ended on a stall: nothing arrived for 30 s, or for 20 s and more before the connection ended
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

// vtStart starts a test of the provider at port, on the channel asked for (want: its number or part of its name;
// "": one at random). ok=false: why not, in words.
func vtStart(port, want string) (string, bool) {
	// (the page prints a channel as "(#123)": typed that way, it is channel 123)
	if want = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(want), "#")); utf8.RuneCountInString(want) > vtWantMax {
		return "That channel name is too long.", false
	}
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
	vtNow = &vtResult{Port: port, Provider: f.name, Step: "scanning", Want: want}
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
	vtSet(t, func() { t.Channels = len(ids) })
	if len(ids) == 0 {
		vtSet(t, func() { t.Step, t.Note = "failed", "The provider did not hand over its channel list through the VPN." })
		lg.Warn().Str("provider", f.name).Msg("VPN test: no channel list")
		return
	}
	if t.Want != "" { // the channel asked for on the page: that one or none
		id, matched := vtChoose(ids, names, t.Want)
		if id == "" {
			vtSet(t, func() {
				t.Step, t.Note = "failed", fmt.Sprintf("No channel of %s has the number %q or a name with %q in it, so nothing was played. Check it, or leave the field empty for a channel picked at random.", f.name, t.Want, t.Want)
			})
			return
		}
		vtSet(t, func() { t.Step, t.Channel, t.ChannelName, t.Matched = "streaming", id, names[id], matched })
		switch why := vtStream(f, t, id); why {
		case "":
			vtSet(t, func() { t.Step = "done" })
			lg.Info().Str("provider", f.name).Str("channel", id).Msgf("VPN test for %s done on channel %s, chosen on the page", f.name, id)
		case "stopped":
			vtSet(t, func() { t.Step, t.Note = "stopped", vtGaveUp })
		default: // (no other channel is tried in its place: this one was asked for)
			vtSet(t, func() {
				t.Step, t.Note = "failed", fmt.Sprintf("%s (#%s) did not play: %s. Choose another channel, or leave the field empty for a channel picked at random.", or(names[id], "The channel"), id, why)
			})
		}
		return
	}
	sort.Strings(ids) // (then shuffled: the same list rolls differently each time)
	rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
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
			vtSet(t, func() { t.Step, t.Note = "stopped", vtGaveUp })
			return
		}
		vtSet(t, func() { t.Tried = append(t.Tried, fmt.Sprintf("%s (%s)", or(names[id], id), why)) })
	}
	vtSet(t, func() {
		t.Step, t.Note = "failed", fmt.Sprintf("None of the %d channels tried played. Run the test again: it picks other channels.", len(t.Tried))
	})
}

const vtGaveUp = "Something started playing on this provider, so the test stopped to give it the line."

// vtChoose: the channel asked for on the page. want is a channel's number, or part of its name (capitals do
// not count). A number the list has wins over a name. A name that fits several channels: the first of them by
// channel number (the list is kept by number, not in the provider's order), and matched says how many fit.
// "": no channel fits.
func vtChoose(ids []string, names map[string]string, want string) (id string, matched int) {
	for _, x := range ids {
		if x == want {
			return x, 1
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		a, errA := strconv.Atoi(ids[i])
		b, errB := strconv.Atoi(ids[j])
		if errA != nil || errB != nil || a == b {
			return ids[i] < ids[j]
		}
		return a < b
	})
	low := strings.ToLower(want)
	for _, x := range ids {
		if strings.Contains(strings.ToLower(names[x]), low) {
			if matched++; id == "" {
				id = x
			}
		}
	}
	return id, matched
}

// vtStream reads channel id through the VPN for vtSeconds and measures it. "": it played; "stopped": something
// started on the provider; else why the channel did not play (try another).
func vtStream(f *front, t *vtResult, id string) string {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url := f.base + "/live/" + f.user + "/" + f.pass + "/" + id + ".ts"
	began := time.Now()
	r, err := fetch(ctx, url, f.agent(agentOf(vtPlayer)), opts{wait: vtAnswer, // (an app name set for the provider wins)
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
					t.GaveUp = true
					t.Note = fmt.Sprintf("Nothing arrived for %.0f s, so the test gave up on the connection after %.0f s. A stall that long freezes any player.", now-m.lastAt, now)
				case math.Round(now-m.lastAt) >= vtQuiet: // (under that it is a pause like any other, and the provider ended the channel in it)
					t.GaveUp = true
					t.Note = fmt.Sprintf("Nothing arrived for %.0f s and then the connection ended, %.0f s into the test; the results cover that much.", now-m.lastAt, now)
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
			m.low(m.media - (at - m.pcrWall))
		}
	}
	m.carry = append([]byte(nil), data[min(i, len(data)):]...)
}

// low: the lead at a clock mark, after vtSettle. The times behind real time are counted from vtSlack: a lump
// that comes a few tenths late on a channel with no head start is timing noise.
func (m *vtMeter) low(lead float64) {
	if !m.leadKnown || lead < m.lowest {
		m.lowest, m.leadKnown = lead, true
	}
	if lead < -vtSlack && !m.isBehind {
		m.behind++
	}
	m.isBehind = lead < -vtSlack || m.isBehind && lead < 0 // (behind until it is ahead again)
	if -lead > m.behindMost {
		m.behindMost = -lead
	}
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
	// The lead: a silence still going on when the test looks has drained it by its length, so that counts too.
	c := *m
	if gap := now - m.lastAt; m.pcr0 >= 0 && gap >= 1 && now-m.pcrWall >= vtSettle {
		c.low(m.media - (now - m.pcrWall))
	}
	t.LeadKnown, t.LowestLead = c.leadKnown, math.Round(c.lowest*10)/10+0 // (+0: never "-0.0")
	t.Behind, t.BehindMost = c.behind, math.Round(c.behindMost*10)/10
	t.Pace = 0
	if c.leadKnown && now > m.pcrWall {
		t.Pace = math.Round(m.media/(now-m.pcrWall)*1000) / 1000
	}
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
	channel string // the channel asked for on the page ("": one at random)
	failed  string // why it could not start ("": it did, or it waits)
}

// apiVPNTest: POST starts a test of ?port= (on ?channel=, a channel's number or part of its name, when given), GET reports the test under way or last run, with its verdict.
func (l *launcher) apiVPNTest(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "POST":
		port := r.URL.Query().Get("port")
		if _, err := strconv.Atoi(port); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false})
			return
		}
		channel := strings.TrimSpace(r.URL.Query().Get("channel"))
		if utf8.RuneCountInString(channel) > vtWantMax {
			writeJSON(w, 400, map[string]any{"ok": false, "message": "That channel name is too long."})
			return
		}
		l.mu.Lock()
		if l.vtBusy {
			l.mu.Unlock()
			writeJSON(w, 409, map[string]any{"ok": false, "message": "A test is already running."})
			return
		}
		l.vtBusy, l.vtState = true, &vtLaunch{port: port, channel: channel}
		why := l.vtBlocked()
		l.vtState.waiting = why
		l.mu.Unlock()
		if why == "" {
			if msg, ok := l.vtBegin(port, channel); !ok {
				l.vtEnd()
				writeJSON(w, 409, map[string]any{"ok": false, "message": msg})
				return
			}
		} else {
			go l.vtWait(port, channel)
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
func (l *launcher) vtWait(port, channel string) {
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
	if msg, ok := l.vtBegin(port, channel); !ok {
		l.vtFail(msg)
	}
}

// vtBegin takes the pinger and starts the test in the proxy part; the pings run alongside, and the launcher lets
// go when the test ends.
func (l *launcher) vtBegin(port, channel string) (string, bool) {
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
	data, ok := askProxy("/vpn-test/start?port="+port+"&channel="+url.QueryEscape(channel), 10*time.Second)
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
	l.optionsNow()
	optionsMu.Lock()
	list := optionsServers[strings.ToLower(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"]))]
	optionsMu.Unlock()
	one, why := serverInUse(env, pick, list)
	if len(one) == 0 {
		return &vtPing{Note: why}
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

// serverInUse: the VPN server the tunnel is on, with its addresses to ping, as far as the settings and the
// service's server list tell. Nothing is asked of anyone for it: no name is looked up, nothing leaves the box.
//   - Coaxial chose the server (pick.go): that one, from the list.
//   - The settings name one server (by name or host name): its addresses are in the list, the same list the
//     page's server fields and the server check read, and gluetun connects by that list too.
//   - The settings give the server's address (your own server, a custom config): that address, when it is an
//     IPv4 address (the pinger pings IPv4 only).
//
// When it cannot be told (several servers named, or none and no city, so gluetun takes any of many; a named
// server the list does not have), why says so in plain words.
func serverInUse(env map[string]string, pick picked, list []serverEntry) (one []candidate, why string) {
	if key := pickKey(env); key != "" { // Coaxial chooses the server for these settings
		if pick.Key != key || pick.Env == "" {
			return nil, "No VPN server has been chosen for these settings yet (the server check does that when nothing plays), so there is no known address to ping."
		}
		for _, c := range candidatesFrom(list, env) {
			if c.env == pick.Env {
				return []candidate{c}, ""
			}
		}
		return nil, "The VPN server in use is not in the server list."
	}
	if env["SERVER_NAMES"] != "" || env["SERVER_HOSTNAMES"] != "" { // named in the settings
		sel := selectionFrom(env)
		at := map[string]int{}
		for _, s := range list {
			name := or(s.ServerName, s.Hostname)
			if name == "" || !sel.accepts(s, true) { // (only what gluetun would connect to with these settings)
				continue
			}
			if i, seen := at[name]; seen {
				one[i].ips = append(one[i].ips, s.IPs...)
				continue
			}
			at[name] = len(one)
			one = append(one, candidate{name: name, ips: append([]string(nil), s.IPs...)})
		}
		if len(one) == 1 && len(probeIPs(one[0])) > 0 {
			return one, ""
		}
		switch {
		case len(one) > 1:
			why = fmt.Sprintf("The settings name %d VPN servers and the VPN takes any one of them, so Coaxial does not know which one to ping.", len(one))
		case len(one) == 1:
			why = "The server list has no address for the VPN server named in the settings, so it cannot be pinged."
		default:
			why = "The VPN server named in the settings is not in the server list, so Coaxial does not know its address to ping."
		}
	}
	for _, k := range []string{"WIREGUARD_ENDPOINT_IP", "OPENVPN_ENDPOINT_IP", "VPN_ENDPOINT_IP"} { // the address itself, in the settings
		ip := net.ParseIP(strings.TrimSpace(env[k]))
		if ip != nil && ip.To4() != nil {
			return []candidate{{name: "The server in the settings", ips: []string{ip.String()}}}, ""
		}
		if ip != nil {
			why = "The VPN server's address in the settings is an IPv6 address, and Coaxial pings IPv4 addresses only."
		}
	}
	return nil, or(why, "The settings name no VPN server and no city, so the VPN takes any server that fits and Coaxial does not know which one to ping.")
}

// vtVerdict: plain-words checks and an overall verdict for a finished test.
//
// The rule. The lead is the channel's own clock delivered, less the time it took, read at every clock mark from
// vtSettle on (and once more at the end, where a silence is still going on). How far ahead a channel starts is
// the provider's doing: a channel in use opens with a burst of many seconds, one nobody was watching often
// starts with none and then reads about 0 as every lump arrives, on any VPN. So a small lead is never marked
// down. Falling behind real time is:
//   - a problem (bad): more than vtFroze behind, or a silence of vtQuiet or more, or a read that ended on a stall;
//   - a weak spot (warn): more than vtSlack behind (up to vtFroze);
//   - else good, told as "little or no head start" where the lowest point was under vtThin.
//
// Silences: a problem at vtQuiet or more (or a read that ended on a stall); a weak spot when delivery fell
// behind and the longest was 5 s or more (it is what used up the video in hand); else good.
// Speed: a problem when the channel arrived slower than it plays over the whole read (under vtSlow of its pace).
// The peak is told and not marked: a channel sent evenly never arrives faster than it plays, on any VPN.
// First video: told, never marked. Pings: 2% lost or 10 ms of jitter a weak spot, 5% or 30 ms a problem.
// The verdict is the worst of the marked checks.
func vtVerdict(t *vtResult) ([]vtCheck, string) {
	var c []vtCheck
	add := func(name, level, text string) { c = append(c, vtCheck{name, level, text}) }
	// (a test through the VPN alone cannot tell which of the two was late: every weak spot and problem says so)
	const cannotTell = " This test reads through your VPN only, so it cannot tell a late provider from a slow VPN: the same on several channels points to the VPN."
	// 1. Video ahead of real time: what a player's buffer lives on.
	lead := "good"
	quiet := math.Round(t.Longest) >= vtQuiet // (judged on the number that is printed)
	behind := ""
	if t.BehindMost > vtSlack {
		behind = fmt.Sprintf(", and delivery was up to %.1f s behind real time", t.BehindMost)
	}
	switch {
	case t.GaveUp:
		lead = "bad"
		add("Video kept ahead of real time", lead, fmt.Sprintf(
			"Nothing arrived for %.0f s and the read ended there%s. A player would have frozen or reconnected there.%s", t.Longest, behind, cannotTell))
	case quiet:
		lead = "bad"
		add("Video kept ahead of real time", lead, fmt.Sprintf(
			"Nothing arrived for %.0f s%s. Most players give up on a connection after about 20 s without video, so a player would have frozen or reconnected there.%s",
			t.Longest, behind, cannotTell))
	case t.BehindMost > vtFroze:
		lead = "bad"
		add("Video kept ahead of real time", lead, fmt.Sprintf(
			"Delivery fell %.1f s behind real time (%d time(s) behind; the longest silence was %.0f s). A player would have frozen or reconnected there.%s",
			t.BehindMost, max(t.Behind, 1), t.Longest, cannotTell))
	case t.BehindMost > vtSlack:
		lead = "warn"
		add("Video kept ahead of real time", lead, fmt.Sprintf(
			"Delivery fell up to %.1f s behind real time (%d time(s)): a player that started playing at once would have paused for about %.1f s.%s",
			t.BehindMost, max(t.Behind, 1), t.BehindMost, cannotTell))
	case !t.LeadKnown:
		// (Every MPEG-TS channel carries a clock: this is a test that ended before 10 s of it had settled.)
		lead = "info"
		add("Video kept ahead of real time", lead, fmt.Sprintf("The channel was read for only %.0f s, too short to judge this.", t.Elapsed))
	case t.LowestLead >= vtThin:
		add("Video kept ahead of real time", lead, fmt.Sprintf(
			"Video never fell behind real time: at its lowest point it was %.1f s ahead.", t.LowestLead))
	default:
		lowest := fmt.Sprintf("%.1f s ahead", t.LowestLead)
		if t.LowestLead < 0 {
			lowest = fmt.Sprintf("%.1f s behind, within timing noise", -t.LowestLead)
		}
		add("Video kept ahead of real time", lead, fmt.Sprintf(
			"Delivery kept pace with real time for the whole test, with little or no video in hand (lowest point: %s). In this run the channel arrived with little or no head start; a channel nobody was watching often starts that way, whatever the VPN. Run the test again on the same channel, or on one that is in use, to see it with a head start.",
			lowest))
	}
	// 2. Silences. Providers send live TV in lumps, with healthy pauses of 15 s and more; a silence matters when
	// it used up what the player had in hand, or lasted longer than players wait.
	switch {
	case t.GaveUp:
		add("Silences", "bad", fmt.Sprintf(
			"The longest stretch with nothing arriving was %.0f s, and the read ended on it. Most players give up on a connection after about 20 s without video.%s", t.Longest, cannotTell))
	case quiet:
		add("Silences", "bad", fmt.Sprintf(
			"The longest stretch with nothing arriving was %.0f s (%d of 10 s or more). Most players give up on a connection after about 20 s without video.%s", t.Longest, t.Silences10, cannotTell))
	case (lead == "warn" || lead == "bad") && t.Longest >= 5:
		add("Silences", "warn", fmt.Sprintf(
			"The longest stretch with nothing arriving was %.0f s (%d of 10 s or more), long enough to use up the video in hand.%s", t.Longest, t.Silences10, cannotTell))
	default:
		add("Silences", "good", fmt.Sprintf(
			"The longest stretch with nothing arriving was %.0f s. Providers send live TV in parts with pauses between them; a pause of that length is usual.", t.Longest))
	}
	// 3. Speed: only what a VPN can cause and the numbers can show. A channel sent evenly never arrives faster
	// than it plays, so the peak is told and not marked.
	switch {
	case t.MediaMbps > 0 && t.Pace > 0 && t.Pace < vtSlow:
		add("Speed", "bad", fmt.Sprintf(
			"This channel needs %.1f Mbit/s; through your VPN it arrived at %.1f Mbit/s on average and up to %.0f Mbit/s. Over the whole read it arrived at %.0f%% of the pace it plays at: slower than it plays.%s",
			t.MediaMbps, t.AvgMbps, t.PeakMbps, t.Pace*100, cannotTell))
	case t.MediaMbps > 0:
		add("Speed", "good", fmt.Sprintf("This channel needs %.1f Mbit/s; through your VPN it arrived at %.1f Mbit/s on average and up to %.0f Mbit/s.",
			t.MediaMbps, t.AvgMbps, t.PeakMbps))
	default:
		add("Speed", "info", fmt.Sprintf("Through your VPN this channel arrived at %.1f Mbit/s on average and up to %.0f Mbit/s.", t.AvgMbps, t.PeakMbps))
	}
	// 4. First video: how soon the provider has video to send for this channel, far more than the VPN. Told, and
	// never counted against the result.
	switch {
	case t.FirstVideo > 5:
		add("Time to first video", "info", fmt.Sprintf("The channel took %.1f s to send its first video, so tuning to it feels slow. That is mostly the provider and the channel, not the VPN: a channel nobody was watching takes longer to start. It does not count against the result.", t.FirstVideo))
	case t.FirstVideo > 2:
		add("Time to first video", "info", fmt.Sprintf("The channel took %.1f s to send its first video. That is mostly the provider and the channel, not the VPN: a channel nobody was watching takes longer to start. It does not count against the result.", t.FirstVideo))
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
	// The verdict: the worst of what a VPN can cause (the lead, silences that drained it, speed, pings). What is
	// only told (info) never pulls it down.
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
