package main

import (
	"testing"
	"time"
)

// One connection per channel, on a provider that counts catch-up of a channel as that channel. A device watches
// channel 12 live. Another device asks about catch-up of channel 12 with a HEAD (a downloader looking at a
// file's length before it reads it), in either address form. Its GET is refused before the provider is asked;
// the HEAD was passed on, and an ask of a channel at the provider is an ask of it whatever the method (a HEAD
// for a live channel is answered here for that reason, see live). It is refused like the GET.
//
// The other way: a HEAD for catch-up of a channel nobody is on, and the watching device's own HEAD (a player
// about to rewind), go to the provider as before, and nothing that plays is ended.
func TestCatchUpHeadOfAWatchedChannel(t *testing.T) {
	const tv, other = "192.0.2.141", "192.0.2.142"
	const file12, file13 = "/timeshift/realU/realP/60/2026-01-01:10-00/12.ts", "/timeshift/realU/realP/60/2026-01-01:10-00/13.ts"
	const php = "/streaming/timeshift.php"
	p := newFdrProv(t)
	p.set(func(p *fdrProv) { p.catchUpIsChannel, p.pace = true, 30*time.Millisecond })
	_, base := limFront(t, p.own, "ts", "5", advanced{OnePerChannel: true})
	live := fdrAsk(t, "GET", base, tv, "/live/tv/easy/12.ts", "")
	if live.resp.StatusCode != 200 {
		t.Fatalf("the live channel: %d", live.resp.StatusCode)
	}
	for end := time.Now().Add(3 * time.Second); live.n() == 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if live.n() == 0 {
		t.Fatalf("the live channel sent no video")
	}
	heads := func(path string) int { return p.count(func(p *fdrProv) int { return p.heads[path] }) }

	free := fdrAsk(t, "HEAD", base, other, "/timeshift/tv/easy/60/2026-01-01:10-00/13.ts", "")
	if free.resp.StatusCode != 200 || heads(file13) != 1 {
		t.Errorf("a HEAD for catch-up of a channel nobody is on: %d, the provider asked %d time(s); want 200 and once",
			free.resp.StatusCode, heads(file13))
	}
	own := fdrAsk(t, "HEAD", base, tv, "/timeshift/tv/easy/60/2026-01-01:10-00/12.ts", "")
	if own.resp.StatusCode != 200 || heads(file12) != 1 {
		t.Errorf("the watching device's own HEAD: %d, the provider asked %d time(s); want 200 and once", own.resp.StatusCode, heads(file12))
	}
	if over, _ := live.ended(500 * time.Millisecond); over {
		t.Errorf("the live channel ended after its own device's HEAD for its catch-up")
	}

	for _, path := range []string{"/timeshift/tv/easy/60/2026-01-01:10-00/12.ts",
		"/streaming/timeshift.php?username=tv&password=easy&stream=12&start=2026-01-01:10-00&duration=60"} {
		h := fdrAsk(t, "HEAD", base, other, path, "")
		if h.resp.StatusCode != 503 {
			t.Errorf("another device's HEAD for catch-up of the watched channel (%s): %d, want 503 as for its GET", path[:22], h.resp.StatusCode)
		}
	}
	if n := heads(file12) - 1 + p.own.count(p.own.hits, php); n != 0 {
		t.Errorf("the provider was asked %d time(s) about catch-up of channel 12 while another device watches it live", n)
	}
	g := ask(t, base, other, "/timeshift/tv/easy/60/2026-01-01:10-00/12.ts")
	if g.StatusCode != 503 {
		t.Errorf("the same as a GET: %d, want 503", g.StatusCode)
	}
	g.Body.Close()
	if over, _ := live.ended(300 * time.Millisecond); over {
		t.Errorf("the live channel ended")
	}
}
