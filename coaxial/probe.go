// Checking the VPN servers by ping. Every server that fits the settings is pinged from outside the tunnel,
// the way the VPN's own packets go, so each one is measured as the VPN would reach it. Pinging needs no
// connection to the servers, no login and almost no data (about 6 KB a server), so every server in the
// places picked is pinged every 3 hours once nothing has played for a while, and nothing is cut while that
// happens. What each check found goes into the record of the servers, and the record decides whether the VPN
// stays or moves (record.go has the score and the rule). The VPN is moved by itself only once nothing has
// played for a while, or right away when asked from the page. The pinging itself is pro-bing's
// (github.com/prometheus-community/pro-bing, MIT).
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	probing "github.com/prometheus-community/pro-bing"
)

const (
	probeEvery    = 3 * time.Hour          // every server that fits is pinged this often (only while nothing plays)
	probeInUse    = 3 * time.Hour          // (the server in use is pinged in that same round; no rounds in between)
	probeCount    = 60                     // pings to each server per round: enough to see loss of a few percent (a round takes about 24 s)
	probeInUseN   = 20                     // ...and to the one in use, in between
	probeGap      = 350 * time.Millisecond // between two pings to one server (Proton and NordVPN drop pings sent faster than about 4 a second, which would read as loss)
	probeTieMS    = 2.0                    // ms: servers this close, with the same loss, are as good as each other
	probeWait     = 3 * time.Second        // a round ends after this, answered or not
	probeMark     = 0xca6c                 // gluetun's mark for the VPN's own packets: they leave outside the tunnel
	probeFloorFor = 24 * time.Hour         // a server's lowest ping over this long is taken as its distance
	probeIdle     = 10 * time.Minute       // nothing playing for this long before the VPN is moved by itself (as long as quietSpell)
	probeBadLoss  = 5.0                    // percent of pings lost, two rounds running: the server is bad
	probeSkipFor  = time.Hour              // a server that would not connect is left out this long
	probeParallel = 1024                   // addresses pinged at once, at most (every server of a city in one go: a round takes as long as one server's pings)
)

// switchWait: how long a new server has to connect before the VPN goes back to the one before.
var switchWait = 45 * time.Second

// probeResult: one server, as pinged in the last round.
type probeResult struct {
	Name   string  `json:"name"`
	Loss   float64 `json:"loss"`           // percent of the pings that got no answer
	Median float64 `json:"median_ms"`      // the middle answer time
	Jitter float64 `json:"jitter_ms"`      // how much the answer times spread
	Floor  float64 `json:"floor_ms"`       // the lowest answer time over the last day: the distance
	Busy   float64 `json:"busy_ms"`        // median minus floor: time spent waiting at a busy server
	Bad    bool    `json:"bad"`            // lost pings this round and the round before
	Score  float64 `json:"score"`          // its score in the record of the servers (record.go; lower is better)
	Rank   int     `json:"rank"`           // ...and its place by it among the servers of the last check
	Smooth float64 `json:"smooth_ms"`      // ...and its answer time smoothed over the checks
	Load   float64 `json:"load,omitempty"` // percent, as the VPN service publishes it (load.go; 0: not known)
	env    string
	lossy  bool
}

// lossStep: the loss a server is ranked by, in steps of 2%: one stray ping in a hundred is not a real difference.
func (p probeResult) lossStep() float64 { return math.Floor(p.Loss / 2) }

// rankProbes: least loss first (a bad server always last), then the quickest answer.
func rankProbes(list []probeResult) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Bad != b.Bad {
			return !a.Bad
		}
		if a.lossStep() != b.lossStep() {
			return a.lossStep() < b.lossStep()
		}
		return a.Median < b.Median
	})
}

// asGood: cur is as good as best in the last check (the same loss step and within probeTieMS): it is what the
// page shows as best then, so servers that only differ by the noise of a check never take turns at the top.
func asGood(cur, best *probeResult) bool {
	return cur != nil && best != nil && !cur.Bad && cur.lossStep() <= best.lossStep() && cur.Median-best.Median < probeTieMS
}

