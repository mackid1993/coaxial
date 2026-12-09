package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// Rule 1 across a slow step. The launcher's watch loop looked at what plays, ran the ping round (about 24 s on
// a real system) and then asked the VPN program's registry through the tunnel on the look it took before the
// round. A viewer who tuned in during the round stopped the round within a second, and in that same moment
// the registry was asked: a token and a manifest through the VPN, in the first seconds of a tune. The round
// and the registry look are both due at the first quiet spell after a start and every 3 hours after, so they
// fall on the same look of the loop.
//
// Runs in about 12 s: the loop looks every second here (20 s really), the quiet spell is 4 s (10 minutes
// really), the viewer tunes 1.5 s into the round, and the registry is looked at 3 s after the round stopped.
// Nothing in it is a race: the round is waited for, then its stop, and without the second look the registry is
// asked in the same millisecond the round stops.
func TestRegistryNotAskedRightAfterAPingRoundAViewerStopped(t *testing.T) {
	f := newFakeRegistry(t)
	oldRegs, oldTry := registries, tryProgram
	defer func() { registries, tryProgram = oldRegs, oldTry }()
	registries, tryProgram = []registry{f.reg()}, func(string) error { return nil }
	oldQuiet, oldEvery := quietSpell, watchEvery
	quietSpell, watchEvery = 4*time.Second, time.Second
	defer func() { quietSpell, watchEvery = oldQuiet, oldEvery }()
	play := playingSocket(t)
	asked := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.asked["token"] + f.asked["manifest"]
	}
	// The ping round: it goes on for 10 s unless it is stopped, as a real one goes on for its 60 pings.
	oldPing, oldAllow := pingIP, allowPings
	defer func() { pingIP, allowPings = oldPing, oldAllow }()
	allowPings = func() error { return nil }
	var began, askedBefore atomic.Int64
	pingIP = func(ctx context.Context, ip string, count int) ([]time.Duration, int, error) {
		if began.CompareAndSwap(0, time.Now().UnixNano()) {
			askedBefore.Store(int64(asked()))
			go func() { // a viewer tunes a channel 1.5 s into the round
				time.Sleep(1500 * time.Millisecond)
				play()
			}()
		}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-time.After(10 * time.Second):
			return []time.Duration{5 * time.Millisecond}, count, nil
		}
	}
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), pickLoaded: true}
	fakeServers(t, l)
	l.vpn, l.vpnUp = &child{ever: true}, true
	go l.watchProgram()
	defer func() { l.mu.Lock(); l.vpn, l.vpnUp = nil, false; l.mu.Unlock() }() // (the loop then idles)
	for end := time.Now().Add(60 * time.Second); began.Load() == 0 && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	if began.Load() == 0 {
		t.Fatal("no ping round ran after the quiet spell")
	}
	if n := askedBefore.Load(); n != 0 {
		t.Fatalf("the registry was asked %d time(s) before the ping round: the round no longer comes first, and this test shows nothing", n)
	}
	halted := func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.probeHalted
	}
	for end := time.Now().Add(30 * time.Second); !halted() && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	if !halted() {
		t.Fatal("the ping round was not stopped by the viewer")
	}
	time.Sleep(3 * time.Second) // (three more looks of the loop)
	if n := asked(); n != 0 {
		t.Errorf("a viewer tuned in during the ping round, which stopped for it, and the registry was then asked %d time(s) through the VPN by the timed update check", n)
	}
}

