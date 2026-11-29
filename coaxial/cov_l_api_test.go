package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// cvlAsk: one request to a handler of the page, the status and the answer as read from its JSON.
func cvlAsk(h http.HandlerFunc, method, target, body string) (int, map[string]any, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	var got map[string]any
	json.Unmarshal(rec.Body.Bytes(), &got)
	return rec.Code, got, rec
}

// cvlSaver: a launcher that runs old (as the settings tests' put), with its VPN running.
func cvlSaver(t *testing.T, old *settings) *launcher {
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram, set: old, uiPort: 8195}
	l.file = filepath.Join(l.dir, "settings.json")
	_, l.vpnKey, _ = l.gluetunEnv(old)
	l.proxyKey = string(old.forProxy())
	l.vpn = &child{done: make(chan struct{})}
	t.Cleanup(func() {
		l.mu.Lock()
		ui := l.ui
		l.mu.Unlock()
		if ui != nil {
			ui.Close()
		}
	})
	return l
}

// cvlPage: the settings as the page sends them back, with the page's port changed to n (0: left as it is).
func cvlPage(s *settings, n int) string {
	m := s.masked()
	if n != 0 {
		m["ui"].(map[string]any)["port"] = n
	}
	data, _ := json.Marshal(m)
	return string(data)
}

// cvlKeepOptions puts the server lists read so far back at the end of the test, and forgets them for now.
func cvlKeepOptions(t *testing.T) {
	optionsMu.Lock()
	kept, key, servers := optionsKept, optionsKey, optionsServers
	optionsKept, optionsKey, optionsServers = nil, "", nil
	optionsMu.Unlock()
	t.Cleanup(func() {
		optionsMu.Lock()
		optionsKept, optionsKey, optionsServers = kept, key, servers
		optionsMu.Unlock()
	})
}

// cvlServerFiles writes gluetun's server lists (two made-up services) into dir, as gluetun keeps them.
func cvlServerFiles(t *testing.T, dir string) {
	os.MkdirAll(dir, 0o755)
	one, two := filepath.Join(dir, "fakevpn.json"), filepath.Join(dir, "othervpn.json")
	os.WriteFile(one, []byte(`{"version":1,"timestamp":1700000000,"servers":[
		{"vpn":"wireguard","country":"Aland","region":"North","city":"Port","server_name":"a2","hostname":"a2.vpn.example"},
		{"vpn":"wireguard","country":"Aland","region":"North","city":"Port","server_name":"a1","hostname":"a1.vpn.example"},
		{"vpn":"wireguard","country":"Aland","region":"South","city":"Bay","server_name":"a3","hostname":"a3.vpn.example"},
		{"vpn":"wireguard","country":"Borduria","city":"Hill","server_name":"b1"}]}`), 0o644)
	os.WriteFile(two, []byte(`{"version":1,"timestamp":1800000000,"servers":[{"vpn":"openvpn","country":"Carpania","hostname":"c1.vpn.example"}]}`), 0o644)
	manifest, _ := json.Marshal(map[string]any{"version": 1, "fakevpn": map[string]string{"filepath": one}, "othervpn": map[string]string{"filepath": two}})
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
}

// The page is served with "do not keep it", an unknown API address answers 404, a port in use is an error, and
// a page that moves to another port leaves the old one a moment later.
func TestCovLPageIsServedAndMoves(t *testing.T) {
	l := &launcher{quit: make(chan int, 4)}
	if err := l.listenUI(cvlBusyPort(t)); err == nil {
		t.Error("the page opened a port that is in use")
	}
	if l.ui != nil {
		t.Error("a page is noted as served though its port could not be opened")
	}
	first := freePort(t)
	if err := l.listenUI(first); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.ui.Close() })
	base := "http://127.0.0.1:" + strconv.Itoa(first)
	code, body, head := cvlGet(base + "/")
	if code != 200 || !strings.Contains(strings.ToLower(body), "<html") || head.Get("Cache-Control") != "no-cache" {
		t.Errorf("the page answered %d, Cache-Control %q, %d bytes; want 200, no-cache and the page", code, head.Get("Cache-Control"), len(body))
	}
	if code, body, _ := cvlGet(base + "/api/no-such-thing"); code != 404 || strings.TrimSpace(body) != `{"ok":false}` {
		t.Errorf("an unknown API address answered %d %s, want 404 and ok false", code, body)
	}
	second := freePort(t)
	if err := l.listenUI(second); err != nil {
		t.Fatal(err)
	}
	if l.uiPort != second {
		t.Errorf("the page's port is noted as %d, want %d", l.uiPort, second)
	}
	if code, _, _ := cvlGet("http://127.0.0.1:" + strconv.Itoa(second) + "/"); code != 200 {
		t.Errorf("the page answers %d on its new port", code)
	}
	time.Sleep(1500 * time.Millisecond)
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(first), time.Second); err == nil {
		conn.Close()
		t.Error("the old port is still open 1.5 s after the page moved")
	}
}

