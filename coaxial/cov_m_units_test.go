package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// renumber.go
// ---------------------------------------------------------------------------

// A PAT that lists two programs: the first one is the program, the second one's table is kept as "others".
func TestCovMProgramOfListsOtherPrograms(t *testing.T) {
	pat := tablePkt(0, []byte{0x00, 0xb0, 17, 0, 1, 0xc1, 0, 0, 0, 1, 0xe1, 0x00, 0, 2, 0xe2, 0x00})
	pmt := tablePkt(0x100, []byte{0x02, 0xb0, 18, 0, 1, 0xc1, 0, 0, 0xe1, 0x01, 0xf0, 0, 0x1b, 0xe1, 0x01, 0xf0, 0})
	buf := append(append([]byte{}, pat...), pmt...)
	buf = append(buf, cutPkt(0x101, true, nil, []byte{0, 0, 1, 0xe0})...)
	pg, ok := programOf(buf)
	if !ok || pg.pmt != 0x100 || pg.pcr != 0x101 || len(pg.es) != 1 || pg.es[0] != [2]int{0x1b, 0x101} {
		t.Fatalf("the first program was read as %+v (ok=%v)", pg, ok)
	}
	if len(pg.others) != 1 || pg.others[0] != 0x200 {
		t.Errorf("the other program's table: %v, want [512]", pg.others)
	}
}

func TestCovMRenumberingCases(t *testing.T) {
	// The readers' program table is listed by the new stream as another program: nothing is renumbered.
	if r := renumbering(numbering{pmt: 100, pcr: 101, es: [][2]int{{0x1b, 101}}, others: []int{200}},
		numbering{pmt: 200, pcr: 201, es: [][2]int{{0x1b, 201}}}); r != nil {
		t.Errorf("a stream that lists the readers' table as another program was renumbered: %+v", r.to)
	}
	// No stream of the same type on either side: nothing can be matched.
	if r := renumbering(numbering{pmt: 100, pcr: 101, es: [][2]int{{0x1b, 101}}},
		numbering{pmt: 200, pcr: 201, es: [][2]int{{0x0f, 201}}}); r != nil {
		t.Errorf("streams of other types were matched: %+v", r.to)
	}
	// A clock on a PID of its own goes to the readers' clock PID when theirs is one of its own too.
	r := renumbering(numbering{pmt: 100, pcr: 500, es: [][2]int{{0x1b, 101}}},
		numbering{pmt: 200, pcr: 600, es: [][2]int{{0x1b, 201}}})
	if r == nil || r.to[500] != 600 || r.to[101] != 201 || r.to[100] != 200 {
		t.Fatalf("a clock on its own PID: %+v", r)
	}
	// The readers' clock rides on their video: the new stream's own clock PID keeps its number.
	r = renumbering(numbering{pmt: 100, pcr: 500, es: [][2]int{{0x1b, 101}}},
		numbering{pmt: 200, pcr: 201, es: [][2]int{{0x1b, 201}}})
	if _, moved := r.to[500]; r == nil || moved {
		t.Errorf("a clock PID was put on the readers' video PID: %+v", r)
	}
	// A stream that keeps its PID, where that PID was given to another one: nothing is renumbered.
	if r := renumbering(numbering{pmt: 100, pcr: 101, es: [][2]int{{0x1b, 101}, {0x0f, 201}}},
		numbering{pmt: 200, pcr: 201, es: [][2]int{{0x1b, 201}}}); r != nil {
		t.Errorf("two streams would have ended on one PID: %+v", r.to)
	}
}

