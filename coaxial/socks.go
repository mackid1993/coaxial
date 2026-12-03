// SOCKS5 mode. With COAXIAL_MODE=socks5 the container is a plain SOCKS5 proxy whose way out is the VPN: the same
// launcher, the same VPN program, the same server picker, but no IPTV providers and no player login. In place of
// the proxy part the launcher starts this part (the same program, "coaxial socks", run as nobody), which
// listens on COAXIAL_SOCKS_PORT (1080 unless set) and connects each client through the tunnel (RFC 1928, CONNECT
// only, no login: a home network appliance, like the provider ports). The same port is also an HTTP proxy
// (httpproxy.go), for apps whose proxy setting takes only http://.
//
// What counts as playing here is traffic: any byte relayed either way in the last socksBusy seconds. The
// launcher's timed work (the hourly server ping round, a move to a better server, a gluetun update) waits, as in
// IPTV mode, until nothing has moved for its quiet spell, and a move or update checks again right before it acts.
package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	defaultSocksPort = 1080
	socksBusy        = 30 // seconds: traffic this recent counts as something playing (as the 30 s video rule of quietNow)
	socksDialWait    = 15 * time.Second
	socksHelloWait   = 30 * time.Second // a client must finish its greeting and request within this
)

// socksQuiet: for a plain HTTP request forwarded by the HTTP proxy (httpproxy.go), how long the answer may send
// nothing before it is ended, as liveQuiet is for a live channel in IPTV mode. Tunnels (SOCKS5 CONNECT and HTTP
// CONNECT) have no such timer. (A variable for the tests.)
var socksQuiet = liveQuiet * time.Second

// How a dead peer is noticed on a tunnel, with what TCP itself offers instead of a timer on silence: keepalive
// probes after socksKeepAlive.Idle without traffic (a live peer answers them, so an idle tunnel stays open; a dead
// one is given up after Idle + Interval*Count, about 25 s), and TCP_USER_TIMEOUT for bytes sent that are never
// acknowledged (without it Linux retries for about 15 minutes). Both ends of every tunnel get both. And when the
// VPN comes back up on a new link, every tunnel is closed at once (/vpn-changed): their old addresses are gone.
var socksKeepAlive = net.KeepAliveConfig{Enable: true, Idle: 10 * time.Second, Interval: 5 * time.Second, Count: 3}

const (
	socksUserTimeout = 30 * time.Second
	tcpUserTimeout   = 0x12 // TCP_USER_TIMEOUT (linux/tcp.h)
)

// socksSockopt sets TCP_USER_TIMEOUT on a socket (a listening one passes it on to every connection it accepts).
func socksSockopt(c syscall.RawConn) error {
	var err error
	if cerr := c.Control(func(fd uintptr) {
		err = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout, int(socksUserTimeout/time.Millisecond))
	}); cerr != nil {
		return cerr
	}
	return err
}

// socksListen opens the proxy port with the keepalive and TCP_USER_TIMEOUT above for every client.
func socksListen(port int) (net.Listener, error) {
	lc := net.ListenConfig{KeepAliveConfig: socksKeepAlive, Control: func(_, _ string, c syscall.RawConn) error { return socksSockopt(c) }}
	return lc.Listen(context.Background(), "tcp", ":"+strconv.Itoa(port))
}

// socksCloseAll ends every tunnel (the VPN came back up on a new link: the old connections cannot carry anything).
func socksCloseAll() int {
	httpOut.CloseIdleConnections() // (the HTTP proxy's connections kept for the next request: same addresses)
	socksMu.Lock()
	defer socksMu.Unlock()
	for c := range socksOpen {
		c.ends[0].Close()
		c.ends[1].Close()
	}
	return len(socksOpen)
}

// socksPort: the SOCKS5 port when the container runs in SOCKS5 mode, 0 in IPTV mode (set by the launcher from
// COAXIAL_MODE and COAXIAL_SOCKS_PORT at its start; the SOCKS part is handed the port).
var socksPort int

