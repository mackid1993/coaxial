// Starting a dead tunnel again. gluetun checks its tunnel by itself (a ping every minute, a name look-up and
// an encrypted connection every 5 minutes) and, as its image is set, stops and starts the tunnel when a check
// fails, whatever plays: a name server that hiccups for a minute cut every stream that was running fine.
// Coaxial starts gluetun with that switched off (HEALTH_RESTART_VPN=off, gluetunEnv) and decides here, by rule
// 1: a tunnel that carries video is working, whatever a check says, and is never stopped.
//
// The VPN is started again only when all of this holds, looked at right before it is done:
//
//   - the health check has called it down without a break for mendAfter (mendFirst for a tunnel that is made
//     but has not been up since its program was started: nothing can play through it yet);
//   - the proxy part answers, and says no video reached a player in the last mendQuiet (no answer: not known,
//     and the VPN is left alone). A VPN program that has not been up since it was started has no proxy part
//     (the launcher starts it once the VPN is up): nothing can play, and nobody is asked;
//   - no VPN test, server move, update or change of settings is in progress;
//   - the last time was long enough ago (mendGaps).
//
// It is done the mildest way: gluetun's control page is told to stop and start the VPN, which is what gluetun's
// own restart does. Its program, firewall and name server stay, and so does the proxy part. Where Coaxial
// cannot use the control page (it was set otherwise in the container's environment), the launcher stops and
// starts the VPN program itself, behind the same look. A user who sets HEALTH_RESTART_VPN to on under vpn.extra
// gets gluetun's own restart back, and Coaxial does none of its own.
package main

import (
	"encoding/json"
	"strings"
	"time"
)

// (variables for the tests)
var (
	// mendAfter: how long the health check must have called a VPN down that was up before. gluetun's own
	// checks have already tried for 55 to 120 s by the time they report. 90 s more is longer than the minute
	// between gluetun's pings: a check that failed for another reason than the tunnel (a name not found) is
	// cleared by the next ping that passes, and must not count as a dead tunnel.
	mendAfter = 90 * time.Second
	// mendFirst: the same for a tunnel that is made (its interface is there) but has not been up since its
	// program was started: a server that does not answer, picked at the start, or a first check that failed.
	// gluetun tried again after 6 s. Nothing plays through a tunnel that was never up, so there is less to wait
	// for. A VPN still connecting (OpenVPN, which makes its interface last) is not cut short by this.
	mendFirst = 30 * time.Second
	// mendQuiet: no video must have reached a player for this long (as stillDown).
	mendQuiet = 30 * time.Second
	// mendGaps: the least time between one restart and the next: after the first, after the second, and from
	// then on. Never a loop: a tunnel that will not come up is tried every 5 minutes.
	mendGaps = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute}
	// mendReset: after the VPN has been up this long, the next trouble starts at the first gap again.
	mendReset = 10 * time.Minute
	// mendRetry: the wait between two tries to tell gluetun to start the VPN it was told to stop.
	mendRetry = 2 * time.Second
)

// tunnelMade: the VPN's interface is there (a variable for the tests).
var tunnelMade = func() bool { return tunnelLink() != 0 }

// mending: what watchProgram remembers between its looks.
type mending struct {
	last time.Time // the last restart
	n    int       // restarts since the VPN last stayed up for mendReset
	upAt time.Time // since when the VPN has been up (zero while it is down)
	said string    // why it was last left alone (each reason is logged once per spell)
}

// sawUp: a look found the VPN up.
func (m *mending) sawUp() {
	if m.upAt.IsZero() {
		m.upAt = time.Now()
	}
	if m.n > 0 && time.Since(m.upAt) >= mendReset {
		m.n = 0
	}
	m.said = ""
}

// gap: the least time since the last restart before the next.
func (m *mending) gap() time.Duration {
	if m.n == 0 {
		return 0
	}
	return mendGaps[min(m.n, len(mendGaps))-1]
}

// leave logs, once per spell and reason, why a VPN called down is left alone.
func (m *mending) leave(why string, down time.Duration) {
	if m.said != why {
		m.said = why
		warn("VPN: the VPN reads as down (for %d s) but %s: left alone", int(down.Seconds()), why)
	}
}

// restartsItself: gluetun was started with its own restart on a failed check left on (set so under vpn.extra).
func restartsItself(env []string) bool {
	on := true // (gluetun's own default, where the variable is not set at all)
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "HEALTH_RESTART_VPN="); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "off", "no", "false", "disabled", "0":
				on = false
			default:
				on = true
			}
		}
	}
	return on
}

// videoLook: what the proxy part says about video. answered: it did; moved: video reached a player in the last d.
func videoLook(d time.Duration) (answered, moved bool) {
	var in struct {
		Video *float64 `json:"video_s"`
	}
	data, ok := askProxy("/playing", 8*time.Second)
	if !ok || json.Unmarshal(data, &in) != nil || in.Video == nil {
		return false, false
	}
	return true, *in.Video >= 0 && *in.Video < d.Seconds()
}

