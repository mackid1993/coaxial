// The record of the VPN servers: what every check found, kept on disk, and the rule that decides from it whether
// the VPN stays where it is or moves.
//
// # DESIGN NOTE
//
// What was wrong before: only the winner of a round was remembered (pick.json), so a round could be compared with
// nothing; a move needed another server to answer 15 ms sooner, which never happens where every server answers
// in about 5 ms; naming a server in the settings for a while deleted the saved choice; and nothing told afterwards
// whether the checks had run or what they found.
//
// The file. One per VPN service, <config>/gluetun/servers-<service>.json (servers-nordvpn.json), written whole
// and atomically after every check and every move, read once at start. A missing, damaged or older-format file
// means a clean start: it is never an error and never holds up the VPN. A file of a newer format (a newer build
// ran here before) is moved aside, not overwritten, so that going back to that build loses nothing. It holds
//   - "servers": every server that was a candidate in the last 30 days (forgetAfter), one line each: its latest check (median, loss, jitter),
//     the smoothed values, how much its median swings from check to check, its score and rank, in how many
//     checks it was, when it was last checked, and what it carried while in use ("played");
//   - "choices": per set of settings (pickKey), the server chosen, since when and why, and the last moves;
//   - "rounds": the last checks: when, how long, how many servers, how many answered, and what was decided.
//
// A choice is kept per set of settings and is not deleted when the settings name a server for a while: it is
// simply not used then, and used again when the settings come back. Only a server that gluetun refuses
// (dropPin) or that does not connect for 2 minutes (dropChoice) is dropped. pick.json of an older build is
// taken over once and then removed.
//
// THE SCORE (lower is better; one number, in milliseconds):
//
//		score = 100 x floor(smoothed loss % / 2)  +  smoothed median ms  +  0.25 x smoothed jitter ms
//
//	  - Lost pings come first, in steps of 2% as before (one stray ping in 60 is not a difference; lost packets
//	    are what hurts video). A step costs 100 ms, more than any two servers of one city differ by.
//	  - Jitter (how far a check's answer times spread) counts a quarter: it tells two servers of the same median
//	    apart, but one late ping in 60 moves it by milliseconds, so it must not outweigh the median.
//	  - Smoothed: new = 0.7 x old + 0.3 x this check (smoothNew), from the first check on. One check moves a value
//	    by under a third, so one odd round cannot swing a server's place; about six checks (18 hours) carry it.
//	  - A server that has never answered scores last. A server not checked for 2 days (fadeAfter) starts over
//	    from its next check: it cannot win on old glory. Only servers measured in this check are ranked at all.
//	  - The load a VPN service publishes is not in the score: it only counts in the stay/move rule (LOAD, below).
//
// THE STAY/MOVE RULE. After every full check each server is compared with the one in use:
//
//		margin = the largest of  2 ms,  10% of the median of the server in use,
//		         3 x sqrt(swing of the one in use ^2 + swing of the other ^2), the swing of the one in use
//		         counted at most as the larger of the other's and 0.67 ms (a third of the 2 ms)
//		ahead in this check = better than the one in use by more than the margin TWICE: on this check's own numbers
//		         (both measured in the same 24 seconds, so trouble on this side of the line cancels out) and on
//		         the smoothed scores
//
//	  - 2 ms (probeTieMS) is the tie the picker always had: nothing about video differs between servers closer
//	    than that. 10%: far away, a few ms more or less is nothing either. The swing (how far a check's
//	    median-and-jitter lies from the check before, each step counted at most as the larger of 2 ms and 3 times
//	    the swing so far, smoothed) is the measurement noise itself: where medians wander by 1 ms from check to
//	    check, a 2 ms lead proves nothing, so the margin grows with it. A lasting step is a move, not noise: it
//	    raises the swing by little, so a server in use that got 30 ms worse is left after 3 checks.
//	    The swing of the one in use is held to that of the other: a server that turns erratic used to widen the
//	    margin by itself (from 2.0 to 4.2 ms in one log, while it fell from rank 1 to 7) and so was harder to leave.
//	  - LOAD (NordVPN publishes it, load.go): a server is also ahead when the one in use is busy (loadBusy, 50%, or
//	    more), its own load is at most 0.4 times that (loadShare), in this check and smoothed alike, and it is not
//	    behind by more than the margin on the two numbers above (so lost pings still come first). 17% against 18%
//	    is nothing. A load not known for either of the two in this check changes nothing.
//	  - A move needs the same server ahead in 3 of the last 4 counted checks (aheadNeed of aheadOf), the last one
//	    included: at the soonest the third check in which it is ahead, 6 hours after the first. Checks are 3 hours
//	    apart; a check asked for from the page counts only when it comes at least aheadEvery after the last one
//	    counted (it still updates the measurements and the page), so pressing the button cannot make a move
//	    ready. The margin takes each server's swing as it was before this check: a server in use that gets
//	    worse by a step is not shielded by the swing the step itself caused. A server better every other check
//	    reaches 2 of 4 and never moves anything; two servers taking turns at the top never reach 3 either.
//	  - The server in use must have been in use for a day (stayAtLeast): load follows the clock, so a server is
//	    judged over a whole day, and there is at most one move a day that nobody asked for (a bad server, or a
//	    chosen one missing from two checks running, is left sooner).
//	  - BAD overrules both: the server in use lost 5% or more, and 3 pings or more, in two checks running (a
//	    server that does not answer loses them all). Then the best healthy server is moved to at the next chance.
//	    If every other server lost pings in that check too, the trouble is on this side, and the VPN stays.
//	  - Loss on this side of the line: when a quarter or more of the servers that answered (and at least
//	    sideLossMin of them) lost a 2% step of pings in the same check, the loss is the user's own line, not the
//	    servers: in that check nobody is ahead on lost pings (only on answer times), no server is counted as
//	    losing pings, and the decision says so. One server, or a few of a big city, losing pings is still judged
//	    on its own. A quarter: on a clean line stray losses reach one server in 20 or fewer, while 2% loss on the
//	    line already reaches about a third of them in every check.
//	  - With no server chosen yet for the settings, the best of the first check is taken at once (gluetun's own
//	    pick is random). A server chosen but not in this check's list stays: it may be a passing gap in the list.
//	    It is left when it is missing from two full checks running, or when gluetun refuses its name (dropPin).
//	  - Ties and near ties stay. Every automatic move still waits until nothing plays (rule 1), is not made for a
//	    provider locked to one address, and "Switch now" on the page moves to the best server of the record
//	    whatever this rule says, because the user asked.
//
// WHAT A STREAM SAW is recorded only. The proxy part counts, for live MPEG-TS readers, the seconds of video it
// handed on, how often delivery fell more than 2 s behind real time, and the longest wait for video; the
// launcher takes those sums over the inside socket (/carried, nothing leaves the box) and adds them to the
// server in use. They decide nothing: a provider with a bad night would blame whichever server is in use and
// cause the hopping this rule forbids. A later rule could use them if the same provider and channel had been
// carried for some hours on two or more servers within the same days, so that the provider's own share can be
// taken out; one server's numbers alone never show whose fault a wait was.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	bookVersion  = 1
	smoothNew    = 0.3                         // the weight of a new check in a smoothed value
	lossStepCost = 100.0                       // ms a 2% step of lost pings costs in the score
	jitterWeight = 0.25                        // ms of score per ms of jitter
	marginShare  = 0.10                        // a real difference is at least this share of the median of the server in use
	marginNoise  = 3.0                         // ...and this many times the noise of the two servers compared
	loadBusy     = 50.0                        // percent: a server in use with this load or more is busy
	loadShare    = 0.4                         // ...and is left for one with at most this share of its load
	aheadNeed    = 3                           // full checks, of the last aheadOf, a server must be ahead in before the VPN moves to it
	aheadOf      = 4                           //
	stayAtLeast  = 24 * time.Hour              // a server is kept this long before a move nobody asked for (unless it is bad)
	fadeAfter    = 48 * time.Hour              // a server not checked for this long starts over at its next check
	forgetAfter  = 30 * 24 * time.Hour         // ...and one not checked for this long leaves the file
	aheadEvery   = probeEvery - 15*time.Minute // a check counts toward aheadNeed only this long after the last one counted
	sideLossMin  = 3                           // servers that must lose pings in one check, at least, before the loss is put on this side
	keepRounds   = 40                          // checks kept in the file (5 days of them)
	keepMoves    = 20                          // moves kept per set of settings
	playEvery    = 5 * time.Minute             // how often the proxy part is asked what it carried (over its socket: local)
	playSave     = 30 * time.Minute            // ...and how often that alone is written to the file
)

