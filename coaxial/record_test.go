package main

// The record of the VPN servers and its stay/move rule (record.go), driven check after check with stand-in
// measurements: hundreds of checks take milliseconds, and the clock is the test's own (3 hours a check).

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// measured: one server as a check found it (lost: pings lost of 60).
func measured(name string, ms float64, lost int) probeResult {
	loss := 100 * float64(lost) / 60
	p := probeResult{Name: name, env: "SERVER_NAMES=" + name, Median: ms, Jitter: 0.3, Loss: loss, lossy: loss >= probeBadLoss && lost >= 3}
	if lost >= 60 {
		p.Median, p.Jitter = 999, 999
	}
	return p
}

// recRun drives checks on a record as the launcher does with nothing playing: a check every 3 hours, and a move
// the moment the rule is ready for one. It returns the moves as "check number: server".
type recRun struct {
	b     *serverBook
	inUse string
	since time.Time
	now   time.Time
	n     int
	moves []string
	last  roundVerdict
}

func newRecRun(inUse string, age time.Duration) *recRun {
	r := &recRun{b: newBook("fakevpn"), now: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}
	if inUse != "" {
		r.inUse, r.since = "SERVER_NAMES="+inUse, r.now.Add(-age)
		r.b.choose("k", r.inUse, inUse, "a test", 0, r.since)
	}
	return r
}

func (r *recRun) check(got []probeResult) roundVerdict {
	r.n++
	r.now = r.now.Add(probeEvery)
	v := r.b.round("k", got, r.inUse, r.since, nil, r.now, true)
	if v.ready && v.better != nil {
		r.moves = append(r.moves, fmt.Sprintf("%d: %s", r.n, v.better.Name))
		r.inUse, r.since = v.better.Env, r.now
		r.b.choose("k", v.better.Env, v.better.Name, v.why, len(got), r.now)
	}
	r.last = v
	return v
}

// 257 servers of one city that all answer in 4.5 to 5.5 ms, each check off by up to 1 ms either way: after the
// first choice the VPN never moves again in 200 checks (25 days), whatever the noise brings to the top.
func TestRecordManyAlikeServersNeverMove(t *testing.T) {
	for seed := int64(1); seed <= 5; seed++ {
		rng := rand.New(rand.NewSource(seed))
		r := newRecRun("", 0)
		for i := 0; i < 200; i++ {
			got := make([]probeResult, 257)
			for k := range got {
				got[k] = measured(fmt.Sprintf("us%04d", k), 4.5+float64(k)/256+2*rng.Float64()-1, 0)
				got[k].Jitter = 0.2 + 0.6*rng.Float64()
				if rng.Intn(40) == 0 {
					got[k].Loss = 100.0 / 60 // (a stray ping lost now and then)
				}
			}
			r.check(got)
		}
		if len(r.moves) != 1 || !strings.HasPrefix(r.moves[0], "1: ") {
			t.Errorf("seed %d: moves %v, want the first choice at check 1 and none after it", seed, r.moves)
		}
	}
}

// One server clearly and steadily better: exactly one move, at the third check and not before, then none. Both
// kinds: 3 ms against 6 ms with no loss, and no loss against 2 pings in 60 lost at every check.
func TestRecordClearlyBetterMovesOnceAfterThreeChecks(t *testing.T) {
	for name, cur := range map[string]probeResult{"quicker": measured("cur", 6, 0), "less loss": measured("cur", 3, 2)} {
		rng := rand.New(rand.NewSource(7))
		r := newRecRun("cur", 48*time.Hour)
		for i := 0; i < 40; i++ {
			noise := func() float64 { return 0.4*rng.Float64() - 0.2 }
			c := cur
			c.Median += noise()
			r.check([]probeResult{c, measured("good", 3+noise(), 0), measured("other", 6.5+noise(), 0)})
		}
		if len(r.moves) != 1 || r.moves[0] != "3: good" {
			t.Errorf("%s: moves %v, want one move to the better server at the third check", name, r.moves)
		}
	}
}

// The same better server, but the one in use was chosen 3 hours ago: the move waits until it has had its day
// (stayAtLeast), and is made once.
func TestRecordStaysADayBeforeAMove(t *testing.T) {
	r := newRecRun("cur", 0)
	for i := 0; i < 20; i++ {
		r.check([]probeResult{measured("cur", 6, 0), measured("good", 3, 0)})
		if r.n == 4 && (r.last.better == nil || !strings.Contains(r.last.text, "less than a day")) {
			t.Errorf("check 4: %q, want the better server named and the day said", r.last.text)
		}
	}
	if want := fmt.Sprintf("%d: good", int(stayAtLeast/probeEvery)); len(r.moves) != 1 || r.moves[0] != want {
		t.Errorf("moves %v, want one move, at check %s (a day after the server in use was chosen)", r.moves, want)
	}
}

