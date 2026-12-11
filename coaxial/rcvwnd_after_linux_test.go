package main

import (
	"context"
	"net"
	"syscall"
	"testing"
)

// A connected provider connection keeps the window clamp: the kernel cannot offer the provider more than
// providerWindow, whatever receive buffer it picked (it offered 409 to 606 KB with the clamp set only before
// connect).
func TestConnectedProviderConnectionWindowIsClamped(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			defer c.Close()
			c.Read(make([]byte, 1))
		}
	}()
	c, err := dialProvider(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	raw.Control(func(fd uintptr) {
		got, err = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_WINDOW_CLAMP)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got <= 0 || got > providerWindow {
		t.Errorf("a connected provider connection's window clamp is %d bytes, want 1 to %d", got, providerWindow)
	}
}