// socksFromEnv reads the mode the container was started in. A mode or port it does not know is said in the log and
// the default taken (IPTV mode for a mode, 1080 for a port), so a typo never leaves the container doing nothing.
func socksFromEnv() int {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("COAXIAL_MODE")))
	switch mode {
	case "", "iptv":
		return 0
	case "socks5", "socks":
	default:
		warn("COAXIAL_MODE=%q is not a mode Coaxial knows (iptv or socks5): running in IPTV mode", mode)
		return 0
	}
	n := defaultSocksPort
	if v := strings.TrimSpace(os.Getenv("COAXIAL_SOCKS_PORT")); v != "" {
		if p, ok := port(v).number(); ok && !ownPorts[p] {
			n = p
		} else {
			warn("COAXIAL_SOCKS_PORT=%q cannot be used (a port from 1 to 65535, not 53, 8000 or 9999): using %d", v, defaultSocksPort)
		}
	}
	return n
}

// socksAllowed: whether a client may be connected to ip. Not to this container itself (loopback: gluetun's name
// service and control page live there) and not to an unspecified address.
var socksAllowed = func(ip net.IP) bool { return !ip.IsLoopback() && !ip.IsUnspecified() }

// socksConn: one client connection (its destination is for the log at the everything level only).
type socksConn struct {
	who, to string
	came    float64
	moved   atomic.Int64
	ends    [2]net.Conn // the client's connection and the one out, closed when the part stops
}

var (
	socksMu    sync.Mutex
	socksOpen  = map[*socksConn]bool{}
	socksMoved atomic.Int64 // when a byte last went through, either way (UnixNano; 0: none since the start)
)

func socksTouch() { socksMoved.Store(time.Now().UnixNano()) }

// socksIdle: seconds since a byte last went through (-1: none since the start).
func socksIdle() float64 {
	at := socksMoved.Load()
	if at == 0 {
		return -1
	}
	return time.Since(time.Unix(0, at)).Seconds()
}

// socksPlaying: what the launcher's /playing look is told. Traffic in the last socksBusy seconds is something
// playing, whether or not a connection is still open; an open connection with nothing moving is not.
func socksPlaying() []any {
	out := []any{}
	if idle := socksIdle(); idle >= 0 && idle < socksBusy {
		socksMu.Lock()
		who := map[string]bool{}
		for c := range socksOpen {
			who[c.who] = true
		}
		socksMu.Unlock()
		for w := range who {
			out = append(out, map[string]any{"device": w})
		}
		if len(out) == 0 {
			out = append(out, map[string]any{"device": "SOCKS5 traffic"})
		}
	}
	return out
}

// runSocks is the SOCKS part: listens on the port in COAXIAL_SOCKS_PORT and on the launcher's inside socket, until
// told to stop. Its standard input carries the settings without the VPN's, for the log detail only.
func runSocks(in io.Reader, stop <-chan struct{}) int {
	data, _ := io.ReadAll(io.LimitReader(in, 4<<20))
	s := &settings{}
	if len(data) > 0 && s.parse(data) == nil {
		setLogLevel(s.UI.LogLevel)
	}
	n, ok := port(os.Getenv("COAXIAL_SOCKS_PORT")).number()
	if !ok {
		n = defaultSocksPort
	}
	ln, err := socksListen(n)
	for try := 0; errors.Is(err, syscall.EADDRINUSE) && try < 20; try++ { // (as the proxy part: a port let go a moment ago)
		time.Sleep(250 * time.Millisecond)
		ln, err = socksListen(n)
	}
	if err != nil {
		lg.Error().Msgf("SOCKS5 PROXY NOT STARTED: port %d could not be opened (%v)", n, err)
		return 1
	}
	var inside *http.Server
	if iln, err := net.Listen("unix", insideSocket); err == nil {
		inside = &http.Server{Handler: http.HandlerFunc(socksInside), ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
		go inside.Serve(iln)
	}
	say("ready: SOCKS5 proxy on port %d, out through the VPN", n)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				time.Sleep(50 * time.Millisecond)
				continue
			}
			go socksServe(c)
		}
	}()
	<-stop
	ln.Close()
	httpOut.CloseIdleConnections()
	if inside != nil {
		inside.Close()
	}
	socksMu.Lock()
	for c := range socksOpen { // let go of every connection at once
		c.ends[0].Close()
		c.ends[1].Close()
	}
	socksMu.Unlock()
	return 0
}

