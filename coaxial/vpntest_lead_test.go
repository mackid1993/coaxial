package main

import (
	"math"
	"strings"
	"testing"
)

// vtFeed feeds the meter a channel as it arrives from a provider: MPEG-TS packets that carry the channel's clock,
// with filler between them to make up the bytes. The meter works the lead out by itself.
type vtFeed struct {
	m     vtMeter
	media float64 // seconds of the channel's clock sent so far
	rate  float64 // Mbit/s the channel needs (bytes per second of video), where a lump's bytes are not given
}

// vtWobble: lumps are never the same size. Each brings a little more or less than its share, so the lead as a
// lump arrives moves by these tenths around its level.
var vtWobble = []float64{0.2, -0.1, 0.1, 0, -0.2, 0.1}

func vtWobbleAt(k int) float64 {
	if k < 0 {
		return 0
	}
	return vtWobble[k%len(vtWobble)]
}

// lump: video seconds of the channel in about bytes bytes (0: by the channel's rate), arriving from wall time
// at over 0.4 s.
func (s *vtFeed) lump(at, video float64, bytes int) {
	if bytes == 0 {
		bytes = int(video * s.rate * 1e6 / 8)
	}
	k := int(math.Max(4, math.Ceil(video/0.5)+1))
	for i := 0; i < k; i++ {
		v := int64(math.Round((100 + s.media + video*float64(i)/float64(k-1)) * 90000))
		b := make([]byte, 188*(1+bytes/k/188))
		for p := 0; p < len(b); p += 188 { // filler packets...
			b[p], b[p+1], b[p+2], b[p+3] = 0x47, 0x1f, 0xff, 0x10
		}
		b[1], b[2], b[3], b[4], b[5] = 0x01, 0x00, 0x30, 7, 0x10 // ...after one with the clock
		b[6], b[7], b[8], b[9], b[10] = byte(v>>25), byte(v>>17), byte(v>>9), byte(v>>1), byte(v<<7)
		s.m.add(at+0.4*float64(i)/float64(k-1), b)
	}
	s.media += video
}

func (s *vtFeed) result(now float64) vtResult {
	r := vtResult{Ping: &vtPing{Server: "s1", Sent: 100, Median: 8, Jitter: 1.2}}
	s.m.fill(&r, now)
	return r
}

// vtAsMade: a channel that arrives with no head start, as it is made: a lump at each of the arrival times (in
// seconds; late[k] seconds later), each bringing the video due until the next one, times pace(at) where the
// line delivers slower than the channel plays. mbit: the size of each lump in Mbit (nil: by the rate).
func vtAsMade(rate float64, arrive []float64, mbit []float64, late map[int]float64, pace func(at float64) float64) *vtFeed {
	s := &vtFeed{rate: rate}
	for k, at := range arrive {
		video := 4.0
		if k+1 < len(arrive) {
			video = arrive[k+1] - at
		}
		if pace != nil {
			video *= pace(at)
		}
		video += vtWobbleAt(k) - vtWobbleAt(k-1)
		bytes := 0
		if mbit != nil {
			bytes = int(mbit[k] * 1e6 / 8)
		}
		s.lump(at+late[k], video, bytes)
	}
	return s
}

// vtWatched: a channel in use: its opening lumps (at, seconds of video), then a lump after each pause (the
// pauses in turn, over and over) that brings the video made meanwhile, to the end of a 180 s read.
func vtWatched(rate float64, open [][2]float64, pauses []float64) *vtFeed {
	s := &vtFeed{rate: rate}
	at := 0.0
	for _, o := range open {
		s.lump(o[0], o[1], 0)
		at = o[0] + 0.4
	}
	for k := 0; ; k++ {
		p := pauses[k%len(pauses)]
		if at+p+0.4 >= 180 {
			break
		}
		at += p
		s.lump(at, p+0.4+vtWobbleAt(k)-vtWobbleAt(k-1), 0)
		at += 0.4
	}
	return s
}