// A server that is better at every other check only never moves anything, and neither do two servers that take
// turns at the top by small margins, in 100 checks.
func TestRecordFlappingAndTradingPlacesNeverMove(t *testing.T) {
	r := newRecRun("cur", 48*time.Hour)
	for i := 0; i < 100; i++ {
		flap := 3.0
		if i%2 == 1 {
			flap = 6.5
		}
		r.check([]probeResult{measured("cur", 6, 0), measured("flap", flap, 0), measured("other", 7, 0)})
	}
	if len(r.moves) != 0 {
		t.Errorf("a server better at every other check: moves %v, want none", r.moves)
	}
	rng := rand.New(rand.NewSource(3))
	r = newRecRun("a", 48*time.Hour)
	for i := 0; i < 100; i++ {
		d := 0.3 + 0.5*rng.Float64()
		if i%2 == 1 {
			d = -d
		}
		r.check([]probeResult{measured("a", 5+d, 0), measured("b", 5-d, 0)})
	}
	if len(r.moves) != 0 {
		t.Errorf("two servers trading first place: moves %v, want none", r.moves)
	}
	// Two servers both clearly better that take turns at being the best: the VPN still moves, once, to one of them.
	r = newRecRun("cur", 48*time.Hour)
	for i := 0; i < 20; i++ {
		d := 0.4
		if i%2 == 1 {
			d = -d
		}
		r.check([]probeResult{measured("cur", 12, 0), measured("a", 5+d, 0), measured("b", 5-d, 0)})
	}
	if len(r.moves) != 1 || !strings.HasPrefix(r.moves[0], "3: ") {
		t.Errorf("two servers both clearly better: moves %v, want one move at the third check", r.moves)
	}
}

// The server in use turns bad (4 of 60 pings lost, twice running): the VPN moves at the next chance, even
// though it was chosen an hour ago. One bad check moves nothing; nor do two when every other server lost pings
// in the same check (the trouble is on this side).
func TestRecordBadServerIsLeftAtOnce(t *testing.T) {
	r := newRecRun("cur", time.Hour)
	r.check([]probeResult{measured("cur", 5, 0), measured("other", 5, 0)})
	r.check([]probeResult{measured("cur", 5, 4), measured("other", 5, 0)})
	if len(r.moves) != 0 {
		t.Fatalf("one check with lost pings moved the VPN: %v", r.moves)
	}
	r.check([]probeResult{measured("cur", 5, 0), measured("other", 5, 0)})
	r.check([]probeResult{measured("cur", 5, 4), measured("other", 5, 0)})
	if len(r.moves) != 0 {
		t.Fatalf("two checks with lost pings, a good one between them, moved the VPN: %v", r.moves)
	}
	v := r.check([]probeResult{measured("cur", 5, 4), measured("other", 5, 0)})
	if len(r.moves) != 1 || r.moves[0] != "5: other" || !strings.Contains(v.why, "losing pings") {
		t.Errorf("lost pings two checks running: moves %v (%q), want a move at once", r.moves, v.text)
	}
	r = newRecRun("cur", time.Hour)
	for i := 0; i < 4; i++ {
		v = r.check([]probeResult{measured("cur", 5, 60), measured("other", 5, 60)})
	}
	if len(r.moves) != 0 || !strings.HasPrefix(v.text, "stays") {
		t.Errorf("no server answers: moves %v (%q), want none", r.moves, v.text)
	}
	r = newRecRun("cur", time.Hour)
	r.check([]probeResult{measured("cur", 5, 60), measured("other", 5, 0)})
	r.check([]probeResult{measured("cur", 5, 60), measured("other", 5, 0)})
	if len(r.moves) != 1 {
		t.Errorf("the server in use does not answer, two checks running: moves %v, want one", r.moves)
	}
}

