// Hooks for the native builds (native*.go, built with -tags native). In the Docker image, built without that
// tag, every hook keeps the value written here and the program behaves exactly as it did before they existed:
// gluetun is the VPN, and the proxy part reaches providers through the container's own network.
package main

import (
	"context"
	"net"
	"net/http"
)

// nativeVPN: the VPN is Coaxial's own built-in WireGuard (native builds), not a downloaded gluetun.
var nativeVPN bool

// nativeMain: a native build's own commands and parts, asked first by mainCode. done=false: mainCode goes on
// as it always did.
var nativeMain func(mode string) (code int, done bool)

// providerDial: how the proxy part connects to a provider (and to the address look-up). In the container that is
// a plain connection: gluetun has made the tunnel the container's only way out.
var providerDial = dialer.DialContext

// dialProvider: what the proxy part's transports dial with (a function, so a native build can set providerDial
// in its init, after the transports were made).
func dialProvider(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := providerDial(ctx, network, addr)
	if err == nil && providerWindow > 0 {
		// The window clamp set before connect (the dialer's ControlContext) only shapes the handshake: the
		// kernel was measured offering 409 to 606 KB on such connections anyway. Set on the connected socket,
		// it caps the window the provider is offered from then on.
		if tc, ok := c.(*net.TCPConn); ok {
			if raw, rerr := tc.SyscallConn(); rerr == nil {
				raw.Control(func(fd uintptr) { clampWindow(int(fd)) })
			}
		}
	}
	return c, err
}

// lookupIPAddr: how a server name is looked up before a redirect is followed (leadsHome). In the container: the
// system's own lookup, which gluetun sends through the tunnel.
var lookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host) // (read at each call: a test puts its own resolver in place)
}

// socksDial: how the SOCKS5 part connects to a destination.
var socksDial = socksDialer.DialContext

// partEnv: what else the proxy or SOCKS part is started with (nothing in the container).
var partEnv = func(dir string) []string { return nil }

// controlTransport: how the launcher reaches the VPN's control page (nil: the standard one, as before).
var controlTransport http.RoundTripper

// vpnTypes: the connection types the page offers.
var vpnTypes = []string{"wireguard", "openvpn"}

// nativeCheck: a native build's look for a newer Coaxial, in place of the look for a newer gluetun.
var nativeCheck func(l *launcher, who string) map[string]any

// nativeUpdate: a native build's "Update now": the newer Coaxial is installed and Coaxial started again.
var nativeUpdate func(l *launcher, w http.ResponseWriter)

// suggestedPorts: the providers' ports a native build's setup asked for, offered when a provider is added on the page.
var suggestedPorts []int
