package main

import (
	"testing"
	"time"
)

// A provider set to MPEG-TS, with "One connection per channel" on. A player asks for a channel as HLS once: it
// gets one playlist, asks for none of its pieces, never reloads it and goes away. That leaves a session that
// still counts as a connection to the channel for half a minute. A recorder that tuned the channel as MPEG-TS in
// that time was refused ("this channel already has a stream open"), though nobody was on the session. At the
// connection limit a session nobody has asked for in a while already makes room for another device; for a
// channel it does the same.
func TestLeftHLSSessionDoesNotRefuseAnotherDevicesTS(t *testing.T) {
	p := newTSRealProv(t, 1, 0)
	feed := rpBuild(80, 1000, 27)
	p.add("7", &rpChannel{feed: feed, lumps: rpLumps(14, 6, 12, 18, 24, 30, 36, 42, 48, 54, 60), back: 8})
	p.addHLS("7", feed, 4, 4)
	_, base := limFront(t, p.fp, "ts", "5", advanced{OnePerChannel: true})
	const player, recorder = "192.0.2.101", "192.0.2.102"
	if status, _, _, _ := tsHLSGet(t, player, base+"/live/tv/easy/7.m3u8"); status != 200 {
		t.Fatalf("the player's one HLS ask: %d", status)
	}
	// (past hlsIdle: a player still there would have reloaded a playlist of 4 s pieces three times by now)
	time.Sleep((hlsIdle + 1) * time.Second)
	rec := ask(t, base, recorder, "/live/tv/easy/7.ts")
	if rec.StatusCode != 200 {
		t.Fatalf("%d s after another device's single HLS ask of the channel, with nothing asked of that session since, the recorder's MPEG-TS tune was answered %d %q",
			int(hlsIdle)+1, rec.StatusCode, body(rec))
	}
	rec.Body.Close()
}
