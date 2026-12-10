//go:build native

// The VPN part of a native build: WireGuard inside this program, in gluetun's place. It reads gluetun's own
// variables (the launcher hands it the same ones it hands gluetun), picks a server from the same lists by the
// same rule (selection.accepts, serverfilter.go), and connects to it with wireguard-go on gVisor's network
// stack. Nothing on the machine changes: there is no network interface, and the only way into the tunnel is
// the private socket the proxy part dials through (dial.sock). gluetun's defaults are kept where they matter:
// WireGuard ports and interface addresses per service (gluetun's internal/provider/*/connection.go and
// internal/configuration/settings/wireguard.go, MIT), and a packet size of 1320 unless WIREGUARD_MTU says
// otherwise.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	wgconn "golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

// wgPorts: each service's WireGuard port, as gluetun has it (NewConnectionDefaults(..., wireguardPort)).
var wgPorts = map[string]uint16{"airvpn": 1637, "fastestvpn": 51820, "ivpn": 58237, "mullvad": 51820, "nordvpn": 51820,
	"protonvpn": 51820, "surfshark": 51820, "windscribe": 1194}

// wgAddresses: the interface address a service gives every user, as gluetun has it (Wireguard.setDefaults).
var wgAddresses = map[string]string{"nordvpn": "10.5.0.2/32", "protonvpn": "10.2.0.2/32"}

const (
	defaultMTU = 1320              // gluetun's packet size in Coaxial (gluetunEnv): what the path is known to carry
	deadMove   = time.Minute       // no data through the tunnel and no test connection through it for this long: another server
	healthKeep = 10 * time.Second  // a health answer is kept this long
	rxFresh    = 15 * time.Second  // data came through this recently: the tunnel works, no test connection is made
	hsFresh    = 180 * time.Second // a handshake this recent: the tunnel works (WireGuard drops keys older than this)
	// unansweredBytes: this much sent through the tunnel with nothing back for rxFresh means it is dead: more than
	// two keepalives (32 bytes each), as much as one handshake initiation (148) or a connection's first packet.
	unansweredBytes = 148
	dialTimeout     = 30 * time.Second
)

// wgEntry: a server as the lists give it, with its WireGuard key.
type wgEntry struct {
	serverEntry
	WgPubKey string `json:"wgpubkey"`
}

// wgPlan: what to connect to, and with what.
type wgPlan struct {
	service, name, city, country string
	endpoint                     netip.AddrPort
	serverKey, privateKey, psk   string // hex
	addresses                    []netip.Addr
	dns                          []netip.Addr
	mtu, keepalive               int
	pinned                       bool // a server named in the settings (or the user's own): never moved away from
}

// hexKey: a WireGuard key as written in the settings (base64) in the form wireguard-go reads (hex).
func hexKey(what, b64 string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil || len(raw) != 32 {
		return "", fmt.Errorf("the %s is not a WireGuard key (44 characters of base64)", what)
	}
	return hex.EncodeToString(raw), nil
}

// readServers: the service's servers from the lists the launcher keeps (gluetun's format and folder).
func readServers(dir, service string) ([]wgEntry, error) {
	var manifest map[string]json.RawMessage
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("no server lists yet (%s)", plain(err))
	}
	json.Unmarshal(data, &manifest)
	var m struct {
		Filepath string `json:"filepath"`
	}
	if json.Unmarshal(manifest[service], &m) != nil || m.Filepath == "" {
		return nil, fmt.Errorf("there is no server list for %q; the built-in VPN knows %s", service, strings.Join(knownServices(manifest), ", "))
	}
	var file struct {
		Servers []wgEntry `json:"servers"`
	}
	data, err = os.ReadFile(m.Filepath)
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	if err != nil {
		return nil, fmt.Errorf("the server list for %s could not be read: %s", service, plain(err))
	}
	return file.Servers, nil
}