// What apply cannot read as a table is handed on as it came; a table behind an adaptation field is rewritten.
func TestCovMRenumberApplyOddPackets(t *testing.T) {
	r := &renumber{to: map[int]int{0x100: 0x200, 0x101: 0x201}, pmt: 0x100}
	patSec := []byte{0x00, 0xb0, 13, 0, 1, 0xc1, 0, 0, 0, 1, 0xe1, 0x00}
	c := crcMPEG(patSec)
	patBody := append(append([]byte{0}, patSec...), byte(c>>24), byte(c>>16), byte(c>>8), byte(c))

	junk := bytes.Repeat([]byte{0x11}, 188) // (no sync byte)
	withAF := cutPkt(0, true, []byte{0x00}, patBody)
	noStart := cutPkt(0, false, nil, patBody)
	farPointer := cutPkt(0, true, nil, []byte{200, 0x00, 0xb0, 13})
	short := cutPkt(0, true, nil, []byte{0, 0x00, 0xb0, 0, 0, 1, 0xc1, 0, 0, 0, 1, 0xe1, 0x00})
	tail := cutPkt(0x101, false, nil, []byte{1, 2, 3})[:100] // (half a packet: kept for the next data)

	in := bytes.Join([][]byte{junk, withAF, noStart, farPointer, short, tail}, nil)
	out := r.apply(append([]byte{}, in...))
	if len(out) != 5*188 || len(r.part) != 100 {
		t.Fatalf("%d bytes handed on and %d kept, want 940 and 100", len(out), len(r.part))
	}
	pk := func(b []byte, i int) []byte { return b[i*188 : (i+1)*188] }
	for i, name := range map[int]string{0: "a packet with no sync byte", 2: "a table packet that starts no table",
		3: "a table whose pointer leads past the packet", 4: "a table shorter than a table can be"} {
		if !bytes.Equal(pk(out, i), pk(in, i)) {
			t.Errorf("%s was changed", name)
		}
	}
	// The PAT behind the adaptation field now names the readers' program table, with a good CRC.
	s := tableStart(pk(out, 1)[6:])
	if got := patPMT(s); got != 0x200 {
		t.Errorf("the PAT behind an adaptation field names table %#x, want 0x200", got)
	}
	if c := crcMPEG(s[:12]); !bytes.Equal(s[12:16], []byte{byte(c >> 24), byte(c >> 16), byte(c >> 8), byte(c)}) {
		t.Errorf("the rewritten PAT's CRC is wrong")
	}
	// The rest of the cut packet comes out with the next data, under the readers' PID.
	rest := r.apply(cutPkt(0x101, false, nil, []byte{1, 2, 3})[100:])
	if len(rest) != 188 || int(rest[1]&0x1f)<<8|int(rest[2]) != 0x201 {
		t.Errorf("the packet cut in two came out as %d bytes on PID %#x", len(rest), int(rest[1]&0x1f)<<8|int(rest[2]))
	}
}

func TestCovMTableHelpersOnShortData(t *testing.T) {
	if s := tableStart(nil); s != nil {
		t.Errorf("tableStart of nothing: %v", s)
	}
	if s := tableStart([]byte{5, 1, 2}); s != nil {
		t.Errorf("tableStart with a pointer past the end: %v", s)
	}
	if got := patPMT([]byte{0, 0xb0, 13}); got != -1 {
		t.Errorf("patPMT of a short section: %d", got)
	}
	if pid, typ := pickType([]byte{2, 0xb0, 13}); pid != -1 || typ != 0 {
		t.Errorf("pickType of a short section: %d, %#x", pid, typ)
	}
}

// ---------------------------------------------------------------------------
// advanced.go: settings
// ---------------------------------------------------------------------------

func TestCovMAdvancedSettingsOddValues(t *testing.T) {
	var a advanced
	if err := json.Unmarshal([]byte(`{"one_per_channel":"yes"}`), &a); err == nil {
		t.Errorf("one_per_channel written as text was taken: %+v", a)
	}
	b, err := json.Marshal(number("soon"))
	if err != nil || string(b) != `"soon"` {
		t.Errorf("a number that is none is written as %s (%v), want the text as typed", b, err)
	}
}

// ---------------------------------------------------------------------------
// advanced.go: the connections held
// ---------------------------------------------------------------------------

// cvmFront: a front door for a provider address used by no other test, cleaned out of the shared tables after.
func cvmFront(t *testing.T, base string, a advanced, connections number) *front {
	f := newFront(provider{Name: "CovM", URL: base, User: "realU", Password: "realP", Port: "18777", Connections: connections,
		LiveTV: "ts", Advanced: a}, player{User: "tv", Password: "easy"})
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, ch := range channels {
			if ch.provider == f.base {
				ch.drop()
			}
		}
		for k := range sessions {
			if strings.HasPrefix(k, f.base+" ") {
				delete(sessions, k)
			}
		}
		for h := range holds {
			if h.f == f {
				delete(holds, h)
			}
		}
		for k := range claims {
			if strings.HasPrefix(k, f.base+" ") {
				delete(claims, k)
			}
		}
		for k := range turnedAway {
			if strings.HasPrefix(k, f.base+" ") {
				delete(turnedAway, k)
			}
		}
		for k := range followUps {
			if strings.HasPrefix(k, f.port+" ") {
				delete(followUps, k)
			}
		}
		for k := range filmParts {
			if strings.HasPrefix(k, f.port+" ") {
				delete(filmParts, k)
			}
		}
	})
	return f
}

