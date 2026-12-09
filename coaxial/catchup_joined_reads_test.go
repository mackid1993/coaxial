package main

import (
	"testing"
	"time"
)

// TestFrontdoorBackToLiveFromCatchUp with the player's second read of the same catch-up file still open: a seek
// inside the file, opened before the read it replaces is closed. The two reads are one connection for the rules
// (the second joins the first, see admit). The device goes back to live. Its catch-up is let go at the provider
// before the live channel is asked for, so the provider, which counts catch-up of a channel as that channel,
// has nothing to end. Only the read that was admitted was cut: the one that had joined it was counted nowhere
// and cut by nobody, and the live channel was asked for while it was still open at the provider.
func TestBackToLiveWithTwoCatchUpReads(t *testing.T) {
	const dev = "192.0.2.146"
	p := newFdrProv(t)
	p.set(func(p *fdrProv) { p.catchUpIsChannel, p.pace = true, 30*time.Millisecond })
	_, base := limFront(t, p.own, "ts", "5", advanced{OnePerChannel: true})
	first := fdrAsk(t, "GET", base, dev, fdrCatchUp, "")
	seek := fdrAsk(t, "GET", base, dev, fdrCatchUp, "bytes=1000000-")
	if first.resp.StatusCode != 200 || seek.resp.StatusCode != 206 {
		t.Fatalf("the catch-up's two reads: %d and %d, want 200 and 206", first.resp.StatusCode, seek.resp.StatusCode)
	}
	time.Sleep(300 * time.Millisecond)
	if n := p.opened(); n != 2 {
		t.Fatalf("%d reads open at the provider before the device goes back to live, want 2 (the test's file is sent too fast)", n)
	}
	live := fdrAsk(t, "GET", base, dev, "/live/tv/easy/12.ts", "")
	if live.resp.StatusCode != 200 {
		t.Fatalf("back to live: %d %q", live.resp.StatusCode, body(live.resp))
	}
	for _, c := range []struct {
		name string
		x    *fdrReading
	}{{"the catch-up's first read", first}, {"the read that joined it", seek}} {
		if over, err := c.x.ended(2 * time.Second); !over || err == nil {
			t.Errorf("%s: ended %v, error %v; want it cut, and broken", c.name, over, err)
		}
	}
	if k := p.count(func(p *fdrProv) int { return p.kicked }); k != 0 {
		t.Errorf("the provider had to end %d read(s): a catch-up read of channel 12 was still open there when the live channel was asked for", k)
	}
	if over, _ := live.ended(300 * time.Millisecond); over {
		t.Errorf("the live channel the device went back to ended")
	}
}