// socksInside answers the launcher, as insideStatus does for the proxy part.
func socksInside(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz":
		answer(w, 200, "", "ok\n")
	case "/playing":
		data, _ := json.Marshal(map[string]any{"playing": socksPlaying(), "video_s": socksIdle()})
		answer(w, 200, "application/json", string(data))
	case "/status":
		st := statusData()      // the exit address and the ping only: where connections go is never shown on the page
		st["playing"] = []any{} // (nothing is listed in this mode)
		data, _ := json.Marshal(st)
		answer(w, 200, "application/json", string(data))
	case "/vpn-changed":
		if n := socksCloseAll(); n > 0 {
			say("SOCKS5: the VPN reconnected on a new link; %d open connection(s) closed so their apps connect again at once", n)
		}
		insideStatus(w, r)
	case "/log-level":
		insideStatus(w, r)
	default:
		answer(w, 404, "", "")
	}
}

// SOCKS5 replies (RFC 1928, section 6).
const (
	socksOK           = 0x00
	socksFailure      = 0x01
	socksNotAllowed   = 0x02
	socksNetUnreach   = 0x03
	socksHostUnreach  = 0x04
	socksRefused      = 0x05
	socksCmdBad       = 0x07
	socksAddrTypeBad  = 0x08
	socksNoMethodSeen = 0xff
)

// socksServe handles one client: greeting, request, then bytes both ways until either side ends.
func socksServe(c net.Conn) {
	defer c.Close()
	who := c.RemoteAddr().String()
	if h, _, err := net.SplitHostPort(who); err == nil {
		who = h
	}
	c.SetDeadline(time.Now().Add(socksHelloWait))
	target, err := socksHello(c)
	var wrong notSocks5
	if errors.As(err, &wrong) {
		if wrong.first >= 'A' && wrong.first <= 'Z' { // an HTTP proxy request (GET, CONNECT, ...)
			c.SetDeadline(time.Time{})
			httpServe(c, who, wrong.got[:])
			return
		}
		socksWrongKind(c, who, wrong.first)
		return
	}
	if err != nil {
		lg.Debug().Str("device", who).Msgf("SOCKS5: a request from %s was refused: %s", who, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), socksDialWait)
	up, err := socksDialer.DialContext(ctx, "tcp", target)
	cancel()
	if err != nil {
		code := socksCode(err)
		socksReply(c, code, nil)
		lg.Debug().Str("device", who).Str("to", target).Msgf("SOCKS5: %s could not be connected to %s: %s", who, target, plain(err))
		return
	}
	defer up.Close()
	if err := socksReply(c, socksOK, up.LocalAddr()); err != nil {
		return
	}
	c.SetDeadline(time.Time{})
	sc := &socksConn{who: who, to: target, came: mono(), ends: [2]net.Conn{c, up}}
	socksMu.Lock()
	socksOpen[sc] = true
	socksMu.Unlock()
	socksTouch()
	lg.Trace().Str("device", who).Str("to", target).Msgf("SOCKS5: %s connected to %s", who, target)
	socksRelay(c, c, up, sc)
	socksMu.Lock()
	delete(socksOpen, sc)
	socksMu.Unlock()
	lg.Trace().Str("device", who).Str("to", target).Float64("mb", mb(sc.moved.Load())).Msgf("SOCKS5: %s let go of %s", who, target)
}

