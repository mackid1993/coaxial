package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Two meanings of the connections typed in, kept apart. "The account allows N" is the user's fact about the
// account (f.bought) and holds whatever stay_under_limit says; "Coaxial keeps the account under N" is the
// option (f.limit(), 0 when it is off). The refusal's wording needs the second.

// The refusal for the limit names a number only while Coaxial keeps the account under it: with stay_under_limit
// off, the number typed in is still there but nothing was refused for it (a wait for a cut stream ran out), so
// the words must not say "All 2 connections ... are in use".
func TestRefusalNamesTheNumberOnlyWhileTheLimitIsKept(t *testing.T) {
	for _, c := range []struct {
		name     string
		bought   int
		on       bool
		want, no string
	}{
		{"two, kept", 2, true, "All 2 connections your provider allows are in use", "has not closed"},
		{"one, kept", 1, true, "The one connection your provider allows is in use", "has not closed"},
		{"two, stay_under_limit off", 2, false, "has not closed", "All 2"},
		{"one, stay_under_limit off", 1, false, "has not closed", "The one connection"},
		{"none, kept", 0, true, "has not closed", "All 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &front{name: "P", base: "http://198.51.100.21:80", bought: c.bought, limitOn: c.on}
			r := f.refusal("192.0.2.41", what{"vod", "9"}, "limit")
			if r == nil || !strings.Contains(string(r.text), c.want) || strings.Contains(string(r.text), c.no) {
				t.Errorf("the refusal reads %q, want it to say %q and not %q", r.text, c.want, c.no)
			}
		})
	}
}

// A device on HLS built from MPEG-TS changes channel on an account that allows one connection, or with no
// number typed in: its old channel's builder and provider connection are let go at once (the provider would
// otherwise see two), with stay_under_limit on or off. Guards releaseFor's other side: it reads the number typed
// in, and only two or more keeps the old channel.
func TestHLSFromTSChannelChangeFreesOldOnOneConnection(t *testing.T) {
	for _, c := range []struct {
		name        string
		connections number
		a           advanced
	}{{"no number", "", advanced{}}, {"no number, stay_under_limit off", "", advanced{StayUnder: off()}},
		{"one connection", "1", advanced{}}, {"one connection, stay_under_limit off", "1", advanced{StayUnder: off()}}} {
		t.Run(c.name, func(t *testing.T) {
			p := &tsHLSProv{s: wreckBuild(11, wreckPart{secs: 34, clock: 1000}), burst: 14,
				asks: map[string]int{}, open: map[string]int{}, closed: map[string]time.Time{}}
			fp := newFakeProv(t, false, func(_ *fakeProv, w http.ResponseWriter, r *http.Request) bool {
				if !strings.HasPrefix(r.URL.Path, "/live/realU/realP/") {
					return false
				}
				p.serve(w, r)
				return true
			})
			_, base := limFront(t, fp, "ts", c.connections, c.a)
			const dev = "192.0.2.73"
			if st, _, _, _ := tsHLSGet(t, dev, base+"/live/tv/easy/7.m3u8"); st != 200 {
				t.Fatalf("channel 7 as HLS: %d", st)
			}
			if st, _, _, _ := tsHLSGet(t, dev, base+"/live/tv/easy/8.m3u8"); st != 200 {
				t.Fatalf("channel 8 as HLS: %d", st)
			}
			eventually(t, func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return p.open["7"] == 0
			}, "the old channel's provider connection closing after the change (it waits for segIdle when it is not let go)")
			p.mu.Lock()
			a7, a8 := p.asks["7"], p.asks["8"]
			p.mu.Unlock()
			if a7 != 1 || a8 != 1 {
				t.Errorf("the provider was asked for channel 7 %d times and channel 8 %d times, want once each", a7, a8)
			}
		})
	}
}