// vtJudged: the verdict and the levels of the first three checks (lead, silences, speed) are as wanted, and
// the lead check says what it should.
func vtJudged(t *testing.T, what string, r vtResult, verdict, lead, silences, speed, says string) []vtCheck {
	t.Helper()
	checks, got := vtVerdict(&r)
	if got != verdict || checks[0].Level != lead || checks[1].Level != silences || checks[2].Level != speed || !strings.Contains(checks[0].Text, says) {
		t.Errorf("%s: verdict %q, lead %q, silences %q, speed %q; want %q, %q, %q, %q, the lead saying %q\n  lowest %.1f s, behind %d, most %.1f s, longest silence %.1f s, pace %.3f, needs %.1f Mbit/s, average %.1f, peak %.0f\n  %q\n  %q\n  %q",
			what, got, checks[0].Level, checks[1].Level, checks[2].Level, verdict, lead, silences, speed, says,
			r.LowestLead, r.Behind, r.BehindMost, r.Longest, r.Pace, r.MediaMbps, r.AvgMbps, r.PeakMbps, checks[0].Text, checks[1].Text, checks[2].Text)
	}
	for _, c := range checks {
		for _, no := range []string{"caught up in full", "usually the provider"} { // what no check says
			if strings.Contains(c.Text, no) {
				t.Errorf("%s: %s says %q: %q", what, c.Name, no, c.Text)
			}
		}
		if math.Round(r.Longest) < 20 && strings.Contains(c.Text, "Most players give up") { // never next to a silence shorter than 20 s
			t.Errorf("%s: %s names the 20 s players wait, with a longest silence of %.1f s: %q", what, c.Name, r.Longest, c.Text)
		}
		if r.LowestLead < 0 && strings.Contains(c.Text, "never fell behind") { // never next to a number that says behind
			t.Errorf("%s: %s says \"never fell behind\" with a lowest point %.1f s behind: %q", what, c.Name, -r.LowestLead, c.Text)
		}
		if (c.Level == "warn" || c.Level == "bad") && c.Name != "VPN server" && !strings.HasSuffix(c.Text, "cannot tell a late provider from a slow VPN: the same on several channels points to the VPN.") {
			t.Errorf("%s: %s is %s and does not end by saying what the test cannot tell: %q", what, c.Name, c.Level, c.Text)
		}
	}
	return checks
}

const vtLittle = "with little or no video in hand"

// (A) The real healthy run: a channel nobody was watching, 6.9 Mbit/s, first video after 3.4 s, no opening
// burst, lumps of unequal size 2 to 7 s apart (the bytes of each second as they arrived, then lumps of 27 Mbit
// every 4 s). The tool measured a lowest lead of 0.0 s, never behind, a longest silence of 6.2 s. That is a
// good result, told as a run with little or no head start.
func TestVPNTestRealRunWithNoHeadStartIsGood(t *testing.T) {
	series := []float64{0, 0, 0, 43, 0, 0, 13, 0, 30, 0, 0, 0, 11, 0, 27, 0, 13, 0, 0, 0, 15, 0, 0, 0, 40, 0, 12, 0, 15, 0, 12, 0, 15, 0, 0, 0, 27, 0, 0, 0, 0, 0,
		28, 0, 28, 0, 0, 0, 0, 0, 27, 0, 0, 0, 23, 0, 25, 0, 0, 0, 0, 0, 28, 0, 26, 0, 0, 0, 0, 0, 0, 26, 0, 28, 0, 0, 0, 27, 0, 0, 0, 27, 0, 0, 0, 27, 0, 0, 0, 25,
		0, 0, 0, 31, 0, 0, 0, 30, 0, 0, 0, 28, 0, 0, 22}
	var arrive, mbit []float64
	for sec, mb := range series {
		if mb > 0 {
			arrive, mbit = append(arrive, float64(sec)+0.4), append(mbit, mb)
		}
	}
	for sec := len(series) + 3; sec < 180; sec += 4 {
		arrive, mbit = append(arrive, float64(sec)+0.4), append(mbit, 27)
	}
	r := vtAsMade(6.9, arrive, mbit, nil, nil).result(180)
	if !r.LeadKnown || r.LowestLead < -0.5 || r.LowestLead > 0.5 || r.Behind != 0 || r.FirstVideo != 3.4 || r.Longest < 5.5 || r.Longest > 7 ||
		r.MediaMbps < 6.4 || r.MediaMbps > 7.4 || r.PeakMbps < 42 || r.PeakMbps > 44 {
		t.Errorf("the real run as the meter read it: lead known %v, lowest %.1f s, behind %d, first video %.1f s, longest silence %.1f s, needs %.1f Mbit/s, peak %.0f; want about 0, never, 3.4 s, about 6.2 s, about 6.9, 43",
			r.LeadKnown, r.LowestLead, r.Behind, r.FirstVideo, r.Longest, r.MediaMbps, r.PeakMbps)
	}
	checks := vtJudged(t, "the real run with no head start", r, "good", "good", "good", "good", vtLittle)
	for _, says := range []string{"In this run the channel arrived with little or no head start; a channel nobody was watching often starts that way, whatever the VPN.",
		"Run the test again on the same channel, or on one that is in use, to see it with a head start."} {
		if !strings.Contains(checks[0].Text, says) {
			t.Errorf("the real run: the lead check does not say %q: %q", says, checks[0].Text)
		}
	}
	if checks[3].Level != "info" || !strings.Contains(checks[3].Text, "took 3.4 s to send its first video") || !strings.Contains(checks[3].Text, "a channel nobody was watching takes longer to start") {
		t.Errorf("the real run: first video %v; want told, not marked", checks[3])
	}
}

