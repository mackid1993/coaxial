package main

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// httpViaProxy: an HTTP client whose proxy is the port as an http:// address.
func httpViaProxy(t *testing.T, proxy string) *http.Client {
	u, _ := url.Parse("http://" + proxy)
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(u),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, // (the stand-in server's own certificate)
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// The same port serves an app set to http://: plain requests are forwarded (one after another on one
// connection), https:// goes through CONNECT, a redirect comes back as it was sent, and the bytes count as traffic.
func TestHTTPProxyForwardsAndConnects(t *testing.T) {
	big := strings.Repeat("coaxial ", 100000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/movie.mkv":
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
			io.WriteString(w, big)
		case "/away":
			http.Redirect(w, r, "http://elsewhere.example/movie.mkv", http.StatusFound)
		case "/chunked":
			w.(http.Flusher).Flush() // (no length: sent chunked)
			io.WriteString(w, "part one ")
			w.(http.Flusher).Flush()
			io.WriteString(w, "part two")
		default:
			if r.Header.Get("Proxy-Connection") != "" || r.Header.Get("Proxy-Authorization") != "" {
				http.Error(w, "proxy headers passed on", 500)
				return
			}
			io.WriteString(w, "hello "+r.URL.Path)
		}
	}))
	defer srv.Close()
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "secure") }))
	defer tlsSrv.Close()
	was := socksMoved.Load()
	t.Cleanup(func() { socksMoved.Store(was) })
	socksMoved.Store(0)
	client := httpViaProxy(t, socksTestServer(t))
	get := func(u string) (*http.Response, string) {
		t.Helper()
		r, err := client.Get(u)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("%s: body: %v", u, err)
		}
		return r, string(b)
	}
	for _, p := range []string{"/a", "/b", "/c"} {
		if r, b := get(srv.URL + p); r.StatusCode != 200 || b != "hello "+p {
			t.Fatalf("%s: %d %q", p, r.StatusCode, b)
		}
	}
	if r, b := get(srv.URL + "/movie.mkv"); r.StatusCode != 200 || b != big || r.ContentLength != int64(len(big)) {
		t.Fatalf("a whole file: %d, %d bytes of %d, length %d", r.StatusCode, len(b), len(big), r.ContentLength)
	}
	if r, _ := get(srv.URL + "/away"); r.StatusCode != 302 || r.Header.Get("Location") != "http://elsewhere.example/movie.mkv" {
		t.Fatalf("a redirect must come back as sent: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if r, b := get(srv.URL + "/chunked"); r.StatusCode != 200 || b != "part one part two" {
		t.Fatalf("an answer with no length: %d %q", r.StatusCode, b)
	}
	if r, b := get(tlsSrv.URL + "/"); r.StatusCode != 200 || b != "secure" {
		t.Fatalf("https:// through CONNECT: %d %q", r.StatusCode, b)
	}
	if idle := socksIdle(); idle < 0 || idle > 5 || len(socksPlaying()) == 0 {
		t.Fatalf("bytes through the HTTP proxy must count as traffic (idle %v)", idle)
	}
}

// An answer with no length (a server sending chunked, as a live playlist generator does) goes back chunked and
// the connection stays open for the next request, as ffmpeg's playlist reloads need: an answer that ends by
// closing the connection makes ffmpeg report the stream ended prematurely, and costs a new connection each time.
func TestHTTPProxyChunkedKeepsTheConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		io.WriteString(w, "#EXTM3U\n")
	}))
	defer srv.Close()
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	for i := 0; i < 2; i++ {
		io.WriteString(c, "GET "+srv.URL+"/playlist.m3u8 HTTP/1.1\r\nHost: "+srv.Listener.Addr().String()+"\r\n\r\n")
		r, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		b, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil || string(b) != "#EXTM3U\n" || len(r.TransferEncoding) != 1 || r.TransferEncoding[0] != "chunked" || r.Close {
			t.Fatalf("request %d: %q %v, transfer %v, close %v; want it chunked on a kept connection", i+1, b, err, r.TransferEncoding, r.Close)
		}
	}
}

// A request for a part of a file (what a player sends to seek) is passed on and its 206 answer comes back.
func TestHTTPProxyRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.mkv", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer srv.Close()
	client := httpViaProxy(t, socksTestServer(t))
	req, _ := http.NewRequest("GET", srv.URL+"/f.mkv", nil)
	req.Header.Set("Range", "bytes=4-6")
	r, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 206 || string(b) != "456" || r.Header.Get("Content-Range") != "bytes 4-6/10" {
		t.Fatalf("range: %d %q %q", r.StatusCode, b, r.Header.Get("Content-Range"))
	}
}

// A far end that stops sending in the middle of a file is let go after socksQuiet (the client sees the answer
// cut short, and asks again), and a far end that refuses is answered 502 with the reason.
func TestHTTPProxyQuietAndRefused(t *testing.T) {
	socksShortQuiet(t, 400*time.Millisecond)
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(hold)
	proxy := socksTestServer(t)
	client := httpViaProxy(t, proxy)
	began := time.Now()
	r, err := client.Get(srv.URL + "/movie.mkv")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err == nil || string(b) != "start" || time.Since(began) > 4*time.Second {
		t.Fatalf("a far end gone quiet mid-file: got %q, %v after %v; want it cut short soon after socksQuiet", b, err, time.Since(began))
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	r, err = client.Get("http://" + dead + "/x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 502 || !strings.Contains(string(b), "could not") && !strings.Contains(string(b), "did not answer") {
		t.Fatalf("a refused far end: %d %q", r.StatusCode, b)
	}
}

// A request that is not for a full address (a browser pointed at the port as if it were a web page) is
// answered 400 with what the port is.
func TestHTTPProxyNotAFullAddress(t *testing.T) {
	c, err := net.Dial("tcp", socksTestServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 400 || !strings.Contains(string(b), "this port is a proxy") {
		t.Fatalf("%d %q", r.StatusCode, b)
	}
}
