package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A 24/7 channel whose clock starts over (its next episode) is dropped, and another channel is played.
func TestVPNTestDropsAChannelWhoseClockRestarts(t *testing.T) {
	keptSecs, keptSettle := vtSeconds, vtSettle
	defer func() { vtSeconds, vtSettle = keptSecs, keptSettle }()
	vtSeconds, vtSettle = 4, 1
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/player_api.php" && r.URL.Query().Get("action") == "get_live_streams":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `[{"stream_id":7,"name":"Jumpy"},{"stream_id":8,"name":"Steady"}]`)
		case r.URL.Path == "/live/realU/realP/7.ts": // 2 s of one episode, then the next starts its clock at 0
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(vtPackets(1300, 2, 100))
			w.(http.Flusher).Flush()
			time.Sleep(500 * time.Millisecond)
			w.Write(vtPackets(0.5, 2, 100))
			w.(http.Flusher).Flush()
			time.Sleep(3 * time.Second)
		case r.URL.Path == "/live/realU/realP/8.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(vtPackets(0, 3, 150))
			w.(http.Flusher).Flush()
			for s := 0; s < 20 && r.Context().Err() == nil; s++ {
				time.Sleep(500 * time.Millisecond)
				w.Write(vtPackets(3+float64(s)*0.5, 0.5, 25))
				w.(http.Flusher).Flush()
			}
		default:
			return false
		}
		return true
	})
	f, _ := limFront(t, prov, "ts", "", advanced{})
	mu.Lock()
	keptChannels, keptRows, keptFilms := channels, hlsRows, films
	channels, hlsRows, films = map[string]*channel{}, map[string]*hlsRow{}, map[string]*film{}
	fronts[f.port] = f
	delete(lastPlayedOn, f.port)
	keptNames := channelNames[f.port]
	mu.Unlock()
	defer func() {
		mu.Lock()
		delete(fronts, f.port)
		delete(lastPlayedOn, f.port)
		channelNames[f.port] = keptNames
		channels, hlsRows, films = keptChannels, keptRows, keptFilms
		mu.Unlock()
		vtMu.Lock()
		vtNow = nil
		vtMu.Unlock()
	}()
	if why, ok := vtStart(f.port, ""); !ok {
		t.Fatalf("the test did not start: %s", why)
	}
	if !vtStreaming.Load() {
		t.Errorf("the test fetches the channel list and does not count as playing for the launcher")
	}
	var st *vtResult
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if st = vtState(); st != nil && (st.Step == "done" || st.Step == "failed" || st.Step == "stopped") {
			break
		}
	}
	if st == nil || st.Step != "done" || st.Channel != "8" {
		t.Fatalf("a test with a channel whose clock restarts: %+v; want done on the steady channel", st)
	}
	if len(st.Tried) > 0 && !strings.Contains(st.Tried[0], "clock restarted") {
		t.Errorf("the channel whose clock restarted was dropped as %q", st.Tried)
	}
	time.Sleep(100 * time.Millisecond)
	if vtStreaming.Load() {
		t.Errorf("the test ended and still counts as playing")
	}
}

// A VPN server that answers no pings cannot be tested: the test fails and says so.
func TestVPNTestFailsWhenTheServerAnswersNoPings(t *testing.T) {
	r := vtResult{LeadKnown: true, LowestLead: 6, Longest: 5, MediaMbps: 5, AvgMbps: 5.2, PeakMbps: 60, FirstVideo: 0.2,
		Ping: &vtPing{Server: "s1", Sent: 100, Loss: 100}}
	checks, verdict := vtVerdict(&r)
	if verdict != "failed" || checks[len(checks)-1].Level != "bad" || !strings.Contains(checks[len(checks)-1].Text, "cannot be tested") {
		t.Errorf("a server that answered no pings: verdict %q, %v", verdict, checks[len(checks)-1])
	}
}
