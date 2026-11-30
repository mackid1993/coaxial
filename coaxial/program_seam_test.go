package main

import (
	"os"
	"testing"
	"time"
)

// No test reaches gluetun's real registries, and a VPN that waits for its program is not tried again behind a
// test's back: tests that need either set them themselves.
func TestMain(m *testing.M) {
	registries, retryEvery = nil, time.Hour
	os.Exit(m.Run())
}

// useProgram: for this test, every start of the VPN runs file as the VPN program (as a copy kept would be).
func useProgram(t *testing.T, file string) {
	t.Helper()
	old := programFor
	programFor = func(l *launcher, tag string) program {
		p := program{Path: file, Source: "cached", Tag: tag, Version: "stand-in"}
		l.mu.Lock()
		l.prog = p
		l.mu.Unlock()
		return p
	}
	t.Cleanup(func() { programFor = old })
}
