// What the launcher asks the proxy part for the web interface: which providers answer, and what is playing.
// Asked over a socket inside the container, never on the network.
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// namesCount, namesAt: how many channel names are known for a provider, and when they were fetched (for the
// page; both called with the lock held).
func namesCount(port string) int {
	if n := channelNames[port]; n != nil {
		return len(n.names)
	}
	return 0
}

func namesAt(port string) string {
	if n := channelNames[port]; n != nil && n.saved > 0 {
		return time.Unix(n.saved, 0).UTC().Format(time.RFC3339)
	}
	return ""
}

func insideStatus(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/names-refresh": // the button on a provider's card: fetch its channel names now. It contacts the provider, and the page has said so, with a warning if something is playing: the user decides
		port := r.URL.Query().Get("port")
		mu.Lock()
		f := fronts[port]
		mu.Unlock()
		switch {
		case f == nil:
			answer(w, 404, "", "no such provider\n")
		default:
			asked := time.Now().Unix()
			select {
			case <-fetchNames(port):
			case <-time.After(100 * time.Second):
			}
			mu.Lock()
			n := channelNames[port]
			got, count := n != nil && n.saved >= asked, namesCount(port)
			mu.Unlock()
			if !got {
				answer(w, 502, "", "not fetched\n")
				return
			}
			lg.Info().Str("provider", f.name).Int("channels", count).Msgf("channel names for %s were fetched again, asked for on the page: %d channels", f.name, count)
			answer(w, 200, "application/json", fmt.Sprintf(`{"channels":%d}`, count))
		}
	case "/vpn-test/start": // the Test VPN page, after the user agreed to what it does (vpntest.go)
		if why, ok := vtStart(r.URL.Query().Get("port"), r.URL.Query().Get("channel")); !ok {
			answer(w, 409, "text/plain; charset=utf-8", why)
		} else {
			answer(w, 200, "application/json", `{"ok":true}`)
		}
	case "/vpn-test/state":
		data, _ := json.Marshal(vtState())
		answer(w, 200, "application/json", string(data))
	case "/healthz":
		mu.Lock()
		n := len(fronts)
		mu.Unlock()
		if n == 0 {
			answer(w, 200, "", "no provider is running\n")
		} else {
			answer(w, 200, "", "ok\n")
		}
	case "/status":
		data, _ := json.Marshal(statusData())
		answer(w, 200, "application/json", string(data))
	case "/vpn-changed": // the launcher saw the VPN come back up: the address may be new (see locked_to_address)
		mu.Lock()
		vpnChanged = mono()
		lastIP = ""                 // (the next look-up starts from the new address: one change starts one wait)
		delete(keptValues, "where") // (the address shown was the old tunnel's: the launcher hands over the new one, see addressHanded)
		locked := false
		for _, f := range fronts {
			locked = locked || f.locked
		}
		mu.Unlock()
		if locked {
			say("the VPN reconnected; providers that lock an account to one address get new streams after a short wait")
		}
		answer(w, 200, "", "ok\n")
	case "/exit-address": // the launcher: where the VPN comes out, as the VPN program recorded it, or that it has no such record (see addressHanded)
		q := r.URL.Query()
		age, _ := strconv.ParseFloat(q.Get("age"), 64)
		addressHanded(q.Get("v"), q.Get("own") != "", age, q.Get("up") != "")
		answer(w, 200, "", "ok\n")
	case "/log-level": // the log detail was changed in the web interface: applied at once, nothing restarts
		if to := r.URL.Query().Get("to"); validLogLevel(to) {
			setLogLevel(to)
			answer(w, 200, "", "ok\n")
		} else {
			answer(w, 400, "", "")
		}
	case "/playing": // what plays, and nothing else (see playingNow)
		video := -1.0 // (seconds since video last reached a player; -1: none since the start)
		if at := videoAt.Load(); at > 0 {
			video = time.Since(time.Unix(0, at)).Seconds()
		}
		data, _ := json.Marshal(map[string]any{"playing": playingNow(), "video_s": video, "quiet_s": quietFor()})
		answer(w, 200, "application/json", string(data))
	case "/carried": // what was handed to players since the launcher last asked (carried.go)
		data, _ := json.Marshal(carriedTake())
		answer(w, 200, "application/json", string(data))
	default:
		answer(w, 404, "", "")
	}
}

