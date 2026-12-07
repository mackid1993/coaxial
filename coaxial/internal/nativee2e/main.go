// nativee2e: an end-to-end check of a native build of Coaxial (go build -tags native), on the machine it runs on.
//
//	go run ./internal/nativee2e /path/to/coaxial
//
// It stands up its own WireGuard server (wireguard-go on a network stack of its own, nothing on the machine
// changes) with a stand-in IPTV provider behind it, sets Coaxial up to use them, runs the real program and
// plays a channel through it. Then it checks what must never happen: a provider that can only be reached
// outside the tunnel is never reached, and with the VPN server gone nothing goes out another way. Last, the
// server comes back and the channel must play again. Each check prints PASS or FAIL; any FAIL exits 1.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/curve25519"
	"golang.org/x/net/dns/dnsmessage"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

var failed bool

func check(ok bool, what string, a ...any) {
	if ok {
		fmt.Printf("PASS  %s\n", fmt.Sprintf(what, a...))
	} else {
		failed = true
		fmt.Printf("FAIL  %s\n", fmt.Sprintf(what, a...))
	}
}

func keyPair() (priv, pub [32]byte) {
	rand.Read(priv[:])
	priv[0] &= 248
	priv[31] = priv[31]&127 | 64
	p, _ := curve25519.X25519(priv[:], curve25519.Basepoint)
	copy(pub[:], p)
	return
}