// serverRec: one server, as the file keeps it.
type serverRec struct {
	Name     string   `json:"name"`
	Env      string   `json:"env"`                    // SERVER_NAMES=... or SERVER_HOSTNAMES=...: how it is named to gluetun
	First    string   `json:"first_checked"`          //
	Checked  string   `json:"checked"`                // its last check
	Rounds   int      `json:"rounds"`                 // the checks it was in
	Counted  int      `json:"counted"`                // ...those in its smoothed values (since it last started over)
	Answered int      `json:"answered"`               // ...and those of them it answered in
	Median   float64  `json:"median_ms"`              // the last check
	Loss     float64  `json:"loss"`                   //
	Jitter   float64  `json:"jitter_ms"`              //
	SMedian  float64  `json:"smooth_median_ms"`       // smoothed over the checks
	SLoss    float64  `json:"smooth_loss"`            //
	SJitter  float64  `json:"smooth_jitter_ms"`       //
	Swing    float64  `json:"swing_ms"`               // how far its median moves from check to check, smoothed: its noise
	Load     float64  `json:"load,omitempty"`         // percent, as the VPN service published it at the last full check (0: not known)
	SLoad    float64  `json:"smooth_load,omitempty"`  //
	Lossy    int      `json:"lossy_checks,omitempty"` // checks running in which it lost 5% and 3 pings or more
	Score    float64  `json:"score"`                  //
	Rank     int      `json:"rank,omitempty"`         // in the last full check (1: best)
	Ahead    string   `json:"ahead,omitempty"`        // the last full checks, oldest first: 1 where it was ahead of the server in use
	Play     *playRec `json:"played,omitempty"`
	was      float64  // its swing before this check: the margin is made of it
}

