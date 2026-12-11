package main

import (
	"context"
	"syscall"
	"testing"
)

// fdConn: a socket not yet connected, handed to the dialer's setup as the standard library would.
type fdConn int

func (c fdConn) Control(f func(fd uintptr)) error    { f(uintptr(c)); return nil }
func (c fdConn) Read(f func(fd uintptr) bool) error  { return nil }
func (c fdConn) Write(f func(fd uintptr) bool) error { return nil }

// A connection to a provider offers a fixed window of at most 256 KB. The receive buffer alone left the kernel
// to pick anywhere from 400 to 600 KB, and the provider sends a whole window per round trip: at a few ms to the
// server that is most of a gigabit for every segment of video, and packets of those bursts went missing. The cap
// is set before the connection is made, as the buffer is, and holds whatever buffer the kernel ends up with.
func TestProviderConnectionWindowIsClamped(t *testing.T) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := dialer.ControlContext(context.Background(), "tcp4", "192.0.2.10:443", fdConn(fd)); err != nil {
		t.Fatal(err)
	}
	got, err := syscall.GetsockoptInt(fd, syscall.IPPROTO_TCP, syscall.TCP_WINDOW_CLAMP)
	if err != nil {
		t.Fatal(err)
	}
	if got <= 0 || got > 256<<10 {
		t.Errorf("a provider connection may offer a window of %d bytes (0: no cap), want at most %d", got, 256<<10)
	}
}