// "Refresh channel names": only by POST and for a port; the proxy part's count is handed on; a proxy part that
// does not answer is said.
func TestCovLNamesRefresh(t *testing.T) {
	l := &launcher{quit: make(chan int, 4)}
	if code, got, _ := cvlAsk(l.apiNames, "GET", "/api/provider/names?port=8095", ""); code != 405 || got["ok"] != false {
		t.Errorf("GET answered %d %v, want 405", code, got)
	}
	if code, got, _ := cvlAsk(l.apiNames, "POST", "/api/provider/names?port=first", ""); code != 400 || got["ok"] != false {
		t.Errorf("a port that is no number answered %d %v, want 400", code, got)
	}
	if code, got, _ := cvlAsk(l.apiNames, "POST", "/api/provider/names?port=8095", ""); code != 502 || got["ok"] != false ||
		got["message"] != "The provider did not hand over its channel list." {
		t.Errorf("with no proxy part: %d %v, want 502 and the reason", code, got)
	}
	asked := cvlSocket(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"channels":7}`) })
	if code, got, _ := cvlAsk(l.apiNames, "POST", "/api/provider/names?port=8095", ""); code != 200 || got["ok"] != true || got["channels"] != float64(7) {
		t.Errorf("with the proxy part answering: %d %v, want 200 and 7 channels", code, got)
	}
	if got := asked(); !reflect.DeepEqual(got, []string{"/names-refresh?port=8095"}) {
		t.Errorf("the proxy part was asked %v, want the names of port 8095", got)
	}
}

// /healthz says the first thing that is not as it should be, and "ok" only when the proxy part says so.
func TestCovLHealthz(t *testing.T) {
	l := &launcher{quit: make(chan int, 4)}
	ask := func() (int, string) {
		rec := httptest.NewRecorder()
		l.healthz(rec, httptest.NewRequest("GET", "/healthz", nil))
		return rec.Code, rec.Body.String()
	}
	check := func(what string, code int, body string) {
		t.Helper()
		if c, b := ask(); c != code || b != body {
			t.Errorf("%s: /healthz answered %d %q, want %d %q", what, c, b, code, body)
		}
	}
	check("no settings", 503, "not set up\n")
	l.set = goodSettings()
	check("no VPN program", 503, "the VPN is not up\n")
	l.vpn = &child{done: make(chan struct{})}
	check("the VPN not up yet", 503, "the VPN is not up\n")
	l.vpnUp = true
	check("no proxy part", 503, "the proxy part is not running\n")
	l.proxy = &child{done: make(chan struct{})}
	check("a proxy part that does not answer", 503, "the proxy part does not answer\n")
	answer := "ok\n"
	cvlSocket(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, answer) })
	check("all well", 200, "ok\n")
	answer = "the provider One does not answer\n"
	check("the proxy part's own trouble", 503, "the provider One does not answer\n")
}

// The settings as the page reads and saves them: what cannot be read is refused, what cannot be written is
// said, other methods are refused, and a new port for the page is opened after the save.
func TestCovLSettingsAPI(t *testing.T) {
	log := captureLog(t)
	old := pageSaved(goodSettings())
	l := cvlSaver(t, old)
	code, got, _ := cvlAsk(l.apiSettings, "GET", "/api/settings", "")
	if player, _ := got["player"].(map[string]any); code != 200 || player["user"] != "tv" || got["problem"] != nil {
		t.Errorf("GET answered %d %v, want the settings in use", code, got)
	}
	code, got, _ = cvlAsk(l.apiSettings, "PUT", "/api/settings", `{"player": nope`)
	if code != 400 || got["ok"] != false || !strings.Contains(jsonText(got["errors"]), "The settings could not be read: ") {
		t.Errorf("settings that are no JSON answered %d %v, want 400 and the reason", code, got)
	}
	code, got, rec := cvlAsk(l.apiSettings, "DELETE", "/api/settings", "")
	if code != 405 || got["ok"] != false || rec.Header().Get("Allow") != "GET, PUT" {
		t.Errorf("DELETE answered %d %v, Allow %q; want 405 and GET, PUT", code, got, rec.Header().Get("Allow"))
	}
	if l.set != old {
		t.Error("the settings in use changed without a save")
	}

	// the settings folder is gone: the save fails, and what runs keeps its settings
	l.file = filepath.Join(l.dir, "gone", "settings.json")
	code, got, _ = cvlAsk(l.apiSettings, "PUT", "/api/settings", cvlPage(old, 0))
	if code != 500 || got["ok"] != false || !strings.Contains(jsonText(got["errors"]), "The settings could not be written to the settings folder") {
		t.Errorf("a save that cannot be written answered %d %v, want 500 and the reason", code, got)
	}
	if l.set != old {
		t.Error("the settings in use changed though the save failed")
	}
	if len(linesWith(log.String(), "settings.json could not be written")) != 1 {
		t.Errorf("the log does not say the save failed:\n%s", log)
	}
	l.file = filepath.Join(l.dir, "settings.json")

	// a new port that is in use: saved, and the log says the page could not move
	busy := cvlBusyPort(t)
	code, got, _ = cvlAsk(l.apiSettings, "PUT", "/api/settings", cvlPage(old, busy))
	if code != 200 || got["ok"] != true {
		t.Fatalf("a save with another port answered %d %v", code, got)
	}
	logSoon(log, func(s string) bool { return len(linesWith(s, "could not move to port "+strconv.Itoa(busy))) > 0 })
	if len(linesWith(log.String(), "could not move to port "+strconv.Itoa(busy))) != 1 {
		t.Errorf("the log does not say the page could not move:\n%s", log)
	}
	if l.ui != nil {
		t.Error("a page is noted as served on a port that could not be opened")
	}

	// a new port that is free: the page answers there
	free := freePort(t)
	code, got, _ = cvlAsk(l.apiSettings, "PUT", "/api/settings", cvlPage(old, free))
	if code != 200 || got["ok"] != true {
		t.Fatalf("a save with another port answered %d %v", code, got)
	}
	logSoon(log, func(s string) bool { return len(linesWith(s, "WEB INTERFACE: now on port "+strconv.Itoa(free))) > 0 })
	if len(linesWith(log.String(), "WEB INTERFACE: now on port "+strconv.Itoa(free))) != 1 {
		t.Errorf("the log does not say the page moved:\n%s", log)
	}
	if code, body, _ := cvlGet("http://127.0.0.1:" + strconv.Itoa(free) + "/api/settings"); code != 200 || !strings.Contains(body, `"port":"`+strconv.Itoa(free)+`"`) && !strings.Contains(body, `"port":`+strconv.Itoa(free)) {
		t.Errorf("the page on its new port answered %d %s, want the settings with the new port", code, body)
	}
	if saved, err := loadSettings(l.file); err != nil || saved.UI.Port.String() != strconv.Itoa(free) {
		t.Errorf("settings.json does not hold the new port (%v)", err)
	}
}

// The status the page shows: with the proxy part answering, the VPN's place and what plays come from it; with
// none running, the providers are listed as set up, none of them up.
func TestCovLStatus(t *testing.T) {
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram, set: goodSettings(), pickLoaded: true}
	l.problem = "a made-up problem"
	code, got, _ := cvlAsk(l.apiStatus, "GET", "/api/status", "")
	list, _ := got["providers"].([]any)
	if code != 200 || len(list) != 2 {
		t.Fatalf("with no proxy part: %d %v, want both providers as set up", code, got)
	}
	if p, _ := list[0].(map[string]any); p["name"] != "One" || p["up"] != false || p["live_tv"] != "ts" || p["connections_missing"] != false || p["channels_open"] != float64(0) {
		t.Errorf("the first provider is shown as %v", list[0])
	}
	vpn, _ := got["vpn"].(map[string]any)
	if got["problem"] != "a made-up problem" || vpn["up"] != false || vpn["server"] == nil {
		t.Errorf("the status is %v, want the problem, the VPN down and what is known of its server", got)
	}

	cvlSocket(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"providers":[{"name":"One","up":true}],"playing":[{"title":"a film"}],"city":"Testville","country":"Testland","ip":"192.0.2.7","network":"TestNet","ping_ms":12}`)
	})
	l.vpn, l.proxy, l.vpnUp = &child{done: make(chan struct{})}, &child{done: make(chan struct{})}, true
	code, got, _ = cvlAsk(l.apiStatus, "GET", "/api/status", "")
	vpn, _ = got["vpn"].(map[string]any)
	if code != 200 || vpn["up"] != true || vpn["city"] != "Testville" || vpn["country"] != "Testland" || vpn["ip"] != "192.0.2.7" ||
		vpn["network"] != "TestNet" || vpn["ping_ms"] != float64(12) {
		t.Errorf("with the proxy part answering, the VPN is shown as %v", vpn)
	}
	if jsonText(got["providers"]) != `[{"name":"One","up":true}]` || jsonText(got["playing"]) != `[{"title":"a film"}]` {
		t.Errorf("providers %s, playing %s; want what the proxy part said", jsonText(got["providers"]), jsonText(got["playing"]))
	}
}