func knownServices(manifest map[string]json.RawMessage) []string {
	var out []string
	for k := range manifest {
		if k != "version" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return append(out, "custom")
}

// planFrom: gluetun's variables to a connection. avoid: a server not to pick again (moving off a dead one).
func planFrom(env map[string]string, dir, avoid string) (*wgPlan, error) {
	service := strings.ToLower(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"]))
	if service == "" {
		return nil, errors.New("no VPN service is set")
	}
	if t := strings.ToLower(strings.TrimSpace(env["VPN_TYPE"])); t != "wireguard" {
		return nil, errors.New("this build of Coaxial connects with WireGuard only: set the connection type to WireGuard (OpenVPN needs the Docker image)")
	}
	p := &wgPlan{service: service, mtu: defaultMTU}
	var list []wgEntry
	var err error
	if service != "custom" { // (first: a service with no WireGuard servers is the thing to say)
		if list, err = readServers(dir, service); err != nil {
			return nil, err
		}
	}
	if p.privateKey, err = hexKey("WireGuard private key", env["WIREGUARD_PRIVATE_KEY"]); err != nil {
		if env["WIREGUARD_PRIVATE_KEY"] == "" {
			return nil, errors.New("the WireGuard private key is not set")
		}
		return nil, err
	}
	if v := strings.TrimSpace(env["WIREGUARD_PRESHARED_KEY"]); v != "" {
		if p.psk, err = hexKey("WireGuard pre-shared key", v); err != nil {
			return nil, err
		}
	} else if service == "airvpn" {
		return nil, errors.New("AirVPN needs the WireGuard pre-shared key (WIREGUARD_PRESHARED_KEY)")
	}
	addrs := strings.TrimSpace(env["WIREGUARD_ADDRESSES"])
	if addrs == "" {
		addrs = strings.TrimSpace(env["WIREGUARD_ADDRESS"])
	}
	if addrs == "" {
		addrs = wgAddresses[service]
	}
	for _, a := range strings.Split(addrs, ",") {
		if a = strings.TrimSpace(a); a == "" {
			continue
		}
		if !strings.Contains(a, "/") {
			a += "/32"
		}
		pre, err := netip.ParsePrefix(a)
		if err != nil {
			return nil, fmt.Errorf("the WireGuard address %q is not an address", a)
		}
		if pre.Addr().Is4() { // (the tunnel carries IPv4 only: names are looked up for IPv4 alone, nothing waits on IPv6)
			p.addresses = append(p.addresses, pre.Addr())
		}
	}
	if len(p.addresses) == 0 {
		return nil, errors.New("the WireGuard addresses are not set (an IPv4 address from your VPN account, such as 10.64.0.2/32)")
	}
	if v := strings.TrimSpace(env["WIREGUARD_MTU"]); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 576 && n <= 9000 {
			p.mtu = n
		}
	}
	if v := strings.TrimSpace(env["WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL"]); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			p.keepalive = int(d.Seconds())
		} else if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.keepalive = n
		}
	}
	p.dns = dnsFrom(env)
	var port uint16
	if v := strings.TrimSpace(env["WIREGUARD_ENDPOINT_PORT"]); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("WIREGUARD_ENDPOINT_PORT must be a port number")
		}
		port = uint16(n)
	}
	var ip netip.Addr
	if v := strings.TrimSpace(env["WIREGUARD_ENDPOINT_IP"]); v != "" {
		if ip, err = netip.ParseAddr(v); err != nil {
			return nil, errors.New("WIREGUARD_ENDPOINT_IP must be an IP address")
		}
	}
	key := strings.TrimSpace(env["WIREGUARD_PUBLIC_KEY"])
	if service == "custom" {
		if !ip.IsValid() || port == 0 || key == "" {
			return nil, errors.New("your own WireGuard server needs WIREGUARD_ENDPOINT_IP, WIREGUARD_ENDPOINT_PORT and WIREGUARD_PUBLIC_KEY")
		}
		if p.serverKey, err = hexKey("server's public key", key); err != nil {
			return nil, err
		}
		p.endpoint, p.name, p.pinned = netip.AddrPortFrom(ip, port), ip.String(), true
		return p, nil
	}
	sel := selectionFrom(env)
	var fit []wgEntry
	for _, s := range list {
		if sel.accepts(s.serverEntry, true) && (s.WgPubKey != "" || key != "") && len(v4(s.IPs)) > 0 || ip.IsValid() && sel.accepts(s.serverEntry, true) {
			fit = append(fit, s)
		}
	}
	if len(fit) == 0 {
		return nil, errors.New("no WireGuard server of " + service + " fits the settings (country, city, server name)")
	}
	p.pinned = len(sel.names) > 0 || len(sel.hosts) > 0 || ip.IsValid()
	if len(fit) > 1 && avoid != "" { // (moving off a dead one: any other)
		var others []wgEntry
		for _, s := range fit {
			if serverName(s) != avoid {
				others = append(others, s)
			}
		}
		if len(others) > 0 {
			fit = others
		}
	}
	s := fit[rand.IntN(len(fit))] // (gluetun picks at random among those that fit; Coaxial's picker names one)
	if !ip.IsValid() {
		ips := v4(s.IPs)
		ip = ips[rand.IntN(len(ips))]
	}
	if port == 0 {
		port = wgPorts[service]
	}
	if port == 0 {
		port = 51820
	}
	if key == "" {
		key = s.WgPubKey
	}
	if p.serverKey, err = hexKey("server's public key", key); err != nil {
		return nil, err
	}
	p.endpoint, p.name, p.city, p.country = netip.AddrPortFrom(ip, port), serverName(s), s.City, s.Country
	return p, nil
}