// (B) A healthy channel in use: 13 s of video in the first 2 s, 21 to 28 s by 10 s, then lumps of unequal size
// after pauses of 6 to 12 s. Good whether its lowest point is 2.3 s ahead (one long pause) or 5 to 10 s.
func TestVPNTestWatchedChannelIsGood(t *testing.T) {
	low := vtWatched(4.8, [][2]float64{{0.5, 13}, {5, 5}, {9, 5}}, []float64{6.2, 6.3, 11.7, 6.1, 9, 6.4, 7.5}).result(180)
	if low.LowestLead < 1.8 || low.LowestLead > 2.8 || low.Behind != 0 {
		t.Errorf("23 s by 10 s, pauses of 6 to 11.7 s: lowest %.1f s, behind %d; want about 2.3 s, never", low.LowestLead, low.Behind)
	}
	vtJudged(t, "a channel in use, 2.3 s ahead at its lowest", low, "good", "good", "good", "good", vtLittle)
	for _, by10 := range []float64{21, 24, 28} {
		r := vtWatched(4.8, [][2]float64{{0.5, 13}, {5, (by10 - 13) / 2}, {9, (by10 - 13) / 2}}, []float64{6.2, 6.5, 8, 6.1, 6.4}).result(180)
		if r.LowestLead < 3 || r.LowestLead > 12 {
			t.Errorf("%.0f s by 10 s, pauses of 6 to 8 s: lowest %.1f s; want 3 to 12 s", by10, r.LowestLead)
		}
		vtJudged(t, "a channel in use, well ahead", r, "good", "good", "good", "good", "Video never fell behind real time: at its lowest point it was")
	}
	vtJudged(t, "28 s by 10 s, pauses of 6 to 12 s", vtWatched(4.8, [][2]float64{{0.5, 14}, {5, 7}, {9, 7}}, []float64{6.5, 10, 12, 6.2, 11}).result(180),
		"good", "good", "good", "good", "Video never fell behind real time")
}