// The VPN choices the page offers are read from gluetun's own server lists in the settings folder.
func TestCovLServerListsFromDisk(t *testing.T) {
	cvlKeepOptions(t)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram}
	cvlServerFiles(t, filepath.Join(l.dir, "gluetun", "servers"))
	code, got, _ := cvlAsk(l.apiOptions, "GET", "/api/vpn/options", "")
	if code != 200 || jsonText(got["providers"]) != `["fakevpn","othervpn","custom"]` {
		t.Fatalf("the choices: %d %v", code, got)
	}
	for key, want := range map[string]string{
		"countries": `{"custom":[],"fakevpn":["Aland","Borduria"],"othervpn":["Carpania"]}`,
		"regions":   `{"custom":[],"fakevpn":["North","South"],"othervpn":[]}`,
		"cities":    `{"custom":[],"fakevpn":["Bay","Hill","Port"],"othervpn":[]}`,
		"updated":   `{"fakevpn":"2023-11-14T22:13:20Z","othervpn":"2027-01-15T08:00:00Z"}`,
	} {
		if jsonText(got[key]) != want {
			t.Errorf("%s: %s, want %s", key, jsonText(got[key]), want)
		}
	}
	if got["updated_at"] != "2027-01-15T08:00:00Z" { // (no service in use: the newest list)
		t.Errorf("updated_at %v, want the newest list's time", got["updated_at"])
	}

	servers := func(query string) (string, string) {
		_, got, _ := cvlAsk(l.apiServers, "GET", "/api/vpn/servers?"+query, "")
		return jsonText(got["names"]), jsonText(got["hostnames"])
	}
	if names, hosts := servers("provider=FakeVPN"); names != `["a1","a2","a3","b1"]` || hosts != `["a1.vpn.example","a2.vpn.example","a3.vpn.example"]` {
		t.Errorf("every server: %s %s", names, hosts)
	}
	if names, hosts := servers("provider=fakevpn&countries=borduria,+ALAND&regions=North"); names != `["a1","a2"]` || hosts != `["a1.vpn.example","a2.vpn.example"]` {
		t.Errorf("the servers of one region: %s %s", names, hosts)
	}
	if names, hosts := servers("provider=fakevpn&cities=Hill"); names != `["b1"]` || hosts != `[]` {
		t.Errorf("the servers of one city: %s %s", names, hosts)
	}
	if names, hosts := servers("provider=nobody"); names != `[]` || hosts != `[]` {
		t.Errorf("the servers of an unknown service: %s %s", names, hosts)
	}

	// a folder for the lists named in the extra VPN variables is the one read, and the service in use gives the time
	other := filepath.Join(t.TempDir(), "lists")
	cvlServerFiles(t, other)
	l.set = &settings{}
	l.set.parse([]byte(`{"vpn":{"service_provider":"fakevpn","type":"wireguard","extra":{"STORAGE_SERVERS_DIRECTORY_PATH":"` + other + `"}}}`))
	if got := l.serversDir(); got != other {
		t.Errorf("the lists are read from %s, want %s", got, other)
	}
	if o := l.optionsNow(); o.UpdatedAt != "2023-11-14T22:13:20Z" {
		t.Errorf("updated_at %q with fakevpn in use, want its own list's time", o.UpdatedAt)
	}
}