// cvmChannel: a channel in the table that reads no provider.
func cvmChannel(f *front, key string) *channel {
	ch := &channel{key: key, provider: f.base, owner: f, id: channelID(key), readers: map[*reader]bool{}, ready: make(chan struct{}), asked: mono()}
	ch.ctx, ch.cancel = context.WithCancel(context.Background())
	channels[key] = ch
	return ch
}

func TestCovMNilHoldReleases(t *testing.T) {
	mu.Lock()
	before := len(holds)
	mu.Unlock()
	var h *hold
	h.release() // (safe on nil: every way out of a request calls it)
	cut := h.wasCut()
	mu.Lock()
	defer mu.Unlock()
	if cut || len(holds) != before {
		t.Errorf("releasing no hold changed the holds: %d before, %d after", before, len(holds))
	}
}

func TestCovMOpenChannelCounts(t *testing.T) {
	f := cvmFront(t, "http://198.51.100.61:8080", advanced{}, "")
	mu.Lock()
	defer mu.Unlock()
	key := "/ts " + f.base + " realU/realP/7"
	if open(key) {
		t.Fatalf("a channel nobody opened counts as open")
	}
	ch := cvmChannel(f, key)
	if !open(key) {
		t.Errorf("an open channel does not count as open")
	}
	ch.drop()
	if open(key) {
		t.Errorf("a channel let go still counts as open")
	}
}

// Ending a live HLS session's connection also lets go of the MPEG-TS channel fed from it (it would open the
// session again at once); ending a kept place removes it.
func TestCovMConnsEndSessionBridgeAndKeptPlace(t *testing.T) {
	f := cvmFront(t, "http://198.51.100.62:8080", advanced{}, "")
	mu.Lock()
	defer mu.Unlock()
	now := mono()
	skey := f.base + " /live/realU/realP/9.m3u8"
	sessions[skey] = &session{used: now, opened: now, what: what{"ch", "9"}, who: map[string]float64{"192.0.2.1": now}, owner: f}
	bridge := cvmChannel(f, "/hls "+f.base+" realU/realP/9")
	other := cvmChannel(f, "/hls "+f.base+" realU/realP/10")
	kept := &hold{f: f, who: "192.0.2.2", w: what{"vod", "movie/3"}, at: now, until: now + 30}
	holds[kept] = true

	var sess, place, alone *conn
	for _, c := range f.conns() {
		switch {
		case c.kept == kept:
			place = c
		case c.w == what{"ch", "9"}:
			sess = c
		case c.w == what{"ch", "10"}:
			alone = c
		}
	}
	if sess == nil || place == nil || alone == nil {
		t.Fatalf("connections counted: session %v, kept place %v, the other channel %v", sess, place, alone)
	}
	if !sess.who["192.0.2.1"] {
		t.Errorf("the session's device is not counted on it: %v", sess.who)
	}
	sess.end()
	if sessions[skey] != nil || !bridge.done || channels[bridge.key] != nil {
		t.Errorf("after ending the session: session still there %v, its bridge channel done %v", sessions[skey] != nil, bridge.done)
	}
	if other.done {
		t.Errorf("the bridge channel of another channel was let go too")
	}
	place.end()
	if holds[kept] {
		t.Errorf("a kept place that was ended is still held")
	}
}

func TestCovMDecideClaimAndClosing(t *testing.T) {
	f := cvmFront(t, "http://198.51.100.63:8080", advanced{OnePerChannel: true}, "")
	mu.Lock()
	defer mu.Unlock()
	now, w := mono(), what{"ch", "5"}
	// Another device's new connection to the channel is on its way: this one is refused.
	k := f.base + " ch 5"
	claims[k] = claim{"192.0.2.1", now}
	if v, why := f.decide("192.0.2.2", w, false, now); v != refuseNow || why != "channel" {
		t.Errorf("with another device's connection on its way: %v %q, want refused for the channel", v, why)
	}
	if v, _ := f.decide("192.0.2.1", w, false, now); v != admitNow {
		t.Errorf("the device whose connection is on its way: %v, want admitted", v)
	}
	delete(claims, k)
	// A connection to the channel that was cut a moment ago and is still closing: wait.
	cut := &hold{f: f, who: "192.0.2.1", w: w, at: now - 5, cutAt: now - 0.5}
	holds[cut] = true
	if v, why := f.decide("192.0.2.2", w, false, now); v != waitNow || why != "" {
		t.Errorf("while a cut connection closes: %v %q, want to wait", v, why)
	}
	// Past its grace it is not counted any more.
	cut.cutAt = now - grace - 1
	if v, _ := f.decide("192.0.2.2", w, false, now); v != admitNow {
		t.Errorf("after the cut connection's grace: %v, want admitted", v)
	}
}

