// SOCKS5 mode. With COAXIAL_MODE=socks5 the container is a plain SOCKS5 proxy whose way out is the VPN: the same
// launcher, the same VPN program, the same server picker, but no IPTV providers and no player login. In place of
// the proxy part the launcher starts this part (the same program, "coaxial socks", run as nobody), which
// listens on COAXIAL_SOCKS_PORT (1080 unless set) and connects each client through the tunnel. The same port is
// also an HTTP proxy, for apps whose proxy setting takes only http://.
//
// Neither proxy is Coaxial's own code. SOCKS5 (RFC 1928, CONNECT only, no login: a home network appliance, like the
// provider ports) is github.com/things-go/go-socks5, pinned in go.mod. HTTP is gluetun's HTTP proxy code, copied
// unchanged into third_party/gluetun/httpproxy (see PROVENANCE.md there) and run by this part on 127.0.0.1:8888
// with timeouts fit for players (the gluetun program's own proxy closes a kept connection after 3 s idle and has no
// setting for it): this port hands it every connection that starts as HTTP, unchanged. What is Coaxial's here is only the door: telling the two apart by the
// first byte, the rule that no client reaches the container itself, TCP's dead-peer settings on every connection,
// closing every connection when the VPN changes, and counting the traffic.
//
// What counts as playing here is traffic: any byte relayed either way in the last socksBusy seconds. The
// launcher's timed work (the hourly server ping round, a move to a better server, a gluetun update) waits, as in
// IPTV mode, until nothing has moved for its quiet spell, and a move or update checks again right before it acts.
package main

import (
	"bytes"
	"context"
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

	"coaxial/third_party/gluetun/httpproxy"

	socks5 "github.com/things-go/go-socks5"
)

const (
	defaultSocksPort = 1080
	socksBusy        = 30 // seconds: traffic this recent counts as something playing (as the 30 s video rule of quietNow)
	socksDialWait    = 15 * time.Second
	socksHelloWait   = 30 * time.Second // a client must finish its greeting and request within this
)

// gluetunHTTP: where the HTTP proxy (gluetun's code, run by this part: httpProxyStart) listens inside the
// container. (A variable for the tests.)
var gluetunHTTP = "127.0.0.1:8888"

// httpHeaderWait: how long a client may take to send a request's heading to the HTTP proxy. There is no read or idle
// limit beyond it: a kept connection waits for the player's next request (a playlist reload every few seconds), and a
// dead one is found by TCP (the SOCKS5 port's keepalive settings, on the client's own connection).
const httpHeaderWait = 10 * time.Second

// httpProxyStart runs gluetun's HTTP proxy code on gluetunHTTP until ctx ends.
func httpProxyStart(ctx context.Context) {
	errs := make(chan error, 1)
	go httpproxy.New(ctx, gluetunHTTP, httpProxyLog{}, true, false, "", "", httpHeaderWait, 0).Run(ctx, errs)
	go func() {
		if err := <-errs; err != nil {
			lg.Error().Msgf("HTTP PROXY NOT STARTED: %s could not be opened (%v)", gluetunHTTP, err)
		}
	}()
}

// httpProxyLog: the HTTP proxy's own messages, to the debug log (a player that hangs up in the middle of an answer,
// as on every seek, is reported by it as an error).
type httpProxyLog struct{}