func freePort(network string) int {
	if network == "udp" {
		c, _ := net.ListenPacket("udp4", "127.0.0.1:0")
		defer c.Close()
		return c.LocalAddr().(*net.UDPAddr).Port
	}
	l, _ := net.Listen("tcp4", "127.0.0.1:0")
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// provider: the stand-in IPTV provider inside the VPN server's network. It sends live MPEG-TS (188-byte packets,
// continuity counters running) at about 4 Mbit/s for as long as it is read, and notes who asked.
type provider struct {
	mu      sync.Mutex
	askedBy []string
	sent    atomic.Int64
	home    string // where channel 2 is sent: an address on this machine, outside the tunnel
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.askedBy = append(p.askedBy, r.RemoteAddr)
	p.mu.Unlock()
	switch {
	case r.URL.Path == "/player_api.php":
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"user_info":{"auth":1,"status":"Active","max_connections":"2","active_cons":"0","username":"u"},"server_info":{"url":"198.18.66.1","port":"80","timezone":"UTC"}}`)
	case r.URL.Path == "/live/u/p/2.ts":
		http.Redirect(w, r, p.home, http.StatusFound)
	case strings.HasPrefix(r.URL.Path, "/live/u/p/"):
		w.Header().Set("Content-Type", "video/mp2t")
		w.WriteHeader(200)
		pkt := make([]byte, 188*70)
		cc := byte(0)
		tick := time.NewTicker(25 * time.Millisecond) // 70 packets every 25 ms: about 4.2 Mbit/s
		defer tick.Stop()
		for range tick.C {
			for i := 0; i < 70; i++ {
				b := pkt[i*188 : (i+1)*188]
				b[0], b[1], b[2], b[3] = 0x47, 0x01, 0x00, 0x10|cc
				cc = (cc + 1) & 15
			}
			n, err := w.Write(pkt)
			p.sent.Add(int64(n))
			if err != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	default:
		http.NotFound(w, r)
	}
}

// vpnServer: the WireGuard server, on its own network stack, with the provider at 198.18.66.1:80.
type vpnServer struct {
	dev *device.Device
	srv *http.Server
}

func startServer(priv, clientPub [32]byte, port int, prov *provider) (*vpnServer, error) {
	tdev, tnet, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr("198.18.66.1")}, nil, 1420)
	if err != nil {
		return nil, err
	}
	dev := device.NewDevice(tdev, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	cfg := fmt.Sprintf("private_key=%s\nlisten_port=%d\npublic_key=%s\nallowed_ip=198.18.66.2/32\n",
		hex.EncodeToString(priv[:]), port, hex.EncodeToString(clientPub[:]))
	if err := dev.IpcSet(cfg); err != nil {
		return nil, err
	}
	if err := dev.Up(); err != nil {
		return nil, err
	}
	if uc, err := tnet.ListenUDP(&net.UDPAddr{IP: net.ParseIP("198.18.66.1"), Port: 53}); err == nil {
		go serveDNS(uc)
	}
	ln, err := tnet.ListenTCP(&net.TCPAddr{IP: net.ParseIP("198.18.66.1"), Port: 80})
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: prov}
	go srv.Serve(ln)
	return &vpnServer{dev: dev, srv: srv}, nil
}

// dnsAsked: names the name server inside the tunnel was asked for. It knows one name, which exists nowhere else.
var dnsAsked atomic.Int64

func serveDNS(c net.PacketConn) {
	buf := make([]byte, 1500)
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			return
		}
		var p dnsmessage.Parser
		h, err := p.Start(buf[:n])
		if err != nil {
			continue
		}
		q, err := p.Question()
		if err != nil {
			continue
		}
		dnsAsked.Add(1)
		b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true})
		b.EnableCompression()
		b.StartQuestions()
		b.Question(q)
		b.StartAnswers()
		if strings.EqualFold(q.Name.String(), "iptv.coaxial.test.") && q.Type == dnsmessage.TypeA {
			b.AResource(dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 60}, dnsmessage.AResource{A: [4]byte{198, 18, 66, 1}})
		}
		out, err := b.Finish()
		if err == nil {
			c.WriteTo(out, from)
		}
	}
}

func (s *vpnServer) stop() {
	s.srv.Close()
	s.dev.Close()
}

func get(url string, wait time.Duration) (*http.Response, error) {
	c := &http.Client{Timeout: wait}
	return c.Get(url)
}

// play: read n bytes of a channel through Coaxial; the bytes must be whole MPEG-TS packets.
func play(url string, n int64, wait time.Duration) (got int64, mbps float64, ok bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, false, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return 0, 0, false, fmt.Errorf("HTTP %d", r.StatusCode)
	}
	br := bufio.NewReaderSize(r.Body, 1<<16)
	start, pkt, ok := time.Now(), make([]byte, 188), true
	for got < n {
		if _, err := io.ReadFull(br, pkt); err != nil {
			return got, 0, false, err
		}
		if pkt[0] != 0x47 {
			ok = false
		}
		got += 188
	}
	return got, float64(got*8) / time.Since(start).Seconds() / 1e6, ok, nil
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: nativee2e /path/to/coaxial (a native build)")
		os.Exit(2)
	}
	src, _ := filepath.Abs(os.Args[1])
	dir, _ := os.MkdirTemp("", "cxe2e-")
	defer os.RemoveAll(dir)
	exe := filepath.Join(dir, "coaxial")
	data, err := os.ReadFile(src)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.WriteFile(exe, data, 0o755)

	sPriv, sPub := keyPair()
	cPriv, cPub := keyPair()
	wgPort, uiPort, p1, p2, p3, decoyPort := freePort("udp"), freePort("tcp"), freePort("tcp"), freePort("tcp"), freePort("tcp"), freePort("tcp")
	prov := &provider{home: fmt.Sprintf("http://127.0.0.1:%d/x.ts", decoyPort)}
	server, err := startServer(sPriv, cPub, wgPort, prov)
	if err != nil {
		fmt.Fprintln(os.Stderr, "WireGuard server:", err)
		os.Exit(2)
	}
	// The decoy: a provider on this machine's own network, outside the tunnel. Nothing may ever reach it.
	var decoyHits atomic.Int64
	decoy := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decoyHits.Add(1)
		io.WriteString(w, "outside the tunnel")
	})}
	dl, _ := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", decoyPort))
	go decoy.Serve(dl)

	os.MkdirAll(filepath.Join(dir, "config"), 0o700)
	st, _ := json.Marshal(map[string]any{"mode": "iptv", "ui_port": uiPort, "provider_ports": []int{p1, p2, p3}})
	os.WriteFile(filepath.Join(dir, "coaxial.json"), st, 0o644)
	settings := map[string]any{
		"player": map[string]any{"user": "tv", "password": "pw"},
		"providers": []any{
			map[string]any{"name": "Inside", "url": "http://198.18.66.1", "user": "u", "password": "p", "port": p1, "connections": 2, "live_tv": "ts"},
			map[string]any{"name": "Outside", "url": fmt.Sprintf("http://127.0.0.1:%d", decoyPort), "user": "u", "password": "p", "port": p2, "connections": 2, "live_tv": "ts"},
			map[string]any{"name": "ByName", "url": "http://iptv.coaxial.test", "user": "u", "password": "p", "port": p3, "connections": 2, "live_tv": "ts"},
		},
		"ui": map[string]any{"port": uiPort},
		"vpn": map[string]any{"service_provider": "custom", "type": "wireguard",
			"wireguard_private_key": base64.StdEncoding.EncodeToString(cPriv[:]), "wireguard_addresses": "198.18.66.2/32",
			"extra": map[string]any{"WIREGUARD_ENDPOINT_IP": "127.0.0.1", "WIREGUARD_ENDPOINT_PORT": fmt.Sprint(wgPort),
				"WIREGUARD_PUBLIC_KEY": base64.StdEncoding.EncodeToString(sPub[:]), "HEALTH_TARGET_ADDRESS": "198.18.66.1:80",
				"DNS_UPSTREAM_RESOLVER_TYPE": "plain", "DNS_UPSTREAM_PLAIN_ADDRESSES": "198.18.66.1:53"}},
	}
	sj, _ := json.MarshalIndent(settings, "", "  ")
	os.WriteFile(filepath.Join(dir, "config", "settings.json"), sj, 0o600)

	logf, _ := os.Create(filepath.Join(dir, "run.log"))
	cmd := exec.Command(exe, "run")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "coaxial run:", err)
		os.Exit(2)
	}
	stopAll := func() {
		cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-done
		}
	}
	ui := fmt.Sprintf("http://127.0.0.1:%d", uiPort)
	healthy := func(wait time.Duration) (bool, time.Duration) {
		start := time.Now()
		for time.Since(start) < wait {
			if r, err := get(ui+"/healthz", 5*time.Second); err == nil {
				r.Body.Close()
				if r.StatusCode == 200 {
					return true, time.Since(start)
				}
			}
			time.Sleep(500 * time.Millisecond)
		}
		return false, time.Since(start)
	}

	ok, took := healthy(60 * time.Second)
	check(ok, "the VPN came up and the proxy part answers (%.1f s)", took.Seconds())

	ch := fmt.Sprintf("http://127.0.0.1:%d/live/tv/pw/1.ts", p1)
	const four = 188 * 22310 // (about 4 MB, whole packets)
	got, mbps, whole, err := play(ch, four, 30*time.Second)
	check(err == nil && got == four && whole, "a channel plays through the tunnel: %d bytes of whole MPEG-TS packets (%v)", got, err)
	fmt.Printf("      (delivered at %.1f Mbit/s; the stand-in sends about 4.2)\n", mbps)
	prov.mu.Lock()
	inside := len(prov.askedBy) > 0
	for _, a := range prov.askedBy {
		inside = inside && strings.HasPrefix(a, "198.18.66.2:")
	}
	asked := append([]string(nil), prov.askedBy...)
	prov.mu.Unlock()
	check(inside, "the provider saw every request come from inside the tunnel (198.18.66.2): %v", asked)

	ch2 := fmt.Sprintf("http://127.0.0.1:%d/live/tv/pw/1.ts", p2)
	_, _, _, err2 := play(ch2, 188, 25*time.Second)
	check(err2 != nil && decoyHits.Load() == 0, "a provider outside the tunnel is never reached (refused: %v; decoy reached %d times)", err2, decoyHits.Load())

	byName := fmt.Sprintf("http://127.0.0.1:%d/live/tv/pw/1.ts", p3)
	got, _, whole, err = play(byName, 188*5578, 30*time.Second)
	check(err == nil && whole && dnsAsked.Load() > 0, "a provider named by host name plays: the name was looked up inside the tunnel (%d lookups at the tunnel's name server; %v)", dnsAsked.Load(), err)

	redirected := fmt.Sprintf("http://127.0.0.1:%d/live/tv/pw/2.ts", p1)
	r2, err4 := get(redirected, 20*time.Second)
	code := 0
	if err4 == nil {
		code = r2.StatusCode
		r2.Body.Close()
	}
	check(code != 200 && decoyHits.Load() == 0, "a provider's redirect to an address on this machine is refused and never followed (HTTP %d, decoy reached %d times)", code, decoyHits.Load())

	if r, err := get(ui+"/api/status", 15*time.Second); err == nil {
		var s struct {
			VPN map[string]any `json:"vpn"`
		}
		json.NewDecoder(r.Body).Decode(&s)
		r.Body.Close()
		check(s.VPN["up"] == true && s.VPN["native"] == true, "the status page shows the built-in VPN up (up=%v, native=%v, ping %v ms)", s.VPN["up"], s.VPN["native"], s.VPN["ping_ms"])
	}

	// The VPN server goes away: nothing may go out any other way, and the page must say the VPN is down.
	server.stop()
	time.Sleep(2 * time.Second)
	_, _, _, err3 := play(ch, 188, 30*time.Second)
	check(err3 != nil && decoyHits.Load() == 0, "with the VPN server gone a channel fails, nothing leaks (%v)", err3)
	down := false
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end) && !down; time.Sleep(2 * time.Second) {
		if r, err := get(ui+"/healthz", 10*time.Second); err == nil {
			down = r.StatusCode != 200
			r.Body.Close()
		}
	}
	check(down, "the launcher sees the VPN down")

	// The server comes back on the same address: the tunnel must recover by itself and the channel play again.
	server, err = startServer(sPriv, cPub, wgPort, prov)
	if err != nil {
		check(false, "the WireGuard server could not start again: %v", err)
	} else {
		ok, took = healthy(150 * time.Second)
		check(ok, "the VPN recovers by itself when the server is back (%.1f s)", took.Seconds())
		got, _, whole, err = play(ch, 188*5578, 30*time.Second)
		check(err == nil && got == 188*5578 && whole, "the channel plays again after the recovery (%v)", err)
	}

	stopAll()
	server.stop()
	decoy.Close()
	logf.Close()
	out, _ := exec.Command("pgrep", "-f", exe).Output()
	check(strings.TrimSpace(string(out)) == "", "every part of Coaxial ended with it (left: %q)", strings.TrimSpace(string(out)))
	if failed {
		log, _ := os.ReadFile(filepath.Join(dir, "run.log"))
		fmt.Println("---- Coaxial's log ----")
		fmt.Println(string(log))
		os.Exit(1)
	}
	fmt.Println("all checks passed")
}