// At the limit, a session nobody has asked for in a while makes room before the device's own one that is in use.
func TestCovMLimitIdleSessionMakesRoomFirst(t *testing.T) {
	for round := 0; round < 8; round++ { // (the tables are walked in any order: both orders are tried)
		f := cvmFront(t, "http://198.51.100.64:8080", advanced{}, "2")
		mu.Lock()
		now := mono()
		mine, idle := f.base+" /live/realU/realP/1.m3u8", f.base+" /live/realU/realP/2.m3u8"
		sessions[mine] = &session{used: now, opened: now - 50, what: what{"ch", "1"}, who: map[string]float64{"192.0.2.1": now}, owner: f}
		sessions[idle] = &session{used: now - 15, opened: now - 60, what: what{"ch", "2"}, who: map[string]float64{"192.0.2.9": now - 15}, owner: f}
		v, why := f.decide("192.0.2.1", what{"ch", "3"}, false, now)
		gone, kept := sessions[idle] == nil, sessions[mine] != nil
		delete(sessions, mine)
		delete(sessions, idle)
		mu.Unlock()
		if v != waitNow || why != "" || !gone || !kept {
			t.Fatalf("round %d: %v %q, idle session ended %v, session in use kept %v", round, v, why, gone, kept)
		}
	}
}

// A connection that never finishes closing is not waited for for long: the request is turned down.
func TestCovMAdmitGivesUpWaiting(t *testing.T) {
	f := cvmFront(t, "http://198.51.100.65:8080", advanced{OnePerChannel: true}, "")
	w := what{"ch", "5"}
	mu.Lock()
	stuck := &hold{f: f, who: "192.0.2.1", w: w, at: mono(), cutAt: mono() + 3600} // (closing, for as long as the test runs)
	holds[stuck] = true
	mu.Unlock()

	// The player hangs up while it waits: no answer is owed.
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	began := time.Now()
	if h, why := f.admit(ctx, "192.0.2.2", w, false, "", nil); h != nil || why != "" {
		t.Errorf("a player that hung up while waiting: hold %v, why %q", h, why)
	}
	if d := time.Since(began); d > 2*time.Second {
		t.Errorf("the hang-up was noticed after %v", d)
	}

	// A player that stays is refused after three times the grace.
	began = time.Now()
	h, why := f.admit(context.Background(), "192.0.2.2", w, false, "", nil)
	d := time.Since(began).Seconds()
	if h != nil || why != "limit" {
		t.Errorf("after the wait: hold %v, why %q, want refused as at the limit", h, why)
	}
	if d < 3*grace || d > 3*grace+2 {
		t.Errorf("waited %.1f s, want just over %.0f", d, 3*grace)
	}
	mu.Lock()
	n := 0
	for o := range holds {
		if o.f == f {
			n++
		}
	}
	mu.Unlock()
	if n != 1 {
		t.Errorf("%d holds of this provider after two requests that were not admitted, want only the closing one", n)
	}
}

func TestCovMRefusalForgetsOldLines(t *testing.T) {
	f := cvmFront(t, "http://198.51.100.66:8080", advanced{}, "1")
	b := captureLog(t)
	mu.Lock()
	now := mono()
	for i := 0; i < 305; i++ {
		turnedAway[f.base+" old "+strings.Repeat("x", i)] = now - 100
	}
	turnedAway[f.base+" fresh"] = now - 5
	mu.Unlock()
	r := f.refusal("192.0.2.7", what{"ch", "5"}, "limit")
	if r.status != 503 || !strings.Contains(string(r.text), "The one connection your provider allows is in use") {
		t.Errorf("the refusal: %d %q", r.status, r.text)
	}
	mu.Lock()
	old, fresh, mine := 0, turnedAway[f.base+" fresh"] != 0, turnedAway[f.base+" 192.0.2.7 limit"] != 0
	for k := range turnedAway {
		if strings.HasPrefix(k, f.base+" old ") {
			old++
		}
	}
	mu.Unlock()
	if old != 0 || !fresh || !mine {
		t.Errorf("after the clear-out: %d old notes left, the fresh one kept %v, this one noted %v", old, fresh, mine)
	}
	if got := linesWith(b.String(), "192.0.2.7 was turned away (CovM)", "the one connection the account allows is in use"); len(got) != 1 {
		t.Errorf("the refusal was logged %d times, want once", len(got))
	}
}

