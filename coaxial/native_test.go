//go:build native

// Tests of a native build's own parts (go test -tags native -run '^TestNative' .), on the server lists the build
// carries (nativeservers/, fetched first: go run ./internal/fetchservers nativeservers). The whole program through
// a real tunnel is checked by internal/nativee2e.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func randomKey() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

// nativeLists: the lists the build carries, put in a folder as the launcher keeps them.
func nativeLists(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	ensureServers(dir)
	if _, err := readServers(dir, "nordvpn"); err != nil {
		t.Skip("the build carries no server lists (go run ./internal/fetchservers nativeservers): ", err)
	}
	return dir
}

func TestNativePlanPicksWithinTheCityLikeGluetun(t *testing.T) {
	dir := nativeLists(t)
	env := map[string]string{"VPN_SERVICE_PROVIDER": "nordvpn", "VPN_TYPE": "wireguard", "WIREGUARD_PRIVATE_KEY": randomKey(),
		"SERVER_CITIES": "New York", "SERVER_CATEGORIES": "Standard VPN servers"}
	list, _ := readServers(dir, "nordvpn")
	sel := selectionFrom(env)
	byName := map[string]wgEntry{}
	for _, s := range list {
		byName[serverName(s)] = s
	}
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p, err := planFrom(env, dir, "")
		if err != nil {
			t.Fatal(err)
		}
		s, ok := byName[p.name]
		if !ok || !sel.accepts(s.serverEntry, true) || p.city != "New York" {
			t.Fatalf("picked %s (%s), which the settings do not allow", p.name, p.city)
		}
		if p.endpoint.Port() != 51820 || p.addresses[0].String() != "10.5.0.2" || p.mtu != 1320 || p.pinned {
			t.Fatalf("NordVPN's defaults were not kept: %+v", p)
		}
		if !strings.Contains(strings.Join(s.IPs, " "), p.endpoint.Addr().String()) {
			t.Fatalf("endpoint %s is not one of %s's addresses %v", p.endpoint.Addr(), p.name, s.IPs)
		}
		seen[p.name] = true
	}
	if len(seen) < 10 { // (gluetun picks at random among those that fit; so does this)
		t.Fatalf("only %d different servers in 200 picks", len(seen))
	}
}

func TestNativePlanNamedServerIsPinned(t *testing.T) {
	dir := nativeLists(t)
	list, _ := readServers(dir, "nordvpn")
	var name, key string // (named as Coaxial's picker names it: candidatesFrom)
	for _, s := range list {
		if s.City == "New York" && s.WgPubKey != "" {
			name, key = s.ServerName, "SERVER_NAMES"
			if name == "" {
				name, key = s.Hostname, "SERVER_HOSTNAMES"
			}
			break
		}
	}
	env := map[string]string{"VPN_SERVICE_PROVIDER": "nordvpn", "VPN_TYPE": "wireguard", "WIREGUARD_PRIVATE_KEY": randomKey(),
		"SERVER_CITIES": "New York", key: name}
	for i := 0; i < 20; i++ {
		p, err := planFrom(env, dir, name) // (avoid does not move off a server that is named)
		if err != nil {
			t.Fatal(err)
		}
		if p.name != name || !p.pinned {
			t.Fatalf("named %s, got %s (pinned %v)", name, p.name, p.pinned)
		}
	}
}

func TestNativePlanMovesOffTheDeadServer(t *testing.T) {
	dir := nativeLists(t)
	env := map[string]string{"VPN_SERVICE_PROVIDER": "mullvad", "VPN_TYPE": "wireguard", "WIREGUARD_PRIVATE_KEY": randomKey(),
		"WIREGUARD_ADDRESSES": "10.64.0.2/32,fc00:bbbb::2/128"}
	first, err := planFrom(env, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.addresses) != 1 || first.addresses[0].String() != "10.64.0.2" {
		t.Fatalf("the tunnel must take the IPv4 address only: %v", first.addresses)
	}
	for i := 0; i < 50; i++ {
		p, err := planFrom(env, dir, first.name)
		if err != nil {
			t.Fatal(err)
		}
		if p.name == first.name {
			t.Fatalf("moved back onto the dead server %s", p.name)
		}
	}
}

func TestNativePlanServiceDefaults(t *testing.T) {
	dir := nativeLists(t)
	for _, c := range []struct {
		service, addr string
		port          uint16
	}{{"protonvpn", "10.2.0.2", 51820}, {"windscribe", "10.1.2.3", 1194}, {"ivpn", "10.1.2.3", 58237}, {"surfshark", "10.1.2.3", 51820}} {
		env := map[string]string{"VPN_SERVICE_PROVIDER": c.service, "VPN_TYPE": "wireguard", "WIREGUARD_PRIVATE_KEY": randomKey()}
		if c.service != "protonvpn" {
			env["WIREGUARD_ADDRESSES"] = c.addr
		}
		p, err := planFrom(env, dir, "")
		if err != nil {
			t.Fatalf("%s: %v", c.service, err)
		}
		if p.endpoint.Port() != c.port || p.addresses[0].String() != c.addr {
			t.Fatalf("%s: port %d address %s, want %d %s", c.service, p.endpoint.Port(), p.addresses[0], c.port, c.addr)
		}
	}
}