// socksRelay carries bytes between a client (read from in, which is c or c with bytes already read in front) and
// the far end up with the standard library's io.Copy, one copy each way. When one side finishes sending, the other
// side is told with a half-close (RFC 793) and the rest of its answer still goes through; when either copy fails,
// both connections are closed. There is no timer: a tunnel stays open as long as both ends keep it, as with any
// TCP proxy, and a dead peer is noticed by TCP itself (keepalive), not by guessing from a silence.
func socksRelay(in, c, up net.Conn, sc *socksConn) {
	ended := make(chan error, 2)
	pipe := func(dst, src net.Conn) {
		_, err := io.Copy(dst, socksCounted{src, sc})
		if hc, ok := dst.(interface{ CloseWrite() error }); !ok || hc.CloseWrite() != nil {
			dst.Close()
		}
		ended <- err
	}
	go pipe(up, in) // the client to the far end
	go pipe(c, up)  // the far end to the client
	if err := <-ended; err != nil {
		c.Close() // (a failed side ends the tunnel: no copy is left waiting on a connection nobody uses)
		up.Close()
	}
	<-ended
	c.Close()
	up.Close()
}

// socksCounted counts every byte read through the proxy as traffic (what tells the launcher something is playing).
type socksCounted struct {
	net.Conn
	sc *socksConn
}

func (r socksCounted) Read(p []byte) (int, error) {
	n, err := r.Conn.Read(p)
	if n > 0 {
		socksTouch()
		r.sc.moved.Add(int64(n))
	}
	return n, err
}

// socksDialer connects through the container's default route, which is the VPN, and refuses what socksAllowed
// refuses (also when a name resolves to it).
var socksDialer = &net.Dialer{KeepAliveConfig: socksKeepAlive, Control: func(_, address string, c syscall.RawConn) error {
	host, _, _ := net.SplitHostPort(address)
	if ip := net.ParseIP(host); ip == nil || !socksAllowed(ip) {
		return errNotAllowed
	}
	return socksSockopt(c)
}}

var errNotAllowed = errors.New("that address is not allowed through this proxy")

// socksHello reads the greeting and the request and returns where to connect ("host:port"). Every refusal is
// answered as RFC 1928 says before it is returned.
func socksHello(c net.Conn) (string, error) {
	var head [2]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return "", err
	}
	if head[0] != 5 {
		return "", notSocks5{head[0], head}
	}
	methods := make([]byte, head[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return "", err
	}
	noLogin := false
	for _, m := range methods {
		noLogin = noLogin || m == 0
	}
	if !noLogin {
		c.Write([]byte{5, socksNoMethodSeen})
		return "", errors.New("the client offers no way in without a login (this proxy asks for none)")
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return "", err
	}
	var req [4]byte
	if _, err := io.ReadFull(c, req[:]); err != nil {
		return "", err
	}
	if req[0] != 5 {
		return "", fmt.Errorf("not SOCKS version 5 (%d)", req[0])
	}
	var host string
	switch req[3] {
	case 1, 4:
		ip := make([]byte, map[byte]int{1: 4, 4: 16}[req[3]])
		if _, err := io.ReadFull(c, ip); err != nil {
			return "", err
		}
		host = net.IP(ip).String()
	case 3:
		var n [1]byte
		if _, err := io.ReadFull(c, n[:]); err != nil {
			return "", err
		}
		name := make([]byte, n[0])
		if _, err := io.ReadFull(c, name); err != nil {
			return "", err
		}
		host = string(name)
	default:
		socksReply(c, socksAddrTypeBad, nil)
		return "", fmt.Errorf("address type %d is not one SOCKS5 has", req[3])
	}
	var p [2]byte
	if _, err := io.ReadFull(c, p[:]); err != nil {
		return "", err
	}
	if req[1] != 1 {
		socksReply(c, socksCmdBad, nil)
		return "", fmt.Errorf("command %d is not offered (CONNECT only)", req[1])
	}
	if host == "" || strings.ContainsAny(host, "\x00/ ") {
		socksReply(c, socksHostUnreach, nil)
		return "", errors.New("an empty or broken name")
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(p[:])))), nil
}