func TestCovMRememberForgetsOldRedirects(t *testing.T) {
	f := cvmFront(t, "http://198.51.100.67:8080", advanced{}, "")
	mu.Lock()
	defer mu.Unlock()
	now := mono()
	for i := 0; i < 501; i++ {
		followUps[f.port+" /old/"+strings.Repeat("x", i)] = &followUp{"192.0.2.1", what{"vod", "movie/1"}, now - 700}
	}
	followUps[f.port+" /recent"] = &followUp{"192.0.2.1", what{"vod", "movie/2"}, now - 10}
	h := &hold{f: f, who: "192.0.2.3", w: what{"vod", "movie/9"}}
	f.remember("/moved/here.mkv", h)
	old := 0
	for k := range followUps {
		if strings.HasPrefix(k, f.port+" /old/") {
			old++
		}
	}
	fu := followUps[f.port+" /moved/here.mkv"]
	if old != 0 || followUps[f.port+" /recent"] == nil {
		t.Errorf("%d redirects older than ten minutes are still remembered; the recent one kept: %v", old, followUps[f.port+" /recent"] != nil)
	}
	if fu == nil || fu.who != "192.0.2.3" || fu.w != (what{"vod", "movie/9"}) || !h.moved {
		t.Errorf("the new redirect: %+v, hold marked as moved: %v", fu, h.moved)
	}
}

// ---------------------------------------------------------------------------
// advanced.go: a film no faster than set
// ---------------------------------------------------------------------------

func TestCovMThrottleStopsWithItsRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	th := &throttle{r: endless{}, ctx: ctx, p: &speed{rate: 10}}
	began := time.Now()
	n, err := th.Read(make([]byte, 1000))
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("a read for a request that is over: %d bytes, %v", n, err)
	}
	if time.Since(began) > time.Second {
		t.Errorf("it waited %v for its turn first", time.Since(began))
	}
}

// A film's HLS: the film has one speed per device, and every address its playlist names is read at that speed.
func TestCovMFilmPartsShareTheFilmsSpeed(t *testing.T) {
	f := cvmFront(t, "http://198.51.100.68:8080", advanced{SlowMovies: true, MovieMbps: "8"}, "")
	const dev = "192.0.2.4"
	req := func(uri string) *http.Request {
		r := httptest.NewRequest("GET", uri, nil)
		r.RemoteAddr = dev + ":5000"
		return r
	}
	film := what{"vod", "movie/77"}
	if p := f.filmSpeed(dev, req("/somewhere/else.m3u8"), what{}); p != nil {
		t.Fatalf("a playlist that is no film's is slowed: %+v", p)
	}
	p := f.filmSpeed(dev, req("/movie/tv/easy/77.m3u8"), film)
	if p == nil || p.rate != 1e6 || p.who != dev {
		t.Fatalf("the film's speed: %+v, want 1,000,000 bytes a second for %s", p, dev)
	}
	if again := f.filmSpeed(dev, req("/movie/tv/easy/77.m3u8"), film); again != p {
		t.Errorf("the same film asked for again got a speed of its own")
	}
	if other := f.filmSpeed("192.0.2.5", req("/movie/tv/easy/77.m3u8"), film); other == p || other == nil {
		t.Errorf("another device shares this device's speed, or has none: %p", other)
	}

	mu.Lock()
	now := mono()
	for i := 0; i < 20001; i++ {
		filmParts[f.port+" old "+strings.Repeat("x", i%300)+string(rune('a'+i/300))] = &filmPart{p, now - 4000}
	}
	stale := len(filmParts)
	mu.Unlock()
	if stale <= 20000 {
		t.Fatalf("the table was filled with %d notes, the clear-out needs more than 20000", stale)
	}
	f.noteFilm("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"/keys/k1\"\n#EXT-X-MEDIA:TYPE=AUDIO,URI=\"/audio/en.m3u8\"\n"+
		"#EXTINF:6,\n /hls/part1.ts \n\n#EXTINF:6,\n/hls/part2.ts\n", p)
	mu.Lock()
	old := 0
	for k := range filmParts {
		if strings.HasPrefix(k, f.port+" old ") {
			old++
		}
	}
	_, blank := filmParts[f.port+" "+dev+" "]
	mu.Unlock()
	if old != 0 {
		t.Errorf("%d notes unused for over an hour were kept", old)
	}
	if blank {
		t.Errorf("an empty line of the playlist was noted as an address")
	}
	for _, uri := range []string{"/keys/k1", "/audio/en.m3u8", "/hls/part1.ts", "/hls/part2.ts"} {
		if got := f.speedOf(req(uri), nil); got != p {
			t.Errorf("%s is not read at its film's speed (speedOf: %p)", uri, got)
		}
	}
	if got := f.filmSpeed(dev, req("/audio/en.m3u8"), what{}); got != p {
		t.Errorf("a playlist the film's playlist names is not read at the film's speed")
	}
	if got := f.speedOf(req("/hls/unknown.ts"), nil); got != nil {
		t.Errorf("an address no film named is slowed")
	}
	r5 := req("/hls/part1.ts")
	r5.RemoteAddr = "192.0.2.5:5000"
	if got := f.speedOf(r5, nil); got != nil {
		t.Errorf("another device asking for this device's piece is put on its speed")
	}
}

