//go:build native

package main

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/tun/netstack"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// A provider connection through the tunnel offers about providerWindow: a sender whose data is never read
// gets about that much in (plus its own 4 KB send buffer). Uncapped, gVisor offered about 516 KB.
func TestNativeProviderWindowIsCapped(t *testing.T) {
	ip := netip.MustParseAddr("192.0.2.1")
	tdev, tnet, err := netstack.CreateNetTUN([]netip.Addr{ip}, nil, 1420)
	if err != nil {
		t.Fatal(err)
	}
	defer tdev.Close()
	s := netStack(tnet)
	if s == nil {
		t.Fatal("the gVisor stack behind netstack.Net was not found")
	}

	// The provider: a listener whose send buffer is the smallest gVisor allows, so what it gets out is what
	// the other side's window lets in.
	var wq waiter.Queue
	lep, terr := s.NewEndpoint(tcp.ProtocolNumber, ipv4.ProtocolNumber, &wq)
	if terr != nil {
		t.Fatal(terr)
	}
	lep.SocketOptions().SetSendBufferSize(4096, true)
	if terr := lep.Bind(tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(ip.As4()), Port: 8080}); terr != nil {
		t.Fatal(terr)
	}
	if terr := lep.Listen(4); terr != nil {
		t.Fatal(terr)
	}
	defer lep.Close()
	sent := make(chan int, 1)
	go func() {
		entry, incoming := waiter.NewChannelEntry(waiter.ReadableEvents)
		wq.EventRegister(&entry)
		defer wq.EventUnregister(&entry)
		ep, cwq, terr := lep.Accept(nil)
		for _, ok := terr.(*tcpip.ErrWouldBlock); ok; _, ok = terr.(*tcpip.ErrWouldBlock) {
			<-incoming
			ep, cwq, terr = lep.Accept(nil)
		}
		if terr != nil {
			sent <- -1
			return
		}
		ep.SocketOptions().SetSendBufferSize(4096, true)
		c := gonet.NewTCPConn(cwq, ep)
		defer c.Close()
		buf, total := make([]byte, 16<<10), 0
		for {
			c.SetWriteDeadline(time.Now().Add(time.Second))
			n, err := c.Write(buf)
			total += n
			if err != nil {
				sent <- total
				return
			}
		}
	}()

	tun := &tunnel{net: tnet}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := tun.dialOut(ctx, "p", ip, "8080")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var got int
	select {
	case got = <-sent:
	case <-time.After(20 * time.Second):
		t.Fatal("the sender never stalled")
	}
	t.Logf("the provider got %d bytes in before the window closed (cap %d)", got, providerWindow)
	if got < providerWindow*3/4 || got > providerWindow+64<<10 {
		t.Errorf("a provider connection let %d bytes in unread, want about %d", got, providerWindow)
	}
}