func (httpProxyLog) Debug(s string) { lg.Debug().Msg("HTTP proxy: " + s) }
func (httpProxyLog) Info(s string)  { lg.Debug().Msg("HTTP proxy: " + s) }
func (httpProxyLog) Warn(s string)  { lg.Debug().Msg("HTTP proxy: " + s) }
func (httpProxyLog) Error(s string) { lg.Debug().Msg("HTTP proxy: " + s) }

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
		if p, ok := port(v).number(); ok && !ownPorts[p] && p != 8888 { // (8888: gluetun's HTTP proxy)
			n = p
		} else {
			warn("COAXIAL_SOCKS_PORT=%q cannot be used (a port from 1 to 65535, not 53, 8000, 8888 or 9999): using %d", v, defaultSocksPort)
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
	hctx, hstop := context.WithCancel(context.Background())
	defer hstop()
	httpProxyStart(hctx)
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

// socksServe takes one client: the first byte says which proxy it speaks. 5 is SOCKS5, served by go-socks5; an
// uppercase letter is HTTP (GET, CONNECT, ...), handed to the HTTP proxy (gluetun's code) unchanged; anything else is
// explained in the log (socksWrongKind) and the connection closed.
func socksServe(c net.Conn) {
	defer c.Close()
	who := c.RemoteAddr().String()
	if h, _, err := net.SplitHostPort(who); err == nil {
		who = h
	}
	c.SetDeadline(time.Now().Add(socksHelloWait)) // (cleared once the client has said where it is going)
	var first [1]byte
	if _, err := io.ReadFull(c, first[:]); err != nil {
		return
	}
	sc := &socksConn{who: who, came: mono(), ends: [2]net.Conn{c, c}}
	in := &socksClient{Conn: c, r: io.MultiReader(bytes.NewReader(first[:]), c), sc: sc}
	switch {
	case first[0] == 5:
		socksOpenAdd(sc)
		defer socksOpenDel(sc)
		srv := socks5.NewServer(
			socks5.WithRule(&socks5.PermitCommand{EnableConnect: true}),
			socks5.WithLogger(socksLibLog{}),
			socks5.WithDial(func(ctx context.Context, network, addr string) (net.Conn, error) {
				ctx, cancel := context.WithTimeout(ctx, socksDialWait)
				defer cancel()
				up, err := socksDialer.DialContext(ctx, network, addr)
				if err != nil {
					lg.Debug().Str("device", who).Str("to", addr).Msgf("SOCKS5: %s could not be connected to %s: %s", who, addr, plain(err))
					return nil, err
				}
				c.SetDeadline(time.Time{})
				socksMu.Lock()
				sc.to, sc.ends[1] = addr, up
				socksMu.Unlock()
				socksTouch()
				lg.Trace().Str("device", who).Str("to", addr).Msgf("SOCKS5: %s connected to %s", who, addr)
				return up, nil
			}))
		err := srv.ServeConn(in)
		if sc.to != "" {
			lg.Trace().Str("device", who).Str("to", sc.to).Float64("mb", mb(sc.moved.Load())).Msgf("SOCKS5: %s let go of %s", who, sc.to)
		} else if err != nil {
			lg.Debug().Str("device", who).Msgf("SOCKS5: a request from %s was refused: %s", who, err)
		}
	case first[0] >= 'A' && first[0] <= 'Z':
		up, err := net.DialTimeout("tcp", gluetunHTTP, socksDialWait)
		if err != nil {
			msg := "Coaxial: the HTTP proxy is not answering yet: " + plain(err) + "\n"
			fmt.Fprintf(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(msg), msg)
			lg.Debug().Str("device", who).Msgf("HTTP proxy: did not answer for %s: %s", who, plain(err))
			return
		}
		c.SetDeadline(time.Time{})
		sc.to, sc.ends[1] = "HTTP proxy", up
		socksOpenAdd(sc)
		defer socksOpenDel(sc)
		socksTouch()
		socksRelay(in, c, up, sc)
	default:
		socksWrongKind(c, who, first[0])
	}
}

func socksOpenAdd(sc *socksConn) { socksMu.Lock(); socksOpen[sc] = true; socksMu.Unlock() }
func socksOpenDel(sc *socksConn) { socksMu.Lock(); delete(socksOpen, sc); socksMu.Unlock() }

// socksClient is the client's connection as the proxies see it: the byte already read comes first, and every byte
// either way counts as traffic (what tells the launcher something is playing). CloseWrite reaches the real
// connection, so a proxy that half-closes it does (the rest of an answer still goes through).
type socksClient struct {
	net.Conn
	r  io.Reader
	sc *socksConn
}

func (k *socksClient) Read(p []byte) (int, error) {
	n, err := k.r.Read(p)
	k.count(n)
	return n, err
}

func (k *socksClient) Write(p []byte) (int, error) {
	n, err := k.Conn.Write(p)
	k.count(n)
	return n, err
}

func (k *socksClient) count(n int) {
	if n > 0 {
		socksTouch()
		k.sc.moved.Add(int64(n))
	}
}

func (k *socksClient) CloseWrite() error {
	if hc, ok := k.Conn.(interface{ CloseWrite() error }); ok {
		return hc.CloseWrite()
	}
	return k.Conn.Close()
}

// socksLibLog: go-socks5's own messages, to the debug log.
type socksLibLog struct{}

func (socksLibLog) Errorf(format string, args ...any) {
	lg.Debug().Msgf("SOCKS5: "+format, args...)
}

// socksRelay carries an HTTP client's connection (read from in, c with its first byte in front) to the HTTP proxy
// (up) and back, with the standard library's io.Copy, one copy each way. When one side finishes sending, the
// other is told with a half-close and the rest of its answer still goes through; when either copy fails, both
// connections are closed. Traffic is counted by in (socksClient) both ways.
func socksRelay(in io.Reader, c, up net.Conn, sc *socksConn) {
	ended := make(chan error, 2)
	pipe := func(dst io.Writer, src io.Reader, half net.Conn) {
		_, err := io.Copy(dst, src)
		if hc, ok := half.(interface{ CloseWrite() error }); !ok || hc.CloseWrite() != nil {
			half.Close()
		}
		ended <- err
	}
	go pipe(up, in, up)                                 // the client to gluetun
	go pipe(&socksClient{Conn: c, r: c, sc: sc}, up, c) // gluetun to the client (counted as it is written)
	if err := <-ended; err != nil {
		c.Close() // (a failed side ends it: no copy is left waiting on a connection nobody uses)
		up.Close()
	}
	<-ended
	c.Close()
	up.Close()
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