// ---------------------------------------------------------------------------
// main.go: small things
// ---------------------------------------------------------------------------

func TestCovMErrorNames(t *testing.T) {
	if got := (&refused{status: 503}).Error(); got != "refused 503" {
		t.Errorf("a refusal reads %q", got)
	}
	var te error = timeoutError{}
	if ne, ok := te.(interface{ Timeout() bool }); te.Error() != "timed out" || !ok || !ne.Timeout() || !wentQuiet(te) {
		t.Errorf("a timeout: %q, says it is a timeout: %v", te.Error(), ok)
	}
	if got := (tooLarge{}).Error(); got != "too large" {
		t.Errorf("an answer too large reads %q", got)
	}
	for want, err := range map[string]error{
		"TimeoutError":           context.DeadlineExceeded,
		"gaierror":               &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "provider.invalid"}},
		"ConnectionRefusedError": &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED},
		"ConnectionResetError":   &net.OpError{Op: "read", Err: syscall.ECONNRESET},
		"OSError":                errors.New("something else"),
	} {
		if got := pyName(err); got != want {
			t.Errorf("%v is named %q in the log, want %q", err, got, want)
		}
	}
}

func TestCovMSleepEndsWithItsRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	began := time.Now()
	if err := sleep(ctx, 30); !errors.Is(err, context.Canceled) || time.Since(began) > time.Second {
		t.Errorf("a sleep for a request that is over: %v after %v", err, time.Since(began))
	}
	if err := sleep(context.Background(), 0.01); err != nil {
		t.Errorf("a sleep that ran out: %v", err)
	}
}

func TestCovMSmallNames(t *testing.T) {
	if got := lineOf("http://198.51.100.70", nil); got != "http://198.51.100.70" {
		t.Errorf("the line of a provider with no account: %q", got)
	}
	for _, uri := range []string{"/live/u/p/news.ts", "/live/u/p/", "/live/u/p/1234567890123.ts"} {
		if got := channelID(uri); got != "?" {
			t.Errorf("channelID(%q) = %q, want ? (never a word from the address)", uri, got)
		}
	}
	r := httptest.NewRequest("GET", "/x", nil)
	r.RemoteAddr = "no address"
	if got := whoIs(r); got != "a player" {
		t.Errorf("a request with no readable address is from %q", got)
	}
	if got := hostOf("provider with no scheme"); got != "?" {
		t.Errorf("hostOf of no address: %q", got)
	}
	for s, want := range map[float64]string{3700: "1h 01m 40s", 125: "2m 05s", 9.9: "9s"} {
		if got := hms(s); got != want {
			t.Errorf("hms(%v) = %q, want %q", s, got, want)
		}
	}
}

func TestCovMCleanStartOddStreams(t *testing.T) {
	// Three whole packets, then something that is no packet: a reader starts at the first whole packet.
	buf := []byte{1, 2, 3, 4, 5}
	for i := 0; i < 3; i++ {
		buf = append(buf, cutPkt(0x100, false, nil, []byte{9})...)
	}
	buf = append(buf, make([]byte, 188*4)...)
	if got := cleanStart(buf); got != 5 {
		t.Errorf("cleanStart = %d, want 5 (the first whole packet)", got)
	}
	// One stray sync byte and nothing like a packet after it: from the beginning.
	stray := make([]byte, 600)
	stray[3] = 0x47
	if got := cleanStart(stray); got != 0 {
		t.Errorf("cleanStart of no stream = %d, want 0", got)
	}
}

// ---------------------------------------------------------------------------
// main.go: fetching
// ---------------------------------------------------------------------------

