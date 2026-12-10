// The status page: what is set up, what is wrong, where the VPN comes out, and who is watching what.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func parseJSON(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	return v, d.Decode(&v)
}

func pyStr(v any) string { // str() as Python writes a JSON value
	switch v := v.(type) {
	case nil:
		return "None"
	case bool:
		return map[bool]string{true: "True", false: "False"}[v]
	case string:
		return v
	}
	return fmt.Sprint(v)
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, _ := v.Float64()
		return f != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

func esc(v any) string { // html.escape(str(v), quote=True)
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;").Replace(pyStr(v))
}

func field(v any, k string) any { m, _ := v.(map[string]any); return m[k] }

// ---- answers from outside, kept so the page is quick (failures are retried after a minute)
type keptValue struct {
	at    float64
	value any
	busy  chan struct{}
}

var keptValues = map[string]*keptValue{}

func kept(name string, keep float64, ask func(context.Context) (any, error)) any {
	mu.Lock()
	k := keptValues[name]
	if k == nil {
		k = &keptValue{at: -1e9}
		keptValues[name] = k
	}
	limit := keep
	if k.value == nil {
		limit = 60
	}
	if k.busy == nil && mono()-k.at >= limit {
		k.busy = make(chan struct{})
		go func(done chan struct{}) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			v, err := ask(ctx)
			cancel()
			if err != nil {
				v = nil
			}
			mu.Lock()
			k.at, k.value, k.busy = mono(), v, nil
			mu.Unlock()
			close(done)
		}(k.busy)
	}
	busy := k.busy
	mu.Unlock()
	if busy != nil {
		<-busy
	}
	mu.Lock()
	defer mu.Unlock()
	return k.value
}

// ---- where the VPN comes out, and the ping to its server
//
// Rule 1: while something plays, nothing but the streams goes through the tunnel. A look-up of the exit address
// is a web request through the tunnel, and a ping is three packets into it. The status page asked for both on
// its own clock (the look-up every 5 minutes, playing or not), and a tool that polled the status all evening
// had half of those look-ups land inside long silences of the live stream, two of them right before a spinner.
//
// So the address now comes from the VPN program's own record wherever that can be read: gluetun looks its
// address up once when its tunnel comes up and keeps the answer, and the launcher reads that over gluetun's
// control page inside the container and hands it over here (/exit-address). Nothing of Coaxial's goes through
// the tunnel for it. Only where there is no such record (a native build, a control page the user set up
// differently, a gluetun that does not answer the question) does Coaxial look the address up itself, and then
// only under tunnelQuiet, never at the coming up of the VPN. The ping is made whenever nothing plays (pingFree),
// at once after a start too, and never while something plays. In between, the page shows the last answer and how
// old it is.

// whereHanded: the address in keptValues["where"] is the VPN program's own record, handed over by the launcher
// (mu). While it is, Coaxial never looks the address up itself.
var whereHanded bool

// tunnelQuiet: rule 1's gate for what Coaxial itself sends through the tunnel for its pages. Nothing plays or
// records right now, and nothing has for quietSpell, the time after a start included (a restart between two
// channels is no quiet spell): the same wait as the account read's. "Nothing plays right now" alone let a
// request out between two channels of a viewer changing channel, just as the next one tuned.
func tunnelQuiet() bool {
	if len(playingNow()) > 0 {
		return false
	}
	if idle := socksIdle(); idle >= 0 && idle < socksBusy+quietSpell.Seconds() { // (SOCKS5 mode: an app's traffic is what plays)
		return false
	}
	mu.Lock()
	defer mu.Unlock()
	return mono()-math.Max(lastPlayedAt(), quietFrom) >= quietSpell.Seconds()
}

// pingFree: the status page's ping (three small packets) may go: nothing plays or records right now, an app's
// traffic is not going through the SOCKS5 proxy, and the launcher is not between channels of a viewer (a
// channel left in the last few seconds). Right after a start, with nothing playing, it goes at once.
func pingFree() bool {
	if len(playingNow()) > 0 {
		return false
	}
	if idle := socksIdle(); idle >= 0 && idle < socksBusy {
		return false
	}
	mu.Lock()
	defer mu.Unlock()
	return lastPlayedAt() == 0 || mono()-lastPlayedAt() >= pingAfterPlay
}

// pingAfterPlay: seconds after something last played before the page's ping goes again (a viewer changing
// channel is between two channels for about this long).
var pingAfterPlay = 10.0

