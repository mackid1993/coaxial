package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cvgStandInVPN: the VPN program is, for this test, one that starts and keeps running. Once
// the launcher has started it, it is marked up and connected (as the health check would), a moment later.
func cvgStandInVPN(t *testing.T, l *launcher) {
	file := filepath.Join(t.TempDir(), "vpn")
	os.WriteFile(file, []byte("#!/bin/sh\nexec sleep 300\n"), 0o755)
	useProgram(t, file)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
			l.mu.Lock()
			c := l.vpn
			l.mu.Unlock()
			if c == nil {
				continue
			}
			select {
			case <-stop:
				return
			case <-time.After(300 * time.Millisecond): // (the start is over by now)
			}
			l.mu.Lock()
			if l.vpn == c {
				c.ever, l.vpnUp = true, true
			}
			l.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
		l.stopVPN()
	})
}

// A move to a server that connects: it is the server chosen from then on, kept in the record for the next start,
// named to the VPN program, and the log says where the VPN is now.
func TestCovGSwitchThatConnects(t *testing.T) {
	cvgPings(t, map[string]float64{"192.0.2.1": 6, "192.0.2.2": 5, "192.0.2.3": 7})
	b := captureLog(t)
	l := vrPicker(t, false)
	cvgStandInVPN(t, l)
	l.probeRound(true)
	if l.better == nil || l.better.Name != "NY#2" {
		t.Fatalf("no first choice: %+v", l.better)
	}
	l.switchServer(true)
	l.mu.Lock()
	p, try, better, env, running := l.pick, l.pickTry, l.better, strings.Join(l.vpnEnv, "\n"), l.vpn != nil
	l.mu.Unlock()
	if p.Name != "NY#2" || p.Env != "SERVER_NAMES=NY#2" || p.Of != 3 || p.Median != 5 || p.Key != pickKey(l.set.vpnEnv()) || p.At == "" {
		t.Errorf("the server chosen: %+v", p)
	}
	if try != "" || better != nil || !running || !strings.Contains(env, "SERVER_NAMES=NY#2") {
		t.Errorf("after the move: trying %q, better %+v, VPN running %v, named to it %v", try, better, running, strings.Contains(env, "SERVER_NAMES=NY#2"))
	}
	if kept := recSavedChoice(l.dir, "fakevpn", p.Key); kept != p.Env { // (the record of the servers, where pick.json was)
		t.Errorf("the record holds %q as the server chosen, want %q", kept, p.Env)
	}
	if got := linesWith(b.String(), "VPN server: now on NY#2 (5 ms, 0% of pings lost), the best of 3 servers pinged"); len(got) != 1 {
		t.Errorf("the log says where the VPN is now %d times, want once", len(got))
	}
	if st := l.pickStatus(); st["name"] != "NY#2" || st["better"] != nil {
		t.Errorf("the status page: %v", st)
	}
}

// An update that could not be fetched: the VPN that runs is not stopped for it (it would come back on the build
// it had, after a cut for nothing). That newer build is not tried again by itself, and the log says so.
func TestCovGAutoUpdateNotFetched(t *testing.T) {
	vrSocket(t)
	b := captureLog(t)
	l := vrPicker(t, false)
	cvgStandInVPN(t, l)
	l.apply()
	var before *child
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		l.mu.Lock()
		before = l.vpn
		up := l.vpnUp
		l.mu.Unlock()
		if before != nil && up {
			break
		}
	}
	if before == nil {
		t.Fatal("the stand-in VPN did not start")
	}
	want := "sha256:" + strings.Repeat("f", 64)
	l.updDigest = want
	l.autoUpdate()
	l.mu.Lock()
	failed, up, running := l.updFailed, l.vpnUp, l.vpn
	l.mu.Unlock()
	if failed != want || !up || running != before {
		t.Errorf("after the update: noted as failed %q (want %s), VPN up %v, the same VPN %v", short(failed), short(want), up, running == before)
	}
	if got := linesWith(b.String(), "could not be had or does not run here; the VPN was left as it is"); len(got) != 1 {
		t.Errorf("the log says the update could not be had %d times, want once:\n%s", len(got), b.String())
	}
	if got := linesWith(b.String(), "stopping the VPN"); len(got) != 0 {
		t.Errorf("the VPN was stopped for an update that could not be fetched: %v", got)
	}
	if skipped(binDir(l.dir)) != "" {
		t.Errorf("a build was marked to be left alone: %s", skipped(binDir(l.dir)))
	}
}

// A program that cannot be put in its place in the cache is not handed out, and nothing of it stays behind.
func TestCovGFetchProgramNotKept(t *testing.T) {
	f := newFakeRegistry(t)
	bin := filepath.Join(t.TempDir(), "bin")
	dir := filepath.Join(bin, strings.TrimPrefix(f.tags["single"], "sha256:"))
	os.MkdirAll(filepath.Join(dir, programName, "in-the-way"), 0o755)
	p, _, err := fetchProgram(context.Background(), f.Client(), f.reg(), "single", "amd64", bin)
	cvgErr(t, "a folder where the program belongs", err, "the program could not be kept")
	if all, _ := os.ReadDir(bin); p.Path != "" || len(all) != 0 {
		t.Errorf("a program was handed out (%q) or %d files were kept", p.Path, len(all))
	}
}

// watchProgram notes the build the VPN is connected with (good.json), 20 s after its start; while servers are
// being tried, when the tunnel comes and goes, it notes nothing.
func TestCovGWatchNotesTheBuildThatConnected(t *testing.T) {
	digest := "sha256:" + strings.Repeat("c", 64)
	watch := func(trying bool) *launcher {
		l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), pickLoaded: true, pickBusy: trying,
			vpnUp: true, vpn: &child{ever: true, prog: digest}}
		os.MkdirAll(binDir(l.dir), 0o755)
		go l.watchProgram()
		return l
	}
	moving, steady := watch(true), watch(false)
	defer func() { // (the two loops never end: left with a VPN that is down and a build of no name, they do nothing)
		for _, l := range []*launcher{moving, steady} {
			l.mu.Lock()
			l.vpnUp, l.vpn = false, nil
			l.mu.Unlock()
		}
	}()
	for end := time.Now().Add(35 * time.Second); connected(binDir(steady.dir)) != digest; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the build the VPN is connected with was not noted in 35 s")
		}
	}
	time.Sleep(time.Second)
	if got := connected(binDir(moving.dir)); got != "" {
		t.Errorf("while servers were being tried a build was noted as connected: %s", got)
	}
}