// statusData: the same facts the status page shows. Nothing here waits long: what is not known yet is
// asked for in the background and is there the next time.
func statusData() map[string]any {
	// The exit address and the ping. The address is the VPN program's own record, handed over by the launcher,
	// wherever there is one; else Coaxial's own look-up through the tunnel. That look-up and the ping (three
	// small packets into the tunnel) are made only when nothing plays and nothing has for quietSpell (rule 1,
	// see whereAmI): until then the page shows the last answers, with their age.
	go whereAmI()
	lastPing(false)
	var ports []string
	mu.Lock()
	for port := range fronts {
		ports = append(ports, port)
	}
	mu.Unlock()
	sort.Slice(ports, func(i, j int) bool { return atoi(ports[i]) < atoi(ports[j]) })
	accts := map[string]map[string]any{}
	for _, port := range ports {
		mu.Lock()
		st := accounts[port]
		fresh := st == nil || (st.good == nil && st.last == nil)
		mu.Unlock()
		wait := time.Duration(0)
		if fresh { // the first look waits a moment for the provider's answer
			wait = 1500 * time.Millisecond
		}
		accts[port] = account(port, wait)
	}
	mu.Lock()
	defer mu.Unlock()
	now := mono()
	for k, t := range hlsSeen {
		if now-t > 30 {
			delete(hlsSeen, k)
		}
	}
	provs, playing, nameOf := []any{}, []any{}, map[string]string{}
	for _, port := range ports {
		f := fronts[port]
		nameOf[port] = f.name
		open := 0
		for _, c := range channels {
			if c.provider == f.base && strings.HasPrefix(c.key, "/ts ") {
				open++
			}
		}
		for k := range hlsSeen {
			if strings.HasPrefix(k, port+"/") {
				open++
			}
		}
		a := accts[port]
		up := a != nil && a["answer"] == 200 && pyStr(a["auth"]) != "0"
		// No account answer yet (the account is not read while anything plays, and may not have been read since
		// the start), but a channel of this provider is playing: it is sending video, so it is up.
		if !up && open > 0 && (a == nil || a["answer"] != 200) {
			up = true
		}
		// A provider answering what goes through it (a movie or an episode, a catch-up, the apps' own
		// requests) is up too, with no account read: that read waits while anything plays, on any provider.
		if !up && (a == nil || a["answer"] != 200) && serving(f.name) {
			up = true
		}
		// (never read, and nothing heard from it: not checked yet, which is not down)
		unchecked := !up && a == nil
		provs = append(provs, map[string]any{"name": f.name, "port": atoi(port), "up": up, "unchecked": unchecked, "live_tv": f.mode, "channels_open": open,
			"connections_missing": f.bought == 0, // (no number typed in: the limit is not kept, the page says so)
			"names":               namesCount(port), "names_at": namesAt(port)})
	}
	row := func(who, id, port, kind string, seconds float64, written int64) {
		name := ""
		if n := channelNames[port]; n != nil {
			name = n.names[id]
		}
		playing = append(playing, map[string]any{"device": who, "channel_id": id, "channel_name": name, "provider": nameOf[port],
			"format": kind, "seconds": int64(math.Max(0, seconds)), "mb_sent": math.Round(float64(written)/1048576*10) / 10})
	}
	for _, c := range channels {
		for rd := range c.readers {
			row(rd.who, rd.id, rd.port, rd.kind, now-rd.came, rd.written.Load())
		}
	}
	for _, h := range hlsRows {
		if now-h.last <= h.keep() {
			row(h.who, h.id, h.port, h.format(), h.last-h.first, h.bytes)
		}
	}
	for who, fl := range films { // movies and episodes, while they play and a minute after (see playingNow)
		if fl.item == "" || fl.open <= 0 && now-fl.last > 60 {
			continue
		}
		kind, id, _ := strings.Cut(fl.item, "/")
		label := "Movie"
		if kind == "series" {
			label = "Episode"
		}
		playing = append(playing, map[string]any{"device": who, "channel_id": id, "channel_name": label, "provider": nameOf[fl.port],
			"format": "VOD", "seconds": int64(math.Max(0, now-fl.first)), "mb_sent": math.Round(float64(fl.bytes)/1048576*10) / 10})
	}
	sort.Slice(playing, func(i, j int) bool {
		a, b := playing[i].(map[string]any), playing[j].(map[string]any)
		return a["device"].(string)+a["channel_id"].(string) < b["device"].(string)+b["channel_id"].(string)
	})
	asks := statusDataAsks()
	// address_from: "vpn" (the VPN program's own record) or "lookup" (Coaxial's own look-up); address_age_s and
	// ping_age_s: how many seconds ago each was learned (the page says so when it is not fresh).
	out := map[string]any{"providers": provs, "playing": playing, "hls_asks": asks, "city": "", "country": "", "ip": "", "network": "", "ping_ms": 0,
		"address_from": "", "address_age_s": 0, "ping_age_s": 0}
	if k := keptValues["where"]; k != nil && k.value != nil {
		out["city"], out["country"] = pyStr(orEmpty(field(k.value, "city"))), pyStr(orEmpty(field(k.value, "country")))
		out["ip"] = pyStr(orEmpty(field(k.value, "ip")))
		out["network"] = pyStr(orEmpty(field(k.value, "org")))
		out["region"] = pyStr(orEmpty(field(k.value, "region")))
		out["address_from"], out["address_age_s"] = map[bool]string{true: "vpn", false: "lookup"}[whereHanded], int64(math.Max(0, now-k.at))
	}
	if k := keptValues["ping"]; k != nil && k.value != nil {
		if ms, ok := k.value.(float64); ok {
			out["ping_ms"], out["ping_age_s"] = int(math.Round(ms)), int64(math.Max(0, now-k.at))
		}
	}
	return out
}