// A server never measured before, however good its first check, wins only after its own three checks; one not
// checked for days starts over, and one that left the list is no longer ranked.
func TestRecordNewAndStaleServersMustEarnIt(t *testing.T) {
	r := newRecRun("cur", 48*time.Hour)
	for i := 0; i < 5; i++ {
		r.check([]probeResult{measured("cur", 6, 0), measured("other", 6.2, 0)})
	}
	for i := 0; i < 2; i++ {
		r.check([]probeResult{measured("cur", 6, 0), measured("other", 6.2, 0), measured("new", 1, 0)})
	}
	if len(r.moves) != 0 {
		t.Fatalf("a server seen in two checks won: %v", r.moves)
	}
	old := r.b.by["SERVER_NAMES=new"]
	if old == nil || old.Rounds != 2 || old.Ahead != "11" {
		t.Fatalf("the new server's record: %+v", old)
	}
	r.check([]probeResult{measured("cur", 6, 0), measured("other", 6.2, 0)}) // it left the list
	if old.Rank != 0 || old.Ahead != "" {
		t.Errorf("a server that left the list is still ranked: rank %d, ahead %q", old.Rank, old.Ahead)
	}
	r.now = r.now.Add(3 * 24 * time.Hour) // nothing was checked for 3 days (something played throughout)
	v := r.check([]probeResult{measured("cur", 6, 0), measured("other", 6.2, 0), measured("new", 9, 0)})
	if old.Counted != 1 || old.SMedian != 9 || len(r.moves) != 0 || v.ready {
		t.Errorf("after 3 days: %+v (moves %v); want its smoothed values to start over from this check", old, r.moves)
	}
}

// The file: valid JSON after every check, the same decisions from a launcher that read it back as from one
// that never stopped, and a clean start from a file that is damaged, cut short, of another format or missing.
func TestRecordFileSurvivesARestartAndDamage(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "gluetun"), 0o755)
	rng := rand.New(rand.NewSource(11))
	gen := func() []probeResult {
		out := make([]probeResult, 12)
		for k := range out {
			lost := 0
			if rng.Intn(6) == 0 {
				lost = rng.Intn(5)
			}
			out[k] = measured(fmt.Sprintf("s%02d", k), 4+float64(k)*0.8+3*rng.Float64(), lost)
		}
		return out
	}
	a := newRecRun("s05", 48*time.Hour)
	for i := 0; i < 9; i++ {
		a.check(gen())
	}
	text := a.b.bytes(a.now)
	var any map[string]any
	if err := json.Unmarshal(text, &any); err != nil || any["servers"] == nil || any["choices"] == nil || any["rounds"] == nil {
		t.Fatalf("the file is not the JSON it should be (%v):\n%s", err, text)
	}
	if err := writeData(bookFile(dir, "fakevpn"), text); err != nil {
		t.Fatal(err)
	}
	b := &recRun{b: readBook(dir, "FakeVPN "), inUse: a.inUse, since: a.since, now: a.now, n: a.n}
	if c := b.b.Choices["k"]; c == nil || c.Env != a.inUse || len(b.b.Servers) != 12 || len(b.b.Rounds) != 9 {
		t.Fatalf("read back: choice %+v, %d servers, %d checks", c, len(b.b.Servers), len(b.b.Rounds))
	}
	for i := 0; i < 30; i++ {
		got := gen()
		va, vb := a.check(got), b.check(append([]probeResult(nil), got...))
		if va.text != vb.text || va.ready != vb.ready {
			t.Fatalf("check %d after the restart: %q, and without one %q", i+1, vb.text, va.text)
		}
	}
	if x, y := string(a.b.bytes(a.now)), string(b.b.bytes(a.now)); x != y {
		t.Errorf("the two records differ after 30 more checks")
	}
	for name, bad := range map[string][]byte{"cut short": text[:len(text)/2], "damaged": []byte("\x00\x01{{{"), "empty": nil,
		"another format": []byte(`{"version":99,"servers":"x"}`), "an older build's": []byte(`{"key":"k","env":"SERVER_NAMES=s01"}`),
		"null entries": []byte(`{"version":1,"servers":[null,{"env":""}],"choices":{"k":null}}`)} {
		os.WriteFile(bookFile(dir, "fakevpn"), bad, 0o644)
		c := readBook(dir, "fakevpn")
		if len(c.Servers) != 0 || len(c.Choices) != 0 {
			t.Errorf("%s: read as %d servers, %d choices; want a clean start", name, len(c.Servers), len(c.Choices))
		}
		if v := c.round("k", gen(), "", time.Time{}, nil, a.now, true); !v.ready {
			t.Errorf("%s: the first check on the new record chose nothing: %q", name, v.text)
		}
	}
	if c := readBook(filepath.Join(dir, "nowhere"), "fakevpn"); c == nil || len(c.Servers) != 0 {
		t.Errorf("no file: %+v", c)
	}
}