func serverName(s wgEntry) string { return or(s.ServerName, s.Hostname) }

func v4(list []string) []netip.Addr {
	var out []netip.Addr
	for _, s := range list {
		if a, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil && a.Is4() {
			out = append(out, a)
		}
	}
	return out
}

// dnsFrom: the name servers asked inside the tunnel: the plain ones set for gluetun (DNS_UPSTREAM_PLAIN_ADDRESSES
// with DNS_UPSTREAM_RESOLVER_TYPE=plain, as NordVPN's own), else Cloudflare's. Inside the tunnel either way:
// a lookup never goes to the home connection's name server.
func dnsFrom(env map[string]string) []netip.Addr {
	var out []netip.Addr
	if strings.EqualFold(strings.TrimSpace(env["DNS_UPSTREAM_RESOLVER_TYPE"]), "plain") {
		for _, s := range strings.Split(env["DNS_UPSTREAM_PLAIN_ADDRESSES"], ",") {
			s = strings.TrimSpace(s)
			if ap, err := netip.ParseAddrPort(s); err == nil && ap.Addr().Is4() {
				out = append(out, ap.Addr())
			} else if a, err := netip.ParseAddr(s); err == nil && a.Is4() {
				out = append(out, a)
			}
		}
	}
	if len(out) == 0 {
		out = []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("1.0.0.1")}
	}
	return out
}

// tunnel: one connection to a server.
type tunnel struct {
	plan *wgPlan
	dev  *device.Device
	net  *netstack.Net
}

func (p *wgPlan) uapi() string {
	var b strings.Builder
	fmt.Fprintf(&b, "private_key=%s\nreplace_peers=true\npublic_key=%s\n", p.privateKey, p.serverKey)
	if p.psk != "" {
		fmt.Fprintf(&b, "preshared_key=%s\n", p.psk)
	}
	fmt.Fprintf(&b, "endpoint=%s\nallowed_ip=0.0.0.0/0\n", p.endpoint)
	if p.keepalive > 0 {
		fmt.Fprintf(&b, "persistent_keepalive_interval=%d\n", p.keepalive)
	}
	return b.String()
}