// Before gluetun has written its lists, its own program is asked for the services it knows and their servers.
func TestCovLServerListsFromTheProgram(t *testing.T) {
	cvlKeepOptions(t)
	prog := cvlScript(t, `if [ "$1" != "format-servers" ]; then exit 4; fi
if [ "$2" = "-help" ]; then
  echo "Usage of format-servers:"
  echo "  -fake-vpn"
  echo "    	Format the servers of this service"
  echo "  -format string"
  echo "  -output string"
  echo "  -broken"
  exit 0
fi
if [ "$2" = "-format" ] && [ "$3" = "json" ] && [ "$4" = "-fake-vpn" ]; then
  echo '[{"country":"Aland","region":"North","city":"Port","server_name":"a1","hostname":"a1.vpn.example"}]'
  exit 0
fi
exit 3`)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: program{Path: prog, Source: "builtin"}}
	o := l.optionsNow()
	if !reflect.DeepEqual(o.Providers, []string{"broken", "fake vpn", "custom"}) {
		t.Fatalf("the services offered: %v", o.Providers)
	}
	if !reflect.DeepEqual(o.Countries["fake vpn"], []string{"Aland"}) || !reflect.DeepEqual(o.Regions["fake vpn"], []string{"North"}) ||
		!reflect.DeepEqual(o.Cities["fake vpn"], []string{"Port"}) {
		t.Errorf("the places of the service: %v %v %v", o.Countries["fake vpn"], o.Regions["fake vpn"], o.Cities["fake vpn"])
	}
	if len(o.Countries["broken"]) != 0 || o.Countries["broken"] == nil || o.Countries["custom"] == nil || o.UpdatedAt != "" {
		t.Errorf("a service with no list: %v, custom: %v, updated_at %q", o.Countries["broken"], o.Countries["custom"], o.UpdatedAt)
	}
	_, got, _ := cvlAsk(l.apiServers, "GET", "/api/vpn/servers?provider=fake+vpn", "")
	if jsonText(got["names"]) != `["a1"]` || jsonText(got["hostnames"]) != `["a1.vpn.example"]` {
		t.Errorf("the servers of the service: %v", got)
	}
}

