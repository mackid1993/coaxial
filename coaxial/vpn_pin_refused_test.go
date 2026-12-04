package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// The test program stands in for a gluetun that refuses its settings when COAXIAL_FAKE_VPN_REFUSE is set: it
// prints gluetun's error for a server its list does not have, and ends before it connects.
func init() {
	if os.Getenv("COAXIAL_FAKE_VPN_REFUSE") != "" {
		fmt.Fprintln(os.Stderr, "ERROR VPN settings: provider settings: server selection: for VPN service provider "+
			"protonvpn: the server name specified is not valid: value is not one of the possible choices")
		os.Exit(1)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal(what)
}

// A newer gluetun brings a newer server list; the server Coaxial chose from the old one is not in it, and gluetun
// refuses to start. The choice must go at once (not after dropChoice's 2 minutes, which outlast an update's own
// wait and get a good build undone and skipped), so the next start lets gluetun choose.
func TestRefusedChosenServerIsDroppedAtOnce(t *testing.T) {
	useProgram(t, os.Args[0])
	old := retryEvery
	retryEvery = time.Hour
	t.Cleanup(func() { retryEvery = old })
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "gluetun"), 0o755)
	pin := "SERVER_NAMES=US-NY#872"
	l := &launcher{dir: dir, quit: make(chan int, 4)}
	l.pick, l.pickLoaded = picked{Key: "k", Env: pin, Name: "US-NY#872"}, true
	writeWhole(pickFile(dir), l.pick)
	l.work.Lock()
	l.startVPN([]string{"COAXIAL_FAKE_VPN_REFUSE=1", pin}, nil, "latest")
	l.work.Unlock()
	waitFor(t, "the server chosen was kept after gluetun refused it", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.pick == (picked{})
	})
	if _, err := os.Stat(pickFile(dir)); !os.IsNotExist(err) {
		t.Errorf("pick.json is still there (%v): the next container start would name the refused server again", err)
	}
}

// A server named in the settings by hand is never Coaxial's to drop, even when gluetun refuses to start.
func TestRefusedStartKeepsAnUnrelatedChoice(t *testing.T) {
	useProgram(t, os.Args[0])
	old := retryEvery
	retryEvery = time.Hour
	t.Cleanup(func() { retryEvery = old })
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "gluetun"), 0o755)
	chosen := picked{Key: "k", Env: "SERVER_NAMES=US-NY#601", Name: "US-NY#601"}
	l := &launcher{dir: dir, quit: make(chan int, 4)}
	l.pick, l.pickLoaded = chosen, true
	writeWhole(pickFile(dir), chosen)
	l.work.Lock()
	l.startVPN([]string{"COAXIAL_FAKE_VPN_REFUSE=1", "SERVER_NAMES=SOMETHING-ELSE"}, nil, "latest")
	l.work.Unlock()
	waitFor(t, "the VPN program did not end", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.vpn == nil
	})
	time.Sleep(200 * time.Millisecond) // (the end is handled just after l.vpn is cleared)
	l.mu.Lock()
	got := l.pick
	l.mu.Unlock()
	if got != chosen {
		t.Errorf("the choice was changed to %+v by a start that did not name it", got)
	}
	if _, err := os.Stat(pickFile(dir)); err != nil {
		t.Errorf("pick.json went away: %v", err)
	}
}

// Two failed starts in a row (an undone update starts the VPN while the first one's retry is pending) must leave
// one retry, not two chains of starts side by side.
func TestBackToBackFailuresLeaveOneRetry(t *testing.T) {
	useProgram(t, os.Args[0])
	old, oldApply := retryEvery, retryApply
	retryEvery = 400 * time.Millisecond
	var calls atomic.Int32
	retryApply = func(*launcher) { calls.Add(1) }
	t.Cleanup(func() { retryEvery, retryApply = old, oldApply })
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)}
	ended := func() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.vpn == nil }
	for i := 0; i < 2; i++ {
		l.work.Lock()
		l.startVPN([]string{"COAXIAL_FAKE_VPN_REFUSE=1"}, nil, "latest")
		l.work.Unlock()
		waitFor(t, "the VPN program did not end", ended)
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(3 * retryEvery)
	if n := calls.Load(); n != 1 {
		t.Errorf("%d retries ran after two failed starts in a row, want 1", n)
	}
}