// pingIP sends count pings to ip from outside the tunnel and returns the answer times of those answered.
var pingIP = func(ctx context.Context, ip string, count int) (rtts []time.Duration, sent int, err error) {
	p, err := probing.NewPinger(ip)
	if err != nil {
		return nil, 0, err
	}
	// (pro-bing's Timeout is the whole run: every ping's turn, then probeWait for the last answers)
	p.Count, p.Interval, p.Timeout = count, probeGap, time.Duration(count)*probeGap+probeWait
	p.SetPrivileged(true)
	p.SetMark(probeMark)
	p.InterfaceName = outsideInterface()
	if err := p.RunWithContext(ctx); err != nil {
		return nil, 0, err
	}
	st := p.Statistics()
	return st.Rtts, st.PacketsSent, nil
}

// outsideInterface: the container's own way out (the default route of the main table), not the tunnel.
func outsideInterface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) > 2 && fields[1] == "00000000" && fields[0] != "Iface" {
			return fields[0]
		}
	}
	return ""
}

// allowPings lets the pings through gluetun's firewall, which drops everything that does not go through the
// tunnel. Only outgoing pings that carry gluetun's own mark are let out, and only on the container's way out;
// their answers come back under gluetun's own rule for answers. Nothing else changes. gluetun may set its
// rules again when it restarts, so this is checked before every round.
var allowPings = func() error { return allowOut("-p", "icmp", "--icmp-type", "echo-request") }

// allowOut lets packets with gluetun's own mark that match out on the container's way out (see allowPings).
func allowOut(match ...string) error {
	dev := outsideInterface()
	if dev == "" {
		return errors.New("the container's way out was not found")
	}
	rule := append(append([]string{"OUTPUT", "-o", dev}, match...), "-m", "mark", "--mark", fmt.Sprintf("%#x", probeMark), "-j", "ACCEPT")
	for _, bin := range []string{"iptables", "iptables-legacy"} {
		out, err := exec.Command(bin, "-S", "OUTPUT").Output()
		if err != nil || !strings.Contains(string(out), "-P OUTPUT DROP") {
			continue // not the one gluetun's firewall is in
		}
		if exec.Command(bin, append([]string{"-C"}, rule...)...).Run() == nil {
			return nil
		}
		return exec.Command(bin, append([]string{"-A"}, rule...)...).Run()
	}
	return errors.New("gluetun's firewall was not found")
}

// probeIPs: a server's addresses to ping (IPv4, a few at most).
func probeIPs(c candidate) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range c.ips {
		if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil && ip.To4() != nil && !seen[ip.String()] && len(out) < 4 {
			seen[ip.String()] = true
			out = append(out, ip.String())
		}
	}
	return out
}

// probeServers pings every one of cands at once, count pings each, and returns them ranked, best first.
// Servers with no address to ping are left out.
func (l *launcher) probeServers(cands []candidate, count int) []probeResult {
	type res struct {
		rtts []time.Duration
		sent int
	}
	got := make([]res, len(cands))
	var wg sync.WaitGroup
	slots := make(chan struct{}, probeParallel)
	ctx, cancel := context.WithTimeout(context.Background(), probeWait+time.Duration(count)*probeGap+5*time.Second)
	defer cancel()
	l.mu.Lock()
	quiet := l.probeQuiet
	l.probeHalted = false
	l.mu.Unlock()
	if quiet { // (a round nobody asked for: rule 1, it gives way the moment anything starts to play)
		go func() {
			for ctx.Err() == nil {
				if !roundMayGoOn() {
					l.mu.Lock()
					l.probeHalted = true
					l.mu.Unlock()
					cancel()
					return
				}
				select {
				case <-ctx.Done():
				case <-time.After(roundCheck):
				}
			}
		}()
	}
	for i, c := range cands {
		for _, ip := range probeIPs(c) {
			wg.Add(1)
			go func(i int, ip string) {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				rtts, sent, err := pingIP(ctx, ip, count)
				if err != nil {
					sent = count // (no answer at all counts as all lost)
				}
				l.mu.Lock()
				got[i].rtts = append(got[i].rtts, rtts...)
				got[i].sent += sent
				l.mu.Unlock()
			}(i, ip)
		}
	}
	wg.Wait()
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.probeHalted { // cut short: its unanswered pings are not loss, so nothing of it is kept
		return nil
	}
	if l.probeFloor == nil {
		l.probeFloor, l.probeLossy = map[string]probeFloor{}, map[string]bool{}
	}
	var out []probeResult
	for i, c := range cands {
		g := got[i]
		if g.sent == 0 {
			continue
		}
		r := probeResult{Name: c.name, env: c.env}
		r.Loss = 100 * float64(g.sent-len(g.rtts)) / float64(g.sent)
		if r.Loss < 0 {
			r.Loss = 0
		}
		if len(g.rtts) == 0 {
			r.Median, r.Jitter = 999, 999
		} else {
			ms := make([]float64, len(g.rtts))
			for k, d := range g.rtts {
				ms[k] = float64(d) / float64(time.Millisecond)
			}
			sort.Float64s(ms)
			r.Median = ms[len(ms)/2]
			mean, sq := 0.0, 0.0
			for _, v := range ms {
				mean += v
			}
			mean /= float64(len(ms))
			for _, v := range ms {
				sq += (v - mean) * (v - mean)
			}
			r.Jitter = math.Sqrt(sq / float64(len(ms)))
			f := l.probeFloor[c.name]
			if f.at.IsZero() || now.Sub(f.at) > probeFloorFor || ms[0] < f.ms {
				f = probeFloor{ms: ms[0], at: now}
				l.probeFloor[c.name] = f
			}
			r.Floor, r.Busy = f.ms, math.Max(0, r.Median-f.ms)
		}
		r.lossy = r.Loss >= probeBadLoss && g.sent-len(g.rtts) >= 3 // (one or two stray pings never count)
		r.Bad = r.lossy && l.probeLossy[c.name]
		l.probeLossy[c.name] = r.lossy
		out = append(out, r)
	}
	rankProbes(out)
	return out
}

