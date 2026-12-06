package main

import "testing"

// What a builder leaves when the provider's stream ends (segCarry) is kept segCarryFor from the end of the stream,
// not from the last ask that got nothing: a provider that refuses the channel for good, under a player that keeps
// reloading, must not keep the old pieces and a frozen playlist going for ever. The playlist's TARGETDURATION
// carries over and never goes down.
func TestCarryIsKeptFromTheStreamsEndOnly(t *testing.T) {
	const key = "/ts carrytest 9"
	mu.Lock()
	defer func() { delete(segCarries, key); mu.Unlock() }()
	seg := &segment{seq: 100, dur: 9.5, data: make([]byte, 188)}
	first := &segmenter{key: key, ended: true, added: 3, segs: []*segment{seg}, next: 101, longest: 9.5}
	first.cut.lastPTS = 50
	first.leave()
	c := segCarries[key]
	if c == nil {
		t.Fatal("a builder whose stream ended under its players left nothing")
	}
	ended := c.at
	c.at -= 30 // (half a minute later)
	ended -= 30
	again := &segmenter{key: key, ended: true, added: 0, segs: []*segment{seg}, next: 101, longest: 4}
	again.leave() // a new builder the provider refused: it cut nothing
	if c = segCarries[key]; c == nil || c.at != ended {
		t.Fatalf("an ask that got nothing moved when the stream ended: at %v, want %v", c.at, ended)
	}
	if c.longest != 9.5 {
		t.Errorf("TARGETDURATION would go down: longest %v, want 9.5", c.longest)
	}
	if c.lastPTS != 50 {
		t.Errorf("the last frame listed was moved by a builder that cut nothing: %v", c.lastPTS)
	}
	if c.tries != 1 {
		t.Errorf("tries %d after one refused ask, want 1", c.tries)
	}
	c.at = mono() - segCarryFor - 1
	if carried(key) != nil {
		t.Errorf("what was left is still carried %v after the stream ended", segCarryFor)
	}
}