// The same, with the viewer tuning in in the moment between the loop's look at what plays and the round's own
// first look: the round stops as it starts, having taken no time at all. The loop looked again only after a
// round that took over a second, so here the registry was asked on the look from before the round, with the
// viewer a few milliseconds into a tune. What plays is now looked at again after every round, long or short.
//
// Runs in about 8 s, at the same shortened paces as the test above. Nothing in it is a race: the viewer is
// put on the channel by the round's own first look (roundMayGoOn), before that look is answered.
func TestRegistryNotAskedWhenAViewerTunesInAsAPingRoundStarts(t *testing.T) {
	f := newFakeRegistry(t)
	oldRegs, oldTry := registries, tryProgram
	defer func() { registries, tryProgram = oldRegs, oldTry }()
	registries, tryProgram = []registry{f.reg()}, func(string) error { return nil }
	oldQuiet, oldEvery := quietSpell, watchEvery
	quietSpell, watchEvery = 4*time.Second, time.Second
	defer func() { quietSpell, watchEvery = oldQuiet, oldEvery }()
	play := playingSocket(t)
	asked := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.asked["token"] + f.asked["manifest"]
	}
	oldPing, oldAllow, oldMay := pingIP, allowPings, roundMayGoOn
	defer func() { pingIP, allowPings, roundMayGoOn = oldPing, oldAllow, oldMay }()
	allowPings = func() error { return nil }
	pingIP = func(ctx context.Context, ip string, count int) ([]time.Duration, int, error) {
		select { // (a round goes on for its 60 pings unless it is stopped)
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-time.After(10 * time.Second):
			return []time.Duration{5 * time.Millisecond}, count, nil
		}
	}
	var began, askedBefore atomic.Int64
	roundMayGoOn = func() bool {
		if began.CompareAndSwap(0, time.Now().UnixNano()) {
			askedBefore.Store(int64(asked()))
			play() // a viewer tunes a channel right after the loop's look, before the round's first one
		}
		return nothingPlaying()
	}
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), pickLoaded: true}
	fakeServers(t, l)
	l.vpn, l.vpnUp = &child{ever: true}, true
	go l.watchProgram()
	defer func() { l.mu.Lock(); l.vpn, l.vpnUp = nil, false; l.mu.Unlock() }() // (the loop then idles)
	for end := time.Now().Add(60 * time.Second); began.Load() == 0 && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	if began.Load() == 0 {
		t.Fatal("no ping round ran after the quiet spell")
	}
	if n := askedBefore.Load(); n != 0 {
		t.Fatalf("the registry was asked %d time(s) before the ping round: the round no longer comes first, and this test shows nothing", n)
	}
	halted := func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.probeHalted
	}
	for end := time.Now().Add(30 * time.Second); !halted() && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if !halted() {
		t.Fatal("the ping round was not stopped by the viewer")
	}
	if took := time.Since(time.Unix(0, began.Load())); took > time.Second {
		t.Fatalf("the round took %v to stop: this test is about a round that stops as it starts, and shows nothing", took)
	}
	time.Sleep(3 * time.Second) // (three more looks of the loop)
	if n := asked(); n != 0 {
		t.Errorf("a viewer tuned in as the ping round started, which stopped for it at once, and the registry was then asked %d time(s) through the VPN by the timed update check", n)
	}
}

// What the same stale look let through when a newer gluetun was waiting: the update nobody asked for asked
// the registry and downloaded the whole program through the VPN before it looked at what plays (only the stop
// of the VPN was looked at again). With something playing it fetches nothing, and is tried again at the next
// quiet spell.
func TestUpdateNotDownloadedWhileSomethingPlays(t *testing.T) {
	f := newFakeRegistry(t)
	oldRegs, oldTry, oldWait := registries, tryProgram, updateWait
	defer func() { registries, tryProgram, updateWait = oldRegs, oldTry, oldWait }()
	registries, tryProgram, updateWait = []registry{f.reg()}, func(string) error { return nil }, 3*time.Second
	play := playingSocket(t)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)}
	l.set = &settings{}
	l.set.parse([]byte(`{"player":{"user":"tv","password":"easy"},"vpn":{"service_provider":"custom","type":"wireguard","gluetun_version":"latest"}}`))
	old := l.chooseProgram("latest")
	if old.Path == "" {
		t.Skipf("the canned registry has no image for %s", runtime.GOARCH)
	}
	// The VPN as it runs: a stand-in process that ends when the VPN is stopped.
	cmd := exec.Command("sleep", "120")
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep program here")
	}
	defer cmd.Process.Kill()
	c := &child{cmd: cmd, done: make(chan struct{}), ever: true, prog: old.Digest}
	go func() { cmd.Wait(); close(c.done) }()
	_, key, _ := l.gluetunEnv(l.set)
	l.mu.Lock()
	l.vpn, l.vpnUp, l.vpnKey = c, true, key
	l.mu.Unlock()
	// A newer build is published under the same tag (another index, naming the same images), and the timed
	// look found it.
	f.mu.Lock()
	var doc struct {
		Manifests []map[string]any `json:"manifests"`
	}
	json.Unmarshal(f.manifests[f.index], &doc)
	newer, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mediaIndex, "manifests": doc.Manifests, "annotations": map[string]string{"build": "2"}})
	digest := "sha256:" + sumHex(newer)
	f.manifests[digest], f.tags["latest"] = newer, digest
	f.mu.Unlock()
	l.checkProgram("hourly")
	l.mu.Lock()
	pending := l.updDigest == digest && l.updDigest != l.prog.Digest
	l.mu.Unlock()
	if !pending {
		t.Fatal("the newer build is not waiting to be installed")
	}
	play() // a viewer is on a channel
	f.set("")
	l.autoUpdate()
	f.mu.Lock()
	blobs, looks := f.asked["blob"], f.asked["token"]+f.asked["manifest"]
	f.mu.Unlock()
	select {
	case <-c.done:
		t.Errorf("the VPN was stopped for an unasked update while a viewer was on a channel")
	default:
	}
	if blobs != 0 || looks != 0 {
		t.Errorf("a viewer is on a channel and the unasked update asked the registry %d time(s) and downloaded %d part(s) of the program through the VPN", looks, blobs)
	}
}
