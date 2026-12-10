package main

import (
	"testing"
	"time"
)

// The tests' stand-in tunnels are no kernel WireGuard: their handshake reads as just made, so gluetun's word (or
// the stand-in's) decides, as before. TestTunnelUpNeedsAFreshHandshake sets its own.
func init() { tunnelHandshake = func() (time.Time, bool) { return time.Now(), true } }

// With WireGuard, gluetun's checks stay inside the container, so the tunnel is called up only while WireGuard's
// last handshake is recent; a handshake that cannot be read leaves gluetun's word alone; OpenVPN is unchanged.
func TestTunnelUpNeedsAFreshHandshake(t *testing.T) {
	was := tunnelHandshake
	t.Cleanup(func() { tunnelHandshake = was })
	wg := []string{"VPN_TYPE=wireguard"}
	for _, c := range []struct {
		name string
		at   time.Time
		ok   bool
		env  []string
		want bool
	}{
		{"a handshake 10 s ago", time.Now().Add(-10 * time.Second), true, wg, true},
		{"a handshake 170 s ago", time.Now().Add(-170 * time.Second), true, wg, true},
		{"a handshake 200 s ago (the server stopped answering)", time.Now().Add(-200 * time.Second), true, wg, false},
		{"no handshake yet, or no tunnel", time.Time{}, true, wg, false},
		{"not readable", time.Time{}, false, wg, true},
		{"OpenVPN", time.Now().Add(-time.Hour), true, []string{"VPN_TYPE=openvpn"}, true},
		{"no type (gluetun's default, OpenVPN)", time.Time{}, true, nil, true},
	} {
		tunnelHandshake = func() (time.Time, bool) { return c.at, c.ok }
		if got := handshakeFresh(c.env); got != c.want {
			t.Errorf("%s: the tunnel reads as up %v, want %v", c.name, got, c.want)
		}
	}
}

// WireGuard: gluetun's ping and connection go to the container's own loopback, so nothing of gluetun's goes
// through the tunnel; OpenVPN keeps the small outside targets.
func TestGluetunChecksStayInsideForWireGuard(t *testing.T) {
	parse := func(vpn string) *settings {
		s := &settings{}
		if err := s.parse([]byte(`{"vpn":{"service_provider":"custom"` + vpn + `}}`)); err != nil {
			t.Fatal(err)
		}
		return s
	}
	wg := startedOver(t, parse(`,"type":"wireguard"`))
	if wg["HEALTH_ICMP_TARGET_IPS"] != "127.0.0.1" || wg["HEALTH_TARGET_ADDRESSES"] != "127.0.0.1:8000" {
		t.Errorf("WireGuard: gluetun pings %q and connects to %q, want 127.0.0.1 and 127.0.0.1:8000",
			wg["HEALTH_ICMP_TARGET_IPS"], wg["HEALTH_TARGET_ADDRESSES"])
	}
	ov := startedOver(t, parse(`,"type":"openvpn"`))
	if ov["HEALTH_ICMP_TARGET_IPS"] != "1.1.1.1" || ov["HEALTH_TARGET_ADDRESSES"] != "1.1.1.1:53" {
		t.Errorf("OpenVPN: gluetun pings %q and connects to %q, want 1.1.1.1 and 1.1.1.1:53",
			ov["HEALTH_ICMP_TARGET_IPS"], ov["HEALTH_TARGET_ADDRESSES"])
	}
	s := parse(`,"type":"wireguard","extra":{"HEALTH_ICMP_TARGET_IPS":"192.0.2.1"}`)
	if v := startedOver(t, s)["HEALTH_ICMP_TARGET_IPS"]; v != "192.0.2.1" {
		t.Errorf("HEALTH_ICMP_TARGET_IPS under vpn.extra, and gluetun pings %q", v)
	}
}