// cvlControl stands in for gluetun's control page (127.0.0.1:8000) for the length of the test. put: the status
// its PUT answers with; gets: what each GET after it answers, in turn (a number: that status; else the state).
type cvlControl struct {
	mu   sync.Mutex
	put  int
	gets []string
	seen []string // each request: method, path, key, content type, body
}

func cvlControlPage(t *testing.T) *cvlControl {
	ln, err := net.Listen("tcp", "127.0.0.1:8000")
	if err != nil {
		t.Skip("port 8000 is in use here")
	}
	c := &cvlControl{put: 200}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.seen = append(c.seen, strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("X-API-Key"), r.Header.Get("Content-Type"), string(body)}, " "))
		if r.Method == "PUT" {
			w.WriteHeader(c.put)
			io.WriteString(w, `{"outcome":"running"}`)
			return
		}
		state := "completed"
		if len(c.gets) > 0 {
			state, c.gets = c.gets[0], c.gets[1:]
		}
		if n, err := strconv.Atoi(state); err == nil {
			w.WriteHeader(n)
			return
		}
		io.WriteString(w, `{"status":"`+state+`"}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	return c
}

func (c *cvlControl) plan(put int, gets ...string) {
	c.mu.Lock()
	c.put, c.gets, c.seen = put, gets, nil
	c.mu.Unlock()
}

func (c *cvlControl) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.seen...)
}

// Asking gluetun's control page: only while the VPN runs and only with the key of this start; an answer that
// is not 200 and no answer at all are errors.
func TestCovLAskGluetun(t *testing.T) {
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram}
	want := func(what, has string) {
		t.Helper()
		if out, err := l.askGluetun("GET", "/v1/updater/status", ""); err == nil || out != "" || !strings.Contains(err.Error(), has) {
			t.Errorf("%s: %q, %v; want an error with %q", what, out, err, has)
		}
	}
	want("no VPN program", "The VPN is not running")
	l.vpn = &child{done: make(chan struct{})}
	want("a control page set otherwise", "was set up differently in the extra VPN variables")
	l.ctlKey = "made-up-key"
	if ln, err := net.Listen("tcp", "127.0.0.1:8000"); err == nil {
		ln.Close()
		want("nothing listening", "gluetun's control page does not answer")
	}
	c := cvlControlPage(t)
	c.plan(200, "500")
	want("an answer that is not 200", "gluetun's control page answered 500")
	c.plan(200)
	if out, err := l.askGluetun("PUT", "/v1/updater/status", `{"status":"running"}`); err != nil || out != "running" {
		t.Errorf("a PUT answered %q, %v; want the outcome", out, err)
	}
	if out, err := l.askGluetun("GET", "/v1/updater/status", ""); err != nil || out != "completed" {
		t.Errorf("a GET answered %q, %v; want the status", out, err)
	}
	if got := c.asked(); !reflect.DeepEqual(got, []string{`PUT /v1/updater/status made-up-key application/json {"status":"running"}`, `GET /v1/updater/status made-up-key  `}) {
		t.Errorf("the control page was asked %q", got)
	}
}

// "Refresh the server list now": refused unless POST and while the VPN does not run; when gluetun's updater
// is done, the lists are read again and their time is given.
func TestCovLRefreshServerList(t *testing.T) {
	cvlKeepOptions(t)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram}
	code, got, rec := cvlAsk(l.apiRefresh, "GET", "/api/vpn/refresh", "")
	if code != 405 || got["ok"] != false || got["message"] != "Use POST" || rec.Header().Get("Allow") != "POST" {
		t.Errorf("GET answered %d %v, Allow %q; want 405", code, got, rec.Header().Get("Allow"))
	}
	code, got, _ = cvlAsk(l.apiRefresh, "POST", "/api/vpn/refresh", "")
	if code != 200 || got["ok"] != false || got["message"] != "The VPN is not running" {
		t.Errorf("with no VPN: %d %v, want ok false and the reason", code, got)
	}
	c := cvlControlPage(t)
	l.vpn, l.ctlKey = &child{done: make(chan struct{})}, "made-up-key"

	// done at the second look, with gluetun's lists on disk
	cvlServerFiles(t, filepath.Join(l.dir, "gluetun", "servers"))
	c.plan(200, "running", "completed")
	code, got, _ = cvlAsk(l.apiRefresh, "POST", "/api/vpn/refresh", "")
	if code != 200 || got["ok"] != true || got["updated_at"] != "2027-01-15T08:00:00Z" {
		t.Errorf("a refresh that completed: %d %v, want ok and the lists' time", code, got)
	}
	if asked := c.asked(); len(asked) != 3 || asked[0] != `PUT /v1/updater/status made-up-key application/json {"status":"running"}` {
		t.Errorf("gluetun was asked %q, want one PUT to start its updater and two looks", asked)
	}
	optionsMu.Lock()
	read := len(optionsServers["fakevpn"])
	optionsMu.Unlock()
	if read != 4 {
		t.Errorf("%d servers of the service were read after the refresh, want 4", read)
	}

	// done, with no lists on disk: the ones built into the program stay
	os.Remove(filepath.Join(l.dir, "gluetun", "servers", "manifest.json"))
	optionsMu.Lock()
	optionsKept, optionsKey = &vpnOptions{Updated: map[string]string{"fakevpn": "2020-01-01T00:00:00Z"}}, "built in"
	optionsMu.Unlock()
	c.plan(200, "completed")
	code, got, _ = cvlAsk(l.apiRefresh, "POST", "/api/vpn/refresh", "")
	if code != 200 || got["ok"] != true || got["updated_at"] != "2020-01-01T00:00:00Z" {
		t.Errorf("a refresh with no lists on disk: %d %v, want ok and the built-in lists' time", code, got)
	}
}

// A refresh gluetun does not finish, or cannot do, is answered with the reason.
func TestCovLRefreshServerListFails(t *testing.T) {
	c := cvlControlPage(t)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram}
	l.vpn, l.ctlKey = &child{done: make(chan struct{})}, "made-up-key"
	post := func(r *http.Request) map[string]any {
		rec := httptest.NewRecorder()
		l.apiRefresh(rec, r)
		var got map[string]any
		json.Unmarshal(rec.Body.Bytes(), &got)
		if rec.Code != 200 || got["ok"] != false {
			t.Errorf("a refresh that failed answered %d %v, want 200 and ok false", rec.Code, got)
		}
		return got
	}
	c.plan(500)
	if got := post(httptest.NewRequest("POST", "/api/vpn/refresh", nil)); got["message"] != "gluetun's control page answered 500" {
		t.Errorf("the updater could not be started: %v", got)
	}
	c.plan(200, "401")
	if got := post(httptest.NewRequest("POST", "/api/vpn/refresh", nil)); got["message"] != "gluetun's control page answered 401" {
		t.Errorf("the look at the updater failed: %v", got)
	}
	c.plan(200, "errored")
	if got := post(httptest.NewRequest("POST", "/api/vpn/refresh", nil)); got["message"] != "gluetun could not update its server list (errored); its reason is in the container log" {
		t.Errorf("the updater failed: %v", got)
	}
	// the page went away while gluetun was still at it
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.plan(200, "running", "running")
	if got := post(httptest.NewRequest("POST", "/api/vpn/refresh", nil).WithContext(ctx)); got["message"] != "gluetun is still updating its server list; look again in a minute" {
		t.Errorf("the updater still running: %v", got)
	}
	if asked := c.asked(); len(asked) != 2 {
		t.Errorf("gluetun was asked %d times after the page went away, want the start and one look", len(asked))
	}
}

// Trying a port from the page: only by POST and for a real port; one in use here is "already" listening; a free
// one answers for 8 seconds and is then let go. (Waits those 8 seconds.)
func TestCovLPortTry(t *testing.T) {
	for _, c := range [][2]string{{"GET", "8095"}, {"POST", "first"}, {"POST", "0"}, {"POST", "65536"}, {"POST", ""}} {
		if code, got, _ := cvlAsk(apiPortTry, c[0], "/api/port/try?port="+c[1], ""); code != 400 || got["ok"] != false {
			t.Errorf("%s port=%q answered %d %v, want 400", c[0], c[1], code, got)
		}
	}
	busy := cvlBusyPort(t)
	if code, got, _ := cvlAsk(apiPortTry, "POST", "/api/port/try?port="+strconv.Itoa(busy), ""); code != 200 || got["ok"] != true || got["listening"] != "already" {
		t.Errorf("a port in use answered %d %v, want already listening", code, got)
	}
	n := freePort(t)
	t.Cleanup(endTries)
	if code, got, _ := cvlAsk(apiPortTry, "POST", "/api/port/try?port="+strconv.Itoa(n), ""); code != 200 || got["ok"] != true || got["listening"] != "for 8 seconds" {
		t.Fatalf("a free port answered %d %v, want listening for 8 seconds", code, got)
	}
	r, err := cvlClient().Get("http://127.0.0.1:" + strconv.Itoa(n) + "/")
	if err != nil {
		t.Fatalf("the port tried does not answer: %v", err)
	}
	r.Body.Close()
	if r.StatusCode != 204 || !r.Close {
		t.Errorf("the port tried answered %d (closing: %v), want 204 and the connection closed", r.StatusCode, r.Close)
	}
	time.Sleep(8300 * time.Millisecond)
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(n), time.Second); err == nil {
		conn.Close()
		t.Error("the port tried is still open after its 8 seconds")
	}
	triesMu.Lock()
	left := len(tries)
	triesMu.Unlock()
	if left != 0 {
		t.Errorf("%d tried ports are still kept after their 8 seconds", left)
	}
}
