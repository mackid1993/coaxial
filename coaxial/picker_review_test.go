package main

// The picker's rule against the faults a review found in it: each of these failed on the build before.

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// lostOf: how many of 60 pings a line that loses share of them loses in one check.
func lostOf(rng *rand.Rand, share float64) int {
	n := 0
	for i := 0; i < 60; i++ {
		if rng.Float64() < share {
			n++
		}
	}
	return n
}

// A server chosen but missing from one check's list stays; only a key with no choice takes the best at once. With
// 1% of the servers missing from each check at random, 20 runs of 500 checks make no move that was not asked for
// by the rule's own reasons.
func TestRecordChosenServerMissingFromACheckStays(t *testing.T) {
	r := newRecRun("cur", 48*time.Hour)
	r.check([]probeResult{measured("cur", 5, 0), measured("other", 5.1, 0)})
	v := r.check([]probeResult{measured("other", 5.1, 0)})
	if v.ready || len(r.moves) != 0 || v.text != "stays: cur was not in this check's list" {
		t.Fatalf("the server in use missing from one check: moves %v, %q", r.moves, v.text)
	}
	r.check([]probeResult{measured("cur", 5, 0), measured("other", 5.1, 0)})
	r.check([]probeResult{measured("other", 5.1, 0)})
	if len(r.moves) != 0 {
		t.Fatalf("missing from two checks with one between them moved the VPN: %v", r.moves)
	}
	v = r.check([]probeResult{measured("other", 5.1, 0)})
	if len(r.moves) != 1 || !strings.Contains(v.why, "was not in the list of the last 2 checks") {
		t.Errorf("missing from two checks running: moves %v (%q), want a move", r.moves, v.text)
	}
	unforced := 0
	for seed := int64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		r := newRecRun("", 0)
		for i := 0; i < 500; i++ {
			var got []probeResult
			for k := 0; k < 100; k++ {
				if rng.Intn(100) == 0 {
					continue // (left out of this check's list)
				}
				got = append(got, measured(fmt.Sprintf("s%03d", k), 5+0.4*rng.Float64(), 0))
			}
			v := r.check(got)
			if v.ready && r.n > 1 && !strings.Contains(v.why, "was not in the list of the last 2 checks") {
				unforced++
			}
			if strings.Contains(v.text, "no server is chosen yet") && r.n > 1 {
				t.Fatalf("seed %d check %d: %q with a server chosen", seed, r.n, v.text)
			}
		}
	}
	if unforced != 0 {
		t.Errorf("%d moves in 20 runs of 500 checks with 1%% of the servers missing at random; want none", unforced)
	}
}

// Loss on the user's own line, alike for every server (2%, 3% and 5% of pings): 257 alike servers for 30 days
// (240 checks) and not one move. One server losing pings among clean ones is still left as before.
func TestRecordLossOnThisSideMovesNothing(t *testing.T) {
	for _, share := range []float64{0.02, 0.03, 0.05} {
		rng := rand.New(rand.NewSource(int64(share * 1000)))
		r := newRecRun("us0100", 48*time.Hour)
		for i := 0; i < 240; i++ {
			got := make([]probeResult, 257)
			for k := range got {
				got[k] = measured(fmt.Sprintf("us%04d", k), 4.5+float64(k)/256+2*rng.Float64()-1, lostOf(rng, share))
			}
			r.check(got)
		}
		if len(r.moves) != 0 {
			t.Errorf("%.0f%% loss on every server: moves %v, want none", 100*share, r.moves)
		}
		if !strings.Contains(r.last.text, "the trouble is on this side of the line") {
			t.Errorf("%.0f%% loss on every server: the decision does not say where the trouble is: %q", 100*share, r.last.text)
		}
	}
	rng := rand.New(rand.NewSource(9))
	r := newRecRun("us0100", time.Hour)
	for i := 0; i < 3; i++ {
		got := make([]probeResult, 257)
		for k := range got {
			got[k] = measured(fmt.Sprintf("us%04d", k), 4.5+float64(k)/256+2*rng.Float64()-1, 0)
		}
		got[100] = measured("us0100", 5, 4)
		r.check(got)
	}
	if len(r.moves) != 1 || r.moves[0] != "2: "+r.b.by[r.inUse].Name || !strings.Contains(r.b.Choices["k"].Why, "losing pings") {
		t.Errorf("one lossy server among 257 clean ones: moves %v, want one at the second check", r.moves)
	}
}

