package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// vtPackets: n MPEG-TS packets of one stream (PID 0x100) whose clock (PCR) runs from start for dur seconds.
func vtPackets(start, dur float64, n int) []byte {
	var out []byte
	for k := 0; k < n; k++ {
		v := int64((start + dur*float64(k)/float64(n)) * 90000)
		p := make([]byte, 188)
		p[0], p[1], p[2], p[3] = 0x47, 0x01, 0x00, 0x30 // (adaptation field and payload)
		p[4], p[5] = 7, 0x10                            // (a PCR)
		p[6], p[7], p[8], p[9], p[10] = byte(v>>25), byte(v>>17), byte(v>>9), byte(v>>1), byte(v&1)<<7|0x7e
		out = append(out, p...)
	}
	return out
}

// The meter, fed second by second: a channel that keeps a 6 s lead is never behind; one that goes silent for
// 12 s falls behind real time once, by about 6 s, and counts one silence of 10 s or more.
func TestVPNTestMeter(t *testing.T) {
	kept := vtSettle
	defer func() { vtSettle = kept }()
	vtSettle = 2
	var steady vtMeter
	steady.add(0, vtPackets(0, 6, 300)) // the opening burst: 6 s of video at once
	for s := 1; s <= 30; s++ {
		steady.add(float64(s), vtPackets(5+float64(s), 1, 50))
	}
	var r vtResult
	steady.fill(&r, 30)
	if !r.LeadKnown || r.Behind != 0 || r.LowestLead < 4 || r.Longest > 1.5 {
		t.Errorf("a steady channel: lead known %v, behind %d, lowest lead %.1f s, longest silence %.1f s; want never behind, about 6 s ahead",
			r.LeadKnown, r.Behind, r.LowestLead, r.Longest)
	}
	if r.MediaMbps <= 0 || r.FirstVideo != 0 {
		t.Errorf("a steady channel: media rate %.2f Mbit/s, first video %.1f s", r.MediaMbps, r.FirstVideo)
	}
	var stall vtMeter
	stall.add(0, vtPackets(0, 6, 300))
	media := 6.0
	for s := 1; s <= 40; s++ {
		if s > 10 && s < 23 { // nothing for 12 s
			continue
		}
		stall.add(float64(s), vtPackets(media, 1, 50))
		media++
	}
	var q vtResult
	stall.fill(&q, 40)
	if q.Behind != 1 || q.BehindMost < 4 || q.Silences10 != 1 || q.Longest < 12 {
		t.Errorf("a channel silent for 12 s: behind %d time(s) by up to %.1f s, %d silences of 10 s, longest %.1f s; want once, about 6 s, 1, 12 s",
			q.Behind, q.BehindMost, q.Silences10, q.Longest)
	}
	var on vtResult // (a silence still going on when the test ends counts too)
	stall.fill(&on, 55)
	if on.Silences10 != 2 || on.Longest < 15 {
		t.Errorf("15 s more of nothing at the end: %d silences of 10 s, longest %.1f s; want 2 and 15 s", on.Silences10, on.Longest)
	}
	checks, verdict := vtVerdict(&q)
	if verdict != "poor" || checks[0].Level != "bad" || checks[1].Level == "good" {
		t.Errorf("a channel that fell behind: verdict %q, first checks %v; want poor, behind marked bad", verdict, checks[:2])
	}
	checks, verdict = vtVerdict(&r)
	if verdict == "poor" || checks[0].Level != "good" {
		t.Errorf("a steady channel: verdict %q, checks %v", verdict, checks)
	}
	// A 14 s silence the video stayed ahead through (a real run: 6.6 s ahead at the lowest) is a good result,
	// not a weak spot.
	real := vtResult{LeadKnown: true, LowestLead: 6.6, Longest: 14, Silences10: 1, MediaMbps: 0.8, AvgMbps: 1.1, PeakMbps: 13,
		FirstVideo: 0.2, Ping: &vtPing{Server: "s", Sent: 100, Median: 6, Jitter: 2.5}}
	if checks, verdict = vtVerdict(&real); verdict != "good" || checks[1].Level != "good" {
		t.Errorf("a 14 s silence the video stayed 6.6 s ahead through: verdict %q, silences %v; want good", verdict, checks[1])
	}
}

