package main

import (
	"context"
	"net"
	"syscall"
	"testing"
)

// A connection to a provider offers a bounded receive buffer, as a player straight at the provider does, not
// the kernel's autotuned tens of megabytes that let a provider burst a whole segment through the VPN at once.
func TestProviderConnectionReceiveBufferIsBounded(t *testing.T) {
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
	c, err := dialer.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	raw.Control(func(fd uintptr) { got, err = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF) })
	if err != nil {
		t.Fatal(err)
	}
	// (Linux keeps twice what was asked for, for its own bookkeeping.)
	if got < providerRcvBuf || got > 2*providerRcvBuf {
		t.Errorf("a provider connection's receive buffer is %d bytes, want %d to %d", got, providerRcvBuf, 2*providerRcvBuf)
	}
}