// (C) The three runs that went wrong: a 27.2 s silence that left delivery 24.8 s behind at 50 s and was made up
// later; a 26.7 s silence, 9.5 s behind; a silence the stream never came back from. All a problem, with the
// silences a problem too, also where everything held back arrives in one lump right after.
func TestVPNTestLongSilencesAreAProblem(t *testing.T) {
	s := &vtFeed{rate: 4.8}
	s.lump(0.5, 13, 0)
	s.lump(6, 4, 0)
	s.lump(12, 4, 0)
	s.lump(18, 3, 0)
	s.lump(22.4, 1, 0) // then 27.2 s of nothing
	s.lump(50, 20, 0)
	for at := 56.9; at < 175; at += 6.9 { // making up a second a lump until it is 12 s ahead again
		video := 7.9
		if s.media-(at-0.5) > 12 {
			video = 6.9
		}
		s.lump(at, video, 0)
	}
	r := s.result(180)
	if r.Longest < 26.7 || r.Longest > 27.7 || r.BehindMost < 24 || r.BehindMost > 25.5 || r.LowestLead > -24 {
		t.Errorf("the 27.2 s silence: longest %.1f s, most behind %.1f s, lowest %.1f s; want 27.2 s, about 24.8 s behind", r.Longest, r.BehindMost, r.LowestLead)
	}
	checks := vtJudged(t, "a 27.2 s silence, 24.8 s behind, made up later", r, "poor", "bad", "bad", "good", "Nothing arrived for 27 s, and delivery was up to")
	if !strings.Contains(checks[0].Text, "a player would have frozen or reconnected there") {
		t.Errorf("a 27.2 s silence: %q", checks[0].Text)
	}
	pauses := []float64{}
	for k := 0; k < 40; k++ {
		pauses = append(pauses, 6.5)
	}
	pauses[2] = 27.2
	one := vtWatched(4.8, [][2]float64{{0.5, 13}, {5, 5}, {9, 5}}, pauses).result(180)
	vtJudged(t, "a 27.2 s silence made up in one lump", one, "poor", "bad", "bad", "good", "Nothing arrived for 27 s, and delivery was up to")
	pauses[2], pauses[15] = 6.5, 26.7
	two := vtWatched(4.8, [][2]float64{{0.5, 14}, {5, 6.1}, {9, 6.1}}, pauses).result(180)
	if two.BehindMost < 8.5 || two.BehindMost > 10.5 {
		t.Errorf("the 26.7 s silence: most behind %.1f s; want about 9.5 s", two.BehindMost)
	}
	vtJudged(t, "a 26.7 s silence, 9.5 s behind", two, "poor", "bad", "bad", "good", "Nothing arrived for 27 s, and delivery was up to")
	// The stream goes quiet for good at about 85 s: the tool gives the read up after 30 s of nothing.
	gone := vtWatched(4.8, [][2]float64{{0.5, 13}, {5, 5}, {9, 5}}, []float64{6.5, 6.5, 6.5, 6.5, 6.5, 6.5, 6.5, 6.5, 6.5, 6.5, 6.5, 500})
	r = gone.result(gone.m.lastAt + 30)
	vtJudged(t, "a stream that went quiet for good, before the tool says it gave up", r, "poor", "bad", "bad", "bad", "Nothing arrived for 30 s")
	r.GaveUp = true // (as vtStream marks it)
	vtJudged(t, "a stream that went quiet for good", r, "poor", "bad", "bad", "bad", "Nothing arrived for 30 s and the read ended there")
}

// (D) A 12 s opening burst and then every pause 15 to 17 s: delivery is behind real time before each lump. Up
// to 5 s behind is a weak spot, more a problem, in plain words. With pauses up to 11 s the same channel stays
// about 1 s ahead and is good.
func TestVPNTestPausesLongerThanTheHeadStart(t *testing.T) {
	weak := vtWatched(4.8, [][2]float64{{0.5, 12}}, []float64{15, 15.5, 16, 15.2}).result(180)
	if weak.BehindMost < 3.8 || weak.BehindMost > 5 || weak.Behind < 3 {
		t.Errorf("12 s burst, pauses of 15 to 16 s: most behind %.1f s, %d time(s); want 4 to 5 s, every lump", weak.BehindMost, weak.Behind)
	}
	checks := vtJudged(t, "12 s burst, pauses of 15 to 16 s", weak, "fair", "warn", "warn", "good", "a player that started playing at once would have paused for about")
	if !strings.Contains(checks[1].Text, "long enough to use up the video in hand") {
		t.Errorf("12 s burst, pauses of 15 to 16 s: silences %q", checks[1].Text)
	}
	bad := vtWatched(4.8, [][2]float64{{0.5, 12}}, []float64{15, 17, 16.5}).result(180)
	if bad.BehindMost <= 5 || bad.BehindMost > 6.5 {
		t.Errorf("12 s burst, pauses of 15 to 17 s: most behind %.1f s; want 5 to 6.5 s", bad.BehindMost)
	}
	vtJudged(t, "12 s burst, pauses of 15 to 17 s", bad, "poor", "bad", "warn", "good", "A player would have frozen or reconnected there.")
	fine := vtWatched(4.8, [][2]float64{{0.5, 12}}, []float64{8, 11, 9, 10.5, 7}).result(180)
	if fine.LowestLead < 0.2 || fine.LowestLead > 1.6 {
		t.Errorf("12 s burst, pauses up to 11 s: lowest %.1f s; want about 1 s", fine.LowestLead)
	}
	vtJudged(t, "12 s burst, pauses up to 11 s", fine, "good", "good", "good", "good", vtLittle)
}