// whereKnown: the exit address last learned (nil: not known), asking nobody.
func whereKnown() any {
	mu.Lock()
	defer mu.Unlock()
	if k := keptValues["where"]; k != nil {
		return k.value
	}
	return nil
}

// whereAmI: what the internet sees, for the pages. It is the VPN program's record when the launcher handed
// one over. Otherwise Coaxial's own look-up, made again when the last is 5 minutes old (a minute, while
// nothing is known), and never unless tunnelQuiet: however old the answer, a page that asks while something
// plays gets the last one.
func whereAmI() any {
	mu.Lock()
	handed := whereHanded
	mu.Unlock()
	if handed || !tunnelQuiet() {
		return whereKnown()
	}
	return kept("where", 300, lookUpAddress)
}

// lookUpAddress: Coaxial's own look-up of the exit address: one small web request through the VPN (certificate
// checked). Its one caller, whereAmI, has looked at tunnelQuiet.
func lookUpAddress(ctx context.Context) (any, error) {
	r, err := fetch(ctx, "https://ipinfo.io/json", agentOf("curl/8"), opts{verify: true, wait: headerWait,
		ask: &askLog{kind: "public address look-up", background: true}})
	if err != nil {
		return nil, err
	}
	data, err := readAll(r, 1<<20, 6)
	if err != nil || r.StatusCode != 200 {
		return nil, err
	}
	v, err := parseJSON(data)
	if ip := pyStr(field(v, "ip")); err == nil && truthy(field(v, "ip")) {
		sawAddress(ip)
	}
	return v, err
}

// addressHanded: the launcher's word about the exit address (/exit-address), sent when the VPN came up and
// when this part was started.
//
//	record  the address as the VPN program recorded it ({"ip","city","region","country","org"}), or as this
//	        part's own look-up found it before a restart of this part (own, learned age seconds ago); "" when
//	        the launcher has none
//	cameUp  the VPN just came up: what was known may be another tunnel's
//
// With no record, nothing is looked up here, not even when the VPN has just come up: a viewer back after a
// reconnect met that look-up, and a tunnel that came up four times in 3 s made four (rule 1). The address stays
// not known until tunnelQuiet lets whereAmI look it up.
func addressHanded(record string, own bool, age float64, cameUp bool) {
	v, err := parseJSON([]byte(record))
	known := record != "" && err == nil && truthy(field(v, "ip"))
	mu.Lock()
	switch {
	case known && own:
		whereHanded = false
		if k := keptValues["where"]; k == nil || k.value == nil {
			keptValues["where"] = &keptValue{at: mono() - math.Max(0, age), value: v}
		}
	case known:
		whereHanded = true
		keptValues["where"] = &keptValue{at: mono(), value: v}
	default:
		whereHanded = false
		if cameUp {
			delete(keptValues, "where")
		}
	}
	mu.Unlock()
	if known && !own {
		sawAddress(pyStr(field(v, "ip")))
	}
}

// pingVPN: how the ping is made (a variable for the tests).
var pingVPN = vpnPing