// mayMend: the look right before a restart: the same VPN program, still called down, nothing else in progress,
// the proxy part answering and no video in the last mendQuiet. why: what stands in the way ("" for the first two).
func (l *launcher) mayMend(c *child) (ok bool, why string) {
	l.mu.Lock()
	same, busy := l.vpn == c && !l.vpnUp, l.vtBusy || l.pickBusy
	// A VPN program that has not been up since it was started has no proxy part: the launcher stops the proxy
	// part before it starts a VPN program and starts it only once that VPN is up (applyIf, startProxy). Nothing
	// can play, and nobody is there to answer the look below.
	bare := same && !c.ever && l.proxy == nil
	l.mu.Unlock()
	if !same || busy {
		return false, ""
	}
	if bare {
		return true, ""
	}
	switch answered, moved := videoLook(mendQuiet); {
	case !answered:
		return false, "the proxy part does not answer, so what plays is not known"
	case moved:
		return false, "video is still flowing"
	}
	return true, ""
}

// mend: the VPN has been called down for this long (watchProgram, at each of its looks while it is). It is
// started again if everything at the top of this file holds.
func (l *launcher) mend(m *mending, down time.Duration) {
	m.upAt = time.Time{}
	if nativeVPN { // (the built-in WireGuard has no check that restarts it, and no such control page)
		return
	}
	l.mu.Lock()
	c, env, key, ever := l.vpn, l.vpnEnv, l.ctlKey, l.vpn != nil && l.vpn.ever
	l.mu.Unlock()
	if c == nil { // (no VPN program runs: a start that failed is tried again by retryLater)
		return
	}
	if !ever && !c.at.IsZero() { // (not up yet: counted from this program's start, not from before there was one)
		down = min(down, time.Since(c.at))
	}
	if down < mendFirst || time.Since(m.last) < m.gap() {
		return
	}
	if down < mendAfter && (ever || !tunnelMade()) {
		return
	}
	if restartsItself(env) {
		if m.said != "gluetun" {
			m.said = "gluetun"
			say("VPN: the VPN has been down for %d s; HEALTH_RESTART_VPN is on in the settings, so restarting it is left to gluetun", int(down.Seconds()))
		}
		return
	}
	if ok, why := l.mayMend(c); !ok {
		if why != "" {
			m.leave(why, down)
		}
		return
	}
	next := mendGaps[min(m.n+1, len(mendGaps))-1]
	if key == "" {
		// The control page is not Coaxial's to use: the launcher stops and starts the VPN program, behind the
		// same look (taken again once the launcher is free).
		say("VPN: the VPN has been down for %d s and no video is moving: starting the VPN program again (gluetun's control page is not Coaxial's to use); the next try not before %s", int(down.Seconds()), next)
		if l.applyIf(true, func() bool { ok, _ := l.mayMend(c); return ok }) {
			m.last, m.n, m.said = time.Now(), m.n+1, ""
		} else {
			say("VPN: the VPN came up, or carries video again, before it was stopped; left as it is")
		}
		return
	}
	if !l.work.TryLock() { // (a change of settings or an update is being applied: looked at again next time)
		return
	}
	if ok, _ := l.mayMend(c); !ok { // (the look right before acting)
		l.work.Unlock()
		return
	}
	say("VPN: the VPN has been down for %d s and no video is moving: restarting it; the next try not before %s", int(down.Seconds()), next)
	m.last, m.n, m.said = time.Now(), m.n+1, ""
	stopped, err := l.askGluetun("PUT", "/v1/vpn/status", `{"status":"stopped"}`)
	halted := err == nil // (the VPN was stopped here: nothing plays through it now)
	if err == nil {
		var started string
		for try := 0; try < 3; try++ { // (stopped by this: it must not be left so)
			if started, err = l.askGluetun("PUT", "/v1/vpn/status", `{"status":"running"}`); err == nil {
				break
			}
			time.Sleep(mendRetry)
		}
		if err == nil {
			l.work.Unlock()
			say("VPN: gluetun was told to stop the VPN (it answered: %s) and to start it (it answered: %s)", stopped, started)
			return
		}
	}
	l.work.Unlock()
	// gluetun's control page did not do it (it does not answer, or not as it did): the VPN program is stopped
	// and started instead. Nothing played a moment ago, and this may have left the VPN stopped.
	warn("VPN: gluetun's control page could not restart the VPN (%s); starting the VPN program again", plain(err))
	l.applyIf(true, func() bool {
		if !halted { // (the tunnel was not stopped: the whole look again, video included)
			ok, _ := l.mayMend(c)
			return ok
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.vpn == c && !l.vpnUp
	})
}