// wgLog: wireguard-go's own messages, at the detailed level (its errors, at most one a minute at normal).
func wgLog() *device.Logger {
	var last atomic.Int64
	return &device.Logger{
		Verbosef: func(format string, a ...any) { lg.Trace().Msgf("WireGuard: "+format, a...) },
		Errorf: func(format string, a ...any) {
			if now := time.Now().Unix(); now-last.Load() >= 60 {
				last.Store(now)
				warn("VPN: WireGuard: "+format, a...)
			} else {
				lg.Debug().Msgf("WireGuard: "+format, a...)
			}
		},
	}
}

func connect(p *wgPlan) (*tunnel, error) {
	tdev, tnet, err := netstack.CreateNetTUN(p.addresses, p.dns, p.mtu)
	if err != nil {
		return nil, err
	}
	dev := device.NewDevice(tdev, wgconn.NewDefaultBind(), wgLog())
	if err := dev.IpcSet(p.uapi()); err != nil {
		dev.Close()
		return nil, err
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, err
	}
	return &tunnel{plan: p, dev: dev, net: tnet}, nil
}

// counters: bytes received from the server and the last handshake, from wireguard-go.
func (t *tunnel) counters() (rx int64, handshake time.Time) {
	rx, _, handshake = t.allCounters()
	return rx, handshake
}

