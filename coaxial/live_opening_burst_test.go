package main

import (
	"context"
	"testing"
	"time"
)

// TestLiveTSRealisticProbeThenPlay on a channel of a higher rate (about 12 Mbit/s, where the provider's opening
// burst of 14 s of video is 20 MB): a media server opens the channel, reads the start of it, hangs up and asks
// again a moment later to play it. The second ask is to be handed everything from the start, as the first was.
// Until a channel's rate is known (its first 8 s) what is kept of it was trimmed to ringMin, 12 MB, so the
// second ask got the last 8 s of the burst and not its 14.
func TestLiveOpeningBurstIsKeptWholeForAPlayerThatAsksAgain(t *testing.T) {
	p := newTSRealProv(t, 1, 0)
	feed := rpBuild(40, 1000, 150)
	p.add("7", &rpChannel{feed: feed, lumps: rpLumps(14, 6), back: 8})
	base := rpFront(t, p, "ts", "")
	const dev, end = "192.0.2.156", 8.0
	ctx, cancel := context.WithTimeout(context.Background(), time.Until(p.start.Add(secs(end))))
	defer cancel()
	pctx, probed := context.WithCancel(ctx)
	probe := rpRead(pctx, p, base, dev, "/live/tv/easy/7.ts", 0, 0)
	time.Sleep(2600 * time.Millisecond) // (the whole opening burst has come: 14 s of video by 1.5 s)
	probed()
	rpWaitAll(probe)
	time.Sleep(150 * time.Millisecond)
	play := rpRead(ctx, p, base, dev, "/live/tv/easy/7.ts", 0, 0)
	time.Sleep(1500 * time.Millisecond)
	play.mu.Lock()
	got := len(play.data)
	play.mu.Unlock()
	rate := float64(feed.upTo(10)) / 10
	t.Logf("the channel: %.1f Mbit/s; the opening burst: %.1f MB (14 s of video); the probe read %.1f MB; the play after it had %.1f MB = %.1f s of video 1.5 s after it asked",
		rate*8/1e6, float64(feed.upTo(14))/1048576, float64(len(probe.bytes()))/1048576, float64(got)/1048576, float64(got)/rate)
	rpWaitAll(play)
	if n := p.asked("7"); n != 1 {
		t.Errorf("a probe and the play right after it had the provider asked %d times, want once", n)
	}
	if secsOf := float64(got) / rate; secsOf < 13 {
		t.Errorf("the play after the probe was handed %.1f s of video to start, want the 14 s the reader who opened the channel was handed", secsOf)
	}
	rpExact(t, "the play after the probe", play, feed.data, 0, feed.upTo(6+14))
}

// The same channel, and a second device that tunes to it in its first seconds while the first is still on it.
// No rate is known yet, so it is handed all that is kept: now the whole opening burst from its first byte (the
// program tables and a keyframe, where any decoder can start), not the last 12 MB of it from wherever that began.
func TestLiveOpeningBurstIsHandedWholeToASecondDeviceInTheFirstSeconds(t *testing.T) {
	p := newTSRealProv(t, 1, 0)
	feed := rpBuild(40, 1000, 150)
	p.add("7", &rpChannel{feed: feed, lumps: rpLumps(14, 6), back: 8})
	base := rpFront(t, p, "ts", "")
	ctx, cancel := context.WithTimeout(context.Background(), time.Until(p.start.Add(5*time.Second)))
	defer cancel()
	first := rpRead(ctx, p, base, "192.0.2.157", "/live/tv/easy/7.ts", 0, 0)
	time.Sleep(time.Until(p.start.Add(2600 * time.Millisecond)))
	second := rpRead(ctx, p, base, "192.0.2.158", "/live/tv/easy/7.ts", 0, 0)
	rpWaitAll(first, second)
	if n := p.asked("7"); n != 1 {
		t.Errorf("two devices on one channel had the provider asked %d times, want once", n)
	}
	rpExact(t, "the device that opened the channel", first, feed.data, 0, feed.upTo(14))
	rpExact(t, "the device that tuned in 2.6 s later", second, feed.data, 0, feed.upTo(14))
}

// What is kept of a channel stays bounded while no rate is known for it, whatever the provider sends in those
// seconds: never more than ringMax and the newest read. (A channel has a rate from its 8th second on; one that
// stops sending before that is closed after liveQuiet.) Here 400 MB arrive at once.
func TestLiveChannelWithNoRateYetKeepsNoMoreThanRingMax(t *testing.T) {
	ch := &channel{key: "burst bound", provider: "burst", id: "7", readers: map[*reader]bool{}, ready: make(chan struct{}),
		asked: mono(), moved: make(chan struct{}, 1)}
	block := make([]byte, 64<<10) // (one block, handed in again and again: the test itself keeps 64 KB)
	most := 0
	mu.Lock()
	for sent := 0; sent < 400<<20; sent += len(block) {
		ch.feed(block)
		most = max(most, ch.kept)
	}
	_, measured := ch.speed(mono())
	kept, items := ch.kept, len(ch.ring)
	mu.Unlock()
	if measured {
		t.Fatalf("the channel has a rate already: this test shows nothing (it took over 8 s to hand in 400 MB)")
	}
	if most > ringMax+len(block) || kept > ringMax+len(block) || items > ringMax/len(block)+1 {
		t.Errorf("with no rate known the channel kept up to %d MB (%d MB at the end, in %d reads); at most %d MB may be kept", most>>20, kept>>20, items, ringMax>>20)
	}
}
