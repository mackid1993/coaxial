//go:build native

// The proxy part's way out in a native build: every connection to a provider (and the address look-up, and the
// SOCKS5 part's) is asked of the VPN part over its private socket and goes through the tunnel. There is no
// other way out: with the VPN part down, a connection fails, it never goes out over the home connection.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	probing "github.com/prometheus-community/pro-bing"
)

// dialVia: a connection to addr through the tunnel. kind: p (plain), g (must not lead home), s (SOCKS5 rule).
func dialVia(ctx context.Context, kind, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", dialSocket())
	if err != nil {
		return nil, errors.New("the VPN is not running")
	}
	stop := context.AfterFunc(ctx, func() { c.SetDeadline(time.Now()) }) // (the caller gave up: so does the wait)
	defer stop()
	if _, err := io.WriteString(c, kind+" "+addr+"\n"); err != nil {
		c.Close()
		return nil, err
	}
	// The answer is read a byte at a time: what follows it is the provider's and is left for the caller.
	var line []byte
	one := make([]byte, 1)
	for len(line) < 600 {
		if _, err := c.Read(one); err != nil {
			c.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		if one[0] == '\n' {
			break
		}
		line = append(line, one[0])
	}
	if !stop() { // (the deadline was set as the answer came in)
		c.Close()
		return nil, ctx.Err()
	}
	c.SetDeadline(time.Time{})
	switch answer := string(line); {
	case answer == "ok":
		return c, nil
	case answer == "refused":
		c.Close()
		return nil, &refused{status: 403}
	case answer == "notallowed":
		c.Close()
		return nil, errNotAllowed
	default:
		c.Close()
		return nil, errors.New(strings.TrimPrefix(answer, "fail "))
	}
}

// nativeProviderDial: the proxy part's connections. One a redirect led to (guardKey) must not lead home, as the
// container's dialer checks at connect time.
func nativeProviderDial(ctx context.Context, network, addr string) (net.Conn, error) {
	kind := "p"
	if ctx.Value(guardKey{}) != nil {
		kind = "g"
	}
	return dialVia(ctx, kind, addr)
}

func nativeSocksDial(ctx context.Context, network, addr string) (net.Conn, error) {
	return dialVia(ctx, "s", addr)
}

// askVPN: a question to the VPN part's control page.
func askVPN(ctx context.Context, path string, v any) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://vpn"+path, nil)
	r, err := (&http.Client{Timeout: 12 * time.Second, Transport: controlTransport}).Do(req)
	if err != nil {
		return errors.New("the VPN is not running")
	}
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(v)
}

// nativeLookup: a name looked up inside the tunnel (leadsHome), never with the home connection's name server.
func nativeLookup(ctx context.Context, host string) ([]net.IPAddr, error) {
	var in struct {
		IPs   []string `json:"ips"`
		Error string   `json:"error"`
	}
	if err := askVPN(ctx, "/resolve?host="+url.QueryEscape(host), &in); err != nil {
		return nil, err
	}
	if in.Error != "" {
		return nil, errors.New(in.Error)
	}
	var out []net.IPAddr
	for _, s := range in.IPs {
		if ip := net.ParseIP(s); ip != nil {
			out = append(out, net.IPAddr{IP: ip})
		}
	}
	return out, nil
}

// vpnPing: the round trip through the tunnel, for the status page (the VPN part pings through it).
func vpnPing() (float64, bool) {
	var in struct {
		OK bool    `json:"ok"`
		MS float64 `json:"ms"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if askVPN(ctx, "/ping", &in) != nil || !in.OK {
		return 0, false
	}
	return in.MS, true
}

// pingUnprivileged: the server picker's pings, from outside the tunnel, without administrator rights (a
// datagram ping socket: macOS allows it to anyone, Linux to the groups in net.ipv4.ping_group_range).
func pingUnprivileged(ctx context.Context, ip string, count int) ([]time.Duration, int, error) {
	p, err := probing.NewPinger(ip)
	if err != nil {
		return nil, 0, err
	}
	p.Count, p.Interval, p.Timeout = count, probeGap, time.Duration(count)*probeGap+probeWait
	p.SetPrivileged(false)
	if err := p.RunWithContext(ctx); err != nil {
		return nil, 0, err
	}
	st := p.Statistics()
	return st.Rtts, st.PacketsSent, nil
}