// playRec: what the proxy part carried while the server was in use (live MPEG-TS readers).
type playRec struct {
	Hours    float64 `json:"hours"`                     // hours of video handed to players
	Seconds  float64 `json:"seconds"`                   // (the same, as counted)
	Behind   int     `json:"behind_2s"`                 // times delivery to a player fell more than 2 s behind real time
	BehindAt string  `json:"last_behind_at,omitempty"`  //
	Wait     float64 `json:"longest_wait_s"`            // the longest wait for video
	WaitAt   string  `json:"longest_wait_at,omitempty"` //
	Since    string  `json:"since"`                     //
	Last     string  `json:"last"`                      //
}

type moveRec struct {
	At   string `json:"at"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	Why  string `json:"why"`
}

// choiceRec: the server chosen for one set of settings.
type choiceRec struct {
	Env   string    `json:"env,omitempty"`
	Name  string    `json:"name,omitempty"`
	Since string    `json:"since,omitempty"`
	Why   string    `json:"why,omitempty"`
	Of    int       `json:"of,omitempty"`
	Moves []moveRec `json:"moves,omitempty"`
	Gone  int       `json:"missing_checks,omitempty"` // full checks running whose list did not have it
}

// roundRec: one full check.
type roundRec struct {
	At       string  `json:"at"`
	Took     float64 `json:"took_s"`
	Servers  int     `json:"servers"`
	Answered int     `json:"answered"`
	Asked    bool    `json:"asked,omitempty"` // from the page's button
	InUse    string  `json:"in_use,omitempty"`
	Rank     int     `json:"rank,omitempty"`
	Decision string  `json:"decision"`
}

// serverBook: the file.
type serverBook struct {
	Version  int                   `json:"version"`
	Provider string                `json:"provider"`
	Saved    string                `json:"saved"`
	Key      string                `json:"compared_for"` // the settings the ranks and "ahead" marks are for
	Choices  map[string]*choiceRec `json:"choices"`
	Rounds   []roundRec            `json:"rounds"`
	Servers  []*serverRec          `json:"servers"`
	Counted  string                `json:"counted_at,omitempty"` // the last check that counted toward aheadNeed
	by       map[string]*serverRec
	goneEnv  string // (a server in use with no choice kept for it: its missing checks, here)
	goneN    int
}

func r2(x float64) float64 { return math.Round(x*100) / 100 }

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func stampTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// bookFile: the record of one VPN service.
func bookFile(dir, provider string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(strings.TrimSpace(provider)))
	return filepath.Join(dir, "gluetun", "servers-"+name+".json")
}

func newBook(provider string) *serverBook {
	return &serverBook{Version: bookVersion, Provider: provider, Choices: map[string]*choiceRec{}, by: map[string]*serverRec{}}
}

// readBook: the record as kept, or a new one. A file that is missing, cut short, damaged or of another format
// is a clean start, never an error.
func readBook(dir, provider string) *serverBook {
	provider = strings.ToLower(strings.TrimSpace(provider))
	data, err := os.ReadFile(bookFile(dir, provider))
	if err != nil {
		return newBook(provider)
	}
	var head struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(data, &head) == nil && head.Version > bookVersion { // a newer build's: kept for it
		file := bookFile(dir, provider)
		aside := fmt.Sprintf("%s.v%d", file, head.Version)
		if err := os.Rename(file, aside); err != nil {
			warn("VPN server: the record of the servers (%s) is of a newer build and could not be moved aside (%s); starting a new one", filepath.Base(file), plain(err))
		} else {
			warn("VPN server: the record of the servers (%s) is of a newer build; it is kept as %s and a new one is started", filepath.Base(file), filepath.Base(aside))
		}
		return newBook(provider)
	}
	b := &serverBook{}
	if json.Unmarshal(data, b) != nil || b.Version != bookVersion {
		warn("VPN server: the record of the servers (%s) could not be read; starting a new one", filepath.Base(bookFile(dir, provider)))
		return newBook(provider)
	}
	b.Provider, b.by = provider, map[string]*serverRec{}
	if b.Choices == nil {
		b.Choices = map[string]*choiceRec{}
	}
	kept := b.Servers[:0]
	for _, s := range b.Servers {
		if s != nil && s.Env != "" && b.by[s.Env] == nil {
			b.by[s.Env] = s
			kept = append(kept, s)
		}
	}
	b.Servers = kept
	for k, c := range b.Choices {
		if c == nil {
			delete(b.Choices, k)
		}
	}
	return b
}

// bytes: the file's text: valid JSON, one server and one check per line, so that it stays readable and small.
func (b *serverBook) bytes(now time.Time) []byte {
	b.Saved = stamp(now)
	chosen := map[string]bool{}
	for _, c := range b.Choices {
		chosen[c.Env] = true
	}
	kept := b.Servers[:0]
	for _, s := range b.Servers {
		if at := stampTime(s.Checked); chosen[s.Env] || at.IsZero() || now.Sub(at) < forgetAfter {
			kept = append(kept, s)
		} else {
			delete(b.by, s.Env)
		}
	}
	b.Servers = kept
	sort.SliceStable(b.Servers, func(i, j int) bool {
		x, y := b.Servers[i], b.Servers[j]
		if (x.Rank == 0) != (y.Rank == 0) {
			return y.Rank == 0
		}
		if x.Rank != y.Rank {
			return x.Rank < y.Rank
		}
		return x.Name < y.Name
	})
	var out bytes.Buffer
	one := func(v any) string { data, _ := json.Marshal(v); return string(data) }
	fmt.Fprintf(&out, "{\n  \"version\": %d,\n  \"provider\": %s,\n  \"saved\": %s,\n  \"compared_for\": %s,\n", b.Version, one(b.Provider), one(b.Saved), one(b.Key))
	choices, _ := json.MarshalIndent(b.Choices, "  ", "  ")
	fmt.Fprintf(&out, "  \"choices\": %s,\n  \"rounds\": [", choices)
	for i, r := range b.Rounds {
		fmt.Fprintf(&out, "%s\n    %s", map[bool]string{true: ",", false: ""}[i > 0], one(r))
	}
	out.WriteString("\n  ],\n  \"servers\": [")
	for i, s := range b.Servers {
		fmt.Fprintf(&out, "%s\n    %s", map[bool]string{true: ",", false: ""}[i > 0], one(s))
	}
	out.WriteString("\n  ]\n}\n")
	return out.Bytes()
}

// takeOver: pick.json, where builds before this one kept the server chosen, is put into the record once and
// removed, so that nobody loses the server they are on. It returns the record it put the choice in (nil for
// none): when that could not be written, pick.json is kept for the next start, and this run uses the record
// as it was made here.
func takeOver(dir string) *serverBook {
	data, err := os.ReadFile(pickFile(dir))
	if err != nil {
		return nil
	}
	var p picked
	json.Unmarshal(data, &p) // (a damaged one is only removed)
	service, _, _ := strings.Cut(p.Key, "|")
	if service != "" && (strings.HasPrefix(p.Env, "SERVER_NAMES=") || strings.HasPrefix(p.Env, "SERVER_HOSTNAMES=")) {
		b := readBook(dir, service)
		if c := b.Choices[p.Key]; c == nil || c.Env == "" {
			b.choose(p.Key, p.Env, p.Name, "taken over from the build before", p.Of, stampTime(p.At))
			os.MkdirAll(filepath.Dir(bookFile(dir, service)), 0o755)
			if err := writeData(bookFile(dir, service), b.bytes(time.Now())); err != nil {
				warn("VPN server: the record of the servers could not be written: %s (the server chosen is used; pick.json is kept)", plain(err))
				return b
			}
		}
		os.Remove(pickFile(dir))
		return b
	}
	os.Remove(pickFile(dir))
	return nil
}

// choose: env is the server for key from now on. An unknown time (a choice of an older build) stays unknown.
func (b *serverBook) choose(key, env, name, why string, of int, at time.Time) {
	c := b.Choices[key]
	if c == nil {
		c = &choiceRec{}
		b.Choices[key] = c
	}
	when := ""
	if !at.IsZero() {
		when = stamp(at)
	}
	if c.Env != env {
		c.note(when, c.Name, name, why)
		c.Gone = 0
	}
	c.Env, c.Name, c.Since, c.Why, c.Of = env, name, when, why, of
	for _, s := range b.Servers { // every server is compared with the new one from the start
		s.Ahead = ""
	}
}

func (c *choiceRec) note(at, from, to, why string) {
	if at == "" {
		at = stamp(time.Now())
	}
	c.Moves = append(c.Moves, moveRec{At: at, From: from, To: to, Why: why})
	if len(c.Moves) > keepMoves {
		c.Moves = c.Moves[len(c.Moves)-keepMoves:]
	}
}

// unchoose: the choice for key is dropped (the server would not connect, or gluetun refused it).
func (b *serverBook) unchoose(key, why string) {
	if c := b.Choices[key]; c != nil && c.Env != "" {
		c.note("", c.Name, "", why)
		c.Env, c.Name, c.Since, c.Why, c.Of, c.Gone = "", "", "", "", 0, 0
	}
}

func lossSteps(loss float64) float64 { return math.Floor(loss / 2) }

// rawScore: a server's score on one check alone.
func rawScore(p probeResult) float64 {
	return lossStepCost*lossSteps(p.Loss) + p.Median + jitterWeight*p.Jitter
}

func (s *serverRec) score() float64 {
	if s.Answered == 0 {
		return 99999 // never answered: last
	}
	return r2(lossStepCost*lossSteps(s.SLoss) + s.SMedian + jitterWeight*s.SJitter)
}

func (s *serverRec) bad() bool { return s.Lossy >= 2 }

// take: one check of the server goes into its record. full: a check of every server (the smoothed values move
// only on those: a short check of the server in use alone counts for its lost pings only).
// side: most servers lost pings in this check, so the loss is on this side and is not counted against it.
func (s *serverRec) take(p probeResult, now time.Time, full, side bool) {
	if at := stampTime(s.Checked); !at.IsZero() && now.Sub(at) > fadeAfter { // too long ago: it starts over
		s.Counted, s.Answered, s.SMedian, s.SLoss, s.SJitter, s.Swing, s.SLoad, s.Lossy, s.Ahead = 0, 0, 0, 0, 0, 0, 0, 0, ""
	}
	s.was = s.Swing
	if s.First == "" {
		s.First = stamp(now)
	}
	s.Checked = stamp(now)
	switch {
	case p.lossy && side: // (not this server's doing: neither counted nor forgiven)
	case p.lossy:
		s.Lossy++
	default:
		s.Lossy = 0
	}
	answered := p.Loss < 100
	before := s.Median + jitterWeight*s.Jitter // (the check before: the swing is the step from it)
	if s.Median == 0 {
		before = s.SMedian + jitterWeight*s.SJitter
	}
	s.Loss, s.Median, s.Jitter = r2(p.Loss), 0, 0
	if answered {
		s.Median, s.Jitter = r2(p.Median), r2(p.Jitter)
	}
	if !full {
		return
	}
	s.Rounds++
	if s.Load = p.Load; s.SLoad == 0 {
		s.SLoad = s.Load
	} else if s.Load > 0 {
		s.SLoad = r2((1-smoothNew)*s.SLoad + smoothNew*s.Load)
	}
	if s.Counted == 0 {
		s.SLoss = s.Loss
	} else {
		s.SLoss = r2((1-smoothNew)*s.SLoss + smoothNew*s.Loss)
	}
	s.Counted++
	if answered {
		if s.Answered == 0 {
			s.SMedian, s.SJitter, s.Swing = s.Median, s.Jitter, 0
		} else {
			// One check's step counts at most as probeTieMS or marginNoise times the swing so far: a server that
			// got worse (or better) for good has moved, it has not become noisy, and must not widen its own margin.
			step := math.Min(math.Abs(s.Median+jitterWeight*s.Jitter-before), math.Max(probeTieMS, marginNoise*s.Swing))
			s.Swing = r2((1-smoothNew)*s.Swing + smoothNew*step)
			s.SMedian = r2((1-smoothNew)*s.SMedian + smoothNew*s.Median)
			s.SJitter = r2((1-smoothNew)*s.SJitter + smoothNew*s.Jitter)
		}
		s.Answered++
	}
	s.Score = s.score()
}

// margin: how much better than cur a server must score for the difference to be real (see the rule above). The
// swings are those from before this check, so that a step this check measured does not widen its own margin, and
// cur's counts no more than that of s (or a third of the tie): being erratic must not keep a server in use.
func margin(cur, s *serverRec) float64 {
	was := math.Min(cur.was, math.Max(s.was, probeTieMS/marginNoise))
	return math.Max(probeTieMS, math.Max(marginShare*cur.SMedian, marginNoise*math.Sqrt(was*was+s.was*s.was)))
}

// emptier: cur is busy and s has well under half its load, in the last full check and smoothed (never when a
// load is not known).
func emptier(s, cur *serverRec) bool {
	return s.Load > 0 && cur.Load >= loadBusy && cur.SLoad >= loadBusy && s.Load <= loadShare*cur.Load && s.SLoad <= loadShare*cur.SLoad
}

func aheadCount(marks string) (n int) { return strings.Count(marks, "1") }

// roundVerdict: what a check came to.
type roundVerdict struct {
	list     []probeResult // this check's servers in the record's order, best first
	cur      *serverRec    // the server in use, when it was among them
	better   *serverRec    // a server ahead of it (or the first choice), and why
	why      string
	ready    bool       // ...and the VPN moves there at the next chance
	rival    *serverRec // the best other server of the record, whatever the rule says ("Switch now")
	text     string     // the decision in plain words, for the page and the log
	answered int
}

// versus: how s compares with cur, in plain words.
func versus(s, cur *serverRec) string {
	if lossSteps(s.SLoss) != lossSteps(cur.SLoss) {
		return fmt.Sprintf("%.1f%% of pings lost against %.1f%%", s.SLoss, cur.SLoss)
	}
	if emptier(s, cur) {
		return fmt.Sprintf("%.0f%% load against %.0f%%", s.SLoad, cur.SLoad)
	}
	return fmt.Sprintf("%.1f ms against %.1f ms", s.SMedian, cur.SMedian)
}

// round takes one check into the record and decides. got: the servers as pinged; inUse: the server chosen for
// key ("" for none) and since when (zero: not known, long ago); skip: servers that would not connect lately;
// full: every server was pinged (else only the one in use).
func (b *serverBook) round(key string, got []probeResult, inUse string, since time.Time, skip map[string]bool, now time.Time, full bool) roundVerdict {
	return b.roundBy(key, got, inUse, since, skip, now, full, false)
}

// roundBy is round; asked: the check was asked for from the page, and counts toward aheadNeed only when it comes
// at least aheadEvery after the last check that counted.
func (b *serverBook) roundBy(key string, got []probeResult, inUse string, since time.Time, skip map[string]bool, now time.Time, full, asked bool) roundVerdict {
	if b.Key != key { // other settings: ranks and marks of the old places no longer count
		for _, s := range b.Servers {
			s.Rank, s.Ahead = 0, ""
		}
		b.Key, b.Counted = key, ""
	}
	for _, s := range b.Servers {
		s.was = s.Swing
	}
	// Loss on this side of the line: a quarter or more of the servers that answered (sideLossMin at least) lost a
	// 2% step of pings in this same check.
	answering, losing := 0, 0
	for _, p := range got {
		if p.Loss < 100 {
			answering++
			if lossSteps(p.Loss) >= 1 {
				losing++
			}
		}
	}
	side := full && losing >= sideLossMin && 4*losing >= answering
	counts := full
	if last := stampTime(b.Counted); full && asked && !last.IsZero() && now.Sub(last) < aheadEvery {
		counts = false
	}
	if counts {
		b.Counted = stamp(now)
	}
	raw, at := map[string]float64{}, map[string]int{}
	for i, p := range got {
		s := b.by[p.env]
		if s == nil {
			s = &serverRec{Name: p.Name, Env: p.env}
			b.by[p.env] = s
			b.Servers = append(b.Servers, s)
		}
		s.Name = p.Name
		s.take(p, now, full, side)
		raw[p.env], at[p.env] = rawScore(p), i
		if side {
			raw[p.env] = p.Median + jitterWeight*p.Jitter
		}
	}
	var seen []*serverRec
	for _, s := range b.Servers {
		_, in := raw[s.Env]
		switch {
		case full && !in:
			s.Rank, s.Ahead = 0, ""
		case in || s.Rank > 0:
			seen = append(seen, s)
		}
	}
	sort.SliceStable(seen, func(i, j int) bool {
		x, y := seen[i], seen[j]
		if x.bad() != y.bad() {
			return !x.bad()
		}
		if !full { // (a short check of the server in use: the order of the last full check stands)
			return x.Rank < y.Rank
		}
		if x.Score != y.Score {
			return x.Score < y.Score
		}
		return x.Name < y.Name
	})
	v := roundVerdict{}
	for i, s := range seen {
		s.Rank = i + 1
		if s.Env == inUse && inUse != "" {
			v.cur = s
		}
		if k, in := at[s.Env]; in {
			p := got[k]
			p.Bad, p.Score, p.Rank, p.Smooth = s.bad(), s.Score, s.Rank, s.SMedian
			v.list = append(v.list, p)
			if p.Loss < 100 {
				v.answered++
			}
		}
	}
	cur := v.cur
	smooth := func(s *serverRec) float64 { // (on this side of the line: answer times only, nobody ahead on loss)
		if side && s.Answered > 0 {
			return s.SMedian + jitterWeight*s.SJitter
		}
		return s.Score
	}
	if counts {
		for _, s := range seen {
			mark := "0"
			if cur != nil && s != cur {
				m, here, usual := margin(cur, s), raw[cur.Env]-raw[s.Env], smooth(cur)-smooth(s)
				if here > m && usual > m || emptier(s, cur) && here >= -m && usual >= -m {
					mark = "1"
				}
			}
			if s.Ahead += mark; len(s.Ahead) > aheadOf {
				s.Ahead = s.Ahead[len(s.Ahead)-aheadOf:]
			}
		}
		if cur != nil {
			cur.Ahead = ""
		}
	}
	// The server chosen for key but not in this check's list: it stays, unless it was missing twice running.
	var chosen *choiceRec
	if inUse != "" {
		if c := b.Choices[key]; c != nil && c.Env == inUse {
			chosen = c
		}
	}
	gone, goneName := 0, ""
	if inUse != "" && cur == nil {
		goneName = strings.TrimPrefix(strings.TrimPrefix(inUse, "SERVER_NAMES="), "SERVER_HOSTNAMES=")
		if s := b.by[inUse]; s != nil {
			goneName = s.Name
		}
		n := &b.goneN
		if chosen != nil {
			n = &chosen.Gone
		} else if b.goneEnv != inUse {
			b.goneEnv, b.goneN = inUse, 0
		}
		if full {
			*n++
		}
		gone = *n
	} else if full {
		b.goneN = 0
		if chosen != nil {
			chosen.Gone = 0
		}
	}
	// The servers the VPN could move to: healthy in their last check, answering, and not just found unable to connect.
	var can []*serverRec
	for _, s := range seen {
		if s != cur && s.Lossy == 0 && s.Answered > 0 && s.Loss < 100 && !skip[s.Name] {
			can = append(can, s)
		}
	}
	lastOne := func(s *serverRec) bool { return strings.HasSuffix(s.Ahead, "1") }
	switch {
	case cur == nil && inUse != "" && (gone < 2 || len(can) == 0):
		v.text = fmt.Sprintf("stays: %s was not in this check's list", goneName)
	case cur == nil && inUse != "":
		v.better, v.ready = can[0], true
		v.why = fmt.Sprintf("%s was not in the list of the last %d checks", goneName, gone)
		v.text = fmt.Sprintf("moves to %s: %s, and it scores best", can[0].Name, v.why)
	case len(can) == 0 && cur == nil:
		v.text = "stays: no server answered well enough to be chosen"
	case cur == nil:
		v.better, v.why, v.ready = can[0], "no server is chosen yet for these settings", true
		v.text = fmt.Sprintf("moves to %s: no server is chosen yet for these settings, and it scores best", can[0].Name)
	case cur.bad() && len(can) == 0:
		v.text = fmt.Sprintf("stays: %s has been losing pings, but so did every other server in this check, so the trouble is not that server", cur.Name)
	case cur.bad():
		v.better, v.ready = can[0], true
		v.why = fmt.Sprintf("%s has been losing pings (%.0f%% in the last round)", cur.Name, cur.Loss)
		v.text = fmt.Sprintf("moves to %s: %s, two checks running", can[0].Name, v.why)
	default:
		for _, s := range can {
			if v.better == nil && aheadCount(s.Ahead) >= aheadNeed && lastOne(s) {
				v.better = s
			}
		}
		for _, s := range can {
			if v.rival == nil && lastOne(s) {
				v.rival = s
			}
		}
		if v.rival == nil && len(can) > 0 {
			v.rival = can[0]
		}
		switch r := v.rival; {
		case v.better != nil:
			s := v.better
			v.rival = s
			v.why = fmt.Sprintf("it has been clearly better than %s in %d of the last %d checks (%s)", cur.Name, aheadCount(s.Ahead), len(s.Ahead), versus(s, cur))
			if v.ready = since.IsZero() || now.Sub(since) >= stayAtLeast; v.ready {
				v.text = fmt.Sprintf("moves to %s: %s", s.Name, v.why)
			} else {
				v.text = fmt.Sprintf("stays for now: %s has been clearly better in %d of the last %d checks (%s), but %s has been in use for less than a day, and Coaxial moves at most once a day unless a server is losing pings",
					s.Name, aheadCount(s.Ahead), len(s.Ahead), versus(s, cur), cur.Name)
			}
		case r == nil:
			v.text = fmt.Sprintf("stays: %s is the only server that can be used right now", cur.Name)
		case lastOne(r):
			v.better = r
			v.why = fmt.Sprintf("it was clearly better than %s in %d of the last %d checks (%s)", cur.Name, aheadCount(r.Ahead), len(r.Ahead), versus(r, cur))
			v.text = fmt.Sprintf("stays: %s has been clearly better in %d of the last %d checks (%s); it takes %d of %d to move",
				r.Name, aheadCount(r.Ahead), len(r.Ahead), versus(r, cur), aheadNeed, aheadOf)
		case r.Score < cur.Score && lossSteps(r.SLoss) == lossSteps(cur.SLoss):
			v.text = fmt.Sprintf("stays: %s is %.1f ms quicker (%s), less than the %.1f ms that counts as a real difference here",
				r.Name, cur.Score-r.Score, versus(r, cur), margin(cur, r))
		case r.Score < cur.Score:
			v.text = fmt.Sprintf("stays: %s scores better (%s), but not clearly in this check and the ones before it", r.Name, versus(r, cur))
		default:
			v.rival = nil
			v.text = fmt.Sprintf("stays: no other server scores better than %s", cur.Name)
		}
	}
	if side {
		v.text += fmt.Sprintf("; %d of the %d servers that answered lost pings in this check, so the trouble is on this side of the line and lost pings decide nothing in it", losing, answering)
	}
	if full && !counts {
		v.text += "; this check, asked for soon after the last one, updates the measurements but does not count toward a move"
	}
	if full {
		r := roundRec{At: stamp(now), Servers: len(got), Answered: v.answered, Decision: v.text}
		if cur != nil {
			r.InUse, r.Rank = cur.Name, cur.Rank
		}
		if b.Rounds = append(b.Rounds, r); len(b.Rounds) > keepRounds {
			b.Rounds = b.Rounds[len(b.Rounds)-keepRounds:]
		}
	}
	return v
}

// asResult: a server of the record in the form the page and the move use.
func (s *serverRec) asResult() *probeResult {
	return &probeResult{Name: s.Name, env: s.Env, Loss: s.Loss, Median: s.Median, Jitter: s.Jitter, Score: s.Score, Rank: s.Rank, Smooth: s.SMedian, Bad: s.bad()}
}

// bookL: the record of the VPN service in the settings, read at its first use. (l.mu held)
func (l *launcher) bookL(service string) *serverBook {
	service = strings.ToLower(strings.TrimSpace(service))
	if !l.pickLoaded {
		l.pickLoaded = true
		if b := takeOver(l.dir); b != nil && b.Provider == service { // (kept in memory: its file may not have been written)
			l.book = b
		}
	}
	if l.book == nil || l.book.Provider != service {
		l.book = readBook(l.dir, service)
	}
	return l.book
}

// pickSyncL: l.pick is the server chosen for key, from the record when the settings changed to key (back from a
// server named in the settings for a while, or to other places and back). (l.mu held)
func (l *launcher) pickSyncL(service, key string) {
	b := l.bookL(service)
	if key == "" || l.pick.Key == key && l.pick.Env != "" {
		return
	}
	if c := b.Choices[key]; c != nil && c.Env != "" {
		l.pick, l.pickAt = picked{Key: key, Env: c.Env, Name: c.Name, Of: c.Of, At: c.Since}, stampTime(c.Since)
	}
}

// saveBook writes the record. One writer at a time; the launcher's lock is held only to make the text.
func (l *launcher) saveBook() {
	l.bookMu.Lock()
	defer l.bookMu.Unlock()
	l.mu.Lock()
	b := l.book
	if b == nil || b.Provider == "" {
		l.mu.Unlock()
		return
	}
	file, data := bookFile(l.dir, b.Provider), b.bytes(time.Now())
	l.playSaved, l.playDirty = time.Now(), false
	l.mu.Unlock()
	os.MkdirAll(filepath.Dir(file), 0o755)
	if err := writeData(file, data); err != nil {
		warn("VPN server: the record of the servers could not be written: %s", plain(err))
	}
}

// pickSince: since when the server chosen for key has been in use (zero: not known). (l.mu held)
func (l *launcher) pickSince(key string) time.Time {
	if l.pick.Key != key {
		return time.Time{}
	}
	if !l.pickAt.IsZero() {
		return l.pickAt
	}
	return stampTime(l.pick.At)
}

// carried: what the proxy part handed to players since it was last asked (its answer to /carried).
type carried struct {
	Video  float64 `json:"video_s"`
	Behind int     `json:"behind_2s"`
	Wait   float64 `json:"longest_wait_s"`
}

// playTick adds what the proxy part carried since the last look to the server in use. It asks the proxy part
// over its own socket: nothing leaves the box, and nothing is decided by it. now: whatever the time since the
// last look (before a move, so that the server left gets what it carried).
func (l *launcher) playTick(now bool) {
	l.mu.Lock()
	due := l.set != nil && (now || time.Since(l.playAt) >= playEvery)
	if due {
		l.playAt = time.Now()
	}
	l.mu.Unlock()
	if !due {
		return
	}
	var c carried
	data, ok := askProxy("/carried", 3*time.Second)
	if !ok || json.Unmarshal(data, &c) != nil || c.Video <= 0 && c.Behind == 0 {
		return
	}
	l.mu.Lock()
	env := l.set.vpnEnv()
	key := pickKey(env)
	var s *serverRec
	if key != "" && l.pick.Key == key && l.pick.Env != "" {
		s = l.bookL(env["VPN_SERVICE_PROVIDER"]).by[l.pick.Env]
	}
	if s != nil {
		s.carry(c, time.Now())
		l.playDirty = true
	}
	save := l.playDirty && time.Since(l.playSaved) >= playSave
	l.mu.Unlock()
	if save {
		l.saveBook()
	}
}

func (s *serverRec) carry(c carried, now time.Time) {
	if s.Play == nil {
		s.Play = &playRec{Since: stamp(now)}
	}
	p := s.Play
	p.Seconds = math.Round(p.Seconds + c.Video)
	p.Hours, p.Last = math.Round(p.Seconds/36)/100, stamp(now)
	if c.Behind > 0 {
		p.Behind, p.BehindAt = p.Behind+c.Behind, stamp(now)
	}
	if c.Wait > p.Wait {
		p.Wait, p.WaitAt = round1(c.Wait), stamp(now)
	}
}
