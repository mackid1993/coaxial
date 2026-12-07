//go:build !native

package main

import (
	"sort"
	"syscall"
	"time"
)

// vpnPing: round trip to the VPN server in ms. A packet allowed one hop dies there and its "time exceeded"
// lands in the socket's error queue (IP_RECVERR): no raw socket or privilege needed.
func vpnPing() (float64, bool) {
	var times []float64
	for n := 0; n < 3; n++ {
		func() {
			fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
			if err != nil {
				return
			}
			defer syscall.Close(fd)
			syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_TTL, 1)
			syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_RECVERR, 1)
			syscall.SetNonblock(fd, true)
			start := mono()
			if syscall.Sendto(fd, []byte{0}, 0, &syscall.SockaddrInet4{Port: 33434 + n, Addr: [4]byte{1, 1, 1, 1}}) != nil {
				return
			}
			oob := make([]byte, 512)
			for mono()-start < 1 {
				_, oobn, _, _, err := syscall.Recvmsg(fd, make([]byte, 64), oob, syscall.MSG_ERRQUEUE)
				if err == syscall.EAGAIN {
					time.Sleep(2 * time.Millisecond)
					continue
				}
				notes, _ := syscall.ParseSocketControlMessage(oob[:oobn])
				for _, m := range notes {
					if err == nil && len(m.Data) > 5 && m.Data[4] == 2 && m.Data[5] == 11 { // ICMP time exceeded
						times = append(times, (mono()-start)*1000)
						break
					}
				}
				return
			}
		}()
	}
	if len(times) == 0 {
		return 0, false
	}
	sort.Float64s(times)
	return times[len(times)/2], true
}