// allCounters: counters, and the bytes sent through the tunnel.
func (t *tunnel) allCounters() (rx, tx int64, handshake time.Time) {
	got, err := t.dev.IpcGet()
	if err != nil {
		return 0, 0, time.Time{}
	}
	var sec int64
	for _, line := range strings.Split(got, "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "rx_bytes":
			rx, _ = strconv.ParseInt(v, 10, 64)
		case "tx_bytes":
			tx, _ = strconv.ParseInt(v, 10, 64)
		case "last_handshake_time_sec":
			sec, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	if sec > 0 {
		handshake = time.Unix(sec, 0)
	}
	return rx, tx, handshake
}

// vpnPart: the running VPN part.
type vpnPart struct {
	env map[string]string
	dir string
	cur atomic.Pointer[tunnel]

	mu       sync.Mutex
	lastRx   int64
	rxAt     time.Time // when data last came through
	txAtRx   int64     // bytes sent through the tunnel when data last came through
	probeAt  time.Time
	probeOK  bool
	goodAt   time.Time // when the tunnel last worked (data through it, or a test connection)
	upd      string    // the server-list refresh: "", running, completed, or what went wrong
	updating bool
}

func envMap() map[string]string {
	m := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func runVPNPart() int {
	v := &vpnPart{env: envMap()}
	v.dir = strings.TrimSuffix(v.env["STORAGE_SERVERS_DIRECTORY_PATH"], "/")
	if v.dir == "" {
		v.dir = filepath.Join(configDir(), "gluetun", "servers")
	}
	p, err := planFrom(v.env, v.dir, "")
	if err != nil {
		warn("VPN: %s", err)
		return 1
	}
	t, err := connect(p)
	if err != nil {
		warn("VPN: WireGuard could not start: %v", err)
		return 1
	}
	v.cur.Store(t)
	v.goodAt = time.Now()
	say("VPN: built-in WireGuard to %s (%s) at %s, packet size %d", p.name, place(p), p.endpoint, p.mtu)
	os.MkdirAll(runDir, 0o700)
	dl, err := listenUnix(dialSocket())
	if err != nil {
		warn("VPN: the private socket could not be opened: %v", err)
		return 1
	}
	cl, err := listenUnix(ctlSocket())
	if err != nil {
		warn("VPN: the control socket could not be opened: %v", err)
		return 1
	}
	go v.serveDial(dl)
	srv := &http.Server{Handler: v.control(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(cl)
	go v.watch()
	go v.updaterTimer()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	dl.Close()
	srv.Close()
	if t := v.cur.Load(); t != nil {
		t.dev.Close()
	}
	os.Remove(dialSocket())
	os.Remove(ctlSocket())
	return 0
}

func place(p *wgPlan) string {
	if p.city == "" {
		return or(p.country, p.service)
	}
	return p.city + ", " + p.country
}

// listenUnix: a socket only this user can use (a part started as nobody, when the launcher runs as root, too).
func listenUnix(path string) (net.Listener, error) {
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	mode := os.FileMode(0o600)
	if os.Getuid() == 0 {
		os.Chown(path, 65534, 65534)
	}
	os.Chmod(path, mode)
	return ln, nil
}

// tunnelGate: what the proxy part says about rule 1's quiet spell. answered: it did; playing: something plays
// now; quiet: nothing has for quietSpell, the time after its start included.
type tunnelGate struct{ answered, playing, quiet bool }

// askGate: the proxy part's word (a variable for the tests). The proxy part runs only once the VPN is up, so no
// answer means nothing can be playing through it yet.
var askGate = func() tunnelGate {
	var in struct {
		Playing []any
		Quiet   *float64 `json:"quiet_s"`
	}
	data, ok := askProxy("/playing", 2*time.Second)
	if !ok || json.Unmarshal(data, &in) != nil {
		return tunnelGate{}
	}
	playing := len(in.Playing) > 0
	return tunnelGate{answered: true, playing: playing, quiet: !playing && in.Quiet != nil && *in.Quiet >= quietSpell.Seconds()}
}

// healthJudge: rule 1's verdict on the tunnel. good: it works, judged without sending anything; probe: a test
// connection may be sent through it. Neither: no verdict (silence while something plays or the quiet spell
// runs is no failure, and nothing of Coaxial's own goes through the tunnel then). While something plays or
// the spell runs, the tunnel is judged only by WireGuard's own counters: data arriving, or a handshake under
// hsFresh old.
func healthJudge(now, rxAt, handshake time.Time, g tunnelGate) (good, probe bool) {
	if handshake.IsZero() {
		return false, !g.answered || g.quiet
	}
	if now.Sub(rxAt) < rxFresh {
		return true, false
	}
	if !g.answered || g.quiet {
		return false, true
	}
	return now.Sub(handshake) < hsFresh, false
}

// healthy: the tunnel works. Data that came through it in the last seconds says so; otherwise, only once nothing
// has played for the quiet spell (rule 1), one test connection through it (to HEALTH_TARGET_ADDRESS, as
// gluetun's health check, else 1.1.1.1:443), its answer kept healthKeep. Until then WireGuard's own counters
// are the only judge (healthJudge): nothing extra is sent while anything plays or the spell runs.
func (v *vpnPart) healthy() (bool, string) {
	t := v.cur.Load()
	if t == nil {
		return false, "not connected"
	}
	rx, tx, hs := t.allCounters()
	now := time.Now()
	v.mu.Lock()
	if rx != v.lastRx || v.rxAt.IsZero() {
		v.lastRx, v.rxAt, v.txAtRx = rx, now, tx
	}
	rxAt, sent := v.rxAt, tx-v.txAtRx
	cached := now.Sub(v.probeAt) < healthKeep
	ok := v.probeOK
	v.mu.Unlock()
	// What went into the tunnel and got nothing back for rxFresh: a dead tunnel, told by WireGuard's own counters
	// with nothing sent for the purpose (rule 1). A keepalive (32 bytes every 25 s) is not counted: a quiet
	// stream sends nothing else, and a server does not answer it; a connection or a handshake is more.
	if now.Sub(rxAt) >= rxFresh && sent >= unansweredBytes {
		return false, "what was sent through the tunnel got no answer"
	}
	good, probe := healthJudge(now, rxAt, hs, askGate())
	if good {
		v.mu.Lock()
		v.goodAt = now
		v.mu.Unlock()
		return true, ""
	}
	if !probe {
		return true, "" // (no verdict: nothing sent, and the tunnel is not counted as working either, see watch)
	}
	if !cached {
		target := or(strings.TrimSpace(v.env["HEALTH_TARGET_ADDRESS"]), "1.1.1.1:443")
		if !strings.Contains(target, ":") {
			target += ":443"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		c, err := t.net.DialContext(ctx, "tcp4", target)
		cancel()
		if ok = err == nil; ok {
			c.Close()
		}
		v.mu.Lock()
		v.probeAt, v.probeOK = time.Now(), ok
		if ok {
			v.goodAt = time.Now()
		}
		v.mu.Unlock()
	}
	if !ok {
		return false, "a test connection through the tunnel failed"
	}
	return true, ""
}

// watch: a tunnel that has carried nothing and failed every test connection for deadMove is connected again,
// to another server unless one is named. A short gap, or one with video still arriving, never moves it (data
// arriving counts as working, see healthy).
func (v *vpnPart) watch() {
	for range time.Tick(5 * time.Second) {
		v.healthy()
		v.mu.Lock()
		dead := time.Since(v.goodAt) > deadMove
		v.mu.Unlock()
		if !dead {
			continue
		}
		if g := askGate(); g.answered && g.playing { // (rule 1: no move under what plays; looked at right before)
			continue
		}
		old := v.cur.Load()
		avoid := ""
		if !old.plan.pinned {
			avoid = old.plan.name
		}
		p, err := planFrom(v.env, v.dir, avoid)
		if err != nil {
			warn("VPN: the tunnel has carried nothing for a minute and it cannot be connected again: %s", err)
			v.mu.Lock()
			v.goodAt = time.Now() // (tried again in a minute)
			v.mu.Unlock()
			continue
		}
		t, err := connect(p)
		if err != nil {
			warn("VPN: the tunnel has carried nothing for a minute and WireGuard could not start again: %v", err)
			v.mu.Lock()
			v.goodAt = time.Now()
			v.mu.Unlock()
			continue
		}
		warn("VPN: the tunnel to %s has carried nothing for a minute; connected again, to %s (%s) at %s", old.plan.name, p.name, place(p), p.endpoint)
		v.cur.Store(t)
		old.dev.Close()
		v.mu.Lock()
		v.goodAt, v.probeAt = time.Now(), time.Time{}
		v.mu.Unlock()
	}
}

// serveDial: the private socket the proxy part connects through. One line asks: a letter (p: plain, g: a
// redirect's address, which must not lead home, s: the SOCKS5 part's rule) and host:port. The answer is one
// line (ok, refused, notallowed, or fail and why); after ok the connection is the provider's.
func (v *vpnPart) serveDial(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go v.dialFor(c)
	}
}

func (v *vpnPart) dialFor(c net.Conn) {
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReaderSize(c, 600).ReadString('\n')
	if err != nil || len(line) > 600 {
		c.Close()
		return
	}
	c.SetReadDeadline(time.Time{})
	kind, addr, _ := strings.Cut(strings.TrimSpace(line), " ")
	host, port, err := net.SplitHostPort(addr)
	t := v.cur.Load()
	if err != nil || t == nil {
		io.WriteString(c, "fail no tunnel\n")
		c.Close()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	ips, err := lookupIn(ctx, t, host)
	if err != nil {
		io.WriteString(c, "fail "+oneLine(plain(err))+"\n")
		c.Close()
		return
	}
	var up net.Conn
	for _, ip := range ips {
		switch {
		case kind == "g" && isPrivate(ip.String()):
			io.WriteString(c, "refused\n")
			c.Close()
			return
		case kind == "s" && !socksAllowed(net.IP(ip.AsSlice())):
			io.WriteString(c, "notallowed\n")
			c.Close()
			return
		}
		if up, err = t.net.DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), port)); err == nil {
			break
		}
	}
	if up == nil {
		io.WriteString(c, "fail "+oneLine(plain(err))+"\n")
		c.Close()
		return
	}
	if _, err := io.WriteString(c, "ok\n"); err != nil {
		up.Close()
		c.Close()
		return
	}
	// Either side ending ends both (as the SOCKS5 part does): nothing lingers on a half-open connection.
	done := make(chan struct{}, 2)
	go func() { io.Copy(up, c); done <- struct{}{} }()
	go func() { io.Copy(c, up); done <- struct{}{} }()
	<-done
	up.Close()
	c.Close()
	<-done
}

func oneLine(s string) string { return strings.NewReplacer("\n", " ", "\r", " ").Replace(s) }

// lookupIn: a name's IPv4 addresses, asked inside the tunnel (an address is taken as it is).
func lookupIn(ctx context.Context, t *tunnel, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if !a.Unmap().Is4() {
			return nil, errors.New("the tunnel carries IPv4 only")
		}
		return []netip.Addr{a.Unmap()}, nil
	}
	got, err := t.net.LookupContextHost(ctx, host)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, s := range got {
		if a, err := netip.ParseAddr(s); err == nil && a.Unmap().Is4() {
			out = append(out, a.Unmap())
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no IPv4 address", host)
	}
	return out, nil
}

// control: what the launcher and the proxy part ask the VPN part (over vpn.sock): its health, a ping through
// the tunnel, a name looked up inside it, and gluetun's own server-list updater, at gluetun's address for it.
func (v *vpnPart) control() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if ok, why := v.healthy(); !ok {
			http.Error(w, why, 503)
			return
		}
		io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		ms, ok := v.ping()
		writeJSON(w, 200, map[string]any{"ok": ok, "ms": ms})
	})
	mux.HandleFunc("/resolve", func(w http.ResponseWriter, r *http.Request) {
		t := v.cur.Load()
		if t == nil {
			writeJSON(w, 200, map[string]any{"error": "not connected"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		ips, err := lookupIn(ctx, t, r.URL.Query().Get("host"))
		if err != nil {
			writeJSON(w, 200, map[string]any{"error": plain(err)})
			return
		}
		var out []string
		for _, ip := range ips {
			out = append(out, ip.String())
		}
		writeJSON(w, 200, map[string]any{"ips": out})
	})
	mux.HandleFunc("/v1/updater/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			var in struct{ Status string }
			json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
			if in.Status == "running" {
				v.startRefresh()
			}
			writeJSON(w, 200, map[string]string{"outcome": "updated"})
			return
		}
		v.mu.Lock()
		st := v.upd
		v.mu.Unlock()
		writeJSON(w, 200, map[string]string{"status": or(st, "stopped")})
	})
	return mux
}

