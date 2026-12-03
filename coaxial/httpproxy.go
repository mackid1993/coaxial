// The HTTP proxy on the SOCKS5 port. An app whose proxy setting takes only http:// (ffmpeg's -http_proxy is one:
// it ignores a socks5:// address and connects directly, outside the VPN) is served on the same port: a request
// that starts with a letter is HTTP, one that starts with 5 is SOCKS5. Both go out the same way (socksDialer,
// through the VPN) and count as traffic the same way. CONNECT carries https:// addresses (the bytes are relayed
// as for SOCKS5); a plain request (GET http://host/path) is forwarded and its answer sent back, request after
// request on one connection while both sides keep it.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// httpHeadWait: how long the far end may take to answer a forwarded request with its heading. Longer than
// socksQuiet: a playlist or an address an IPTV server works out before it answers can take tens of seconds.
const httpHeadWait = 90 * time.Second

// httpProxyOut: the connections out for forwarded requests (through the VPN, never through another proxy).
// Connections are not kept between requests here: each client connection has its own, kept while it is.
func httpProxyOut() *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           socksDialer.DialContext,
		DisableCompression:    true, // (the answer goes back as the server sent it)
		DisableKeepAlives:     false,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       socksQuiet,
		ResponseHeaderTimeout: httpHeadWait,
		TLSHandshakeTimeout:   socksDialWait,
	}
}

// prefixed: a connection whose first bytes were already read (to tell SOCKS5 from HTTP) and are read again.
type prefixed struct {
	net.Conn
	r io.Reader
}

func (p *prefixed) Read(b []byte) (int, error) { return p.r.Read(b) }

// httpServe handles one client connection that speaks HTTP to the proxy port; head holds the bytes already read.
func httpServe(c net.Conn, who string, head []byte) {
	br := bufio.NewReaderSize(&prefixed{c, io.MultiReader(strings.NewReader(string(head)), c)}, 32<<10)
	sc := &socksConn{who: who, came: mono(), ends: [2]net.Conn{c, c}}
	socksMu.Lock()
	socksOpen[sc] = true
	socksMu.Unlock()
	defer func() {
		socksMu.Lock()
		delete(socksOpen, sc)
		socksMu.Unlock()
	}()
	out := httpProxyOut()
	defer out.CloseIdleConnections()
	for {
		c.SetReadDeadline(time.Now().Add(socksHelloWait)) // (a client keeps a connection for its next request this long)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		c.SetReadDeadline(time.Time{})
		socksTouch()
		if req.Method == http.MethodConnect {
			httpConnect(c, br, req, sc)
			return
		}
		if !req.URL.IsAbs() || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || req.URL.Host == "" {
			httpRefuse(c, 400, "Coaxial: this port is a proxy. Ask for a full address (http://host/path), or CONNECT host:port.")
			return
		}
		if !httpForward(c, req, sc, out) {
			return
		}
	}
}

// httpRefuse answers with a short text and the connection closed.
func httpRefuse(c net.Conn, code int, text string) {
	text += "\n"
	fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		code, http.StatusText(code), len(text), text)
}

// httpConnect: CONNECT host:port. Answered 200 once the far end is connected, then bytes both ways as for SOCKS5.
func httpConnect(c net.Conn, br *bufio.Reader, req *http.Request, sc *socksConn) {
	target := req.Host
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "443")
	}
	sc.to = target
	ctx, cancel := context.WithTimeout(context.Background(), socksDialWait)
	up, err := socksDialer.DialContext(ctx, "tcp", target)
	cancel()
	if err != nil {
		code := 502
		if errors.Is(err, errNotAllowed) {
			code = 403
		}
		httpRefuse(c, code, "Coaxial: "+target+" could not be connected to: "+plain(err))
		lg.Debug().Str("device", sc.who).Str("to", target).Msgf("HTTP proxy: %s could not be connected to %s: %s", sc.who, target, plain(err))
		return
	}
	defer up.Close()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	lg.Trace().Str("device", sc.who).Str("to", target).Msgf("HTTP proxy: %s connected to %s", sc.who, target)
	// (bytes the client sent after its CONNECT, before the answer, are in br: they go first)
	in := &prefixed{c, io.MultiReader(io.LimitReader(br, int64(br.Buffered())), c)}
	socksRelay(in, c, up, sc)
	lg.Trace().Str("device", sc.who).Str("to", target).Float64("mb", mb(sc.moved.Load())).Msgf("HTTP proxy: %s let go of %s", sc.who, target)
}

// httpForward sends one request on and its answer back. false: the connection is done with (closed by either
// side, or the answer ran to the far end closing).
func httpForward(c net.Conn, req *http.Request, sc *socksConn, out *http.Transport) bool {
	sc.to = req.URL.Host
	keep := !req.Close
	req.RequestURI = ""
	dropHop(req.Header)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := out.RoundTrip(req.WithContext(ctx))
	if err != nil {
		code := 502
		switch {
		case errors.Is(err, errNotAllowed):
			code = 403
		case errors.Is(err, context.DeadlineExceeded), strings.Contains(err.Error(), "timeout"):
			code = 504
		}
		httpRefuse(c, code, "Coaxial: "+req.URL.Host+" did not answer: "+plain(err))
		lg.Debug().Str("device", sc.who).Str("to", req.URL.Host).Msgf("HTTP proxy: %s's request to %s failed: %s", sc.who, req.URL.Host, plain(err))
		return false
	}
	defer resp.Body.Close()
	socksTouch()
	dropHop(resp.Header)
	body := req.Method != http.MethodHead && resp.StatusCode != 204 && resp.StatusCode != 304 && resp.StatusCode >= 200
	if body && resp.ContentLength < 0 {
		keep = false // (no length: the end of the answer is the end of the connection)
	}
	w := bufio.NewWriterSize(c, 32<<10)
	fmt.Fprintf(w, "HTTP/1.1 %s\r\n", resp.Status)
	if resp.ContentLength >= 0 && (body || req.Method == http.MethodHead) {
		resp.Header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	if !keep {
		resp.Header.Set("Connection", "close")
	}
	resp.Header.Write(w)
	io.WriteString(w, "\r\n")
	if err := w.Flush(); err != nil {
		return false
	}
	if !body {
		return keep
	}
	buf := make([]byte, 32<<10)
	var sent int64
	for {
		n, err := readWithDeadline(resp.Body, buf, socksQuiet) // (a far end quiet for socksQuiet ends the answer)
		if n > 0 {
			socksTouch()
			sc.moved.Add(int64(n))
			sent += int64(n)
			if _, werr := c.Write(buf[:n]); werr != nil {
				return false
			}
		}
		if err == io.EOF {
			return keep && (resp.ContentLength < 0 || sent == resp.ContentLength)
		}
		if err != nil {
			lg.Debug().Str("device", sc.who).Str("to", req.URL.Host).Msgf("HTTP proxy: the answer from %s to %s ended: %s", req.URL.Host, sc.who, plain(err))
			return false
		}
	}
}