func TestNativePlanRefusals(t *testing.T) {
	dir := nativeLists(t)
	base := func() map[string]string {
		return map[string]string{"VPN_SERVICE_PROVIDER": "nordvpn", "VPN_TYPE": "wireguard", "WIREGUARD_PRIVATE_KEY": randomKey()}
	}
	for _, c := range []struct {
		change func(map[string]string)
		want   string
	}{
		{func(e map[string]string) { e["VPN_TYPE"] = "openvpn" }, "WireGuard only"},
		{func(e map[string]string) { delete(e, "VPN_TYPE") }, "WireGuard only"},
		{func(e map[string]string) { e["WIREGUARD_PRIVATE_KEY"] = "not-a-key" }, "not a WireGuard key"},
		{func(e map[string]string) { e["WIREGUARD_PRIVATE_KEY"] = "" }, "not set"},
		{func(e map[string]string) { e["SERVER_CITIES"] = "Atlantis" }, "fits the settings"},
		{func(e map[string]string) { e["VPN_SERVICE_PROVIDER"] = "mullvad" }, "addresses are not set"},
		{func(e map[string]string) { e["VPN_SERVICE_PROVIDER"] = "privado" }, "no server list"},
		{func(e map[string]string) { e["VPN_SERVICE_PROVIDER"] = "custom"; e["WIREGUARD_ADDRESSES"] = "10.1.1.1" }, "WIREGUARD_ENDPOINT_IP"},
		{func(e map[string]string) { e["VPN_SERVICE_PROVIDER"] = "airvpn"; e["WIREGUARD_ADDRESSES"] = "10.1.1.1" }, "pre-shared key"},
	} {
		env := base()
		c.change(env)
		if _, err := planFrom(env, dir, ""); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: got %v, want an error saying %q", env, err, c.want)
		}
	}
}

func TestNativePlanMTUAndDNS(t *testing.T) {
	dir := nativeLists(t)
	env := map[string]string{"VPN_SERVICE_PROVIDER": "nordvpn", "VPN_TYPE": "wireguard", "WIREGUARD_PRIVATE_KEY": randomKey(),
		"WIREGUARD_MTU": "1280", "DNS_UPSTREAM_RESOLVER_TYPE": "plain", "DNS_UPSTREAM_PLAIN_ADDRESSES": "103.86.96.100:53,103.86.99.100:53"}
	p, err := planFrom(env, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.mtu != 1280 || len(p.dns) != 2 || p.dns[0].String() != "103.86.96.100" {
		t.Fatalf("mtu %d dns %v", p.mtu, p.dns)
	}
	delete(env, "DNS_UPSTREAM_RESOLVER_TYPE")
	p, _ = planFrom(env, dir, "")
	if p.dns[0].String() != "1.1.1.1" { // (plain addresses count only with the plain resolver, as in gluetun)
		t.Fatalf("dns %v", p.dns)
	}
}

// A stand-in VPN part on the dial socket: each answer the proxy part can get, and what it makes of it.
func TestNativeDialAnswers(t *testing.T) {
	setRunDir(t.TempDir())
	ln, err := net.Listen("unix", dialSocket())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	asked := make(chan string, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 600)
			n, _ := c.Read(buf)
			line := strings.TrimSpace(string(buf[:n]))
			asked <- line
			switch {
			case strings.HasSuffix(line, "home:1"):
				io.WriteString(c, "refused\n")
			case strings.HasSuffix(line, "loop:1"):
				io.WriteString(c, "notallowed\n")
			case strings.HasSuffix(line, "gone:1"):
				io.WriteString(c, "fail no such host\n")
			case strings.HasSuffix(line, "slow:1"):
				time.Sleep(3 * time.Second)
			default:
				io.WriteString(c, "ok\nHELLO") // (the provider's first bytes come right after the answer)
			}
			c.Close()
		}
	}()
	ctx := context.Background()
	c, err := nativeProviderDial(ctx, "tcp", "provider.example:80")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(c)
	if string(got) != "HELLO" || <-asked != "p provider.example:80" {
		t.Fatalf("got %q", got)
	}
	_, err = nativeProviderDial(context.WithValue(ctx, guardKey{}, true), "tcp", "home:1")
	var r *refused
	if !errors.As(err, &r) || r.status != 403 || <-asked != "g home:1" {
		t.Fatalf("a redirect home: %v", err)
	}
	if _, err = nativeSocksDial(ctx, "tcp", "loop:1"); !errors.Is(err, errNotAllowed) || <-asked != "s loop:1" {
		t.Fatalf("SOCKS5 rule: %v", err)
	}
	if _, err = nativeProviderDial(ctx, "tcp", "gone:1"); err == nil || err.Error() != "no such host" {
		t.Fatalf("a failure: %v", err)
	}
	<-asked
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err = nativeProviderDial(short, "tcp", "slow:1"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("the caller's deadline must end the wait: %v after %v", err, time.Since(start))
	}
	ln.Close()
	if _, err = nativeProviderDial(ctx, "tcp", "x:1"); err == nil || !strings.Contains(err.Error(), "VPN is not running") {
		t.Fatalf("no VPN part: %v (nothing may go out another way)", err)
	}
}

func TestNativeNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"v2026.12.08.0100", "v2026.12.07.2359", true}, {"v2026.12.07.0100", "v2026.12.07.0100", false},
		{"v2026.12.06.0100", "v2026.12.07.0100", false}, {"v2026.12.08.0100", "dev", true}, {"nightly", "v2026.12.07.0100", false}} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("newer(%s, %s) = %v", c.a, c.b, !c.want)
		}
	}
}

func TestNativeRunDirShortEnoughForASocket(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("deep-folder/", 10))
	setRunDir(long)
	if len(insideSocket) > 100 || len(dialSocket()) > 100 {
		t.Fatalf("socket path too long: %s", insideSocket)
	}
	setRunDir("/short/run")
	if insideSocket != "/short/run/proxy.sock" {
		t.Fatalf("%s", insideSocket)
	}
}

func TestNativeLogRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coaxial.log")
	r, err := openRotator(path, 1000, 3)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 99) + "\n")
	for i := 0; i < 100; i++ { // 10 KB through a 1 KB limit
		r.Write(line)
	}
	total := int64(0)
	for _, f := range []string{path, path + ".1", path + ".2"} {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if fi.Size() > 1000 {
			t.Fatalf("%s is %d bytes, past the 1000 limit", f, fi.Size())
		}
		total += fi.Size()
	}
	if _, err := os.Stat(path + ".3"); err == nil {
		t.Fatal("more than 3 files kept")
	}
	if total > 3000 || total < 2000 {
		t.Fatalf("kept %d bytes in all", total)
	}
}

func TestNativeUpdateReadsZipAndTarGz(t *testing.T) {
	prog := bytes.Repeat([]byte{0x7f}, 2<<20)
	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	w, _ := zw.Create("coaxial/coaxial")
	w.Write(prog)
	zw.Close()
	var g bytes.Buffer
	gw := gzip.NewWriter(&g)
	tw := tar.NewWriter(gw)
	tw.WriteHeader(&tar.Header{Name: "coaxial/README.txt", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
	tw.Write([]byte("hi"))
	tw.WriteHeader(&tar.Header{Name: "coaxial/coaxial", Mode: 0o755, Size: int64(len(prog)), Typeflag: tar.TypeReg})
	tw.Write(prog)
	tw.Close()
	gw.Close()
	for name, data := range map[string][]byte{"coaxial-macos-universal.zip": z.Bytes(), "coaxial-linux-amd64.tar.gz": g.Bytes()} {
		got, err := programIn(name, data)
		if err != nil || !bytes.Equal(got, prog) {
			t.Fatalf("%s: %v (%d bytes)", name, err, len(got))
		}
	}
	if _, err := programIn("x.tar.gz", []byte("not an archive")); err == nil {
		t.Fatal("a broken archive was taken")
	}
}

// Rule 1 in a native build: while something plays, or nothing has played for less than the quiet spell, the
// VPN part's health check sends no test connection through the tunnel (it did once nothing had come through
// for 15 s, at most every 10 s, through a stream's silences). It judges the tunnel by WireGuard's own
// counters then; only after the quiet spell may it send its test connection.
func TestNativeHealthSendsNothingWhilePlayingOrQuiet(t *testing.T) {
	now := time.Now()
	silent, hs := now.Add(-time.Minute), now.Add(-90*time.Second)
	playing := tunnelGate{answered: true, playing: true}
	inSpell := tunnelGate{answered: true}
	quiet := tunnelGate{answered: true, quiet: true}
	for _, tc := range []struct {
		name            string
		rxAt, handshake time.Time
		g               tunnelGate
		good, probe     bool
	}{
		{"a stream's silence, recent handshake", silent, hs, playing, true, false},
		{"a stream's silence, old handshake: no verdict", silent, now.Add(-10 * time.Minute), playing, false, false},
		{"inside the quiet spell", silent, hs, inSpell, true, false},
		{"inside the quiet spell, old handshake: no verdict", silent, now.Add(-10 * time.Minute), inSpell, false, false},
		{"no handshake yet while playing", silent, time.Time{}, playing, false, false},
		{"data arriving", now, hs, quiet, true, false},
		{"after the quiet spell", silent, hs, quiet, false, true},
		{"the proxy part not started yet", silent, time.Time{}, tunnelGate{}, false, true},
	} {
		good, probe := healthJudge(now, tc.rxAt, tc.handshake, tc.g)
		if good != tc.good || probe != tc.probe {
			t.Errorf("%s: good %v, test connection %v; want %v, %v", tc.name, good, probe, tc.good, tc.probe)
		}
	}
}