// (E) No head start, on a line that delivers at 0.8 of the channel's pace for 60 s: 12 s behind, a problem, and
// the channel arrived slower than it plays. One lump 0.6 s late on such a channel is timing noise: good.
func TestVPNTestNoHeadStartSlowLineAndLateLump(t *testing.T) {
	var arrive []float64
	for at, k := 0.4, 0; at < 178; k++ {
		arrive = append(arrive, at)
		at += []float64{4, 3, 5, 6, 4, 3, 4, 5}[k%8]
	}
	slow := vtAsMade(6.9, arrive, nil, nil, func(at float64) float64 {
		if at >= 60 && at < 120 {
			return 0.8
		}
		return 1
	}).result(180)
	if slow.BehindMost < 10.5 || slow.BehindMost > 13.5 || slow.Pace > 0.95 || slow.Pace < 0.91 {
		t.Errorf("0.8 of the pace for 60 s: most behind %.1f s, pace %.3f; want about 12 s, about 0.93", slow.BehindMost, slow.Pace)
	}
	checks := vtJudged(t, "no head start, 0.8 of the pace for 60 s", slow, "poor", "bad", "warn", "bad", "behind real time")
	if !strings.Contains(checks[2].Text, "slower than it plays") {
		t.Errorf("0.8 of the pace for 60 s: speed %q", checks[2].Text)
	}
	late := vtAsMade(6.9, arrive, nil, map[int]float64{20: 0.6}, nil).result(180)
	if late.LowestLead > -0.5 || late.LowestLead < -1 || late.Behind != 0 {
		t.Errorf("one lump 0.6 s late: lowest %.1f s, behind %d; want 0.6 to 0.9 s behind, not counted", late.LowestLead, late.Behind)
	}
	checks = vtJudged(t, "no head start, one lump 0.6 s late", late, "good", "good", "good", "good", vtLittle)
	if !strings.Contains(checks[0].Text, "s behind, within timing noise") {
		t.Errorf("one lump 0.6 s late: %q; want the lowest point told as behind, within timing noise", checks[0].Text)
	}
}

