//go:build native

// The window a provider connection offers, in a native build. The tunnel's TCP is gVisor's (wireguard-go's
// netstack), not the kernel's, so the Docker build's socket options (providerRcvBuf, clampWindow) never reach it.
// gVisor offers about half of the connection's receive buffer as its window (measured: 1 MB, its default, let
// 516 KB in unread; 256 KB let 132 KB in), so a buffer of twice providerWindow, set before the connection opens
// (the window scale is picked from it then), caps the window at the same number as Docker. A buffer set this
// way is not grown by gVisor's receive-buffer tuning.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"strconv"
	"unsafe"

	"golang.zx2c4.com/wireguard/tun/netstack"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// netStack: the gVisor stack behind a netstack.Net. wireguard-go keeps it in an unexported field and offers
// no other way to set an option on a connection before it opens; the field is found by name and type, and
// nil (the plain dial, uncapped) is the answer if a wireguard-go update renames or retypes it.
func netStack(n *netstack.Net) *stack.Stack {
	if n == nil {
		return nil
	}
	f := reflect.ValueOf(n).Elem().FieldByName("stack")
	if !f.IsValid() || f.Type() != reflect.TypeOf((*stack.Stack)(nil)) {
		return nil
	}
	return *(**stack.Stack)(unsafe.Pointer(f.UnsafeAddr()))
}

// dialOut: a connection through the tunnel for dialFor. A provider's (kind p or g) offers at most
// providerWindow; the SOCKS5 part's (s) is left as gVisor makes it, as in Docker, where its dial is not capped.
func (t *tunnel) dialOut(ctx context.Context, kind string, ip netip.Addr, port string) (net.Conn, error) {
	addr := net.JoinHostPort(ip.String(), port)
	pn, err := strconv.ParseUint(port, 10, 16)
	s := netStack(t.net)
	if kind == "s" || providerWindow <= 0 || s == nil || err != nil || !ip.Is4() {
		return t.net.DialContext(ctx, "tcp4", addr)
	}
	c, err := dialCapped(ctx, s, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(ip.As4()), Port: uint16(pn)}, 2*providerWindow)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// dialCapped: gonet.DialContextTCP, with the receive buffer set to rcvBuf before the connection opens.
func dialCapped(ctx context.Context, s *stack.Stack, addr tcpip.FullAddress, rcvBuf int) (*gonet.TCPConn, error) {
	var wq waiter.Queue
	ep, terr := s.NewEndpoint(tcp.ProtocolNumber, ipv4.ProtocolNumber, &wq)
	if terr != nil {
		return nil, errors.New(terr.String())
	}
	ep.SocketOptions().SetReceiveBufferSize(int64(rcvBuf), true)
	entry, ready := waiter.NewChannelEntry(waiter.WritableEvents)
	wq.EventRegister(&entry)
	defer wq.EventUnregister(&entry)
	if err := ctx.Err(); err != nil {
		ep.Close()
		return nil, err
	}
	terr = ep.Connect(addr)
	if _, ok := terr.(*tcpip.ErrConnectStarted); ok {
		select {
		case <-ctx.Done():
			ep.Close()
			return nil, ctx.Err()
		case <-ready:
		}
		terr = ep.LastError()
	}
	if terr != nil {
		ep.Close()
		return nil, &net.OpError{Op: "connect", Net: "tcp", Addr: &net.TCPAddr{IP: net.IP(addr.Addr.AsSlice()), Port: int(addr.Port)},
			Err: fmt.Errorf("%s", terr)}
	}
	return gonet.NewTCPConn(&wq, ep), nil
}