// 5,000 servers: a check is taken into the record, decided and written in well under a second, and the file
// stays a few hundred bytes a server. Nothing in it but servers' names and numbers: no address, no login.
func TestRecordFiveThousandServers(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	r := newRecRun("", 0)
	began := time.Now()
	for i := 0; i < 5; i++ {
		got := make([]probeResult, 5000)
		for k := range got {
			got[k] = measured(fmt.Sprintf("host%04d.example.net", k), 5+40*rng.Float64(), rng.Intn(2))
		}
		r.check(got)
	}
	text := r.b.bytes(r.now)
	took := time.Since(began)
	if took > 5*time.Second || len(text) > 3<<20 {
		t.Errorf("5 checks of 5,000 servers took %v and the file is %d KB; want under 5 s and 3 MB", took.Round(time.Millisecond), len(text)>>10)
	}
	t.Logf("5 checks of 5,000 servers: %v, file %d KB (%d bytes a server)", took.Round(time.Millisecond), len(text)>>10, len(text)/5000)
	var back serverBook
	if err := json.Unmarshal(text, &back); err != nil || len(back.Servers) != 5000 {
		t.Fatalf("read back: %v, %d servers", err, len(back.Servers))
	}
}

// The launcher's own round: the record is written after every check with the servers, the check and the
// decision in it; one plain line per check goes to the log; nothing private is in the file; and a launcher
// started again on the same folder knows the server, its history and the last decision's inputs.
func TestRecordWrittenByTheLaunchersRound(t *testing.T) {
	fakePings(t, map[string]float64{"192.0.2.1": 3, "192.0.2.2": 6, "192.0.2.3": 6.5}, nil)
	log := captureLog(t)
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	key := pickKey(l.set.vpnEnv())
	l.pick = picked{Key: key, Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	l.probeRound(true)
	l.probeRound(true)
	data, err := os.ReadFile(bookFile(l.dir, "fakevpn"))
	if err != nil {
		t.Fatalf("no record after a check: %v", err)
	}
	var b serverBook
	if err := json.Unmarshal(data, &b); err != nil || len(b.Servers) != 3 || len(b.Rounds) != 2 || b.Servers[0].Name != "NY#1" || b.Servers[0].Ahead != "11" {
		t.Fatalf("the record after two checks (%v):\n%s", err, data)
	}
	if r := b.Rounds[1]; r.Servers != 3 || r.Answered != 3 || r.InUse != "NY#2" || r.Rank != 2 || !strings.HasPrefix(r.Decision, "stays: NY#1 has been clearly better in 2 of the last 2 checks") {
		t.Errorf("the second check in the record: %+v", r)
	}
	for _, private := range []string{"192.0.2.", "password", "wireguard_private", "user"} {
		if strings.Contains(string(data), private) {
			t.Errorf("the record holds %q:\n%s", private, data)
		}
	}
	if got := linesWith(log.String(), "VPN server check: 3 of 3 servers answered", "NY#2 ranks 2 of 3", "stays: NY#1 has been clearly better"); len(got) != 2 {
		t.Errorf("the log has %d lines of the two checks, want 2:\n%s", len(got), log.String())
	}
	if st := l.pickStatus(); st["answered"] != 3 || st["rank"] != 2 || st["switch_to"] != "NY#1" || !strings.HasPrefix(fmt.Sprint(st["decision"]), "stays: NY#1") || st["record"] != "servers-fakevpn.json" {
		t.Errorf("the status: %v", st)
	}
	// A launcher started again on the same folder: the third check makes the move ready, as it would have.
	l2 := &launcher{dir: l.dir, pickLoaded: true}
	l2.set = l.set
	l2.pick = picked{Key: key, Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	l2.probeRound(true)
	if !l2.betterReady() || l2.better.Name != "NY#1" {
		t.Errorf("after a restart the third check did not make the move ready: %s", l2.stayText)
	}
	// A damaged file never stops a round: it is replaced.
	os.WriteFile(bookFile(l.dir, "fakevpn"), data[:len(data)/3], 0o644)
	l3 := &launcher{dir: l.dir, pickLoaded: true}
	l3.set = l.set
	l3.probeRound(true)
	data, _ = os.ReadFile(bookFile(l.dir, "fakevpn"))
	if json.Unmarshal(data, &b) != nil || len(b.Rounds) != 1 || !l3.betterReady() {
		t.Errorf("after a damaged file: %d checks in the record, first choice ready %v", len(b.Rounds), l3.betterReady())
	}
}

// What the proxy part carried reaches the record of the server in use, over the inside socket, and changes no
// decision: with and without it the same check says the same.
func TestRecordKeepsWhatWasCarriedAndDecidesNothingByIt(t *testing.T) {
	vrSocket(t)
	fakePings(t, map[string]float64{"192.0.2.1": 5, "192.0.2.2": 5.5, "192.0.2.3": 6}, nil)
	l := vrPicker(t, true)
	l.probeRound(true)
	before := l.stayText
	carriedTake() // (whatever earlier tests left)
	carriedMS.Add(2 * 3600e3)
	carriedBehind.Add(7)
	carriedWait(4)
	carriedWait(31.5)
	carriedWait(12)
	l.playTick(true)
	l.playTick(true) // (taken once: the sums started again from zero)
	l.mu.Lock()
	p := l.book.by["SERVER_NAMES=NY#2"].Play
	other := l.book.by["SERVER_NAMES=NY#1"].Play
	l.mu.Unlock()
	if p == nil || p.Hours != 2 || p.Behind != 7 || p.Wait != 31.5 || p.Since == "" || other != nil {
		t.Fatalf("carried on the server in use: %+v (on another: %+v)", p, other)
	}
	for i := 0; i < 4; i++ {
		l.probeRound(true)
	}
	if l.stayText != before || l.better != nil || l.betterReady() {
		t.Errorf("after what was carried came in: %q (before: %q), better %+v", l.stayText, before, l.better)
	}
	data, _ := os.ReadFile(bookFile(l.dir, "fakevpn"))
	if !strings.Contains(string(data), `"played":{"hours":2,"seconds":7200,"behind_2s":7`) {
		t.Errorf("the file does not hold what was carried:\n%s", data)
	}
	if st := l.pickStatus(); st["played"] == nil {
		t.Errorf("the status does not show it: %v", st)
	}
}

// The sums the proxy part keeps for /carried: the longest wait is the longest, and taking them starts them again.
func TestCarriedSumsAreTakenOnce(t *testing.T) {
	carriedTake()
	carriedWait(3)
	carriedWait(1)
	carriedMS.Add(1500)
	if c := carriedTake(); c.Video != 1.5 || c.Wait != 3 || c.Behind != 0 {
		t.Errorf("taken: %+v", c)
	}
	if c := carriedTake(); c != (carried{}) {
		t.Errorf("taken twice: %+v", c)
	}
}

// recSaveChoice puts the launcher's server chosen (l.pick) into the record on disk, as a move leaves it.
func recSaveChoice(l *launcher) {
	l.mu.Lock()
	service, _, _ := strings.Cut(l.pick.Key, "|")
	l.bookL(service).choose(l.pick.Key, l.pick.Env, l.pick.Name, "a test", 0, time.Time{})
	l.mu.Unlock()
	l.saveBook()
}

// recSavedChoice: the server the record on disk holds for key ("" for none).
func recSavedChoice(dir, service, key string) string {
	if c := readBook(dir, service).Choices[key]; c != nil {
		return c.Env
	}
	return ""
}

// A server gluetun refuses (dropPin) leaves the record too, with a line in the moves saying why; a server that is
// merely not in use because the settings name one stays (TestPickKeptWhileAServerIsNamed).
func TestRecordChoiceDroppedWhenGluetunRefusesIt(t *testing.T) {
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	key := pickKey(l.set.vpnEnv())
	l.pick = picked{Key: key, Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	recSaveChoice(l)
	if got := recSavedChoice(l.dir, "fakevpn", key); got != "SERVER_NAMES=NY#2" {
		t.Fatalf("the record holds %q", got)
	}
	l.dropPin("SERVER_NAMES=NY#2")
	c := readBook(l.dir, "fakevpn").Choices[key]
	if c == nil || c.Env != "" || len(c.Moves) == 0 || !strings.Contains(c.Moves[len(c.Moves)-1].Why, "gluetun would not start") {
		t.Errorf("after gluetun refused the server: %+v", c)
	}
	if got := l.pickOverride(l.set); got != "" {
		t.Errorf("the refused server is named again: %q", got)
	}
}