// The smoothed half of "ahead": a server that wins on this check's own numbers in 3 of 4 checks, but whose
// smoothed score still carries the pings it lost before, is not moved to.
func TestRecordAheadOnRawNumbersAloneDoesNotMove(t *testing.T) {
	r := newRecRun("cur", 48*time.Hour)
	for i := 0; i < 10; i++ {
		r.check([]probeResult{measured("cur", 6, 0), measured("x", 3, 3), measured("other", 7, 0)})
	}
	for _, lost := range []int{0, 0, 3, 0} {
		r.check([]probeResult{measured("cur", 6, 0), measured("x", 3, lost), measured("other", 7, 0)})
	}
	x := r.b.by["SERVER_NAMES=x"]
	if len(r.moves) != 0 {
		t.Errorf("ahead on raw numbers only (marks %q, smoothed loss %.1f%%): moves %v, want none", x.Ahead, x.SLoss, r.moves)
	}
}

// The server in use gets worse by a step while another stays clean: it is left after 3 checks (4 for a 5 ms
// step, which the smoothed score shows only from its second check), and inside the day only when the day is up.
func TestRecordServerInUseGettingWorseIsLeft(t *testing.T) {
	for step, want := range map[float64]int{5: 4, 30: 3, 100: 3} {
		r := newRecRun("cur", 48*time.Hour)
		for i := 0; i < 10; i++ {
			r.check([]probeResult{measured("cur", 5, 0), measured("good", 5, 0)})
		}
		for i := 0; i < 12; i++ {
			r.check([]probeResult{measured("cur", 5+step, 0), measured("good", 5, 0)})
		}
		if w := fmt.Sprintf("%d: good", 10+want); len(r.moves) != 1 || r.moves[0] != w {
			t.Errorf("%.0f ms worse: moves %v, want %q", step, r.moves, w)
		}
	}
	r := newRecRun("cur", 0)
	for i := 0; i < 12; i++ {
		r.check([]probeResult{measured("cur", 35, 0), measured("good", 5, 0)})
	}
	if w := fmt.Sprintf("%d: good", int(stayAtLeast/probeEvery)); len(r.moves) != 1 || r.moves[0] != w {
		t.Errorf("30 ms worse within the day: moves %v, want %q", r.moves, w)
	}
}

// Checks asked for from the page, three in a minute: they update the measurements and the page, but count toward
// a move only 3 hours apart, so they make no move ready that the checks nobody asked for would not.
func TestRecordChecksAskedFromThePageDoNotMakeAMove(t *testing.T) {
	fakePings(t, map[string]float64{"192.0.2.1": 3, "192.0.2.2": 6, "192.0.2.3": 6.5}, nil)
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	l.pick = picked{Key: pickKey(l.set.vpnEnv()), Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	for i := 1; i <= 3; i++ {
		rec := httptest.NewRecorder()
		l.apiPick(rec, httptest.NewRequest("POST", "/api/vpn/server/pick", nil))
		waitFor(t, "the check asked for from the page", func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			return !l.probing && !l.probeAsked && l.book != nil && len(l.book.Rounds) == i
		})
	}
	l.mu.Lock()
	ready, text, rounds := l.betterReady(), l.stayText, len(l.book.Rounds)
	l.mu.Unlock()
	if ready || rounds != 3 {
		t.Errorf("three checks asked for in a minute: ready to move %v after %d checks (%q)", ready, rounds, text)
	}
}

// The user names a server for a while, and the named server does not connect for 2 minutes: the city's choice
// is kept for when the settings come back.
func TestRecordNamedServerThatFailsKeepsTheCityChoice(t *testing.T) {
	vrSocket(t)
	l := vrPicker(t, true)
	vrRunningVPN(t, l, "")
	recSaveChoice(l)
	key := pickKey(l.set.vpnEnv())
	named := &settings{}
	named.parse([]byte(`{"vpn":{"service_provider":"fakevpn","type":"wireguard","server_cities":"New York","server_names":"NY#1","gluetun_version":"builtin"}}`))
	l.mu.Lock()
	l.set, l.vpnUp = named, false
	l.mu.Unlock()
	l.dropChoice()
	if got := recSavedChoice(l.dir, "fakevpn", key); got != "SERVER_NAMES=NY#2" {
		t.Errorf("the city's choice after the named server failed: %q, want NY#2 kept", got)
	}
}