func TestCovMFetchRefusesWhatIsNoWebAddress(t *testing.T) {
	for _, u := range []string{"ftp://198.51.100.71/x", "http:///x", "http://user:pw@198.51.100.71/x", "http://198.51.100.71/\x7f"} {
		_, err := fetch(context.Background(), u, nil, opts{})
		var r *refused
		if !errors.As(err, &r) || r.status != 502 {
			t.Errorf("fetch(%q): %v, want refused 502", u, err)
		}
	}
}

// get: a whole small answer; over the limit it is given up; a redirect to another server is not followed.
func TestCovMGetSmallAnswers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/small":
			w.WriteHeader(203)
			io.WriteString(w, "hello "+r.Header.Get("User-Agent"))
		case "/large":
			w.Write(make([]byte, 5000))
		case "/away":
			http.Redirect(w, r, "http://198.51.100.72:9/elsewhere", 302)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	status, data, err := get(ctx, srv.URL+"/small", agentOf("Player/1"), 100, nil)
	if err != nil || status != 203 || string(data) != "hello Player/1" {
		t.Errorf("a small answer: %d %q %v", status, data, err)
	}
	status, data, err = get(ctx, srv.URL+"/large", nil, 100, nil)
	if !errors.As(err, new(tooLarge)) || status != 200 || len(data) != 101 {
		t.Errorf("an answer over the limit: %d, %d bytes, %v; want too large", status, len(data), err)
	}
	status, data, err = get(ctx, srv.URL+"/away", nil, 100, nil)
	var r *refused
	if !errors.As(err, &r) || r.status != 502 || status != 0 || data != nil {
		t.Errorf("a redirect to another server: %d %q %v, want refused 502", status, data, err)
	}
	if status, _, err := get(ctx, "ftp://198.51.100.71/x", nil, 100, nil); err == nil || status != 0 {
		t.Errorf("an address that is no web address: %d %v", status, err)
	}
}

// cvmLate answers after a pause, whatever became of the request meanwhile.
type cvmLate struct {
	after  time.Duration
	closed chan struct{}
}

type cvmBody struct {
	io.Reader
	closed chan struct{}
}

func (b cvmBody) Close() error { close(b.closed); return nil }

func (l cvmLate) RoundTrip(r *http.Request) (*http.Response, error) {
	time.Sleep(l.after)
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: cvmBody{strings.NewReader("late"), l.closed}, Request: r}, nil
}

// An answer whose heading comes after the wait is given up, and closed, even when it did come.
func TestCovMGetWithinLateAnswer(t *testing.T) {
	late := cvmLate{after: 300 * time.Millisecond, closed: make(chan struct{})}
	began := time.Now()
	status, data, err := getWithin(context.Background(), "http://198.51.100.73/piece.ts", nil, 100, late, 0.05)
	if !errors.As(err, new(timeoutError)) || status != 0 || data != nil {
		t.Errorf("a late answer: %d %q %v, want timed out", status, data, err)
	}
	select {
	case <-late.closed:
	case <-time.After(2 * time.Second):
		t.Errorf("the late answer was left open")
	}
	if d := time.Since(began); d > 3*time.Second {
		t.Errorf("it took %v", d)
	}
}

// A server that accepts the connection and never answers: given up after the connect wait, as a timeout.
func TestCovMFetchGivesUpOnASilentServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	b := captureLog(t)
	began := time.Now()
	_, err = fetch(context.Background(), "http://"+ln.Addr().String()+"/live/u/p/1.ts", nil,
		opts{wait: 0.5, ask: &askLog{kind: "stream", id: "4411", device: "192.0.2.8", provider: "CovM"}})
	d := time.Since(began)
	if !errors.As(err, new(timeoutError)) {
		t.Errorf("a server that never answers: %v, want timed out", err)
	}
	if want := connectWait + 500*time.Millisecond; d < want || d > want+3*time.Second {
		t.Errorf("given up after %v, want just over %v", d, want)
	}
	if got := linesWith(b.String(), "4411"); len(got) == 0 {
		t.Errorf("nothing was logged about the request that timed out")
	}
}

// ---------------------------------------------------------------------------
// main.go: channels
// ---------------------------------------------------------------------------

// cvmRun: a channel run on this source to its end; its status and the log lines about it.
func cvmRun(t *testing.T, id string, src source) (*channel, string) {
	b := captureLog(t)
	mu.Lock()
	ch := newChannel("/ts http://198.51.100.74 u/p/"+id, src, "http://198.51.100.74")
	mu.Unlock()
	select {
	case <-ch.ready:
	case <-time.After(5 * time.Second):
		t.Fatalf("the channel did not end")
	}
	return ch, strings.Join(linesWith(b.String(), id), "\n")
}

