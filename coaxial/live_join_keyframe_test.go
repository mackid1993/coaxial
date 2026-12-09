package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

// A second device tunes to a channel a recorder is on. What it is handed to start must begin where a decoder can
// start: the program tables just before a video keyframe (keyStart's own rule). The search for that keyframe read
// only the first 2 MB of what the joiner is handed, so on a channel with more than 2 MB between keyframes the
// joiner was started on video no decoder can use, up to a whole keyframe interval of it.
//
// One stand-in provider, six channels with a recorder on each, and one joiner per channel 13 to 17 s in:
//   - four channels of high rates (20 to 33 Mbit/s) with a keyframe every 1.5 s: 3.6 to 5.8 MB between keyframes;
//   - the other half: a channel of 2 Mbit/s with a keyframe every 1.5 s, where the rule held before;
//   - a channel of an ordinary rate (about 5 Mbit/s) with a keyframe only every 10 s: 6 MB between keyframes. Its
//     joiner comes at 17 s, when the 10 s of video it is handed begin 7 s before a keyframe.
//
// Runs in about 18 s.
func TestLiveJoinerStartsAtAKeyframeWhereKeyframesAreFarApart(t *testing.T) {
	chans := []struct {
		id    string
		per   int     // packets of video per frame
		every float64 // seconds between keyframes
		burst float64 // seconds of video in the provider's opening burst
		at    float64 // when its joiner comes (0: right after the one before)
	}{
		{"91", 250, rpGOP, 14, 13.2}, {"92", 300, rpGOP, 14, 0}, {"93", 350, rpGOP, 14, 0}, {"94", 400, rpGOP, 14, 0},
		{"96", 27, rpGOP, 14, 0},
		{"95", 64, 10, 18, 17},
	}
	feeds := map[string]*rpFeed{}
	for _, c := range chans { // (built before the provider starts its clock: 370 MB of video take a moment)
		feeds[c.id] = rpBuildEvery(int(c.burst)+13, 1000, c.per, c.every)
	}
	p := newTSRealProv(t, 1, 0)
	for _, c := range chans {
		p.add(c.id, &rpChannel{feed: feeds[c.id], lumps: rpLumps(c.burst, 6, 12), back: 8})
	}
	base := rpFront(t, p, "ts", "")
	ctx, cancel := context.WithTimeout(context.Background(), time.Until(p.start.Add(17900*time.Millisecond)))
	defer cancel()
	var recorders sync.WaitGroup
	for i, c := range chans { // the recorders: they read all of it and keep none of it (the test's own memory)
		recorders.Add(1)
		go func() {
			defer recorders.Done()
			req, _ := http.NewRequestWithContext(ctx, "GET", base+"/live/tv/easy/"+c.id+".ts", nil)
			req.Header.Set("X-Dev", fmt.Sprintf("192.0.2.%d", 160+i))
			if resp, err := devClient.Do(req); err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
	}
	for i, c := range chans { // (the joiners come between the lumps at 12 and 18 s; the channels' rates are known)
		time.Sleep(time.Until(p.start.Add(secs(c.at))))
		feed := feeds[c.id]
		jctx, stop := context.WithTimeout(ctx, 500*time.Millisecond)
		j := rpRead(jctx, p, base, fmt.Sprintf("192.0.2.%d", 170+i), "/live/tv/easy/"+c.id+".ts", 0, 0)
		rpWaitAll(j)
		stop()
		data := j.bytes()
		rate, gop := float64(feed.upTo(10))/10, int(c.every*float64(feed.fps))
		between := float64(feed.frameAt[min(2*gop, len(feed.frameAt)-1)]-feed.frameAt[gop]) / 1048576
		what := fmt.Sprintf("channel %s (%.1f Mbit/s, a keyframe every %.1f s: %.1f MB apart)", c.id, rate*8/1e6, c.every, between)
		at := rpIsPart(feed.data, data[:min(len(data), 1<<20)])
		if at < 0 {
			t.Errorf("%s: what the joiner was handed (%d bytes read) is not the provider's stream", what, len(data))
			continue
		}
		frame := 0
		for frame < len(feed.frameAt) && feed.frameAt[frame] < at {
			frame++
		}
		wait := float64((gop-frame%gop)%gop) / float64(feed.fps) // video from its first byte to its first keyframe
		t.Logf("%s: the joiner starts at second %.2f of the channel's video, %.2f s before a keyframe, and read %.1f MB in half a second",
			what, float64(frame)/float64(feed.fps), wait, float64(len(data))/1048576)
		if frame == len(feed.frameAt) || feed.frameAt[frame] != at || wait != 0 {
			t.Errorf("%s: the joiner was handed %.2f s of video no decoder can start at before its first keyframe", what, wait)
		}
	}
	cancel()
	recorders.Wait()
	for _, c := range chans {
		if n := p.asked(c.id); n != 1 {
			t.Errorf("channel %s: the provider was asked %d times, want once", c.id, n)
		}
	}
}