// pick.json is taken over even when the record cannot be written: the server chosen is used in this run.
func TestRecordTakeOverUsedWhenTheRecordCannotBeWritten(t *testing.T) {
	l := &launcher{dir: t.TempDir()}
	fakeServers(t, l)
	os.MkdirAll(bookFile(l.dir, "fakevpn"), 0o755) // (a folder where the file goes: it cannot be written)
	writeWhole(pickFile(l.dir), picked{Key: pickKey(l.set.vpnEnv()), Env: "SERVER_NAMES=NY#3", Name: "NY#3", Of: 3, At: "2026-01-02T03:04:05Z"})
	if got := l.pickOverride(l.set); got != "SERVER_NAMES=NY#3" {
		t.Errorf("the server an older build chose, with the record unwritable: %q, want NY#3", got)
	}
	if _, err := os.Stat(pickFile(l.dir)); err != nil {
		t.Errorf("pick.json was removed though the record was not written: %v", err)
	}
}

// The status page's "played" is a copy: the page may turn it into JSON while playTick adds to it (run with -race).
func TestRecordPlayedOnThePageIsACopy(t *testing.T) {
	l := &launcher{dir: t.TempDir(), pickLoaded: true}
	fakeServers(t, l)
	key := pickKey(l.set.vpnEnv())
	l.pick = picked{Key: key, Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	l.mu.Lock()
	b := l.bookL("fakevpn")
	b.round(key, []probeResult{measured("NY#2", 5, 0)}, l.pick.Env, time.Time{}, nil, time.Now(), true)
	s := b.by[l.pick.Env]
	s.carry(carried{Video: 1}, time.Now())
	l.mu.Unlock()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			l.mu.Lock()
			s.carry(carried{Video: 1, Behind: 1, Wait: float64(i)}, time.Now())
			l.mu.Unlock()
		}
	}()
	for i := 0; i < 200; i++ {
		st := l.pickStatus()
		if _, err := json.Marshal(st); err != nil || st["played"] == nil {
			t.Fatalf("the status: %v (%v)", st, err)
		}
	}
	wg.Wait()
}

// A record written by a newer build is moved aside, not overwritten, and a new one is started.
func TestRecordOfANewerBuildIsKept(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "gluetun"), 0o755)
	newer := []byte(`{"version":7,"provider":"fakevpn","choices":{"k":{"env":"SERVER_NAMES=a","name":"a"}},"servers":[]}`)
	os.WriteFile(bookFile(dir, "fakevpn"), newer, 0o644)
	b := readBook(dir, "fakevpn")
	if len(b.Choices) != 0 || len(b.Servers) != 0 {
		t.Errorf("a newer build's record read as %d choices", len(b.Choices))
	}
	if kept, err := os.ReadFile(bookFile(dir, "fakevpn") + ".v7"); err != nil || string(kept) != string(newer) {
		t.Errorf("the newer build's record was not kept aside: %v", err)
	}
	if writeData(bookFile(dir, "fakevpn"), b.bytes(time.Now())) != nil {
		t.Fatal("the new record was not written")
	}
	if kept, _ := os.ReadFile(bookFile(dir, "fakevpn") + ".v7"); string(kept) != string(newer) {
		t.Errorf("the newer build's record changed after the new one was written")
	}
}

// A server that pings well but does not connect loses its marks: after its hour left out it must be ahead in 3 of
// 4 checks again before the VPN tries it once more.
func TestRecordServerThatDidNotConnectStartsOver(t *testing.T) {
	old := switchWait
	switchWait = 300 * time.Millisecond // (no VPN here: the move is tried and given up)
	defer func() { switchWait = old }()
	fakePings(t, map[string]float64{"192.0.2.1": 3, "192.0.2.2": 6, "192.0.2.3": 6.5}, nil)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), pickLoaded: true}
	fakeServers(t, l)
	l.pick = picked{Key: pickKey(l.set.vpnEnv()), Env: "SERVER_NAMES=NY#2", Name: "NY#2"}
	for i := 0; i < 3; i++ {
		l.probeRound(true)
	}
	if !l.betterReady() {
		t.Fatalf("no move ready after three checks: %s", l.stayText)
	}
	l.switchServer(true)
	l.mu.Lock()
	if _, tried := l.probeSkip["NY#1"]; !tried {
		l.mu.Unlock()
		t.Fatalf("the move was not tried: %s", l.stayText)
	}
	l.probeSkip["NY#1"] = time.Now().Add(-probeSkipFor - time.Minute) // (its hour is up)
	l.mu.Unlock()
	l.probeRound(true)
	if l.betterReady() {
		t.Errorf("the server that did not connect is ready again at once: %s", l.stayText)
	}
}