// notSocks5: a client that does not speak SOCKS5 at all; first is its first byte, got the two bytes read.
type notSocks5 struct {
	first byte
	got   [2]byte
}

func (e notSocks5) Error() string { return fmt.Sprintf("not SOCKS version 5 (%d)", e.first) }

// socksWarned: when each device was last told in the log that it speaks the wrong protocol to this port, and how
// many of its requests were refused since (an app set to http:// asks dozens of times a minute).
var (
	socksWarnMu sync.Mutex
	socksWarned = map[string]*struct {
		at      time.Time
		refused int
	}{}
)

// socksWarnEvery: how often the log repeats it for one device.
const socksWarnEvery = time.Minute

// socksWrongKind: a client that sent neither SOCKS5 nor HTTP to the proxy port (an app set to socks4:// or to
// https://, a proxy spoken to over TLS). The log says it at the normal level, once a minute per device, with how
// many requests were refused meanwhile.
func socksWrongKind(c net.Conn, who string, first byte) {
	_, port, _ := net.SplitHostPort(c.LocalAddr().String())
	want := "socks5://<this machine's address>:" + port + " or http://<this machine's address>:" + port
	kind, as := "something that is not SOCKS5", "socks5://"
	switch {
	case first == 4:
		kind, as = "SOCKS4", "socks4://"
	case first == 0x16:
		kind, as = "an HTTPS proxy request", "https://"
	}
	socksWarnMu.Lock()
	w := socksWarned[who]
	if w == nil {
		w = &struct {
			at      time.Time
			refused int
		}{}
		socksWarned[who] = w
	}
	w.refused++
	due, n := time.Since(w.at) >= socksWarnEvery, w.refused
	if due {
		w.at, w.refused = time.Now(), 0
	}
	socksWarnMu.Unlock()
	if !due {
		return
	}
	msg := fmt.Sprintf("SOCKS5: %s sent %s to the SOCKS5 port and was refused: set that app's proxy to %s, not %s", who, kind, want, as)
	if as == "socks5://" {
		msg = fmt.Sprintf("SOCKS5: %s sent %s to the SOCKS5 port and was refused: set that app's proxy to %s", who, kind, want)
	}
	if n > 1 {
		msg += fmt.Sprintf(" (%d requests refused in the last minute)", n)
	}
	lg.Warn().Str("device", who).Msg(msg)
}

// socksReply sends a reply with the address the proxy connected from (none: all zeros).
func socksReply(c net.Conn, code byte, at net.Addr) error {
	ip, p := net.IPv4zero.To4(), 0
	if a, ok := at.(*net.TCPAddr); ok {
		ip, p = a.IP, a.Port
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
	}
	kind := byte(1)
	if len(ip) == 16 {
		kind = 4
	}
	out := append([]byte{5, code, 0, kind}, ip...)
	out = binary.BigEndian.AppendUint16(out, uint16(p))
	_, err := c.Write(out)
	return err
}

// socksCode: the SOCKS5 reply for a failed connection.
func socksCode(err error) byte {
	var dns *net.DNSError
	switch {
	case errors.Is(err, errNotAllowed):
		return socksNotAllowed
	case errors.Is(err, syscall.ECONNREFUSED):
		return socksRefused
	case errors.Is(err, syscall.ENETUNREACH):
		return socksNetUnreach
	case errors.Is(err, syscall.EHOSTUNREACH), errors.As(err, &dns), errors.Is(err, context.DeadlineExceeded):
		return socksHostUnreach
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return socksHostUnreach
	}
	return socksFailure
}