// lastPing: the round trip to the VPN server for the pages, in ms, and how many seconds ago it was measured.
// It is measured again when the last is 30 s old, whenever nothing plays (pingFree; the packets go into the
// tunnel); wait: the caller waits for a measurement that is under way.
func lastPing(wait bool) (ms, age float64, ok bool) {
	if pingFree() {
		ask := func() {
			kept("ping", 30, func(context.Context) (any, error) {
				if ms, ok := pingVPN(); ok {
					return ms, nil
				}
				return nil, errors.New("no answer")
			})
		}
		if wait {
			ask()
		} else {
			go ask()
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if k := keptValues["ping"]; k != nil {
		if ms, ok = k.value.(float64); ok {
			age = mono() - k.at
		}
	}
	return ms, age, ok
}

// ago: an age in plain words, for the pages.
func ago(seconds float64) string {
	switch {
	case seconds < 90:
		return "a moment ago"
	case seconds < 5400:
		return fmt.Sprintf("%d minutes ago", int(seconds/60+0.5))
	}
	return fmt.Sprintf("%d hours ago", int(seconds/3600+0.5))
}

var lastIP string // the public address last seen (mu; "" after the launcher said the VPN came back up)

// sawAddress: the public address the status page's look-up found. Another one than the last seen means the
// VPN came out somewhere else (see locked_to_address).
func sawAddress(ip string) {
	mu.Lock()
	defer mu.Unlock()
	if was := lastIP; was != "" && was != ip {
		vpnChanged = mono()
		say("the VPN's public address changed")
	}
	lastIP = ip
}

// ---- the provider's account page, asked of the provider with its own login: at most every 15 s while the
// page is viewed; after failures 2, 4, 8... at most 15 minutes apart; the last good answer shown with its age.
// It is only shown: the connection limit is the number the user typed in (see limit), never this.
type accountState struct {
	good, last map[string]any
	at, tried  float64
	fails      int
	task       chan struct{}
}

var accounts = map[string]*accountState{}

// accountEvery: seconds between two reads of a provider's account for the status page.
var accountEvery = 1800.0

func playerAPI(ctx context.Context, port, extra string) (int, []byte, error) {
	f := fronts[port]
	if f == nil {
		return 0, nil, &refused{status: 502}
	}
	u := fmt.Sprintf("%s/player_api.php?username=%s&password=%s%s", f.base, url.QueryEscape(f.user), url.QueryEscape(f.pass), extra)
	ask := func() (int, []byte, error) {
		r, err := fetch(ctx, u, f.agent(agentOf("")), opts{guardAll: true, wait: headerWait,
			ask: &askLog{kind: apiKind(extra), provider: f.name, background: true}})
		if err != nil {
			return 0, nil, err
		}
		data, err := readAll(r, 64<<20, headerWait)
		return r.StatusCode, data, err
	}
	status, data, err := ask()
	if err != nil || status == 502 { // most often a name lookup that failed for a moment
		time.Sleep(500 * time.Millisecond)
		status, data, err = ask()
	}
	return status, data, err
}

// apiKind: what a background player_api request is, for its log line.
// quietFrom: when the quiet spell after a start begins: the start itself (mono() starts at 1e6). A variable for
// the tests.
var quietFrom = 1e6

func apiKind(extra string) string {
	if strings.Contains(extra, "action=get_live_streams") {
		return "provider channel-name list for the status page"
	}
	return "provider account read for the status page"
}

func account(port string, wait time.Duration) map[string]any {
	// Each read is a login to the provider. It is made at most once every accountEvery seconds, and never while
	// anything plays or records, on any provider (rule 1): a provider sees a run of logins during a stream as
	// abuse, and the stream pays. The page shows the last answer, with its age, in between; a provider not read
	// yet is shown as not checked, not as down.
	busy := len(playingNow()) > 0
	mu.Lock()
	st := accounts[port]
	if st == nil {
		st = &accountState{tried: -1e9}
		accounts[port] = st
	}
	every := accountEvery
	if st.fails > 0 {
		every = math.Min(60*math.Pow(2, float64(st.fails)), accountEvery)
	}
	// "Nothing plays right now" is not enough for a read that is due again: a viewer between two channels, or
	// one whose player dropped out and is on its way back, found the login made just as it tuned. Such a read
	// waits until nothing has played for quietSpell, as the launcher's timed work does. The first read after
	// a start waits too (a restart between two channels is no quiet spell): until then the page shows the
	// provider as not checked, or up while it serves video.
	quiet := mono()-math.Max(lastPlayedAt(), quietFrom) >= quietSpell.Seconds()
	if !busy && quiet && st.task == nil && mono()-st.tried >= every {
		st.tried, st.task = mono(), make(chan struct{})
		go func(done chan struct{}) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var value map[string]any
			if status, data, err := playerAPI(ctx, port, ""); err == nil && status != 200 {
				value = map[string]any{"answer": status}
			} else if err == nil {
				if v, err := parseJSON(data); err == nil {
					info := field(v, "user_info")
					value = map[string]any{"answer": 200, "status": field(info, "status"), "auth": field(info, "auth"),
						"exp": field(info, "exp_date"), "used": field(info, "active_cons"), "max": field(info, "max_connections")}
				}
			}
			mu.Lock()
			if value != nil && value["answer"] == 200 {
				st.good, st.at, st.fails, st.last = value, mono(), 0, nil
			} else {
				st.fails, st.last = st.fails+1, value
			}
			st.task = nil
			mu.Unlock()
			close(done)
		}(st.task)
	}
	task := st.task
	mu.Unlock()
	if task != nil { // an answer is on its way: wait a little for it
		select {
		case <-task:
		case <-time.After(wait):
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if st.good != nil {
		a := map[string]any{"age": mono() - st.at}
		for k, v := range st.good {
			a[k] = v
		}
		return a
	}
	return st.last
}

// ---- channel names for the table. A provider's live list (one login and the whole list) is fetched at most
// once a day, and only after nothing has played or recorded for an hour; or when the button on the provider's
// card asks, which says first that it contacts the provider. The names are kept in a file, so a start does not
// lose them, and the page itself never makes a provider hand over its list.
type nameList struct {
	at    float64 // when a fetch was last tried (0: never)
	saved int64   // when the names were fetched, in seconds since 1970 (0: never)
	names map[string]string
	busy  bool
}

var (
	channelNames = map[string]*nameList{}
	namesFile    string             // where the names are kept between starts ("": nowhere)
	namesFD      *os.File           // the same file, handed over open by the launcher (nil: none; see namesOpen)
	namesIdle    = 3600.0           // seconds with nothing playing before a fetch nobody asked for (a variable for the tests)
	namesEvery   = int64(24 * 3600) // seconds between two such fetches for one provider
	namesLook    = time.Minute      // how often namesLoop looks
)

// namesW: one write of the names file at a time (it is emptied, then written).
var namesW sync.Mutex

// savedNames: one provider's names in the file, under its port. The provider's name is kept beside them: a
// port given to another provider does not show the old one's channels.
type savedNames struct {
	Provider string            `json:"provider"`
	Saved    int64             `json:"saved"`
	Names    map[string]string `json:"names"`
}

// fetchNames fetches one provider's channel names now, unless a fetch is already running. The caller has
// decided that it may: nothing here looks at what is playing.
func fetchNames(port string) chan struct{} {
	done := make(chan struct{})
	mu.Lock()
	n := channelNames[port]
	if n == nil {
		n = &nameList{}
		channelNames[port] = n
	}
	if n.busy {
		mu.Unlock()
		close(done)
		return done
	}
	n.busy = true
	mu.Unlock()
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		got := map[string]string{}
		if status, data, err := playerAPI(ctx, port, "&action=get_live_streams"); err == nil && status == 200 {
			var list []struct {
				ID   json.RawMessage `json:"stream_id"`
				Name string          `json:"name"`
			}
			json.Unmarshal(data, &list)
			for _, s := range list {
				got[strings.Trim(string(s.ID), `"`)] = s.Name
			}
		}
		mu.Lock()
		n.at, n.busy = mono(), false
		if len(got) > 0 {
			n.names, n.saved = got, time.Now().Unix() // (a new map each time: one handed out is never changed)
		}
		mu.Unlock()
		if len(got) > 0 {
			saveNames()
			lg.Debug().Int("channels", len(got)).Msg("background: a provider's channel names were fetched for the status page")
		} else {
			lg.Warn().Msg("a provider's channel names could not be fetched; the status page shows the names it had")
		}
	}()
	return done
}

func saveNames() {
	if namesFile == "" && namesFD == nil {
		return
	}
	out := map[string]savedNames{}
	mu.Lock()
	for port, n := range channelNames {
		if f := fronts[port]; f != nil && len(n.names) > 0 {
			out[port] = savedNames{f.name, n.saved, n.names}
		}
	}
	mu.Unlock()
	if namesFD != nil { // (written in place through the open file: the folder may be closed to this part)
		data, _ := json.MarshalIndent(out, "", "  ")
		namesW.Lock()
		err := namesFD.Truncate(0)
		if err == nil {
			_, err = namesFD.WriteAt(append(data, '\n'), 0)
		}
		namesW.Unlock()
		if err != nil {
			lg.Warn().Msgf("the channel names could not be kept in their file (%v): the next start will not have them", err)
		}
		return
	}
	if writeWhole(namesFile, out) == nil {
		return
	}
	// The proxy part has no privileges and cannot make a new file in the settings folder (writeWhole makes one
	// beside the old). The launcher made this file for it (namesHome): it is written where it is.
	data, _ := json.MarshalIndent(out, "", "  ")
	if err := os.WriteFile(namesFile, append(data, '\n'), 0o644); err != nil {
		lg.Warn().Msgf("the channel names could not be kept in their file (%v): the next start will not have them", err)
	}
}

// loadNames: the names kept by the run before, for the providers that are still the same.
func loadNames() {
	var data []byte
	var err error
	switch {
	case namesFD != nil:
		data, err = io.ReadAll(io.NewSectionReader(namesFD, 0, 64<<20))
	case namesFile != "":
		data, err = os.ReadFile(namesFile)
	default:
		return
	}
	if err != nil {
		return
	}
	var in map[string]savedNames
	if json.Unmarshal(data, &in) != nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	for port, s := range in {
		if f := fronts[port]; f != nil && f.name == s.Provider && len(s.Names) > 0 {
			channelNames[port] = &nameList{saved: s.Saved, names: s.Names}
		}
	}
}

// namesDue: a provider whose names are a day old or were never fetched, if any (now: seconds since 1970). One
// that could not be fetched is left alone for namesIdle seconds.
func namesDue(now int64) string {
	mu.Lock()
	defer mu.Unlock()
	var ports []string
	for port := range fronts {
		ports = append(ports, port)
	}
	sort.Strings(ports)
	for _, port := range ports {
		n := channelNames[port]
		if n == nil {
			return port
		}
		if !n.busy && now-n.saved >= namesEvery && (n.at == 0 || mono()-n.at >= namesIdle) {
			return port
		}
	}
	return ""
}

// namesLoop fetches the names that are due, one provider at a look, and only once nothing has played or
// recorded for namesIdle seconds (an hour). A start counts as "something just played": a channel that was
// playing when the program was started again is on its way back.
func namesLoop(stop <-chan struct{}) {
	quiet := mono()
	t := time.NewTicker(namesLook)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		if len(playingNow()) > 0 {
			quiet = mono()
			continue
		}
		if mono()-quiet < namesIdle {
			continue
		}
		if port := namesDue(time.Now().Unix()); port != "" {
			<-fetchNames(port)
		}
	}
}

const style = `
:root{--bg:#f5f6f8;--card:#fff;--ink:#16181d;--soft:#5b6270;--line:#e6e8ee;--chip:#eef0f5;--good:#12805c;--goodbg:#e7f6ef;
--bad:#c0362c;--badbg:#fdecea;--warn:#8a5a00;--warnbg:#fff4d6;--link:#2457d6;--shadow:0 1px 2px rgba(16,24,40,.06),0 4px 16px rgba(16,24,40,.06)}
@media (prefers-color-scheme:dark){:root{--bg:#0f1115;--card:#181b22;--ink:#eceef2;--soft:#9aa3b2;--line:#272b35;--chip:#232733;
--good:#4ad295;--goodbg:#11281f;--bad:#ff8a80;--badbg:#2b1614;--warn:#ffcf66;--warnbg:#2a2210;--link:#8ab0ff;--shadow:0 1px 2px rgba(0,0,0,.4)}}
*{box-sizing:border-box}html{-webkit-text-size-adjust:100%}
body{margin:0;background:var(--bg);color:var(--ink);font:17px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif}
main{max-width:860px;margin:0 auto;padding:28px 18px 48px}
header{display:flex;align-items:center;gap:12px;margin:0 0 18px}
header .dot{width:14px;height:14px;border-radius:50%;background:var(--good);box-shadow:0 0 0 5px var(--goodbg)}
header.down .dot{background:var(--bad);box-shadow:0 0 0 5px var(--badbg)}
h1{font-size:24px;letter-spacing:-.01em;margin:0;font-weight:700}
h2{font-size:13px;letter-spacing:.08em;text-transform:uppercase;color:var(--soft);margin:0 0 12px;font-weight:700}
.card{background:var(--card);border:1px solid var(--line);border-radius:14px;padding:20px 22px;margin:14px 0;box-shadow:var(--shadow)}
.banner{border:0;font-size:20px;font-weight:700;display:flex;gap:12px;align-items:flex-start}
.banner small{display:block;font-size:16px;font-weight:500;margin-top:2px}
.good{background:var(--goodbg);color:var(--good)}.bad{background:var(--badbg);color:var(--bad)}.warn{background:var(--warnbg);color:var(--warn)}
.bad ul,.warn ul{font-size:16px;font-weight:500;margin:8px 0 0;padding-left:20px}
.pair{display:grid;grid-template-columns:max-content 1fr;gap:6px 18px;margin:0}
.pair dt{color:var(--soft)}.pair dd{margin:0;font-weight:600}
.provider{border-top:1px solid var(--line);padding:16px 0}.provider:first-of-type{border-top:0;padding-top:2px}.provider:last-of-type{padding-bottom:2px}
.provider .top{display:flex;flex-wrap:wrap;align-items:center;gap:8px 10px;margin-bottom:8px}
.provider .name{font-size:19px;font-weight:700;margin-right:4px}
.pill{display:inline-block;font-size:13px;font-weight:700;padding:3px 10px;border-radius:999px;background:var(--chip);color:var(--soft);white-space:nowrap}
.pill.good{background:var(--goodbg);color:var(--good)}.pill.bad{background:var(--badbg);color:var(--bad)}.pill.warn{background:var(--warnbg);color:var(--warn)}
code{font:14.5px/1.4 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;background:var(--chip);padding:3px 8px;border-radius:7px;word-break:break-all}
.facts{display:flex;flex-wrap:wrap;gap:6px 22px;color:var(--soft);font-size:15.5px;margin-top:8px}.facts b{color:var(--ink);font-weight:600}
p{margin:10px 0 0}.note{color:var(--soft);font-size:15px}ul{margin:8px 0 0;padding-left:20px}li{margin:7px 0}
a{color:var(--link);text-decoration:none}a:hover{text-decoration:underline}
footer{color:var(--soft);font-size:14px;text-align:center;margin-top:22px}
`

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func statusPage(w http.ResponseWriter, r *http.Request) {
	host := "this-machine"
	if r.Host != "" {
		host = r.Host
		if i := strings.LastIndexByte(host, ':'); i >= 0 {
			host = host[:i]
		}
	}
	info := startNotes // what was found in the settings file at this start
	var problems []string
	ps, _ := field(info, "problems").([]any)
	for _, p := range ps {
		problems = append(problems, pyStr(p))
	}
	var good, skipped []any
	provs, _ := field(info, "providers").([]any)
	provName := map[string]string{} // port -> NAME, for the table
	for _, p := range provs {
		if truthy(field(p, "ok")) {
			good = append(good, p)
			provName[pyStr(field(p, "port"))] = pyStr(field(p, "name"))
		} else {
			skipped = append(skipped, p)
		}
	}
	working := len(problems) == 0 && len(good) > 0

	var where any
	accts := make([]map[string]any, len(good))
	var ping, pingAge float64
	var pinged bool
	var wg sync.WaitGroup
	wg.Add(len(good))
	wg.Add(2)
	// (Neither goes through the tunnel while anything plays or within the quiet spell after: rule 1, see whereAmI.)
	go func() { defer wg.Done(); where = whereAmI() }()
	go func() { defer wg.Done(); ping, pingAge, pinged = lastPing(true) }()
	for i, p := range good {
		go func() { defer wg.Done(); accts[i] = account(pyStr(field(p, "port")), 6*time.Second) }()
	}
	wg.Wait()

	var o strings.Builder
	add := func(f string, a ...any) { fmt.Fprintf(&o, f, a...) }
	add(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">`)
	add(`<meta name="color-scheme" content="light dark"><meta http-equiv="refresh" content="30"><title>Coaxial status</title><style>%s</style></head><body><main>`, style)
	add(`<header class="%s"><span class="dot"></span><h1>Coaxial status</h1></header>`, map[bool]string{true: "", false: "down"}[working])
	if working {
		add(`<div class="card banner good"><div>&#9989;</div><div>The proxy is working.<small>%d provider%s loaded.</small></div></div>`, len(good), plural(len(good), " is", "s are"))
	} else {
		add(`<div class="card banner bad"><div>&#10060;</div><div>The proxy is NOT working yet.<ul>`)
		for _, p := range problems {
			add(`<li>%s</li>`, esc(p))
		}
		if len(problems) == 0 && len(good) == 0 {
			add(`<li>No provider is set up. Add one on the settings page (the web page port, 8195 unless you changed it).</li>`)
		}
		add(`</ul><small>After you fix it on the settings page, reload this page.</small></div></div>`)
	}
	if len(skipped) > 0 {
		add(`<div class="card warn"><h2 style="color:inherit">&#9888;&#65039; These providers were left out</h2><ul>`)
		for _, p := range skipped {
			add(`<li><b>%s</b>: %s</li>`, esc(field(p, "name")), esc(field(p, "why")))
		}
		add(`</ul><p>Fix it on the settings page (the web page port, 8195 unless you changed it).</p></div>`)
	}

	add(`<div class="card"><h2>Your VPN</h2>`)
	if truthy(field(where, "ip")) {
		var place []string
		for _, k := range []string{"city", "region", "country"} {
			if truthy(field(where, k)) {
				place = append(place, pyStr(field(where, k)))
			}
		}
		org, pl := "", ""
		if truthy(field(where, "org")) {
			org = "<dt>Network</dt><dd>" + esc(field(where, "org")) + "</dd>"
		}
		if pinged && pingAge < 90 {
			pl = fmt.Sprintf("<dt>Ping to the VPN server</dt><dd>%.0f ms</dd>", ping)
		} else if pinged {
			pl = fmt.Sprintf("<dt>Ping to the VPN server</dt><dd>%.0f ms, measured %s</dd>", ping, ago(pingAge))
		}
		add(`<dl class="pair"><dt>The internet sees you as</dt><dd>%s</dd><dt>Location</dt><dd>%s</dd>%s%s</dl>`, esc(field(where, "ip")), esc(strings.Join(place, ", ")), org, pl)
		add(`<p class="note">This should be your VPN, not your home. If you see your own town and your own internet company here, stop and check your VPN settings.</p>`)
		mu.Lock()
		handed, learned := whereHanded, 0.0
		if k := keptValues["where"]; k != nil {
			learned = mono() - k.at
		}
		mu.Unlock()
		if handed {
			add(`<p class="note">The address is the one the VPN program found when it connected, %s. The ping is measured only while nothing plays.</p>`, ago(learned))
		} else {
			add(`<p class="note">The address was looked up %s. It is looked up again only when nothing has played for a while; the ping is measured only while nothing plays.</p>`, ago(learned))
		}
	} else {
		add(`The address the internet sees is not known yet. Coaxial looks it up only when nothing has played for a while, so that nothing of its own travels beside your video.<p class="note">The VPN container still blocks all traffic when the VPN is down, so nothing leaves from your home address.</p>`)
	}
	add(`</div><div class="card"><h2>Your providers</h2>`)
	if len(good) == 0 {
		add(`None loaded.`)
	}
	for i, p := range good {
		a := accts[i]
		pill, facts := `<span class="pill warn">no answer from the provider</span>`, ""
		if a != nil && a["answer"] == 200 {
			state := ""
			if truthy(a["status"]) {
				state = pyStr(a["status"])
			}
			switch {
			case pyStr(a["auth"]) == "0":
				pill = `<span class="pill bad">login refused by the provider</span>`
			case state != "":
				pill = fmt.Sprintf(`<span class="pill %s">%s</span>`, map[bool]string{true: "good", false: "warn"}[strings.ToLower(state) == "active"], esc(state))
			default:
				pill = `<span class="pill">answered</span>`
			}
			if !truthy(a["exp"]) {
				facts += "<span>No end date</span>"
			} else if t, err := strconv.ParseFloat(strings.TrimSpace(pyStr(a["exp"])), 64); err == nil {
				facts += "<span>Expires <b>" + time.Unix(int64(t), 0).UTC().Format("2006-01-02") + "</b></span>"
			}
			if a["max"] != nil {
				used := a["used"]
				if used == nil {
					used = "?"
				}
				facts += fmt.Sprintf("<span>In use <b>%s of %s</b></span>", esc(used), esc(a["max"]))
			}
			switch age := a["age"].(float64); {
			case age < 5:
				facts += "<span>Checked <b>just now</b></span>"
			case age < 120:
				facts += fmt.Sprintf("<span>Checked <b>%d s ago</b></span>", int(age))
			default:
				facts += fmt.Sprintf("<span>Checked <b>%d min ago</b></span>", int(age/60))
			}
		} else if a != nil && truthy(a["answer"]) {
			pill = fmt.Sprintf(`<span class="pill bad">the provider answered %s</span>`, esc(a["answer"]))
		}
		if truthy(field(p, "connections_missing")) {
			pill += `<span class="pill warn">Enter how many connections you bought</span>`
		}
		add(`<div class="provider"><div class="top"><span class="name">%s</span>%s<span class="pill">%s</span></div><div>Type this into your player: <code>http://%s:%s</code></div><div class="facts">%s</div></div>`,
			esc(field(p, "name")), pill, map[bool]string{true: "MPEG-TS", false: "HLS"}[field(p, "mode") == "ts"], esc(host), esc(field(p, "port")), facts)
	}
	if len(good) > 0 {
		add(`<p class="note">In your player, add an Xtream login with that address and the player login from the settings page.</p>`)
	}
	add(`</div><div class="card"><h2>The Live TV setting</h2>Each provider has a Live TV setting on the settings page that says how your players watch its live channels.<ul><li><code>&quot;live_tv&quot;: &quot;ts&quot;</code> Your players use <b>MPEG-TS</b>. This is the format Coaxial is built and tested for. You get the provider&#39;s own stream, and everyone on a channel shares one connection to the provider. A player that asks for HLS instead is given the provider&#39;s own HLS, which the provider counts as a connection of its own.</li><li><code>&quot;live_tv&quot;: &quot;hls&quot;</code> Your players use <b>HLS</b>. HLS is unsupported: it remains for the rare provider or player that offers nothing else, and it comes as it is. Everyone on a channel shares one session at the provider, and a recorder that asks for MPEG-TS is given the same video as your players.</li></ul><p class="note">Use MPEG-TS, and set your players and your playlist manager, if you use one, to match. They have to agree.</p></div>`)

	add(`<div class="card"><h2>Playing right now</h2>%s<p class="note">Live channels, catch-up watched as HLS, and movies and episodes. Other catch-up is not counted.</p></div>`, playing(provName))
	add(`<div class="card"><h2>Still stuck?</h2>The container keeps one log. Run the command on the machine it runs on, with the name you gave the container.<ul><li><code>docker logs coaxial</code></li><li>Lines with <code>coaxial:</code> in them are this program&#39;s: every provider that was found at the start, and any that was left out and why; who is watching what, when a live channel is opened and closed, how long the provider took to send the first video, and anything that went wrong with a channel; and one <code>access</code> line for every request (never the address asked for).</li><li>Problems are <code>WRN</code> lines: every time a provider answered with an error (such as 403 or 404) or did not answer, and every live channel that got nothing from its provider for 15 s or more. Search for them with <code>docker logs coaxial 2&gt;&amp;1 | grep WRN</code>. How much is written is the Log detail setting.</li><li>The other lines are the VPN&#39;s own. They say whether the tunnel is up and where it comes out.</li></ul></div><footer>Coaxial</footer></main></body></html>`)
	w.Header().Set("Cache-Control", "no-store")
	answer(w, map[bool]int{true: 200, false: 503}[working], "text/html; charset=utf-8", o.String())
}

// playing: the Python summary line, then one table row per live reader and per HLS player.
func playing(provName map[string]string) string {
	type row struct{ who, id, port, provider, kind, since, data string }
	var rows []row
	mu.Lock()
	now := mono()
	for k, t := range hlsSeen {
		if now-t > 30 {
			delete(hlsSeen, k)
		}
	}
	hls, ts, readers, recorders := len(hlsSeen), 0, 0, 0
	for _, c := range channels {
		if strings.HasPrefix(c.key, "/ts ") {
			ts, readers = ts+1, readers+len(c.readers)
		} else {
			recorders += len(c.readers)
		}
		for rd := range c.readers {
			rows = append(rows, row{rd.who, rd.id, rd.port, c.provider, rd.kind, hms(now - rd.came), fmt.Sprintf("%.1f MB", float64(rd.written.Load())/1048576)})
		}
	}
	for _, h := range hlsRows {
		if now-h.last <= h.keep() {
			rows = append(rows, row{h.who, h.id, h.port, h.provider, h.format(), hms(h.last - h.first), "-"})
		}
	}
	for who, fl := range films { // movies and episodes (see statusData)
		if fl.item != "" && (fl.open > 0 || now-fl.last <= 60) {
			rows = append(rows, row{who, fl.item, fl.port, "", "VOD", hms(now - fl.first), fmt.Sprintf("%.1f MB", float64(fl.bytes)/1048576)})
		}
	}
	for i, x := range rows { // channel names, provider NAMEs
		if n := channelNames[x.port]; n != nil && n.names[x.id] != "" {
			rows[i].id = n.names[x.id]
		}
		if name := provName[x.port]; name != "" {
			rows[i].provider = name
		} else {
			rows[i].provider = hostOf(x.provider)
		}
	}
	mu.Unlock()
	var lines []string
	if hls > 0 {
		lines = append(lines, fmt.Sprintf("<b>%d</b> channel%s as HLS", hls, plural(hls, "", "s")))
	}
	if ts > 0 {
		lines = append(lines, fmt.Sprintf("<b>%d</b> channel%s as MPEG-TS, shared by <b>%d</b> reader%s", ts, plural(ts, "", "s"), readers, plural(readers, "", "s")))
	}
	if recorders > 0 {
		lines = append(lines, fmt.Sprintf("<b>%d</b> MPEG-TS reader%s being fed from HLS", recorders, plural(recorders, "", "s")))
	}
	if len(lines) == 0 && len(rows) == 0 {
		return "Nothing."
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].who+rows[i].id < rows[j].who+rows[j].id })
	cell := `<td style="padding:6px 10px;border-top:1px solid var(--line)">`
	t := `<table style="width:100%;border-collapse:collapse;margin-top:12px;font-size:15px"><tr style="color:var(--soft);text-align:left">` +
		`<th style="padding:6px 10px">Device</th><th style="padding:6px 10px">Channel</th><th style="padding:6px 10px">Provider</th>` +
		`<th style="padding:6px 10px">Format</th><th style="padding:6px 10px">Watching for</th><th style="padding:6px 10px">Data sent</th></tr>`
	for _, x := range rows {
		t += "<tr>"
		for _, v := range []string{x.who, x.id, x.provider, x.kind, x.since, x.data} {
			t += cell + esc(v) + "</td>"
		}
		t += "</tr>"
	}
	return strings.Join(lines, "<br>") + t + "</table>"
}
