package main

import (
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// playingSocket serves the proxy part's inside socket (what the launcher asks "is anything playing?") with
// no channel, film or HLS player, and gives back a way to put one reader on a channel.
func playingSocket(t *testing.T) (play func()) {
	ln, err := net.Listen("unix", insideSocket)
	if err != nil {
		t.Skip("the proxy part's socket is in use here")
	}
	srv := &http.Server{Handler: http.HandlerFunc(insideStatus)}
	go srv.Serve(ln)
	mu.Lock()
	keptChannels, keptRows, keptFilms := channels, hlsRows, films
	channels, hlsRows, films = map[string]*channel{}, map[string]*hlsRow{}, map[string]*film{}
	mu.Unlock()
	keptVideo := videoAt.Swap(0) // (no video either: an earlier test's player may have had some moments ago)
	t.Cleanup(func() {
		srv.Close()
		mu.Lock()
		channels, hlsRows, films = keptChannels, keptRows, keptFilms
		mu.Unlock()
		videoAt.Store(keptVideo)
	})
	return func() {
		ch := &channel{key: "/ts bgtest 2", readers: map[*reader]bool{{kind: "MPEG-TS", who: "192.0.2.8"}: true}}
		mu.Lock()
		channels[ch.key] = ch
		mu.Unlock()
	}
}

// The look for a newer VPN program (a token and a manifest from the registry, a few KB through the tunnel) runs
// every 3 hours whether or not anything plays, and no more often: the first look comes about 20 s after a
// start, and a recording that goes on is not met with another. Installing one still waits for nothing to have
// played for idleMinutes (TestAutoUpdateLooksAgainBeforeStoppingTheVPN). (Runs about 50 s: the loop looks
// every 20 s.)
func TestUpdateCheckRunsEveryThreeHoursPlayingOrNot(t *testing.T) {
	if testing.Short() {
		t.Skip("about 50 s")
	}
	f := newFakeRegistry(t)
	oldRegs, oldTry := registries, tryProgram
	defer func() { registries, tryProgram = oldRegs, oldTry }()
	registries, tryProgram = []registry{f.reg()}, func(string) error { return nil }
	play := playingSocket(t)
	play() // a recording runs
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)}
	l.set = &settings{}
	l.set.parse([]byte(`{"vpn":{"service_provider":"custom","type":"wireguard","gluetun_version":"latest"}}`))
	l.vpn, l.vpnUp = &child{ever: true}, true
	asked := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.asked["token"] + f.asked["manifest"]
	}
	go l.watchProgram()
	defer func() { l.mu.Lock(); l.vpn, l.vpnUp = nil, false; l.mu.Unlock() }() // (the loop then idles)
	for end := time.Now().Add(30 * time.Second); asked() == 0 && time.Now().Before(end); {
		time.Sleep(250 * time.Millisecond)
	}
	n := asked()
	if n == 0 {
		t.Fatalf("a recording runs and the registry was never asked: the look runs playing or not")
	}
	time.Sleep(22 * time.Second) // (another look of the loop)
	if m := asked(); m != n {
		t.Errorf("the registry was asked %d more time(s) within a minute: the look comes every %v", m-n, updateEvery)
	}
}

// An update installed by itself is meant to cut nothing (incident 11, rule 10). watchProgram saw nothing
// playing, then autoUpdate downloaded the new build through the VPN (seconds, up to two minutes) and stopped
// the VPN without looking again. A recording that started during the download was cut. pick.go's
// switchServer looks again right before it moves the VPN; the update must do the same.
func TestAutoUpdateLooksAgainBeforeStoppingTheVPN(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("the canned image is for amd64")
	}
	f := newFakeRegistry(t)
	oldRegs, oldTry, oldWait := registries, tryProgram, updateWait
	defer func() { registries, tryProgram, updateWait = oldRegs, oldTry, oldWait }()
	registries, tryProgram, updateWait = []registry{f.reg()}, func(string) error { return nil }, 3*time.Second
	play := playingSocket(t)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)}
	l.set = &settings{}
	l.set.parse([]byte(`{"player":{"user":"tv","password":"easy"},"vpn":{"service_provider":"custom","type":"wireguard","gluetun_version":"single"}}`))
	old := l.chooseProgram("single").Digest
	// The VPN as it runs: a stand-in process that ends when the VPN is stopped.
	cmd := exec.Command("sleep", "120")
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep program here")
	}
	defer cmd.Process.Kill()
	c := &child{cmd: cmd, done: make(chan struct{}), ever: true, prog: old}
	go func() { cmd.Wait(); close(c.done) }()
	_, key, _ := l.gluetunEnv(l.set)
	l.mu.Lock()
	l.vpn, l.vpnUp, l.vpnKey = c, true, key
	l.mu.Unlock()
	// A newer build is published and the hourly look found it.
	f.mu.Lock()
	f.tags["single"] = f.index
	f.mu.Unlock()
	l.checkProgram("hourly")
	if !nothingPlaying() {
		t.Fatal("something plays before the update")
	}
	// The DVR starts a recording while the new build downloads.
	inner := f.Server.Config.Handler
	f.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/blobs/") {
			play()
		}
		inner.ServeHTTP(w, r)
	})
	l.autoUpdate() // what watchProgram calls after 10 minutes with nothing playing
	select {
	case <-c.done:
		t.Errorf("the VPN was stopped for an unasked update although a recording had started during its download")
	default:
	}
}
