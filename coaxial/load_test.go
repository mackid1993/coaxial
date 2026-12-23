package main

// The published load in the stay/move rule, and the margin of an erratic server in use (record.go, load.go).

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func loaded(name string, ms, load float64) probeResult {
	p := measured(name, ms, 0)
	p.Load = load
	return p
}

// A busy server is left at the third check for one with well under half its load, inside the 2 ms tie; small
// differences, a load under loadBusy, a slower or lossier server and a load not known never move anything.
func TestLoadMovesOnlyOffABusyServer(t *testing.T) {
	lossy := measured("other", 5, 2)
	lossy.Load = 10
	for name, c := range map[string]struct {
		cur, other probeResult
		want       string
	}{
		"busy":               {loaded("cur", 5, 60), loaded("other", 5.5, 15), "[3: other]"},
		"17 against 18":      {loaded("cur", 5, 18), loaded("other", 4.5, 17), "[]"},
		"not busy":           {loaded("cur", 5, 40), loaded("other", 5, 5), "[]"},
		"busy, not half":     {loaded("cur", 5, 60), loaded("other", 5, 28), "[]"},
		"clearly slower":     {loaded("cur", 5, 60), loaded("other", 9, 15), "[]"},
		"loses pings":        {loaded("cur", 5, 60), lossy, "[]"},
		"other not known":    {loaded("cur", 5, 60), loaded("other", 5, 0), "[]"},
		"in use not known":   {loaded("cur", 5, 0), loaded("other", 5, 15), "[]"},
		"quicker, not known": {loaded("cur", 8, 0), loaded("other", 5, 0), "[3: other]"},
	} {
		r := newRecRun("cur", 48*time.Hour)
		for i := 0; i < 40; i++ {
			r.check([]probeResult{c.cur, c.other})
			if name == "busy" && r.n == 3 && !strings.Contains(r.last.text, "15% load against 60%") {
				t.Errorf("busy: the reason given: %q", r.last.text)
			}
		}
		if got := fmt.Sprint(r.moves); got != c.want {
			t.Errorf("%s: moves %s, want %s", name, got, c.want)
		}
	}
}

// One busy check, or a load read only every other check, is not enough.
func TestLoadSpikeNeverMoves(t *testing.T) {
	for name, load := range map[string]func(i int) float64{
		"one spike":   func(i int) float64 { return map[bool]float64{true: 95, false: 20}[i == 10] },
		"every other": func(i int) float64 { return map[bool]float64{true: 60, false: 0}[i%2 == 0] },
	} {
		r := newRecRun("cur", 48*time.Hour)
		for i := 0; i < 40; i++ {
			r.check([]probeResult{loaded("cur", 5, load(i)), loaded("other", 5, 15)})
		}
		if len(r.moves) != 0 {
			t.Errorf("%s: moves %v, want none", name, r.moves)
		}
	}
}

// A server in use that swings by 3 ms and is then 3 to 4.5 ms worse at every check is left: its own swing used to
// widen the margin past that. While it is only worse at every other check it stays.
func TestErraticServerInUseCanBeLeft(t *testing.T) {
	r := newRecRun("cur", 48*time.Hour)
	for i := 0; i < 32; i++ {
		ms := []float64{5, 8}[i%2]
		if i >= 12 {
			ms = []float64{8, 9.5}[i%2]
		}
		r.check([]probeResult{measured("cur", ms, 0), measured("steady", 5, 0)})
		if i == 11 && len(r.moves) != 0 {
			t.Fatalf("moves %v while it was worse at every other check only", r.moves)
		}
	}
	if len(r.moves) != 1 || !strings.HasSuffix(r.moves[0], ": steady") {
		t.Errorf("moves %v, want one, to the steady server", r.moves)
	}
}

// The load is read for the cities in the settings; an odd answer, another VPN service or something playing
// leaves every server as it was, and with something playing nothing is asked at all.
func TestLoadsRead(t *testing.T) {
	asks, answer := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks++
		if strings.HasSuffix(r.URL.Path, "/countries") {
			fmt.Fprint(w, `[{"name":"A","cities":[{"id":7,"name":"Town"}]},{"name":"B","cities":[{"id":8,"name":"Town"}]}]`)
			return
		}
		if id := r.URL.Query().Get("filters[country_city_id]"); id != "7" {
			t.Errorf("asked for city %s, want 7 only", id)
		}
		fmt.Fprint(w, answer)
	}))
	defer srv.Close()
	oldAPI, oldClient, oldMay := loadAPI, loadClient, roundMayGoOn
	defer func() { loadAPI, loadClient, roundMayGoOn = oldAPI, oldClient, oldMay }()
	loadAPI, loadClient = srv.URL, func() (*http.Client, error) { return srv.Client(), nil }
	good := `[{"hostname":"a.example","load":61,"status":"online"},{"hostname":"b.example","load":12,"status":"offline"},{"hostname":"c.example","load":900,"status":"online"}]`
	for name, c := range map[string]struct {
		service, answer string
		playing         bool
		want            []float64
		asks            int
	}{
		"read":            {"nordvpn", good, false, []float64{61, 0, 0}, 2},
		"cut short":       {"nordvpn", good[:60], false, []float64{0, 0, 0}, 2},
		"not a list":      {"nordvpn", `{"errors":1}`, false, []float64{0, 0, 0}, 2},
		"playing":         {"nordvpn", good, true, []float64{0, 0, 0}, 0},
		"another service": {"fakevpn", good, false, []float64{0, 0, 0}, 0},
	} {
		asks, answer = 0, c.answer
		roundMayGoOn = func() bool { return !c.playing }
		var got []probeResult
		var cands []candidate
		for _, n := range []string{"a", "b", "c"} {
			got = append(got, measured(n, 5, 0))
			cands = append(cands, candidate{name: n, env: "SERVER_NAMES=" + n, host: n + ".example"})
		}
		addLoads(got, cands, map[string]string{"VPN_SERVICE_PROVIDER": c.service, "SERVER_COUNTRIES": "A", "SERVER_CITIES": "Town"}, true)
		if loads := []float64{got[0].Load, got[1].Load, got[2].Load}; !reflect.DeepEqual(loads, c.want) || asks != c.asks {
			t.Errorf("%s: loads %v after %d asks, want %v after %d", name, loads, asks, c.want, c.asks)
		}
	}
}
