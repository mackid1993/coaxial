// The HTTP proxy on the SOCKS5 port. An app whose proxy setting takes only http:// (ffmpeg's -http_proxy is one:
// it ignores a socks5:// address and connects directly, outside the VPN) is served on the same port: a request
// that starts with a letter is HTTP, one that starts with 5 is SOCKS5. Both go out the same way (socksDialer,
// through the VPN) and count as traffic the same way. CONNECT carries https:// addresses (the bytes are relayed
// as for SOCKS5); a plain request (GET http://host/path) is forwarded and its answer sent back.
//
// The HTTP side is the standard library's: net/http's Server reads the requests and keeps the connection between
// them, and httputil.ReverseProxy forwards each one (hop-by-hop headers, chunked answers sent on chunked, keep-alive
// both ways). Coaxial adds only the way out (socksDialer), the traffic count and the stall limit on an answer.
package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"
)

// httpHeadWait: how long the far end may take to answer a forwarded request with its heading. Longer than
// socksQuiet: a playlist or an address an IPTV server works out before it answers can take tens of seconds.
const httpHeadWait = 90 * time.Second

// httpOut: the connections out for forwarded requests (through the VPN, never through another proxy), shared by
// every client so a connection to a server is reused from one request to the next, whichever client asked.
var httpOut = &http.Transport{
	Proxy:                 nil,
	DialContext:           socksDialer.DialContext,
	DisableCompression:    true, // (the answer goes back as the server sent it)
	MaxIdleConnsPerHost:   8,
	IdleConnTimeout:       90 * time.Second,
	ResponseHeaderTimeout: httpHeadWait,
	TLSHandshakeTimeout:   socksDialWait,
}

// prefixed: a connection whose first bytes were already read (to tell SOCKS5 from HTTP) and are read again.
type prefixed struct {
	net.Conn
	r io.Reader
}

func (p *prefixed) Read(b []byte) (int, error) { return p.r.Read(b) }

// oneConn: a listener that hands net/http's Server the one connection, then waits until that connection is done.
type oneConn struct {
	c    net.Conn
	once sync.Once
	done chan struct{}
}

func (l *oneConn) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.c })
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return l.c.LocalAddr() }

// debugLog sends the standard library's own messages (a copy cut short, a bad request) to the debug log.
type debugLog struct{}

func (debugLog) Write(p []byte) (int, error) {
	lg.Debug().Msgf("HTTP proxy: %s", strings.TrimSpace(string(p)))
	return len(p), nil
}

// countedBody counts an answer's bytes as traffic and gives up on a far end that sends nothing for socksQuiet in
// the middle of it (the client sees the answer cut short, and asks again).
type countedBody struct {
	body io.ReadCloser
	sc   *socksConn
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := readWithDeadline(b.body, p, socksQuiet)
	if n > 0 {
		socksTouch()
		b.sc.moved.Add(int64(n))
	}
	return n, err
}
func (b *countedBody) Close() error { return b.body.Close() }

// httpServe handles one client connection that speaks HTTP to the proxy port; head holds the bytes already read.
func httpServe(c net.Conn, who string, head []byte) {
	sc := &socksConn{who: who, came: mono(), ends: [2]net.Conn{c, c}}
	socksMu.Lock()
	socksOpen[sc] = true
	socksMu.Unlock()
	defer func() {
		socksMu.Lock()
		delete(socksOpen, sc)
		socksMu.Unlock()
	}()
	ln := &oneConn{c: &prefixed{c, io.MultiReader(strings.NewReader(string(head)), c)}, done: make(chan struct{})}
	var end sync.Once
	finish := func() { end.Do(func() { close(ln.done) }) }
	fwd := &httputil.ReverseProxy{
		Rewrite:       func(pr *httputil.ProxyRequest) { pr.Out.URL = pr.In.URL; pr.Out.Host = pr.In.Host },
		Transport:     httpOut,
		FlushInterval: -1, // (each piece goes on as it arrives: a live playlist or segment is never held back)
		ErrorLog:      log.New(debugLog{}, "", 0),
		ModifyResponse: func(r *http.Response) error {
			socksTouch()
			r.Body = &countedBody{r.Body, sc}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			code := http.StatusBadGateway
			switch {
			case errors.Is(err, errNotAllowed):
				code = http.StatusForbidden
			case errors.Is(err, context.DeadlineExceeded), strings.Contains(err.Error(), "timeout"):
				code = http.StatusGatewayTimeout
			}
			lg.Debug().Str("device", who).Str("to", r.URL.Host).Msgf("HTTP proxy: %s's request to %s failed: %s", who, r.URL.Host, plain(err))
			http.Error(w, "Coaxial: "+r.URL.Host+" did not answer: "+plain(err), code)
		},
	}
	srv := &http.Server{
		ReadHeaderTimeout: socksHelloWait,
		IdleTimeout:       socksHelloWait, // (a client keeps a connection for its next request this long)
		ErrorLog:          log.New(debugLog{}, "", 0),
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed {
				finish()
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			socksTouch()
			if r.Method == http.MethodConnect {
				defer finish()
				httpConnect(w, r, c, sc)
				return
			}
			if !r.URL.IsAbs() || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.Host == "" {
				w.Header().Set("Connection", "close")
				http.Error(w, "Coaxial: this port is a proxy. Ask for a full address (http://host/path), or CONNECT host:port.", http.StatusBadRequest)
				return
			}
			sc.to = r.URL.Host
			fwd.ServeHTTP(w, r)
		}),
	}
	srv.Serve(ln)
	<-ln.done
}

// httpConnect: CONNECT host:port. Answered 200 once the far end is connected, then bytes both ways as for SOCKS5,
// on the client's own connection c (taken over from net/http's Server).
func httpConnect(w http.ResponseWriter, r *http.Request, c net.Conn, sc *socksConn) {
	target := r.Host
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "443")
	}
	sc.to = target
	ctx, cancel := context.WithTimeout(context.Background(), socksDialWait)
	up, err := socksDialer.DialContext(ctx, "tcp", target)
	cancel()
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, errNotAllowed) {
			code = http.StatusForbidden
		}
		w.Header().Set("Connection", "close")
		http.Error(w, "Coaxial: "+target+" could not be connected to: "+plain(err), code)
		lg.Debug().Str("device", sc.who).Str("to", target).Msgf("HTTP proxy: %s could not be connected to %s: %s", sc.who, target, plain(err))
		return
	}
	defer up.Close()
	_, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		c.Close()
		return
	}
	lg.Trace().Str("device", sc.who).Str("to", target).Msgf("HTTP proxy: %s connected to %s", sc.who, target)
	// (bytes the client sent after its CONNECT, before the answer, are in rw: they go first)
	in := &prefixed{c, io.MultiReader(io.LimitReader(rw.Reader, int64(rw.Reader.Buffered())), c)}
	socksRelay(in, c, up, sc)
	lg.Trace().Str("device", sc.who).Str("to", target).Float64("mb", mb(sc.moved.Load())).Msgf("HTTP proxy: %s let go of %s", sc.who, target)
}