type probeFloor struct {
	ms float64
	at time.Time
}

// roundMayGoOn: an unasked ping round may go on (nothing plays); checked every roundCheck while it runs.
var roundMayGoOn = nothingPlaying

var roundCheck = time.Second

// probeRound pings every server that fits the settings (all, or only the one in use) and works out whether
// another one is clearly better than the one in use. Called by watchProgram, and from the page's button.
func (l *launcher) probeRound(all bool) {
	l.mu.Lock()
	s := l.set
	if s == nil || l.probing {
		l.mu.Unlock()
		return
	}
	l.probing = true
	quietRound, byPage := l.probeQuiet, l.probePage
	l.mu.Unlock()
	defer func() { l.mu.Lock(); l.probing = false; l.mu.Unlock() }()
	env := s.vpnEnv()
	key := pickKey(env)
	if key == "" {
		return
	}
	l.optionsNow()
	optionsMu.Lock()
	list := optionsServers[strings.ToLower(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"]))]
	optionsMu.Unlock()
	cands := candidatesFrom(list, env)
	l.mu.Lock()
	if l.probeKey != key { // other settings: what was learned about the old places no longer counts
		l.probeKey, l.probeList, l.probeAt, l.better, l.betterWhy, l.betterRuns = key, nil, time.Time{}, nil, "", 0
		l.probeFloor, l.probeLossy, l.betterGo, l.rival, l.stayText = nil, nil, false, nil, ""
	}
	l.pickSyncL(env["VPN_SERVICE_PROVIDER"], key) // (the server kept for these settings, when they were away for a while)
	inUse := ""
	if l.pick.Key == key {
		inUse = l.pick.Env
	}
	for name, at := range l.probeSkip {
		if time.Since(at) > probeSkipFor {
			delete(l.probeSkip, name)
		}
	}
	skip := map[string]bool{}
	for name := range l.probeSkip {
		skip[name] = true
	}
	l.mu.Unlock()
	if len(cands) == 0 {
		return
	}
	if !all {
		var one []candidate
		for _, c := range cands {
			if c.env == inUse {
				one = append(one, c)
			}
		}
		if len(one) == 0 {
			return
		}
		cands = one
	}
	if err := allowPings(); err != nil {
		warn("VPN server: the servers cannot be pinged: %s", plain(err))
		return
	}
	count := probeCount
	if !all {
		count = probeInUseN
	}
	began := time.Now()
	got := l.probeServers(cands, count)
	l.mu.Lock()
	halted := l.probeHalted
	l.mu.Unlock()
	if halted {
		lg.Info().Int("servers", len(cands)).Int64("ms", time.Since(began).Milliseconds()).
			Msg("background: VPN server ping round stopped: something started to play (it runs again after a quiet spell)")
		return
	}
	took, now := time.Since(began), time.Now()
	if all {
		addLoads(got, cands, env, quietRound)
	}
	l.mu.Lock()
	b := l.bookL(env["VPN_SERVICE_PROVIDER"])
	v := b.roundBy(key, got, inUse, l.pickSince(key), skip, now, all, byPage)
	if all {
		l.probeList, l.probeAt, l.probeAnswered, l.probeTook = v.list, now, v.answered, took
		b.Rounds[len(b.Rounds)-1].Took, b.Rounds[len(b.Rounds)-1].Asked = round1(took.Seconds()), !quietRound
	} else if len(v.list) == 1 { // the one in use: its line in the last full round is brought up to date
		for i := range l.probeList {
			if l.probeList[i].env == v.list[0].env {
				l.probeList[i] = v.list[0]
			}
		}
	}
	l.better, l.betterWhy, l.betterGo, l.rival, l.stayText, l.betterRuns = nil, "", false, nil, v.text, 0
	if v.better != nil {
		l.better, l.betterWhy, l.betterGo, l.betterRuns = v.better.asResult(), v.why, v.ready, aheadCount(v.better.Ahead)
	}
	if v.rival != nil {
		l.rival = v.rival.asResult()
	}
	line := fmt.Sprintf("%d of %d servers answered in %.0f s", v.answered, len(got), took.Seconds())
	if v.cur != nil {
		line += fmt.Sprintf("; %s ranks %d of %d (%.1f ms, %.0f%% of pings lost, score %.1f)", v.cur.Name, v.cur.Rank, len(v.list), v.cur.Median, v.cur.Loss, v.cur.Score)
	}
	l.mu.Unlock()
	if all { // one plain line per check: the evidence of what the checks found and why the VPN stayed or moved
		if v.answered == 0 {
			warn("VPN server check: %s; %s", line, v.text)
		} else {
			say("VPN server check: %s; %s", line, v.text)
		}
	}
	l.saveBook()
}

// betterReady: a better server is known and the stay/move rule (record.go) says to move to it at the next
// chance: it is the first choice for these settings, the one in use is losing pings, or it has been clearly
// better in enough checks and the one in use has had its day.
func (l *launcher) betterReady() bool { return l.better != nil && l.betterGo }

// switchServer moves the VPN to the better server. asked: from the page's button, which goes on even if
// something is playing (the page said what that costs). If the new server does not connect, the VPN goes
// back to the one before and the new one is left out for a while.
func (l *launcher) switchServer(asked bool) {
	l.mu.Lock()
	to, why := l.better, l.betterWhy
	if to == nil && asked && l.rival != nil { // (the page's button: the best of the record, whatever the rule says)
		to, why = l.rival, "it scores best in the record of the servers, and the move was asked for"
	}
	if l.pickBusy || l.vtBusy || to == nil || l.set == nil { // (never under a VPN test)
		l.mu.Unlock()
		return
	}
	b, s, prev, n := *to, l.set, l.pick, len(l.probeList)
	l.pickBusy = true
	l.mu.Unlock()
	defer func() { l.mu.Lock(); l.pickBusy = false; l.mu.Unlock() }()
	key := pickKey(s.vpnEnv())
	if key == "" {
		return
	}
	named := prev.Key == key && prev.Env != ""
	if !asked && s.addressLocked() && named {
		return // (a provider locked to one address: the server is changed only from the page)
	}
	if !asked && someonePlaying() {
		return
	}
	var mayStop func() bool
	if asked {
		say("VPN server: moving to %s, as asked for from the web page (anything playing stops for a few seconds): %s", b.Name, why)
	} else {
		say("VPN server: moving to %s: %s", b.Name, why)
		mayStop = quietNow // (looked at again right before the VPN is stopped: the registry may have been asked through it first)
	}
	l.playTick(true) // (what was carried so far belongs to the server being left; asked locally)
	l.mu.Lock()
	l.pickTry = b.env
	l.mu.Unlock()
	if !l.applyIf(false, mayStop) {
		say("VPN server: something started playing; the move to %s waits until nothing plays", b.Name)
		l.mu.Lock()
		l.pickTry = ""
		l.mu.Unlock()
		return
	}
	if !l.waitUp(switchWait) {
		warn("VPN server: %s did not connect; going back", b.Name)
		l.mu.Lock()
		if l.probeSkip == nil {
			l.probeSkip = map[string]time.Time{}
		}
		l.probeSkip[b.Name] = time.Now()
		l.pickTry, l.better, l.betterWhy, l.betterRuns, l.betterGo, l.rival = "", nil, "", 0, false, nil
		l.stayText = fmt.Sprintf("stays: %s did not connect within %.0f s, so the VPN went back; it is left out for an hour", b.Name, switchWait.Seconds())
		book := l.bookL(s.vpnEnv()["VPN_SERVICE_PROVIDER"])
		if c := book.Choices[key]; c != nil {
			c.note("", prev.Name, prev.Name, b.Name+" did not connect; the VPN went back")
		}
		if t := book.by[b.env]; t != nil { // (after its hour left out it must be ahead in 3 of 4 checks again)
			t.Ahead = ""
		}
		l.mu.Unlock()
		l.apply()
		l.saveBook()
		return
	}
	p := picked{Key: key, Env: b.env, Name: b.Name, Of: n, At: time.Now().UTC().Format(time.RFC3339), Median: b.Median, Loss: b.Loss}
	l.mu.Lock()
	l.pick, l.pickAt, l.pickTry, l.better, l.betterWhy, l.betterRuns, l.betterGo, l.rival = p, time.Now(), "", nil, "", 0, false, nil
	l.stayText = fmt.Sprintf("stays: it moved to %s at the last check (%s)", b.Name, why)
	l.bookL(s.vpnEnv()["VPN_SERVICE_PROVIDER"]).choose(key, b.env, b.Name, why, n, time.Now())
	l.mu.Unlock()
	os.Remove(pickFile(l.dir)) // (an older build's file: the record holds the choice now)
	l.saveBook()
	say("VPN server: now on %s (%.0f ms, %.0f%% of pings lost), the best of %d servers pinged", b.Name, b.Median, b.Loss, n)
}

// probeTick: called by watchProgram every 20 s while the VPN is up. quiet: how long nothing has played (0 while
// something plays).
func (l *launcher) probeTick(quiet time.Duration) {
	l.mu.Lock()
	s, at, last, asked := l.set, l.probeAt, l.probeInUseAt, l.probeAsked
	l.probeAsked = false
	l.mu.Unlock()
	if s == nil {
		return
	}
	// Rule 1: nothing is pinged while anything plays or records, nor until nothing has played for quietSpell:
	// the network is left to the streams, and to a viewer on its way back (incident 18; putting the rounds back
	// under playback on Dec 6 was followed by stutters again). The first round after a start waits the same
	// quiet spell (it used to run the moment nothing played, and on Dec 7 it pinged 257 servers 60 times each
	// right between two channel changes). A round not asked for stops as soon as anything starts to play
	// (probeServers). The page's button still runs a round at any time.
	if !asked && quiet < quietSpell {
		return
	}
	l.mu.Lock()
	l.probeQuiet, l.probePage = !asked, asked
	l.mu.Unlock()
	defer func() { l.mu.Lock(); l.probeQuiet, l.probePage = false, false; l.mu.Unlock() }()
	if pickKey(s.vpnEnv()) == "" {
		l.pickDrop()
		return
	}
	switch {
	case asked || at.IsZero() || time.Since(at) >= probeEvery:
		l.probeRound(true)
		l.mu.Lock()
		l.probeInUseAt = time.Now()
		l.mu.Unlock()
	case time.Since(last) >= probeInUse:
		l.probeRound(false)
		l.mu.Lock()
		l.probeInUseAt = time.Now()
		l.mu.Unlock()
	}
	l.mu.Lock()
	ready := l.betterReady()
	l.mu.Unlock()
	if ready && quiet >= probeIdle {
		l.switchServer(false)
	}
}

// pickDrop: a server is named in the settings now (or no city is): the one Coaxial chose is not used. It stays
// in the record of the servers, under the settings it was chosen for, and is used again when they come back
// (pickSyncL); gluetun is the judge of whether it still exists (dropPin).
func (l *launcher) pickDrop() {
	l.mu.Lock()
	l.pick, l.pickAt, l.pickTry, l.better, l.betterWhy, l.betterRuns, l.probeList, l.probeKey = picked{}, time.Time{}, "", nil, "", 0, nil, ""
	l.betterGo, l.rival, l.stayText = false, nil, ""
	l.mu.Unlock()
}