// ping: the round trip through the tunnel, in ms (the median of three pings to 1.1.1.1).
func (v *vpnPart) ping() (float64, bool) {
	t := v.cur.Load()
	if t == nil {
		return 0, false
	}
	var times []float64
	for seq := 1; seq <= 3; seq++ {
		pc, err := t.net.DialPingAddr(netip.Addr{}, netip.MustParseAddr("1.1.1.1"))
		if err != nil {
			return 0, false
		}
		msg := make([]byte, 16)
		msg[0] = 8 // echo request
		binary.BigEndian.PutUint16(msg[4:], uint16(os.Getpid()))
		binary.BigEndian.PutUint16(msg[6:], uint16(seq))
		binary.BigEndian.PutUint16(msg[2:], icmpSum(msg))
		start := time.Now()
		pc.SetDeadline(start.Add(time.Second))
		if _, err := pc.Write(msg); err == nil {
			buf := make([]byte, 1500)
			if n, err := pc.Read(buf); err == nil && n >= 8 && buf[0] == 0 {
				times = append(times, float64(time.Since(start).Microseconds())/1000)
			}
		}
		pc.Close()
	}
	if len(times) == 0 {
		return 0, false
	}
	sort.Float64s(times)
	return times[len(times)/2], true
}

func icmpSum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

// vpnHealthcheck: `coaxial healthcheck` as the VPN part (the launcher's look, as at gluetun's health check).
func vpnHealthcheck() int {
	c := &http.Client{Timeout: 8 * time.Second, Transport: controlTransport}
	r, err := c.Get("http://vpn/health")
	if err != nil {
		return 1
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		return 1
	}
	return 0
}
