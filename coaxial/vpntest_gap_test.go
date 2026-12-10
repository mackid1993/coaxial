package main

import (
	"io"
	"net/http"
	"testing"
	"time"
)

// A channel that goes quiet for 10 s after its first lump, as providers do between lumps, is read on through the
// gap. The 8 s the test gives a channel to answer is for the answer only: kept as the wait for data, it cut the
// channel off after the gap and reported that the provider had ended it.
func TestVPNTestReadsThroughANormalGap(t *testing.T) {
	keptSecs, keptSettle := vtSeconds, vtSettle
	defer func() { vtSeconds, vtSettle = keptSecs, keptSettle }()
	vtSeconds, vtSettle = 16, 1
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/player_api.php" && r.URL.Query().Get("action") == "get_live_streams":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `[{"stream_id":5,"name":"Gap Five"}]`)
		case r.URL.Path == "/live/realU/realP/5.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			w.Write(vtPackets(0, 12, 300)) // a 12 s lump at once...
			w.(http.Flusher).Flush()
			select { // ...then 10 s of nothing...
			case <-time.After(10 * time.Second):
			case <-r.Context().Done():
				return true
			}
			for s := 0; s < 20 && r.Context().Err() == nil; s++ { // ...then real time
				w.Write(vtPackets(12+float64(s)*0.5, 0.5, 25))
				w.(http.Flusher).Flush()
				time.Sleep(500 * time.Millisecond)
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
	var st *vtResult
	for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if st = vtState(); st != nil && (st.Step == "done" || st.Step == "failed" || st.Step == "stopped") {
			break
		}
	}
	if st == nil || st.Step != "done" || st.Elapsed < 15.5 || st.Note != "" {
		t.Fatalf("a channel with a normal 10 s gap: %+v; want read for the full 16 s with no note", st)
	}
	if st.Longest < 9.5 {
		t.Errorf("the 10 s gap was measured as %.1f s", st.Longest)
	}
}