// films: devices sent a film, an episode or catch-up through the pass-through: how many such answers are under
// way, and when the last one ended. A player often asks for a film in parts, one after another.
type film struct {
	open  int
	last  float64
	item  string  // the movie or episode last asked for ("movie/123", "series/456"); "" when not known
	port  string  // its provider's port
	first float64 // when that one was first asked for
	bytes int64   // sent of it so far
}

// filmAsked notes the movie or episode (item, from classify) device who asked for on the provider at port. (A
// player asks for one in many parts; another item starts the count again.)
func filmAsked(who, port, item string) {
	mu.Lock()
	defer mu.Unlock()
	f := films[who]
	if f == nil {
		f = &film{}
		films[who] = f
	}
	if f.item != item || f.port != port {
		f.item, f.port, f.first, f.bytes = item, port, mono(), 0
	}
	// (not f.last: only video sent counts as playing, see watching; a film refused with a 404 does not)
}

// filmSent adds n bytes sent of device who's film.
func filmSent(who string, n int64) {
	mu.Lock()
	defer mu.Unlock()
	if f := films[who]; f != nil && f.item != "" {
		f.bytes += n
	}
}

var films = map[string]*film{}

// hlsAsks: players that asked a provider set to MPEG-TS for a live channel as HLS on their own, by address (mu).
// A player Coaxial sent to a channel's HLS because the provider answers that channel with HLS (tsIsHLS) is not
// one of them. The status page shows each one in a banner for a day after its last such ask: the player is set
// to the wrong format, and saying so beats a channel that plays badly with nobody knowing why.
type hlsAsk struct {
	channel, port string
	at            float64   // mono() of the last ask
	wall          time.Time // the same, for the page
}

var hlsAsks = map[string]*hlsAsk{}

const hlsAskKept = 24 * 3600.0

// noteHLSAsk: device who asked provider f for the live channel at uri (…/<n>.m3u8) as HLS.
func noteHLSAsk(f *front, who, uri string) {
	if isLoop(who) {
		return
	}
	u, _, _ := strings.Cut(uri, "?")
	key, id := channelKey("/ts", f.base, strings.TrimSuffix(u, ".m3u8")), channelID(strings.TrimSuffix(u, ".m3u8"))
	mu.Lock()
	if tsIsHLS[key] { // (sent there by Coaxial: the provider answers this channel with HLS)
		mu.Unlock()
		return
	}
	a := hlsAsks[who]
	tell := a == nil || a.channel != id || mono()-a.at >= 600
	hlsAsks[who] = &hlsAsk{channel: id, port: f.port, at: mono(), wall: time.Now()}
	mu.Unlock()
	if tell {
		lg.Warn().Str("device", who).Str("channel", id).Str("provider", f.name).
			Msgf("%s asked for channel %s as HLS; this provider is set to MPEG-TS, so set that player to MPEG-TS", who, id)
	}
}

// statusDataAsks: the players named in the status answer's hls_asks, newest first; one a day past its last ask is
// forgotten (mu held).
func statusDataAsks() []any {
	now := mono()
	nameOf := map[string]string{}
	for port, f := range fronts {
		nameOf[port] = f.name
	}
	asks := []any{}
	for who, a := range hlsAsks {
		if now-a.at > hlsAskKept {
			delete(hlsAsks, who)
			continue
		}
		name := ""
		if n := channelNames[a.port]; n != nil {
			name = n.names[a.channel]
		}
		asks = append(asks, map[string]any{"device": who, "channel_id": a.channel, "channel_name": name, "provider": nameOf[a.port],
			"at": a.wall.UTC().Format(time.RFC3339)})
	}
	sort.Slice(asks, func(i, j int) bool {
		return asks[i].(map[string]any)["at"].(string) > asks[j].(map[string]any)["at"].(string)
	})
	return asks
}

