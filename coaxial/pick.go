// Picking the VPN server. When the settings name places (countries, regions or cities) but no server,
// gluetun picks one of the matching servers at random, near or far, busy or not. So Coaxial pings every
// matching server (probe.go) and keeps the VPN on the closest healthy one. A server named in the settings
// is never overruled.
package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// picked: the server chosen, and for which settings.
type picked struct {
	Key    string  `json:"key"`
	Env    string  `json:"env"` // SERVER_NAMES=... or SERVER_HOSTNAMES=...
	Name   string  `json:"name"`
	Of     int     `json:"of"` // how many were pinged
	At     string  `json:"at"`
	Median float64 `json:"median_ms,omitempty"` // its ping when chosen
	Loss   float64 `json:"loss,omitempty"`
}

type candidate struct {
	name, env string
	ips       []string
}

func isOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "true", "yes", "1":
		return true
	}
	return false
}

// pickKey: the settings a choice of server depends on; "" when no server is to be picked (one is named,
// no city is named, or the service is the user's own config).
func pickKey(env map[string]string) string {
	service := strings.ToLower(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"]))
	if service == "" || service == "custom" || env["SERVER_NAMES"] != "" || env["SERVER_HOSTNAMES"] != "" ||
		env["SERVER_CITIES"] == "" { // only within cities: a country or a region can hold thousands of servers
		return ""
	}
	key := []string{service, strings.ToLower(env["VPN_TYPE"]), env["SERVER_COUNTRIES"], env["SERVER_REGIONS"], env["SERVER_CITIES"]}
	for _, k := range []string{"SERVER_CATEGORIES", "ISP", "SERVER_NUMBER", "OPENVPN_PROTOCOL"} { // (only when set, so
		if v := strings.TrimSpace(env[k]); v != "" { // a choice made before these counted is kept)
			key = append(key, k+"="+v)
		}
	}
	var only []string
	for k, v := range env {
		if strings.HasSuffix(k, "_ONLY") && isOn(v) {
			only = append(only, k)
		}
	}
	sort.Strings(only)
	return strings.ToLower(strings.Join(append(key, only...), "|"))
}

// slowCategory: a category some services use, in place of gluetun's flags, for a server that is slower by design
// (NordVPN's Double VPN enters in one country and leaves in another; Onion Over VPN goes through Tor).
func slowCategory(c string) bool {
	return oneOf(c, []string{"double vpn", "onion over vpn"})
}

// candidatesFrom: the service's servers that fit the settings, every one of them, each with its addresses.
// Only servers gluetun would connect to with these settings (selection.accepts, the same rule as the page's
// lists); beyond that, the kinds of server that are slower by design (secure core, Tor, free, multihop, and
// the categories of slowCategory) are left out unless the settings ask for them.
func candidatesFrom(list []serverEntry, env map[string]string) []candidate {
	sel := selectionFrom(env)
	at := map[string]int{}
	var out []candidate
	for _, s := range list {
		special := []struct {
			has bool
			key string
		}{{s.SecureCore, "SECURE_CORE_ONLY"}, {s.Tor, "TOR_ONLY"}, {s.Free, "FREE_ONLY"}, {s.MultiHop, "MULTIHOP_ONLY"}}
		ok := sel.accepts(s, true) // (only what gluetun would connect to)
		for _, f := range special {
			ok = ok && f.has == isOn(env[f.key])
		}
		for _, c := range s.Categories { // the same kinds where a service marks them only by category
			if slowCategory(c) && (len(sel.categories) == 0 || !oneOf(c, sel.categories)) {
				ok = false
			}
		}
		c := candidate{name: s.ServerName, env: "SERVER_NAMES=" + s.ServerName}
		if s.ServerName == "" {
			c = candidate{name: s.Hostname, env: "SERVER_HOSTNAMES=" + s.Hostname}
		}
		if !ok || c.name == "" || strings.ContainsAny(c.name, ",\n") {
			continue
		}
		if i, seen := at[c.env]; seen { // one entry per server, with every address gluetun may use for it
			out[i].ips = append(out[i].ips, s.IPs...)
			continue
		}
		c.ips = append([]string(nil), s.IPs...)
		at[c.env] = len(out)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func pickFile(dir string) string { return filepath.Join(dir, "gluetun", "pick.json") }

// pickOverride: the server to name to gluetun for this start of the VPN ("" for none). (l.work held)
func (l *launcher) pickOverride(s *settings) string {
	key := pickKey(s.vpnEnv())
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.pickLoaded {
		l.pickLoaded = true
		data, _ := os.ReadFile(pickFile(l.dir))
		json.Unmarshal(data, &l.pick)
	}
	switch {
	case key == "":
		return ""
	case l.pickTry != "":
		return l.pickTry
	case l.pick.Key == key && (strings.HasPrefix(l.pick.Env, "SERVER_NAMES=") || strings.HasPrefix(l.pick.Env, "SERVER_HOSTNAMES=")):
		return l.pick.Env
	}
	return ""
}

// someonePlaying: the last look before the VPN is stopped by itself (a server move, an update). Only a proxy
// part that answers and says nothing plays lets it go on. One that does not answer (stopped, being started again
// after a crash, too busy) may have viewers and recordings on their way back to it, and watchProgram's own look
// already counts it as something playing (nothingPlaying): the move or update waits for the next quiet spell.
func someonePlaying() bool { return !nothingPlaying() }

// quietNow: the look a stop nobody asked for takes right before it stops the VPN while the VPN is up (applyIf's
// mayStop for a server move or an update): the proxy part answers, nothing plays, and no video reached a player in
// the last 30 s. A proxy part that does not answer counts as playing, as for someonePlaying.
func quietNow() bool {
	var in struct {
		Playing []any
		Video   *float64 `json:"video_s"`
	}
	data, ok := askProxy("/playing", 8*time.Second)
	return ok && json.Unmarshal(data, &in) == nil && len(in.Playing) == 0 && (in.Video == nil || *in.Video < 0 || *in.Video >= 30)
}

// dropChoice: the VPN has not connected for 2 minutes on the server chosen (watchProgram): the choice is dropped
// and gluetun picks for itself. If, by the time the VPN would be stopped, it came up or carries video again (a
// wait for another change, such as the proxy part being started again, can come first), the choice is kept.
func (l *launcher) dropChoice() bool {
	warn("VPN server: the VPN has not connected for 2 minutes on the server chosen; letting gluetun choose")
	l.mu.Lock()
	prev, prevTry := l.pick, l.pickTry
	l.pick, l.pickTry = picked{}, ""
	l.mu.Unlock()
	os.Remove(pickFile(l.dir))
	if l.applyIf(false, l.stillDown) {
		return true
	}
	l.mu.Lock()
	if l.pick == (picked{}) && l.pickTry == "" {
		l.pick, l.pickTry = prev, prevTry
	}
	l.mu.Unlock()
	if prev.Env != "" {
		writeWhole(pickFile(l.dir), prev)
	}
	say("VPN server: the VPN came up, or carries video again, before it was stopped; the server chosen is kept")
	return false
}

func (l *launcher) waitUp(d time.Duration) bool {
	for end := time.Now().Add(d); time.Now().Before(end); {
		time.Sleep(time.Second)
		l.mu.Lock()
		up := l.vpn != nil && l.vpn.ever && l.vpnUp
		l.mu.Unlock()
		if up {
			return true
		}
	}
	return false
}

// pickStatus: for the status page. possible: the settings leave the server to Coaxial.
func (l *launcher) pickStatus() map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.set == nil {
		return nil
	}
	env := l.set.vpnEnv()
	key := pickKey(env)
	possible, why := key != "", ""
	switch service := strings.ToLower(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"])); {
	case possible:
	case service == "" || service == "custom":
		return nil
	case env["SERVER_NAMES"] != "" || env["SERVER_HOSTNAMES"] != "":
		why = "named" // a server is named in the settings: it is used as it is
	default:
		why = "city" // no city is picked
	}
	st := map[string]any{"name": "", "at": "", "switching": l.pickBusy, "checking": l.probing || l.probeAsked,
		"possible": possible, "why_not": why, "locked": l.set.addressLocked(), "count": len(l.probeList)}
	if l.pick.Key == key && l.pick.Env != "" {
		st["name"], st["at"] = l.pick.Name, l.pick.At
	}
	if !l.probeAt.IsZero() && l.probeKey == key {
		st["checked_at"] = l.probeAt.UTC().Format(time.RFC3339)
		var cur *probeResult
		for i, p := range l.probeList {
			if p.env == l.pick.Env {
				st["now"], cur = p, &l.probeList[i]
			}
		}
		if len(l.probeList) > 0 {
			st["best"] = l.probeList[0].Name
			if asGood(cur, &l.probeList[0]) { // (as good as the top one: no other server is shown as better)
				st["best"] = cur.Name
			}
		}
	}
	if l.better != nil {
		st["better"] = map[string]any{"name": l.better.Name, "why": l.betterWhy, "median_ms": l.better.Median, "ready": l.betterReady()}
	}
	if l.pickBusy && l.better != nil {
		st["to"] = l.better.Name
	}
	return st
}

// apiPick: "check the servers now", from the page. Pinging cuts nothing, so it only asks for a round now;
// it answers at once and the round shows on the status page.
func (l *launcher) apiPick(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeJSON(w, 405, map[string]any{"ok": false})
		return
	}
	l.mu.Lock()
	s := l.set
	l.mu.Unlock()
	if s == nil || pickKey(s.vpnEnv()) == "" {
		writeJSON(w, 200, map[string]any{"ok": false, "message": "Pick a city and leave both server boxes empty. Then Coaxial can choose the server."})
		return
	}
	l.mu.Lock()
	if l.vtBusy {
		l.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": false, "message": "A VPN test is running. Check the servers when it has finished."})
		return
	}
	l.probeAsked = true
	l.mu.Unlock()
	go l.probeTick(0)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// apiSwitch: "switch now", from the page: moves to the better server even if something is playing.
func (l *launcher) apiSwitch(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeJSON(w, 405, map[string]any{"ok": false})
		return
	}
	l.mu.Lock()
	better, busy, testing := l.better, l.pickBusy, l.vtBusy
	l.mu.Unlock()
	switch {
	case testing:
		writeJSON(w, 200, map[string]any{"ok": false, "message": "A VPN test is running. Move when it has finished."})
	case busy:
		writeJSON(w, 200, map[string]any{"ok": true, "message": "Already moving to another server."})
	case better == nil:
		writeJSON(w, 200, map[string]any{"ok": false, "message": "There is no better server to move to right now."})
	default:
		go l.switchServer(true)
		writeJSON(w, 200, map[string]any{"ok": true})
	}
}
