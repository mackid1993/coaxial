package main

import (
	"strings"
	"testing"
)

// The tune line states what was delivered, as a plain line even when delivery's lead was at or under zero: Coaxial
// cannot see the player's buffer, and a player that fills one before it starts holds more than the lead.
func TestTuneLineStatesDeliveryNotAStall(t *testing.T) {
	log := captureLog(t)
	rd := &reader{who: "dev-a", id: "7", came: mono() - 31}
	tw := &tuneWatch{pid: -1, first: mono() - 5, low: 1e9}
	tw.see(clockChunk(0), rd, "p") // no video beyond the first, 5 s after it went out: 5 s behind real time
	got := log.String()
	lines := linesWith(got, "INF", "tune: dev-a was sent", "delivery's lowest lead over real time -5.0 s")
	if len(lines) != 1 || !tw.done {
		t.Fatalf("the tune line: %d, done %v; log:\n%s", len(lines), tw.done, got)
	}
	if strings.Contains(got, "WRN") || strings.Contains(got, "spinner") || strings.Contains(got, "spare") {
		t.Errorf("a low lead is not a warning nor a stall: %s", got)
	}
	if !strings.Contains(lines[0], "lowest_lead_s=-5") {
		t.Errorf("the field: %s", lines[0])
	}
}

// A whole tune in order: video by 2, 5 and 10 s, the clock's wrap, and a tune too short to have a lead (logged as 0).
func TestTuneLineThroughATune(t *testing.T) {
	log := captureLog(t)
	rd := &reader{who: "dev-b", id: "8"}
	tw := &tuneWatch{pid: -1}
	wrap := float64(int64(1)<<33) / 90000
	for _, c := range []struct{ since, clock float64 }{{0.5, wrap - 3}, {2.5, wrap - 1}, {5.5, 1}, {10.5, 4}, {31, 9}} {
		rd.came = mono() - c.since
		tw.see(clockChunk(c.clock), rd, "p")
	}
	lines := linesWith(log.String(), "INF", "tune: dev-b was sent 2.0 s of video by 2 s, 4.0 by 5 s, 7.0 by 10 s")
	if len(lines) != 1 || !strings.Contains(lines[0], "lowest_lead_s=0") {
		t.Fatalf("the tune line: %v; log:\n%s", lines, log.String())
	}
}

// The line when a reader leaves: no lead counted yet reads 0, and a channel that never got video says 0 s quiet.
func TestLeftLineWithNothingCounted(t *testing.T) {
	log := captureLog(t)
	rd := &reader{who: "dev-c", id: "9", came: mono()}
	vw := &viewWatch{pid: -1}
	vw.see(clockChunk(0), mono(), mono(), rd, "p")
	vw.left(rd, "p", 0, 0)
	lines := linesWith(log.String(), "when dev-c left channel 9")
	if len(lines) != 1 || !strings.Contains(lines[0], "lowest_lead_s=0") || !strings.Contains(lines[0], "provider_quiet_s=0") {
		t.Fatalf("the line at the end: %v; log:\n%s", lines, log.String())
	}
}

// A reader's count carries on across the clock's wrap.
func TestViewWatchAcrossTheWrap(t *testing.T) {
	captureLog(t)
	rd := &reader{who: "dev-d", id: "10", came: 1000}
	vw := &viewWatch{pid: -1}
	wrap := float64(int64(1)<<33) / 90000
	vw.see(clockChunk(wrap-2), 1000, 1000.01, rd, "p")
	vw.see(clockChunk(1), 1000.1, 1000.11, rd, "p")
	if vw.span < 2.9 || vw.span > 3.1 {
		t.Errorf("video counted across the wrap: %.2f s, want 3", vw.span)
	}
}