// watching notes a film answer to who; the function it returns notes its end.
func watching(who string) func() {
	mu.Lock()
	defer mu.Unlock()
	f := films[who]
	if f == nil {
		f = &film{}
		films[who] = f
	}
	f.open++
	stampPlayed(mono())
	return func() {
		mu.Lock()
		defer mu.Unlock()
		f.open, f.last = f.open-1, mono()
		stampPlayed(f.last)
	}
}

// filmRead: device who asked for a piece of a film or an episode watched as HLS (see inUse). Its playlist is
// complete and asked for once, so its pieces are all that shows it is being watched, and a server may type them
// as anything (text, or nothing at all). Without this the film counted as playing only while its playlist was
// asked for, about 30 s, and a VPN server move or an update could run under the rest of it. Each piece counts
// as a film answer that just ended (see playingNow). (mu held)
func filmRead(who string) {
	f := films[who]
	if f == nil {
		f = &film{}
		films[who] = f
	}
	f.last = mono()
	stampPlayed(f.last)
}

// playingNow: who is playing, counted as statusData counts them, without asking anyone anything. The launcher
// asks this every 20 s, day and night; /status would ask each provider for its account each time, and for its
// channel list every minute while that fails. That is for the page, while someone looks at it. A film, an
// episode or catch-up counts too (not on the page), until a minute after its last part was sent: the VPN must
// not be restarted under it for an update or a server check.
func playingNow() []any {
	mu.Lock()
	defer mu.Unlock()
	now, out := mono(), []any{}
	for who, f := range films {
		if f.open > 0 || now-f.last <= 60 {
			out = append(out, map[string]any{"device": who})
			if f.port != "" {
				lastPlayedOn[f.port] = now
			} else { // (a film of a provider not known: every provider counts as playing)
				for port := range fronts {
					lastPlayedOn[port] = now
				}
			}
		} else {
			delete(films, who)
		}
	}
	for _, c := range channels {
		for rd := range c.readers {
			out = append(out, map[string]any{"device": rd.who})
			lastPlayedOn[rd.port] = now
		}
	}
	for _, h := range hlsRows {
		if now-h.last <= h.keep() {
			out = append(out, map[string]any{"device": h.who})
			lastPlayedOn[h.port] = now
		}
	}
	if vtStreaming.Load() { // (the Test VPN page reading a channel: playing, for the launcher's timed work)
		out = append(out, map[string]any{"device": "VPN test"})
	}
	if len(out) > 0 {
		lastPlayed = now
	}
	return out
}

// lastPlayed: when something was last seen playing or recording (mu; 0: not since this start). The launcher
// looks every 20 s, the open page every 2 s.
var lastPlayed float64

// playedAt: the same, stamped where a reader, a film or an HLS row is added or removed (math.Float64bits of
// mono(); 0: not since this start). playingNow alone saw only what was there when it looked: a stream that
// started and ended between two looks left no quiet spell behind it (rule 1). One atomic store, no lock.
var playedAt atomic.Uint64

// stampPlayed: something plays, or just stopped, at mono() t (kept only if newer than what is there).
func stampPlayed(t float64) {
	for {
		old := playedAt.Load()
		if math.Float64frombits(old) >= t || playedAt.CompareAndSwap(old, math.Float64bits(t)) {
			return
		}
	}
}

// lastPlayedAt: when something last played, from either record (mu held).
func lastPlayedAt() float64 { return math.Max(lastPlayed, math.Float64frombits(playedAt.Load())) }

// quietFor: seconds since something last played, the start counted as playing (SOCKS5 traffic too, see
// tunnelQuiet). What the VPN part of a native build is told, so it sends nothing of its own through the tunnel
// either (mu not held).
func quietFor() float64 {
	mu.Lock()
	q := mono() - math.Max(lastPlayedAt(), quietFrom)
	mu.Unlock()
	if idle := socksIdle(); idle >= 0 {
		q = math.Min(q, idle-socksBusy)
	}
	return q
}

// lastPlayedOn: per provider (by port), when something of it was last seen playing (mu). A provider's account is
// read only once nothing of that provider has played for quietSpell: a login to one provider does not touch a
// stream from another, and a provider nobody watches was shown down for as long as another one played.
var lastPlayedOn = map[string]float64{}

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}