// The whole test against a stand-in provider: it fetches the live list, picks the channel on it, reads it
// through for the test's length and finishes with measurements. It does not start while a channel of that
// provider plays.
func TestVPNTestRunsAgainstTheProvider(t *testing.T) {
	keptSecs, keptSettle := vtSeconds, vtSettle
	defer func() { vtSeconds, vtSettle = keptSecs, keptSettle }()
	vtSeconds, vtSettle = 4, 1
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/player_api.php" && r.URL.Query().Get("action") == "get_live_streams":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `[{"stream_id":7,"name":"Test Seven"}]`)
		case r.URL.Path == "/live/realU/realP/7.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(vtPackets(0, 3, 150)) // 3 s at once, then real time
			w.(http.Flusher).Flush()
			for s := 0; s < 40 && r.Context().Err() == nil; s++ {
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
	keptChannels, keptRows, keptFilms := channels, hlsRows, films // (what other tests left: not this test's business)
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
	if _, ok := vtStart(f.port, ""); ok {
		t.Errorf("a second test started while one runs")
	}
	var st *vtResult
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if st = vtState(); st != nil && (st.Step == "done" || st.Step == "failed" || st.Step == "stopped") {
			break
		}
	}
	if st == nil || st.Step != "done" {
		t.Fatalf("the test ended as %+v; want done", st)
	}
	if st.Channels != 1 || st.Channel != "7" || st.ChannelName != "Test Seven" || st.MB <= 0 || st.Elapsed < 3.5 || st.Longest > 2 {
		t.Errorf("the test: %d channels, channel %q %q, %.2f MB in %.1f s, longest silence %.1f s", st.Channels, st.Channel, st.ChannelName, st.MB, st.Elapsed, st.Longest)
	}
	// A test under way gives the line up within a second when something of the provider starts playing.
	vtSeconds = 30
	if why, ok := vtStart(f.port, ""); !ok {
		t.Fatalf("the second test did not start: %s", why)
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if st = vtState(); st != nil && st.Step == "streaming" && st.MB > 0 {
			break
		}
	}
	if !vtStreaming.Load() || len(playingNow()) == 0 {
		t.Errorf("the test reads a channel and does not count as playing for the launcher (no server move or update under it)")
	}
	mu.Lock()
	ch0 := &channel{key: "/ts " + f.base + " vt 8", provider: f.base, readers: map[*reader]bool{{kind: "MPEG-TS", who: "192.0.2.8", port: f.port, id: "8"}: true}}
	channels = map[string]*channel{ch0.key: ch0}
	mu.Unlock()
	began := time.Now()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if st = vtState(); st != nil && st.Step == "stopped" {
			break
		}
	}
	if st == nil || st.Step != "stopped" || time.Since(began) > 2500*time.Millisecond {
		t.Errorf("something started playing on the provider and the test was %+v after %.1f s; want stopped within about a second", st, time.Since(began).Seconds())
	}
	mu.Lock()
	channels = map[string]*channel{}
	mu.Unlock()
	time.Sleep(200 * time.Millisecond)

	// Something of the provider plays: the test does not start.
	mu.Lock()
	lastPlayedOn[f.port] = mono()
	mu.Unlock()
	mu.Lock()
	ch := &channel{key: "/ts " + f.base + " vt 9", provider: f.base, readers: map[*reader]bool{{kind: "MPEG-TS", who: "192.0.2.9", port: f.port, id: "9"}: true}}
	channels = map[string]*channel{ch.key: ch}
	mu.Unlock()
	if why, ok := vtStart(f.port, ""); ok || !strings.Contains(why, "playing") {
		t.Errorf("a channel of the provider plays and the test started (%q)", why)
	}
}