// The words and the levels, check by check: only what a VPN can cause pulls the result down, and what is only
// told (a slow first video, a peak no higher than the channel's own rate) never does.
func TestVPNTestVerdictWordsAndLevels(t *testing.T) {
	ping := &vtPing{Server: "s1", Sent: 100, Median: 8, Jitter: 1.2}
	real := vtResult{LeadKnown: true, LowestLead: 0, Longest: 6.2, Silences5: 4, MediaMbps: 6.9, AvgMbps: 6.9, PeakMbps: 43, Pace: 1,
		FirstVideo: 3.4, Elapsed: 180, Ping: ping}
	checks, verdict := vtVerdict(&real)
	want := []struct{ name, level, text string }{
		{"Video kept ahead of real time", "good", "Delivery kept pace with real time for the whole test, with little or no video in hand (lowest point: 0.0 s ahead). In this run the channel arrived with little or no head start; a channel nobody was watching often starts that way, whatever the VPN. Run the test again on the same channel, or on one that is in use, to see it with a head start."},
		{"Silences", "good", "The longest stretch with nothing arriving was 6 s. Providers send live TV in parts with pauses between them; a pause of that length is usual."},
		{"Speed", "good", "This channel needs 6.9 Mbit/s; through your VPN it arrived at 6.9 Mbit/s on average and up to 43 Mbit/s."},
		{"Time to first video", "info", "The channel took 3.4 s to send its first video. That is mostly the provider and the channel, not the VPN: a channel nobody was watching takes longer to start. It does not count against the result."},
		{"VPN server", "good", "s1: 0% of 100 pings lost, 8 ms answer time, 1.2 ms jitter."}}
	if verdict != "good" || len(checks) != len(want) {
		t.Fatalf("the real run: verdict %q, %v; want good", verdict, checks)
	}
	for i, w := range want {
		if checks[i].Name != w.name || checks[i].Level != w.level || checks[i].Text != w.text {
			t.Errorf("the real run, check %d: %+v; want %q %q %q", i, checks[i], w.name, w.level, w.text)
		}
	}
	with := func(change func(r *vtResult)) vtResult {
		r := real
		p := *ping
		r.Ping = &p
		change(&r)
		return r
	}
	table := []struct {
		what    string
		r       vtResult
		verdict string
		check   int
		level   string
		says    string
	}{
		{"9 s to the first video", with(func(r *vtResult) { r.FirstVideo = 9 }), "good", 3, "info", "so tuning to it feels slow"},
		{"0.4 s to the first video", with(func(r *vtResult) { r.FirstVideo = 0.4 }), "good", 3, "good", "in 0.4 s"},
		{"3% of pings lost", with(func(r *vtResult) { r.Ping.Loss = 3 }), "fair", 4, "warn", "3% of 100 pings lost"},
		{"jitter of 40 ms", with(func(r *vtResult) { r.Ping.Jitter = 40 }), "poor", 4, "bad", "40.0 ms jitter"},
		{"a peak no higher than the channel's own rate", with(func(r *vtResult) { r.PeakMbps, r.LowestLead = 7.4, 6 }), "good", 2, "good", "up to 7 Mbit/s."},
		{"arrived at 96% of its pace", with(func(r *vtResult) { r.Pace, r.AvgMbps = 0.96, 6.6 }), "poor", 2, "bad", "at 96% of the pace it plays at: slower than it plays."},
		{"arrived at 98% of its pace", with(func(r *vtResult) { r.Pace = 0.98 }), "good", 2, "good", "This channel needs"},
		{"0.3 s behind at the lowest", with(func(r *vtResult) { r.LowestLead, r.BehindMost = -0.3, 0.3 }), "good", 0, "good", "(lowest point: 0.3 s behind, within timing noise)"},
		{"2.9 s ahead at the lowest", with(func(r *vtResult) { r.LowestLead = 2.9 }), "good", 0, "good", "(lowest point: 2.9 s ahead)"},
		{"3 s ahead at the lowest", with(func(r *vtResult) { r.LowestLead = 3 }), "good", 0, "good", "Video never fell behind real time: at its lowest point it was 3.0 s ahead."},
		{"1.5 s behind", with(func(r *vtResult) { r.LowestLead, r.BehindMost = -1.5, 1.5 }), "good", 0, "good", "(lowest point: 1.5 s behind, within timing noise)"},
		{"2 s behind", with(func(r *vtResult) { r.LowestLead, r.BehindMost = -2, 2 }), "good", 0, "good", "2.0 s behind, within timing noise"},
		{"2.1 s behind", with(func(r *vtResult) { r.LowestLead, r.BehindMost, r.Behind = -2.1, 2.1, 1 }), "fair", 0, "warn", "Delivery fell up to 2.1 s behind real time (1 time(s))"},
		{"2.5 s behind twice", with(func(r *vtResult) { r.LowestLead, r.BehindMost, r.Behind = -2.5, 2.5, 2 }), "fair", 0, "warn",
			"Delivery fell up to 2.5 s behind real time (2 time(s)): a player that started playing at once would have paused for about 2.5 s."},
		{"5 s behind", with(func(r *vtResult) { r.LowestLead, r.BehindMost, r.Behind = -5, 5, 1 }), "fair", 0, "warn", "up to 5.0 s behind"},
		{"5.1 s behind", with(func(r *vtResult) { r.LowestLead, r.BehindMost, r.Behind = -5.1, 5.1, 1 }), "poor", 0, "bad",
			"Delivery fell 5.1 s behind real time (1 time(s) behind; the longest silence was 6 s). A player would have frozen or reconnected there."},
		{"2.5 s behind, silences", with(func(r *vtResult) { r.LowestLead, r.BehindMost, r.Behind = -2.5, 2.5, 2 }), "fair", 1, "warn", "long enough to use up the video in hand"},
		{"2.5 s behind with no silence of 5 s", with(func(r *vtResult) { r.LowestLead, r.BehindMost, r.Behind, r.Longest = -2.5, 2.5, 2, 4 }), "fair", 1, "good", "4 s"},
		{"a 19 s silence the video stayed ahead through", with(func(r *vtResult) { r.LowestLead, r.Longest, r.Silences10 = 4, 19, 1 }), "good", 1, "good", "19 s"},
		{"a 19.4 s silence, shown as 19 s", with(func(r *vtResult) { r.LowestLead, r.Longest, r.Silences10 = 4, 19.4, 1 }), "good", 1, "good", "was 19 s. Providers"},
		{"a 19.5 s silence, shown as 20 s", with(func(r *vtResult) { r.LowestLead, r.Longest, r.Silences10 = 4, 19.5, 1 }), "poor", 1, "bad", "was 20 s (1 of 10 s or more). Most players give up"},
		{"a 19.5 s silence, shown as 20 s, the lead", with(func(r *vtResult) { r.LowestLead, r.Longest, r.Silences10 = 4, 19.5, 1 }), "poor", 0, "bad", "Nothing arrived for 20 s. Most players give up"},
		{"a channel the provider ended 14 s into a pause, 1.5 s behind by then", with(func(r *vtResult) { r.LowestLead, r.BehindMost, r.Longest, r.Silences10 = -1.5, 1.5, 14, 1 }), "good", 1, "good", "was 14 s. Providers"},
		{"a 20 s silence the video stayed ahead through", with(func(r *vtResult) { r.LowestLead, r.Longest, r.Silences10 = 4, 20, 1 }), "poor", 0, "bad",
			"Nothing arrived for 20 s. Most players give up on a connection after about 20 s without video, so a player would have frozen or reconnected there."},
		{"a 20 s silence, silences", with(func(r *vtResult) { r.LowestLead, r.Longest, r.Silences10 = 4, 20, 1 }), "poor", 1, "bad", "was 20 s (1 of 10 s or more). Most players give up"},
		{"a read that ended on a 21 s stall", with(func(r *vtResult) { r.GaveUp, r.Longest, r.LowestLead, r.BehindMost = true, 21, -3, 3 }), "poor", 0, "bad",
			"Nothing arrived for 21 s and the read ended there, and delivery was up to 3.0 s behind real time. A player would have frozen or reconnected there."},
		{"a read that ended on a stall, silences", with(func(r *vtResult) { r.GaveUp, r.Longest = true, 21 }), "poor", 1, "bad", "was 21 s, and the read ended on it"},
		{"too short a read", with(func(r *vtResult) { r.LeadKnown, r.Elapsed = false, 6 }), "good", 0, "info", "read for only 6 s, too short to judge this"},
	}
	for _, x := range table {
		checks, verdict := vtVerdict(&x.r)
		for _, c := range checks {
			if math.Round(x.r.Longest) < 20 && strings.Contains(c.Text, "Most players give up") {
				t.Errorf("%s: %s names the 20 s players wait, with a longest silence of %.1f s: %q", x.what, c.Name, x.r.Longest, c.Text)
			}
		}
		if verdict != x.verdict || checks[x.check].Level != x.level || !strings.Contains(checks[x.check].Text, x.says) {
			t.Errorf("%s: verdict %q, %s %q (%q); want %q, %q, saying %q", x.what, verdict, checks[x.check].Name, checks[x.check].Level, checks[x.check].Text, x.verdict, x.level, x.says)
		}
	}
}
