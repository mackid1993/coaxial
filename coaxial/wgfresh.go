package main

import (
	"net"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl"
)

// WireGuard's own word on whether its tunnel is alive, read from the kernel, which sends nothing. With a
// keepalive every 25 s (gluetunEnv) a live tunnel makes a new handshake with its server about every two
// minutes, whether video flows or not. A handshake older than wgStale (WireGuard's Reject-After-Time, 180 s)
// means the server has not answered for that long: the tunnel is dead, whatever a check inside the container
// says. gluetun's own checks are pointed at the container's loopback for WireGuard (gluetunEnv) so that they
// send nothing through the tunnel, and so cannot tell this themselves.

// wgStale: the oldest handshake of a live tunnel.
var wgStale = 180 * time.Second

// tunnelHandshake: the last handshake of the tunnel's server (zero: none yet, or no tunnel). ok: it could be
// read (false: not a WireGuard tunnel of the kernel's, or this program may not ask). A variable for the tests.
var tunnelHandshake = func() (at time.Time, ok bool) {
	idx := tunnelLink()
	if idx == 0 {
		return time.Time{}, true // (no tunnel: not up)
	}
	ifc, err := net.InterfaceByIndex(idx)
	if err != nil {
		return time.Time{}, false
	}
	c, err := wgctrl.New()
	if err != nil {
		return time.Time{}, false
	}
	defer c.Close()
	d, err := c.Device(ifc.Name)
	if err != nil || len(d.Peers) == 0 {
		return time.Time{}, false
	}
	for _, p := range d.Peers {
		if p.LastHandshakeTime.After(at) {
			at = p.LastHandshakeTime
		}
	}
	return at, true
}

// wgUnread: logged once when the handshake cannot be read (gluetun's own word then stands alone).
var wgUnread bool

// handshakeFresh: for a WireGuard VPN, whether its last handshake is recent enough for the tunnel to be alive.
// Any other VPN, the built-in one (which judges its tunnel itself, native_vpn.go), or a handshake that cannot be
// read: true, and gluetun's own check decides as before.
func handshakeFresh(env []string) bool {
	if nativeVPN || !isWireGuard(env) {
		return true
	}
	at, ok := tunnelHandshake()
	if !ok {
		if !wgUnread {
			wgUnread = true
			warn("VPN: WireGuard's last handshake could not be read; gluetun's own check alone says whether the VPN is up")
		}
		return true
	}
	return !at.IsZero() && time.Since(at) <= wgStale
}

// isWireGuard: gluetun is started for WireGuard (VPN_TYPE; gluetun's own default is OpenVPN).
func isWireGuard(env []string) bool {
	t := ""
	for _, kv := range env {
		if v, found := strings.CutPrefix(kv, "VPN_TYPE="); found {
			t = v
		}
	}
	return strings.EqualFold(strings.TrimSpace(t), "wireguard")
}