func TestCovMChannelEndsBeforeAnyVideo(t *testing.T) {
	quiet, log := cvmRun(t, "7701", func(context.Context, *channel, func([]byte) bool) error { return timeoutError{} })
	mu.Lock()
	status, done := quiet.status, quiet.done
	mu.Unlock()
	if status != 504 || !done || !strings.Contains(log, "a channel sent nothing for too long and was closed") {
		t.Errorf("a source that went quiet before any video: status %d, done %v, log:\n%s", status, done, log)
	}

	broke, log := cvmRun(t, "7702", func(context.Context, *channel, func([]byte) bool) error {
		return &net.OpError{Op: "read", Err: syscall.ECONNRESET}
	})
	mu.Lock()
	status, done = broke.status, broke.done
	mu.Unlock()
	if status != 502 || !done || !strings.Contains(log, "a channel ended: ConnectionResetError") {
		t.Errorf("a source whose connection was reset before any video: status %d, done %v, log:\n%s", status, done, log)
	}

	// The provider cannot be reached at all: the same, with the reason named.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	shut, log := cvmRun(t, "7703", tsSource("http://"+addr+"/live/u/p/7703.ts", nil, &askLog{kind: "stream", id: "7703", device: "192.0.2.8", provider: "CovM"}))
	mu.Lock()
	status, done = shut.status, shut.done
	mu.Unlock()
	if status != 502 || !done || !strings.Contains(log, "a channel ended: ConnectionRefusedError") {
		t.Errorf("a provider that refuses the connection: status %d, done %v, log:\n%s", status, done, log)
	}
}

func TestCovMChannelBooks(t *testing.T) {
	mu.Lock()
	defer mu.Unlock()
	now := mono()
	data := bytes.Repeat(cutPkt(0x100, false, nil, []byte{1}), 10)

	// The once-a-second marks go back a minute, no further.
	ch := &channel{key: "cvm marks", provider: "cvm", readers: map[*reader]bool{}, ready: make(chan struct{}),
		marks: []mark{{now - 100, 0}, {now - 90, 1000}, {now - 30, 5000}}, hasBorn: true, born: now - 100, total: 9000}
	ch.feed(data)
	if len(ch.marks) != 2 || ch.marks[0].t != now-30 || ch.marks[1].total != 9000+int64(len(data)) {
		t.Errorf("the marks after a minute and more: %+v", ch.marks)
	}

	// A feed that stopped is measured up to its last video, not up to now.
	st := &channel{marks: []mark{{now - 40, 0}, {now - 20, 1000000}}, ring: []item{{now - 20, data}}, total: 1000000}
	if sp, ok := st.speed(now); !ok || sp < 49000 || sp > 51000 {
		t.Errorf("the speed of a feed that stopped 20 s ago: %.0f (%v), want 50000 (1 MB in its 20 s)", sp, ok)
	}

	// The reader that opens a channel gets everything kept so far, and none of it counts as a joiner's start.
	op := &channel{readers: map[*reader]bool{}, ring: []item{{now, data}, {now, data[:188]}}, kept: len(data) + 188}
	rd := op.join(true)
	if rd.n != len(data)+188 || len(rd.q) != 2 || rd.given != 0 || !op.readers[rd] {
		t.Errorf("the opener was given %d bytes in %d parts (%d as a joiner's start)", rd.n, len(rd.q), rd.given)
	}
}

// A channel in its first seconds is kept a moment after its last reader left; a second leave in that moment
// starts the moment anew, and then the channel is let go.
func TestCovMLeaveWhileTuningStartsTheLingerAnew(t *testing.T) {
	f := cvmFront(t, "http://198.51.100.75:8080", advanced{}, "")
	mu.Lock()
	ch := cvmChannel(f, "/ts "+f.base+" realU/realP/31")
	fired := make(chan struct{}, 1)
	old := time.AfterFunc(time.Hour, func() { fired <- struct{}{} })
	ch.timer = old
	rd := &reader{wake: make(chan struct{}, 1)}
	ch.readers[rd] = true
	ch.leave(rd)
	stopped, replaced, done := !old.Stop(), ch.timer != nil && ch.timer != old, ch.done
	mu.Unlock()
	if !stopped || !replaced || done {
		t.Fatalf("after the leave: old timer stopped %v, a new one set %v, channel let go at once %v", stopped, replaced, done)
	}
	eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return ch.done && channels[ch.key] == nil }, "letting go of the channel after its linger")
	if ch.ctx.Err() == nil {
		t.Errorf("the channel was let go without ending its source")
	}
}
