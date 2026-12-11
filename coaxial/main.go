// Coaxial: one program in front of your IPTV providers, run inside a VPN container.
//
// This file is the relay: the jobs a plain reverse proxy cannot do. The front door (front.go) calls these
// directly.
//
//	live             one provider MPEG-TS stream per channel, shared by every reader ("/ts"), or MPEG-TS
//	                 for recorders made from the channel's HLS, sharing the players' one HLS session ("/hls")
//	playlistRequest  HLS playlists: one provider session per live channel, every address pointed back here
//	api              player_api.php lists: logos and posters pointed back here
//	nameOK           whether a /__cdn/ server name leads to this machine or a home network
//	statusPage       the status page
//
// Same status codes and timing rules as the relay it grew from. Standard library only, apart from the log (zerolog, see logging.go).
// main.go: channels and their sources. hls.go: playlists, sessions, lists. status.go: the page.
// front.go: the provider ports. settings.go: settings.json. launcher.go: the VPN, the proxy part and the
// web interface. passthrough.go: copying an answer on (two small functions from ah4c, see its notice).
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	joinSeconds   = 10               // a joiner starts this far behind live: its cushion, handed over in its first seconds
	keepSeconds   = 15               // what is kept of each channel for joiners...
	ringMin       = 12 << 20         // ...never less than this
	ringMax       = 64 << 20         // ...nor more than this
	burstSeconds  = 2.5              // the provider's opening burst is measured over this and logged
	dropGap       = 0.1              // time a provider gets to see a hang-up before another channel is asked for
	linger        = 0.4              // a channel in its first seconds is kept this long after its last reader (tuning)
	readersMax    = 100              // readers served at once, all channels together
	behind        = 16 << 20         // a reader this far behind for behindSeconds is disconnected...
	behindSeconds = 15               //
	behindVideo   = 15               // ...(on a channel of a high rate: this many seconds of its video behind, where that is more)...
	farBehind     = 64 << 20         // ...or this far behind at any moment
	connectWait   = 10 * time.Second // to accept a connection
	keepIdle      = 20 * time.Second // an idle connection to a server is kept this long for the next request
	headerWait    = 20               // seconds for an answer's heading
	playlistWait  = 30               // the same for a playlist
	startWait     = 60               // seconds a reader waits for a channel's first video
	// liveQuiet: seconds a live channel's provider connection may send nothing before the channel is closed and
	// its readers let go (tsSource). Above the longest pause providers make on a healthy live stream (6 to 12 s
	// lumps, 15 to 17 s at peak load, see gapWarn) and above the silence of up to 20 s a channel that loops
	// files makes at each change of file: closed at 20 s, a recorder that does not reconnect lost its
	// recording there, and players that asked again replayed earlier video. Without it a connection that went
	// quiet without closing (through a VPN tunnel that can happen) would hold every reader on the channel.
	// The known cost: with a recorder on the channel, a viewer whose player gives up at 20 s and asks again
	// is put back on the quiet stream until 25 s.
	liveQuiet = 25
)

var mu sync.Mutex // all shared state; held only between waits (the Python ran on one thread)

var clockStart = time.Now()

func mono() float64 { return time.Since(clockStart).Seconds() + 1e6 } // starts high so "never" (0) is long ago

func secs(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func sleep(ctx context.Context, s float64) error {
	t := time.NewTimer(secs(math.Max(0, s)))
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ---------------------------------------------------------------------------
// Fetching: net/http, certificates not checked (many players do not check them either)
// ---------------------------------------------------------------------------

type refused struct { // the other side said no; carries what to tell the reader
	status int
	kind   string
	text   []byte
	after  int  // seconds to ask again after (Retry-After), when known
	hls    bool // a channel asked for as MPEG-TS was answered with an HLS playlist (see tsSource)
}

func (e *refused) Error() string { return "refused " + strconv.Itoa(e.status) }

type timeoutError struct{}

func (timeoutError) Error() string { return "timed out" }
func (timeoutError) Timeout() bool { return true }

var errStop = errors.New("the feed's reader stopped")

// wentQuiet: the error is a server sending nothing for too long (idleBody's or a deadline's).
func wentQuiet(err error) bool { return errors.As(err, new(timeoutError)) || isTimeout(err) }

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout()
}

func pyName(err error) string { // the names the Python log used
	var dns *net.DNSError
	switch {
	case isTimeout(err):
		return "TimeoutError"
	case errors.As(err, &dns):
		return "gaierror"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "ConnectionRefusedError"
	case errors.Is(err, syscall.ECONNRESET):
		return "ConnectionResetError"
	}
	return "OSError"
}

var privateNets = func() (out []netip.Prefix) {
	for _, n := range strings.Fields("0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 127.0.0.0/8 169.254.0.0/16 172.16.0.0/12 192.168.0.0/16 ::/127 fc00::/7 fe80::/10") {
		out = append(out, netip.MustParsePrefix(n))
	}
	return
}()

// isPrivate: this machine, a home or private network (false for anything not written as an address).
func isPrivate(host string) bool {
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	ip = ip.WithZone("").Unmap()
	for _, n := range privateNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// looseNumbers: 127.1, 2130706433, 0x7f000001: the C library reads these as addresses, DNS never answers them.
var looseNumbers = regexp.MustCompile(`(?i)^(0x[0-9a-f]+|[0-9]+)(\.(0x[0-9a-f]+|[0-9]+)){0,3}$`)

// leadsHome looks a server name up and says whether any answer is this machine or a home network.
func leadsHome(ctx context.Context, host string) (bool, error) {
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return isPrivate(host), nil
	}
	if strings.EqualFold(host, "localhost") || looseNumbers.MatchString(host) {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, connectWait)
	defer cancel()
	found, err := lookupIPAddr(ctx, host)
	for _, f := range found {
		if isPrivate(f.IP.String()) {
			return true, nil
		}
	}
	return false, err
}

type guardKey struct{}

// providerRcvBuf: the receive buffer of a connection to a provider, set before it connects. Left to the kernel,
// it grew to 3.6 to 27 MB, and the provider was offered room to push a whole segment of video (2 to 7 MB) through
// the VPN in one burst at full speed after each idle second; on that path 8 to 63% of a burst's packets came out
// of order, and the provider fell a send cycle behind (a silence of about 12 s, then two segments at once). A
// player straight at the provider never offers that much room: the provider sends in steps as the player
// acknowledges. This does the same. 1 MB (the kernel keeps twice that, about half of it offered as the window)
// still carries far more than any stream: at 15 ms to the server, hundreds of Mbit/s. 0: the kernel's own.
// Measured on a live connection (Dec 10): with 1 MB asked for, the kernel kept 2 MB and offered the provider a
// window of 573 to 606 KB, about 29% of what it kept, and a window clamp (providerWindow), set before connect
// or after, did not hold the window under it there. The window follows the buffer, so the buffer is sized for
// the window wanted: 448 KB asked for, about 896 KB kept, about 256 KB offered. The standard for the window is
// twice the bandwidth-delay product: a 7 MB piece of video within a second at a 15 ms round trip needs about
// 105 KB, so about 210 KB.
var providerRcvBuf = 448 << 10

// providerWindow: the most a provider connection offers as its window (Linux). With the 1 MB buffer the kernel
// still picked anywhere from 400 to 600 KB, and the provider sends a whole window each round trip: at 5 to 7 ms
// to the server, every segment came at 660 to 880 Mbit/s, and some of those bursts lost packets (refilled a
// round trip later, hundreds of packets held out of order meanwhile). Nights the kernel picked 400 KB ran clean.
// 256 KB is a fixed 300 to 400 Mbit/s at those distances, a 7 MB segment in about 0.2 s; at 50 ms, 40 Mbit/s.
var providerWindow = 256 << 10

// The private-address check happens at connect time, on the address actually dialed.
var dialer = &net.Dialer{Timeout: connectWait, ControlContext: func(ctx context.Context, network, addr string, c syscall.RawConn) error {
	if host, _, _ := net.SplitHostPort(addr); ctx.Value(guardKey{}) != nil && isPrivate(host) {
		return &refused{status: 403}
	}
	if strings.HasPrefix(network, "tcp") {
		c.Control(func(fd uintptr) {
			if providerRcvBuf > 0 {
				syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, providerRcvBuf)
			}
			if providerWindow > 0 {
				clampWindow(int(fd))
			}
		})
	}
	return nil
}}

func newTransport(verify, keep bool) *http.Transport {
	return &http.Transport{DialContext: dialProvider, TLSClientConfig: &tls.Config{InsecureSkipVerify: !verify},
		TLSHandshakeTimeout: connectWait, DisableKeepAlives: !keep, DisableCompression: true,
		MaxIdleConns: 256, MaxIdleConnsPerHost: 32, IdleConnTimeout: keepIdle,
		TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}}
}

// plainTransport: one connection per request (a live stream, a channel's first open, a list).
// sharedTransport: connections to every server are kept open and reused, by the pass-through and by the
// relay's own playlist refreshes alike; an idle one is let go after keepIdle.
var plainTransport, checkedTransport, sharedTransport = newTransport(false, false), newTransport(true, false), newTransport(false, true)

type opts struct {
	guardAll bool // every connection checked (otherwise only those a redirect leads to)
	noFollow bool
	stay     bool              // redirects may not leave the first server
	verify   bool              // check the certificate (only ipinfo.io)
	shared   bool              // over the connections kept open to each server
	fresh    bool              // on a new connection of its own (a kept one went quiet)
	via      http.RoundTripper // answered inside this program (see inside in front.go)
	wait     float64
	ask      *askLog // what it is, for the log (nil: not logged)
}

// idleBody gives up when one read waits longer than wait (a stream that went quiet).
type idleBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	wait   atomic.Int64
	timed  atomic.Bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	t := time.AfterFunc(time.Duration(b.wait.Load()), func() { b.timed.Store(true); b.cancel() })
	n, err := b.ReadCloser.Read(p)
	t.Stop()
	if err != nil && err != io.EOF && b.timed.Load() {
		err = timeoutError{}
	}
	return n, err
}

func (b *idleBody) Close() error { b.cancel(); return b.ReadCloser.Close() }

func setWait(r *http.Response, s float64) { r.Body.(*idleBody).wait.Store(int64(secs(s))) }

func isRedirect(s int) bool { return s == 301 || s == 302 || s == 303 || s == 307 || s == 308 }

// fetch opens url with the given headers (the player's own, or just a name). The caller closes the body.
func fetch(ctx context.Context, url string, h http.Header, o opts) (*http.Response, error) {
	asked, began := ctx, time.Now()
	ctx, cancel := context.WithCancel(ctx)
	if o.guardAll {
		ctx = context.WithValue(ctx, guardKey{}, true)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || req.URL.Hostname() == "" || req.URL.User != nil {
		cancel()
		return nil, &refused{status: 502}
	}
	req.Header = h.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header["User-Agent"] = []string{""} // no Go-http-client name
	}
	var tr http.RoundTripper = plainTransport
	switch {
	case o.via != nil:
		tr = o.via
	case o.verify:
		tr = checkedTransport
	case o.fresh:
		tr = plainTransport
	case o.shared:
		tr = sharedTransport
	}
	client := &http.Client{Transport: tr, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if o.noFollow || len(via) >= 10 {
			return http.ErrUseLastResponse
		}
		if o.stay && r.URL.Host != via[0].URL.Host {
			return &refused{status: 502}
		}
		*r = *r.WithContext(context.WithValue(r.Context(), guardKey{}, true)) // a redirect may not lead home
		return nil
	}}
	var timed atomic.Bool
	t := time.AfterFunc(connectWait+secs(o.wait), func() { timed.Store(true); cancel() })
	resp, err := client.Do(req)
	t.Stop()
	if err != nil {
		cancel()
		var r *refused
		if errors.As(err, &r) {
			o.ask.failed(r, false, time.Since(began))
			return nil, r
		}
		if timed.Load() {
			o.ask.failed(timeoutError{}, false, time.Since(began))
			return nil, timeoutError{}
		}
		o.ask.failed(err, asked.Err() != nil, time.Since(began))
		return nil, err
	}
	o.ask.answered(resp.StatusCode, time.Since(began))
	b := &idleBody{ReadCloser: resp.Body, cancel: cancel}
	b.wait.Store(int64(secs(o.wait)))
	resp.Body = b
	return resp, nil
}

type tooLarge struct{}

func (tooLarge) Error() string { return "too large" }

// readAll reads a whole small answer (a playlist, a piece, a list) and closes it.
func readAll(r *http.Response, limit int64, wait float64) ([]byte, error) {
	defer r.Body.Close()
	setWait(r, wait)
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = tooLarge{}
	}
	return data, err
}

// get fetches a whole small answer from this proxy's own front door (never sent elsewhere).
func get(ctx context.Context, url string, h http.Header, limit int64, via http.RoundTripper) (int, []byte, error) {
	r, err := fetch(ctx, url, h, opts{stay: true, via: via, wait: headerWait})
	if err != nil {
		return 0, nil, err
	}
	data, err := readAll(r, limit, headerWait)
	return r.StatusCode, data, err
}

// pieceWait: seconds a playlist or a piece of HLS video fetched for an MPEG-TS reader may send nothing before
// it is given up and asked again.
// ExoPlayer's default read timeout (DefaultHttpDataSource, 8 s); a stuck download otherwise held the stream
// for the full headerWait while the playlist already listed newer pieces.
const pieceWait = 8

// getWithin: get, giving up when the answer sends nothing for wait seconds.
func getWithin(ctx context.Context, url string, h http.Header, limit int64, via http.RoundTripper, wait float64) (int, []byte, error) {
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t := time.AfterFunc(secs(wait), cancel) // (the answer's heading within wait seconds, connecting included)
	r, err := fetch(hctx, url, h, opts{stay: true, via: via, wait: wait})
	if !t.Stop() {
		if err == nil {
			r.Body.Close()
		}
		return 0, nil, timeoutError{}
	}
	if err != nil {
		return 0, nil, err
	}
	data, err := readAll(r, limit, wait)
	return r.StatusCode, data, err
}

func agentOf(name string) http.Header { // the relay's own fetches: just a name
	h := http.Header{"Accept": {"*/*"}}
	if name != "" {
		h.Set("User-Agent", name)
	}
	return h
}

// ---------------------------------------------------------------------------
// A channel: one source of video, any number of readers
// ---------------------------------------------------------------------------

// cleanStart: where a reader can start in MPEG-TS: a program table nearby, else the first whole packet.
func cleanStart(buf []byte) int {
	end := len(buf) - 376
	for i, tries := bytes.IndexByte(buf, 0x47), 0; 0 <= i && i < end && tries < 2000; tries++ {
		if buf[i+188] == 0x47 && buf[i+376] == 0x47 {
			for k := i; k < min(end, i+188*3000); k += 188 {
				if buf[k] != 0x47 {
					break
				}
				if buf[k+1]&0x1f == 0 && buf[k+2] == 0 {
					return k
				}
			}
			return i
		}
		j := bytes.IndexByte(buf[i+1:], 0x47)
		if j < 0 {
			break
		}
		i += 1 + j
	}
	return 0
}

// keyStart: where a joiner's decoder can start at once: the program table (PAT) just before the first video
// keyframe. Started at any PAT, the player was handed up to a whole keyframe interval of video it could not
// decode, out of the few seconds it gets at once, and stalled. Streams that mark no keyframes: cleanStart.
func keyStart(buf []byte) int {
	at, _ := keyFound(buf)
	return at
}

// keyFound: keyStart, and whether a keyframe was found. A keyframe is a video frame marked as one, or, in
// H.264 or HEVC, a frame not marked whose first picture is one a decoder can start at (see keyNAL), the way
// players find them in streams that mark none.
func keyFound(buf []byte) (int, bool) {
	start := cleanStart(buf)
	pmtPID, vid, typ, lastPAT := -1, -1, byte(0), -1
	var es []byte // the start of an unmarked frame, read for its first picture
	esPAT := -1
	for i := start; i+188 <= len(buf) && buf[i] == 0x47; i += 188 {
		pkt := buf[i : i+188]
		pid, afc, off, rai := int(pkt[1]&0x1f)<<8|int(pkt[2]), pkt[3]>>4&3, 4, false
		if afc&2 != 0 {
			rai, off = pkt[4] > 0 && pkt[5]&0x40 != 0, 5+int(pkt[4])
		}
		if afc&1 == 0 || off >= 188 {
			continue
		}
		body := pkt[off:]
		if pid == vid && es != nil && pkt[1]&0x40 == 0 { // the frame goes on: read on, about two packets more
			es = append(es, body...)
			if key, done := keyNAL(es, typ); key {
				return esPAT, true
			} else if done || len(es) > 2*184 {
				es = nil
			}
		}
		if pkt[1]&0x40 == 0 {
			continue
		}
		switch {
		case pid == 0:
			lastPAT = i
			if pmt := patPMT(tableStart(body)); pmt >= 0 {
				pmtPID = pmt
			}
		case pid == pmtPID && vid < 0:
			vid, typ = pickType(tableStart(body))
		case pid == vid && rai && lastPAT >= 0:
			return lastPAT, true
		case pid == vid:
			es = nil
			if lastPAT >= 0 && len(body) >= 9 && body[0] == 0 && body[1] == 0 && body[2] == 1 {
				es, esPAT = append([]byte{}, body[min(len(body), 9+int(body[8])):]...), lastPAT
				if key, done := keyNAL(es, typ); key {
					return esPAT, true
				} else if done {
					es = nil
				}
			}
		}
	}
	return start, false
}

// keyNAL: whether the first picture in the start of a frame (es) is one a decoder can start at: in H.264
// (stream type 0x1b) an IDR picture, in HEVC (0x24) an IRAP picture (BLA, IDR or CRA). done: a picture
// was found (or the stream is neither), so reading on cannot change the answer.
func keyNAL(es []byte, typ byte) (key, done bool) {
	if typ != 0x1b && typ != 0x24 {
		return false, true
	}
	for i := 0; i+3 < len(es); i++ {
		if es[i] != 0 || es[i+1] != 0 || es[i+2] != 1 {
			continue
		}
		if n := es[i+3]; typ == 0x1b && n&0x1f >= 1 && n&0x1f <= 5 { // a picture: IDR is 5
			return n&0x1f == 5, true
		} else if t := n >> 1 & 0x3f; typ == 0x24 && t <= 31 { // a picture: IRAP is 16 to 21
			return t >= 16 && t <= 21, true
		}
	}
	return false, false
}

// lastPCR: the last program clock reference in b on the given stream (-1: the first one that carries one).
func lastPCR(b []byte, want int) (int, float64, bool) {
	start := -1
	for i := 0; i+376 < len(b); i++ {
		if b[i] == 0x47 && b[i+188] == 0x47 && b[i+376] == 0x47 {
			start = i
			break
		}
	}
	pid, v, ok := want, 0.0, false
	for i := start; start >= 0 && i+188 <= len(b) && b[i] == 0x47; i += 188 {
		p := b[i : i+188]
		id := int(p[1]&0x1f)<<8 | int(p[2])
		if p[3]&0x20 == 0 || p[4] < 7 || p[5]&0x10 == 0 || (pid >= 0 && id != pid) {
			continue
		}
		pid = id
		v = float64(int64(p[6])<<25|int64(p[7])<<17|int64(p[8])<<9|int64(p[9])<<1|int64(p[10])>>7) / 90000
		ok = true
	}
	return pid, v, ok
}

type reader struct {
	q                   [][]byte
	n, given            int
	wake                chan struct{}
	over, dropped       bool
	behindAt            float64
	who, id, port, kind string // for the status page
	came                float64
	written             atomic.Int64
	cut                 func() // cuts its connection
	tap                 bool   // the player the proxy serves itself (proxy.go): never queued here
}

func (rd *reader) signal() {
	select {
	case rd.wake <- struct{}{}:
	default:
	}
}

func (rd *reader) push(d []byte) { rd.q = append(rd.q, d); rd.n += len(d); rd.signal() }

func (rd *reader) end(drop bool) {
	if drop { // nothing more is sent, not even what was waiting, and the connection is cut
		rd.q, rd.n, rd.dropped = nil, 0, true
		if rd.cut != nil {
			rd.cut()
		}
	}
	rd.over = true
	rd.signal()
}

type item struct {
	t    float64
	data []byte
}

type source func(ctx context.Context, ch *channel, yield func([]byte) bool) error

type channel struct {
	key, provider      string
	id                 string // the channel's number, for the log
	owner              *front // the provider account it is opened for (see conns in advanced.go)
	readers            map[*reader]bool
	timer              *time.Timer
	ring               []item
	kept               int
	status             int         // 200 once video flows, or the refusal; 0 not yet
	hdr                http.Header // the provider's own answer headers for this stream, passed on to readers
	refusal            *refused
	ready              chan struct{}
	done, paced        bool
	total, burst       int64
	marks              []mark // (time, total so far) once a second for a minute
	born, asked        float64
	hasBorn, readySent bool
	ctx                context.Context
	cancel             context.CancelFunc
	slow               int           // how far behind a reader may be on this channel now (see feed)
	held               bool          // the source waits for the channel's only reader to catch up (see yield)
	heldAt             float64       // when that wait began (0: not waiting), for the log
	moved              chan struct{} // woken when that reader took video, or a reader came or left
	proxied            bool          // read by the ReverseProxy of its opener (proxy.go): never held
}

type mark struct {
	t     float64
	total int64
}

var (
	channels = map[string]*channel{}
	lastDrop = map[string]float64{} // per provider: when one of its streams was last let go
	lastOpen = map[string]opened{}  // per provider account (see lineOf): when a channel was last opened, and which
)

type opened struct {
	at  float64
	key string
}

// lineOf: what lastOpen is kept under: the provider account (its server address and login). Two providers in the
// settings can be two accounts on one server address, and a channel opened on one account ends nothing on the
// other. (The same login written in twice is one account, as before.)
func lineOf(provider string, f *front) string {
	if f == nil {
		return provider
	}
	return provider + " " + f.user
}

func allReaders() (n int) {
	for _, c := range channels {
		n += len(c.readers)
	}
	return
}

func newChannel(key string, src source, provider string) *channel { // (mu held)
	ch := &channel{key: key, provider: provider, id: channelID(key), readers: map[*reader]bool{}, ready: make(chan struct{}), asked: mono(),
		moved: make(chan struct{}, 1)}
	ch.ctx, ch.cancel = context.WithCancel(context.Background())
	go ch.run(src)
	return ch
}

func (ch *channel) setReady() {
	if !ch.readySent {
		ch.readySent = true
		close(ch.ready)
	}
}

func (ch *channel) run(src source) {
	err := src(ch.ctx, ch, ch.yield)
	mu.Lock()
	defer mu.Unlock()
	var r *refused
	switch {
	case err == nil || errors.Is(err, errStop):
		if ch.status == 0 {
			ch.status = 502
		}
	case ch.ctx.Err() != nil: // let go of on purpose
	case errors.As(err, &r):
		if ch.status == 0 {
			ch.status, ch.refusal = r.status, r
		}
	case wentQuiet(err):
		if ch.status == 0 {
			ch.status = 504
		}
		lg.Warn().Str("channel", ch.id).Msg("a channel sent nothing for too long and was closed")
	default:
		if ch.status == 0 {
			ch.status = 502
		}
		lg.Warn().Str("channel", ch.id).Str("reason", pyName(err)).Msgf("a channel ended: %s", pyName(err))
	}
	ch.done = true
	lastDrop[ch.provider] = mono()
	if channels[ch.key] == ch {
		delete(channels, ch.key)
	}
	lg.Info().Str("channel", ch.id).Int("open", len(channels)).Msgf("a channel was closed (%d open now)", len(channels))
	ch.setReady()
	for rd := range ch.readers {
		rd.end(false)
	}
}

// yield: video from the source, handed to the channel's readers. A channel's only reader that stopped reading
// (a player that was paused) is not cut: yield returns only once that reader has caught up, or another reader
// came, or it left, or the channel was let go. Until then the source reads nothing more from the provider,
// whose connection fills up and waits, as it does for a paused player straight at the provider. Nothing is
// held back from a reader meanwhile: all the video that came is in its queue.
func (ch *channel) yield(data []byte) bool {
	mu.Lock()
	if !ch.done {
		ch.feed(data)
	}
	for ch.waits() {
		mu.Unlock() // (never waited for with the lock held)
		select {
		case <-ch.moved:
		case <-ch.ctx.Done():
		}
		mu.Lock()
	}
	ok := !ch.done
	mu.Unlock()
	return ok
}

// waits: whether the source still waits for the channel's only reader (see yield). It stops waiting as soon as
// that reader is back within what it may be behind, so the provider is read again as the player reads, the way
// a provider's connection to a player straight at it opens again as soon as the player reads. (It used to wait
// until the reader was under half of that: with a player that keeps a large buffer, the provider's connection
// then stayed shut for many seconds at a time, and a provider that does not wait for a live client skipped
// or stalled that stream.) It stops waiting at once when the reader has left, a second reader is on the
// channel (a slow reader is then cut as before, see feed) or the channel is let go. (mu held)
func (ch *channel) waits() bool {
	if ch.held && !ch.done && len(ch.readers) == 1 && ch.ctx.Err() == nil {
		for rd := range ch.readers {
			ch.held = rd.n > rd.given+ch.slow
		}
	} else {
		ch.held = false
	}
	if !ch.held && ch.heldAt != 0 {
		lg.Info().Str("channel", ch.id).Float64("waited_s", round1(mono()-ch.heldAt)).
			Msgf("channel %s: its player took video again, and the provider is read again after %.1f s", ch.id, mono()-ch.heldAt)
		ch.heldAt = 0
	}
	return ch.held
}

// nudge: wakes a source that waits for its only reader, to look again. (mu held)
func (ch *channel) nudge() {
	select {
	case ch.moved <- struct{}{}:
	default:
	}
}

func (ch *channel) feed(data []byte) {
	if ch.status == 0 {
		ch.status = 200
		ch.setReady()
	}
	now := mono()
	if !ch.hasBorn {
		ch.born, ch.hasBorn = now, true
	}
	ch.total += int64(len(data))
	if len(ch.marks) == 0 || now-ch.marks[len(ch.marks)-1].t >= 1 {
		ch.marks = append(ch.marks, mark{now, ch.total})
		for now-ch.marks[0].t > 60 {
			ch.marks = ch.marks[1:]
		}
	}
	// (A provider's silence is logged by the source, outside this lock: see streamStats.)
	if now-ch.born < burstSeconds {
		ch.burst += int64(len(data))
	} else if ch.burst >= 0 {
		ch.burst = -ch.burst // (measured once)
	}
	ch.ring = append(ch.ring, item{now, data})
	ch.kept += len(data)
	// A reader may be behind by the same seconds of video on every channel: 16 MB is 25 s of a 5 Mbit/s channel
	// but 6 s of a 20 Mbit/s one, where a player that stopped reading for 10 s and then read on at playing speed
	// was cut. So on a channel of a high rate the allowance is behindVideo seconds of it (never past farBehind,
	// which bounds what is kept for a reader whatever the channel). That much is in the ring for joiners anyway.
	keep, slow := ringMin, behind
	if speed, ok := ch.speed(now); ok {
		keep = min(max(ringMin, int(speed*keepSeconds)), ringMax)
		slow = min(max(behind, int(speed*behindVideo)), farBehind)
	} else {
		// No rate yet (a channel's first seconds): the provider's opening burst is kept whole, up to ringMax, for
		// the player that hangs up and asks again in its tune. Trimmed to ringMin, that player got the last 12 MB
		// of a burst of 20 MB on a channel of 12 Mbit/s: 8 s of video where the reader who opened it had 14.
		keep = ringMax
	}
	for ch.kept-len(ch.ring[0].data) >= keep {
		ch.kept -= len(ch.ring[0].data)
		ch.ring[0] = item{}
		ch.ring = ch.ring[1:]
	}
	// A reader that far behind is cut, so that one device that stopped reading cannot hold up the others on
	// its channel. The only reader of a channel holds up nobody: it is not cut, and the source waits for it
	// (see yield).
	ch.slow = slow
	alone := len(ch.readers) == 1 && !ch.proxied // (the proxy's player reads at its own pace: nothing is held)
	for rd := range ch.readers {
		if rd.tap {
			continue
		}
		if rd.n <= slow+rd.given { // (what a joiner was handed at the start is not "falling behind")
			rd.behindAt = 0
		} else if rd.behindAt == 0 {
			rd.behindAt = now
		}
		late := rd.n > farBehind+rd.given || (rd.behindAt != 0 && now-rd.behindAt > behindSeconds)
		if late && alone {
			if !ch.held {
				ch.heldAt = now
				lg.Info().Str("channel", ch.id).Str("device", rd.who).Int("waiting_kb", (rd.n-rd.given)/1024).
					Msgf("channel %s: its only player is %d KB behind; the provider is not read until it takes more", ch.id, (rd.n-rd.given)/1024)
			}
			ch.held, late = true, false
		}
		if late {
			lg.Warn().Str("channel", ch.id).Str("device", rd.who).Msg("a reader was too slow to keep up with its channel and was disconnected")
			rd.end(true)
			delete(ch.readers, rd)
			stampPlayed(now)
			ch.dropIfEmpty()
		} else {
			rd.push(data)
		}
	}
}

// speed: bytes a second over the last minute or last 15 s, whichever is larger; false in the first seconds.
func (ch *channel) speed(now float64) (float64, bool) {
	if len(ch.marks) < 2 || now-ch.marks[0].t < 8 {
		return 0, false
	}
	end := now
	if last := ch.ring[len(ch.ring)-1].t; now-last >= 15 { // a stopped feed is measured up to its last video
		end = last
	}
	older := ch.marks[0]
	for i := len(ch.marks) - 1; i >= 0; i-- {
		if end-ch.marks[i].t >= 15 {
			older = ch.marks[i]
			break
		}
	}
	best := 0.0
	for _, m := range []mark{ch.marks[0], older} {
		if end-m.t >= 8 {
			best = math.Max(best, float64(ch.total-m.total)/(end-m.t))
		}
	}
	return best, best != 0
}

// join: the opener gets everything from the first byte; a joiner the newest joinSeconds, on a whole packet.
func (ch *channel) join(first bool) *reader {
	if ch.timer != nil { // somebody is here after all
		ch.timer.Stop()
		ch.timer = nil
	}
	rd := &reader{wake: make(chan struct{}, 1)}
	// Nobody is on the channel any more (it is kept a moment after its last reader left, in its first
	// seconds): this is the same tune carrying on, most often a player that hung up and asked again. It is
	// given everything kept so far at once, as the reader who opened it was, not a joiner's paced cushion:
	// that cushion is there for a second device on a channel someone is watching, and here nobody is.
	if !first && len(ch.readers) == 0 && len(ch.ring) > 0 {
		var head []byte // (the ring may have been trimmed: start where a decoder can)
		n := 0
		for ; n < len(ch.ring) && len(head) < 2<<20; n++ {
			head = append(head, ch.ring[n].data...)
		}
		rd.push(head[keyStart(head):])
		for _, it := range ch.ring[n:] {
			rd.push(it.data)
		}
		rd.given = rd.n
		lg.Debug().Str("channel", ch.id).Int("kb", rd.n/1024).Msgf("a reader came back to a channel nobody else was on and was given %d KB at once", rd.n/1024)
	} else if first {
		for _, it := range ch.ring {
			rd.push(it.data)
		}
	} else if len(ch.ring) > 0 {
		speed, measured := ch.speed(mono())
		want := ch.kept // (no speed yet: all of it)
		if measured {
			want = int(speed * joinSeconds)
		}
		var take [][]byte
		size, oldest := 0, ch.ring[len(ch.ring)-1].t-2*joinSeconds
		for i := len(ch.ring) - 1; i >= 0; i-- {
			if d := ch.ring[i].data; size == 0 || (size+len(d) <= want && ch.ring[i].t >= oldest) {
				take, size = append([][]byte{d}, take...), size+len(d)
			} else {
				break
			}
		}
		// Only the beginning is copied, to find where a decoder can start: 2 MB of it, and where that holds no
		// keyframe (a channel of a high rate, or one with keyframes far apart) 8 MB, then 32 MB.
		var head []byte
		n, at := 0, 0
		for limit := 2 << 20; ; limit *= 4 {
			need, m := len(head), n // (sized once a round: grown by append, a 32 MB search allocated 190 MB under mu)
			for ; m < len(take) && need < limit; m++ {
				need += len(take[m])
			}
			if cap(head) < need {
				head = append(make([]byte, 0, need), head...)
			}
			for ; n < m; n++ {
				head = append(head, take[n]...)
			}
			var found bool
			if at, found = keyFound(head); found || n == len(take) || limit >= 32<<20 {
				break
			}
		}
		rd.push(head[at:])
		for _, d := range take[n:] {
			rd.push(d)
		}
		rd.given = rd.n
		// The cushion is handed over at once, as fast as the player reads it, the way the provider hands a new
		// connection its opening burst and other restreamers hand a new client their buffer. Pacing it (as this
		// did before) left a joiner under a second of video in its first seconds, and its player stalled.
		extra := ""
		if measured {
			extra = fmt.Sprintf(" (%d s at %d KB a second)", joinSeconds, int64(speed/1024))
		}
		lg.Debug().Str("channel", ch.id).Int("kb", rd.n/1024).Msgf("a reader joined a channel and was given %d KB to start%s", rd.n/1024, extra)
	}
	ch.readers[rd] = true
	stampPlayed(mono()) // (rule 1: a reader added is something playing, however soon it leaves)
	ch.nudge()          // (a source that waited for the only reader has two now)
	return rd
}

func (ch *channel) leave(rd *reader) { // (mu held)
	delete(ch.readers, rd)
	stampPlayed(mono())
	ch.nudge() // (a source that waited for this reader does not any more)
	if len(ch.readers) > 0 || ch.done {
		return
	}
	now, op := mono(), lastOpen[lineOf(ch.provider, ch.owner)]
	tuning := now-ch.born < 5 // a player tunes in a channel's first seconds
	if !ch.hasBorn {
		// No video yet. A connection the provider has not answered yet (hdr is set when its answer to the
		// stream comes, tsSource) is kept for the player that asks again, however long ago it was asked for:
		// before the answer, slow and dead cannot be told apart, and a provider that answers after 10 s must
		// still play for a player that waits 8 s and asks again (one provider connection, video at 10 s). A
		// connection that was answered and has sent no video more than 5 s after it was asked for is given
		// up: the player that hung up gets a new one when it asks again, as it would straight at the
		// provider. (Kept, its next ask was put back on the same connection and waited there until that was
		// closed: 504.) A channel read from its HLS (hlsSource) has no such connection and never sets hdr:
		// it is kept as before.
		tuning = now-ch.asked < 5 || ch.hdr == nil
	}
	moved := now-op.at < 1.0 && op.key != ch.key // it has just gone to another channel
	if !tuning || moved {
		ch.drop()
		return
	}
	if ch.timer != nil {
		ch.timer.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(secs(linger), func() {
		mu.Lock()
		defer mu.Unlock()
		if ch.timer == t {
			ch.dropIfEmpty()
		}
	})
	ch.timer = t
}

func (ch *channel) dropIfEmpty() {
	if len(ch.readers) == 0 {
		ch.drop()
	}
}

func (ch *channel) drop() { // let go of the provider's stream now (mu held)
	if ch.timer != nil {
		ch.timer.Stop()
		ch.timer = nil
	}
	if !ch.done {
		ch.cancel()
		ch.done = true
		lastDrop[ch.provider] = mono()
		if channels[ch.key] == ch {
			delete(channels, ch.key)
		}
	}
}

// a: the channel, the device that opened it and the provider, for the log.
// passHeaders: the provider's answer headers a player straight from the provider would get and that say nothing
// about the provider (no server, address, cookie or tracking headers). Framing (length, chunking, connection) is
// this program's own. The content type is passed on when it names video or audio (a radio channel can be plain
// MP3 or AAC, and a player told it is video/mp2t may read it with the wrong reader).
func passHeaders(in http.Header) http.Header {
	out := http.Header{}
	for _, k := range []string{"Content-Type", "Cache-Control", "Pragma", "Expires", "Accept-Ranges",
		"Access-Control-Allow-Origin", "Access-Control-Allow-Headers", "Access-Control-Allow-Methods",
		"Access-Control-Expose-Headers", "Access-Control-Allow-Credentials", "Access-Control-Max-Age"} {
		if v := in.Values(k); len(v) > 0 {
			if kind := strings.ToLower(v[0]); k == "Content-Type" && !strings.HasPrefix(kind, "video/") && !strings.HasPrefix(kind, "audio/") {
				continue
			}
			out[http.CanonicalHeaderKey(k)] = append([]string(nil), v...)
		}
	}
	return out
}

// tsSource: the provider's own MPEG-TS stream, passed on as it comes. When the provider ends it, or sends nothing
// for liveQuiet, the channel is closed and its readers' connections with it (run), as the provider's own
// connection would have ended for a player straight at it: each player asks again by itself, and the first
// one back opens the channel anew for the others to share. Coaxial does not ask again in a player's place.
func tsSource(target string, h http.Header, a *askLog) source {
	return func(ctx context.Context, ch *channel, yield func([]byte) bool) error {
		st := newStreamStats(a)
		err := func() error {
			r, err := fetch(ctx, target, h, opts{wait: headerWait, ask: st.asking(false)})
			if err != nil {
				return err
			}
			defer r.Body.Close()
			if r.StatusCode != 200 && r.StatusCode != 206 { // (logged as the provider's answer, see ask)
				text, _ := readAll(r, 65536, 5) // what the provider said, passed on to the player
				return &refused{status: r.StatusCode, kind: r.Header.Get("Content-Type"), text: text[:min(len(text), 65536)]}
			}
			// A provider may answer a channel asked for as MPEG-TS with HLS: a playlist, not a stream. Passed on
			// as it came, the player got a text file where it asked for video, with addresses that lead nowhere
			// here, and the channel did not play. It is sent to the channel's HLS instead (live), where the
			// provider's HLS is passed on with its addresses kept inside this proxy.
			if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "mpegurl") {
				return &refused{status: 502, hls: true}
			}
			passOn := passHeaders(r.Header)
			mu.Lock()
			ch.hdr = passOn
			mu.Unlock()
			buf := make([]byte, 65536)
			for first := true; ; first = false {
				setWait(r, liveQuiet)
				n, err := r.Body.Read(buf)
				if first && bytes.HasPrefix(buf[:n], []byte("#EXTM3U")) { // (a playlist under another content type)
					return &refused{status: 502, hls: true}
				}
				if n > 0 {
					st.got(n) // (a few sums; a line only after a long silence or every 10 minutes)
					began := mono()
					if !yield(append([]byte(nil), buf[:n]...)) {
						return errStop
					}
					// Time the channel waited for its only reader (see yield) is not the provider being
					// quiet: nothing was read from it. (The wait for bytes itself, setWait above, is counted
					// from each read, so it does not count that time either.)
					if waited := mono() - began; waited >= 1 {
						st.lastByte += waited
					}
				}
				if err == io.EOF {
					return nil
				} else if err != nil {
					return err
				}
			}
		}()
		st.end(ctx, err)
		return err
	}
}

// ---------------------------------------------------------------------------
// Requests from the front door
// ---------------------------------------------------------------------------

// What a player sent that is not passed on: what belongs to one connection, and this proxy's notes.
var skipRe = regexp.MustCompile(`(?i)^(host|connection|keep-alive|proxy-.*|te|trailer|transfer-encoding|upgrade|content-length` +
	`|range|if-range|accept-encoding|via|x-relay-.*|x-hls-.*|x-real-ip|x-forwarded-.*)$`)
var notPrintable = regexp.MustCompile(`[^\x20-\x7e]`)

func answer(w http.ResponseWriter, status int, kind, text string) {
	if kind == "" {
		kind = "text/plain"
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(status)
	io.WriteString(w, text)
}

// channelKey: one name per channel, whichever address form (/live/u/p/1.ts, /u/p/1.ts, /u/p/1) is used.
func channelKey(path, provider, uri string) string {
	parts := strings.FieldsFunc(strings.SplitN(uri, "?", 2)[0], func(r rune) bool { return r == '/' })
	if len(parts) > 0 && parts[0] == "live" {
		parts = parts[1:]
	}
	if len(parts) > 0 {
		parts[len(parts)-1] = strings.TrimSuffix(parts[len(parts)-1], ".ts")
	}
	return path + " " + provider + " " + strings.Join(parts, "/")
}

// channelID: the channel's number (last address part without extension); never a login.
func channelID(uri string) string {
	parts := strings.Split(strings.SplitN(uri, "?", 2)[0], "/")
	id, _, _ := strings.Cut(parts[len(parts)-1], ".")
	if id == "" || len(id) > 12 || strings.Trim(id, "0123456789") != "" {
		return "?"
	}
	return id
}

func whoIs(r *http.Request) string { // the player's address, from its connection (never from a header)
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return ap.Addr().WithZone("").Unmap().String()
	}
	return "a player"
}

func hostOf(provider string) string {
	if i := strings.Index(provider, "://"); i >= 0 {
		h, _, _ := strings.Cut(provider[i+3:], "/")
		if host, _, err := net.SplitHostPort(h); err == nil {
			return host
		}
		return h
	}
	return "?"
}

func hms(s float64) string {
	n := int64(s)
	switch {
	case n >= 3600:
		return fmt.Sprintf("%dh %02dm %02ds", n/3600, n/60%60, n%60)
	case n >= 60:
		return fmt.Sprintf("%dm %02ds", n/60, n%60)
	}
	return fmt.Sprintf("%ds", n)
}

// failed answers a refusal with its status; anything else that broke before an answer, 502.
func failed(w http.ResponseWriter, err error) {
	var r *refused
	if errors.As(err, &r) {
		if r.after > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(r.after))
		}
		answer(w, r.status, r.kind, string(r.text))
	} else if err != nil {
		answer(w, 502, "", "")
	}
}

// live: path is "/ts" (the provider's own MPEG-TS) or "/hls" (MPEG-TS made from the channel's HLS).
// tuneWatch: what a player was sent in the first tuneWatchFor seconds after it asked for a channel, logged once:
// seconds of video (by the stream's clock) sent by 2, 5 and 10 s, the lowest lead (video sent minus time since the
// first video went out) and the longest pause between sends. These are facts about delivery, not about the player:
// Coaxial cannot see a player's buffer, and a player that fills a buffer before it starts (as most do) holds more
// than the lead. It only reads what was already sent; nothing waits on it.
type tuneWatch struct {
	done            bool
	pid             int
	have            bool
	pcr0, span      float64
	first, last     float64 // when the first video went out, and the last send
	gap, gapAt      float64
	low, lowAt      float64
	at2, at5, at10  float64
	got2, got5, g10 bool
}

const tuneWatchFor = 30

func (tw *tuneWatch) see(data []byte, rd *reader, provider string) {
	now := mono()
	if tw.first == 0 {
		tw.first, tw.low = now, 1e9
	}
	since := now - rd.came
	if tw.last > 0 && now-tw.last > tw.gap {
		tw.gap, tw.gapAt = now-tw.last, since
	}
	tw.last = now
	if pid, v, ok := lastPCR(data, tw.pid); ok {
		tw.pid = pid
		if !tw.have {
			tw.pcr0, tw.have = v, true
		}
		d := v - tw.pcr0
		if d < -1000 { // (the clock's wrap)
			d += float64(int64(1)<<33) / 90000
		}
		if d > tw.span && d < 600 {
			tw.span = d
		}
	}
	if spare := tw.span - (now - tw.first); tw.have && now-tw.first >= 1 && spare < tw.low {
		tw.low, tw.lowAt = spare, since
	}
	if !tw.got2 && since >= 2 {
		tw.at2, tw.got2 = tw.span, true
	}
	if !tw.got5 && since >= 5 {
		tw.at5, tw.got5 = tw.span, true
	}
	if !tw.g10 && since >= 10 {
		tw.at10, tw.g10 = tw.span, true
	}
	if since >= tuneWatchFor {
		tw.done = true
		low := tw.low
		if low == 1e9 {
			low = 0
		}
		lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", provider).Float64("video_at_2s", round1(tw.at2)).
			Float64("video_at_5s", round1(tw.at5)).Float64("video_at_10s", round1(tw.at10)).Float64("lowest_lead_s", round1(low)).
			Float64("lowest_at_s", round1(tw.lowAt)).Float64("longest_pause_s", round1(tw.gap)).Float64("pause_at_s", round1(tw.gapAt)).
			Msgf("tune: %s was sent %.1f s of video by 2 s, %.1f by 5 s, %.1f by 10 s; delivery's lowest lead over real time %.1f s (at %.0f s); longest wait between sends %.1f s (at %.0f s)",
				rd.who, tw.at2, tw.at5, tw.at10, low, tw.lowAt, tw.gap, tw.gapAt)
	}
}

// viewWatch: a reader of live MPEG-TS, watched for as long as it stays (tuneWatch covers only its first seconds).
// It only counts and logs: nothing about what is sent, or when, depends on it. The count is the one tuneWatch
// keeps, the lead: the seconds of video sent to the player, by the stream's own clock, less the seconds gone by
// since the first of it went out. It is a fact about delivery, not the player's buffer, which Coaxial cannot see:
// a player that fills a buffer before it starts (as most do) holds more than the lead, one that jumps to the
// newest video less. So a lead at zero is not a stall; only the player's screen says that.
//   - When the lead is at or under zero as new video is about to go out, delivery fell behind real time: one
//     plain line (not a warning) says by how much, and how long the wait for that video was.
//   - When one send takes slowSend seconds or more, the player (or the line to it) was not taking video: a warning.
//   - When the reader leaves, one line: how long before that the provider last sent, how long before that the
//     player last took video, how much waited for it, and the lowest and longest of the above over its stay.
type viewWatch struct {
	pid              int
	have             bool
	pcr, span        float64 // the last clock value sent; seconds of video sent since base
	base, last       float64 // when counting began (the first send, or the last time it ran out); when the last send ended
	low, lowAt       float64
	gap, gapAt       float64 // the longest wait between two sends
	slow, slowAt     float64 // the longest one send took
	dry              int
	drySaid, slowSay float64 // when each warning was last logged
}

const (
	slowSend    = 2.0  // a send that takes this many seconds is logged
	viewSayGap  = 30.0 // at most one warning of each kind per reader in this many seconds
	dryRegather = 2.0  // a player that ran out is taken to gather this many seconds of video before it plays on
)

func (vw *viewWatch) see(data []byte, began, now float64, rd *reader, provider string) {
	if vw.base == 0 {
		vw.base, vw.low = began, 1e9
	}
	since := now - rd.came
	waited := 0.0
	if vw.last > 0 {
		waited = began - vw.last
	}
	if waited > vw.gap {
		vw.gap, vw.gapAt = waited, since
		carriedWait(waited) // (a sum for the record of the VPN servers: carried.go)
	}
	took := now - began
	if took > vw.slow {
		vw.slow, vw.slowAt = took, since
	}
	if took >= slowSend && (vw.slowSay == 0 || now-vw.slowSay >= viewSayGap) {
		vw.slowSay = now
		lg.Warn().Str("device", rd.who).Str("channel", rd.id).Str("provider", provider).Float64("send_took_s", round1(took)).Float64("at_s", round1(since)).
			Msgf("%s did not take video for %.1f s on channel %s (one send to it took that long)", rd.who, took, rd.id)
	}
	if vw.have && began-vw.base >= 1 { // what the player had left as this video was about to go out
		spare := vw.span - (began - vw.base)
		if spare < vw.low {
			vw.low, vw.lowAt = spare, since
		}
		if spare <= 0 {
			vw.dry++
			if -spare > carriedBehindS {
				carriedBehind.Add(1)
			}
			if vw.drySaid == 0 || now-vw.drySaid >= viewSayGap {
				vw.drySaid = now
				lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", provider).Float64("behind_s", round1(-spare)).
					Float64("waited_s", round1(waited)).Float64("at_s", round1(since)).
					Msgf("delivery to %s on channel %s fell %.1f s behind real time after a %.1f s wait for video (not a stall by itself: a player's own buffer usually covers it)", rd.who, rd.id, -spare, waited)
			}
			vw.base, vw.span = began, dryRegather
		}
	}
	vw.last = now
	if pid, v, ok := lastPCR(data, vw.pid); ok {
		vw.pid = pid
		if vw.have {
			d := v - vw.pcr
			if d < -1000 { // (the clock's wrap)
				d += float64(int64(1)<<33) / 90000
			}
			if d > 0 && d < 60 {
				vw.span += d
				carriedMS.Add(int64(d * 1000))
			}
		}
		vw.pcr, vw.have = v, true
	}
}

// left: the one line when the reader leaves (fed: when its channel last got video from the provider; waiting:
// the bytes that waited for the reader). Nothing is logged for a reader that was sent no video.
func (vw *viewWatch) left(rd *reader, provider string, fed float64, waiting int) {
	if vw.base == 0 {
		return
	}
	now, low, quiet := mono(), vw.low, 0.0
	if low == 1e9 {
		low = 0
	}
	if fed > 0 {
		quiet = now - fed
	}
	lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", provider).Float64("provider_quiet_s", round1(quiet)).
		Float64("player_quiet_s", round1(now-vw.last)).Float64("waiting_mb", mb(int64(waiting))).Float64("lowest_lead_s", round1(low)).
		Float64("lowest_at_s", round1(vw.lowAt)).Float64("longest_wait_s", round1(vw.gap)).Float64("wait_at_s", round1(vw.gapAt)).
		Float64("slowest_send_s", round1(vw.slow)).Float64("slow_at_s", round1(vw.slowAt)).Int("behind", vw.dry).
		Msgf("when %s left channel %s: the provider had last sent video %.1f s before, the player had last taken video %.1f s before, %.1f MB waited for it; over its stay: delivery's lowest lead over real time %.1f s (at %.0f s), longest wait for video %.1f s (at %.0f s), slowest send %.1f s (at %.0f s), delivery fell behind real time %d time(s)",
			rd.who, rd.id, quiet, now-vw.last, float64(waiting)/1048576, low, vw.lowAt, vw.gap, vw.gapAt, vw.slow, vw.slowAt, vw.dry)
}

// tsIsHLS: live channels (by channelKey) a provider answered with HLS when they were asked for as MPEG-TS. Kept
// while a device is on the channel's HLS, so the next device shares it (see live). (mu)
var tsIsHLS = map[string]bool{}

// hlsAddress: a channel's HLS address at this proxy, from the address a player asked for it as MPEG-TS.
func hlsAddress(orig string) string {
	to, query, _ := strings.Cut(orig, "?")
	if strings.HasSuffix(strings.ToLower(to), ".ts") {
		to = to[:len(to)-3]
	}
	if to += ".m3u8"; query != "" {
		to += "?" + query
	}
	return to
}

func live(w http.ResponseWriter, r *http.Request, rt *route, path string) {
	provider, uri := rt.f.base, rt.uri
	if r.Method == "HEAD" { // always 200 here: asking the provider would open a connection
		w.Header().Set("Content-Type", "video/mp2t")
		w.WriteHeader(200)
		return
	}
	if r.Method != "GET" {
		answer(w, 400, "", "")
		return
	}
	// Icy-MetaData is not sent on: a radio provider asked with it puts metadata blocks into the audio and says
	// where in an answer header that is not passed back (passHeaders), and the stream is shared, so every
	// device on the channel would get blocks it cannot tell from audio. Without it the provider sends plain
	// audio, which every player plays.
	sent := http.Header{} // the player's own headers, for the provider
	for k, vs := range r.Header {
		if !skipRe.MatchString(k) && !strings.EqualFold(k, "Icy-MetaData") {
			for _, v := range vs {
				sent.Add(k, notPrintable.ReplaceAllString(v, ""))
			}
		}
	}
	rt.f.agent(sent)
	key, gone := channelKey(path, provider, uri), r.Context().Done()
	// A channel the provider answers with HLS (see tsSource) that a device is on as HLS right now: this device
	// is sent to that HLS at once and shares its session. Asking the provider for the channel as MPEG-TS once
	// more would open it there a second time, which ends the first device's session where a provider allows a
	// channel once.
	if path != "/hls" {
		mu.Lock()
		hk := provider + " /live/" + rt.f.encU + "/" + rt.f.encP + "/" + channelID(uri) + ".m3u8"
		s := sessions[hk]
		if s == nil {
			s = sessions[hk+" live"] // (a playlist the provider answers itself: see keepLive)
		}
		on := tsIsHLS[key] && s != nil && mono()-s.used <= s.held()
		if !on {
			delete(tsIsHLS, key)
		}
		mu.Unlock()
		if on {
			sendOn(w, r, hlsAddress(rt.orig))
			return
		}
	}
	// relay-proxy branch: the player that opens a /ts channel is served by httputil.ReverseProxy (proxy.go);
	// one on a channel that is open already joins it below.
	if path == "/ts" && !sharedTS(key) && !proxyLive(w, r, rt, key, sent) {
		return
	}
	mu.Lock()
	ch := channels[key]
	first := ch == nil
	if first && path == "/ts" { // (it was let go in the meantime)
		mu.Unlock()
		if !proxyLive(w, r, rt, key, sent) {
			return
		}
		mu.Lock()
		if ch = channels[key]; ch == nil {
			mu.Unlock()
			answer(w, 502, "", "")
			return
		}
		first = false
	}
	if first {
		// Changing channel: the hang-up on the old one and this request arrive in either order. Channels of
		// this provider nobody reads go now; a hang-up just behind gets 30 ms; the provider gets dropGap to see it.
		was := lastOpen[lineOf(provider, rt.f)]
		lastOpen[lineOf(provider, rt.f)] = opened{mono(), key}
		var mine []*channel
		live := false
		for _, c := range channels {
			if c.provider == provider {
				mine = append(mine, c)
				c.dropIfEmpty()
				live = live || !c.done
			}
		}
		mu.Unlock()
		if live {
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			for _, c := range mine {
				c.dropIfEmpty()
			}
			mu.Unlock()
		}
		// A new provider connection: by the rules this provider has on (advanced.go). Another request for the
		// same channel in the meantime joins it. MPEG-TS made from HLS reads the channel's HLS session: one
		// that is open already (a device watching the channel as HLS) costs nothing more.
		want, opens := what{"ch", channelID(uri)}, key
		if path == "/hls" {
			opens = provider + " /live/" + rt.f.encU + "/" + rt.f.encP + "/" + want.item + ".m3u8"
		}
		h, why := rt.f.admit(r.Context(), rt.client, want, false, opens, nil)
		if h == nil {
			unOpen(lineOf(provider, rt.f), key, was)
			if why != "" {
				failed(w, rt.f.refusal(rt.client, want, why))
			}
			return
		}
		defer h.release()
		mu.Lock()
		wait := lastDrop[provider] + dropGap - mono()
		mu.Unlock()
		time.Sleep(secs(math.Max(0, wait)))
		if r.Context().Err() != nil { // the player has already moved on
			return
		}
		mu.Lock()
		for _, c := range channels { // once more, for hang-ups during the waits
			if c.provider == provider && c.key != key {
				c.dropIfEmpty()
			}
		}
		if ch = channels[key]; ch == nil {
			src := tsSource(provider+uri, sent, &askLog{kind: "stream", id: channelID(uri), device: rt.client, provider: rt.f.name})
			if path == "/hls" {
				port := rt.f.port
				plain, query, _ := strings.Cut(rt.orig, "?")
				if query != "" {
					query = "?" + query
				}
				// One HLS address per channel whatever form the reader used: a second form would be a
				// second provider session, which ends the players' one.
				parts := strings.FieldsFunc(strings.TrimSuffix(plain, ".ts"), func(r rune) bool { return r == '/' })
				if len(parts) > 0 && parts[0] == "live" {
					parts = parts[1:]
				}
				plain = strings.TrimSuffix(plain, ".ts")
				if len(parts) == 3 {
					plain = "/live/" + strings.Join(parts, "/")
				}
				src = hlsSource(fmt.Sprintf("http://127.0.0.1:%s/__ch%s.m3u8/__index.m3u8%s", port, plain, query),
					notPrintable.ReplaceAllString(r.Header.Get("User-Agent"), ""), inside{rt.f})
			}
			ch = newChannel(key, src, provider)
			ch.owner = rt.f
			channels[key] = ch
		} else {
			first = false
		}
		delete(holds, h) // (counted as the channel from here on)
	}
	if allReaders() >= readersMax {
		if first {
			ch.drop()
		}
		mu.Unlock()
		answer(w, 503, "", "Too many readers at once.\n")
		return
	}
	rd := ch.join(first)
	rd.who, rd.id, rd.port, rd.came = rt.client, channelID(uri), rt.f.port, mono()
	rd.kind = map[string]string{"/ts": "MPEG-TS", "/hls": "MPEG-TS fed from HLS"}[path]
	mu.Unlock()
	vw := &viewWatch{pid: -1}
	why, started := "the player hung up", false
	defer func() {
		mu.Lock()
		still := max(0, len(ch.readers)-1)
		fed, waiting := 0.0, rd.n // (for the log: when the provider last sent, and what waited for this reader)
		if n := len(ch.ring); n > 0 {
			fed = ch.ring[n-1].t
		}
		ch.leave(rd)
		mu.Unlock()
		if started {
			lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Float64("seconds", round1(mono()-rd.came)).
				Float64("mb", mb(rd.written.Load())).Str("reason", why).Int("still_on", still).
				Msgf("%s left channel %s after %s, %.1f MB sent: %s (%d still on it)", rd.who, rd.id, hms(mono()-rd.came), float64(rd.written.Load())/1048576, why, still)
		} else {
			lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Str("reason", why).Int("still_on", still).
				Msgf("a reader left after %d s, before any video: %s (%d still on its channel)", int64(mono()-rd.came), why, still)
		}
		vw.left(rd, rt.f.name, fed, waiting)
	}()
	t := time.NewTimer(startWait * time.Second)
	select {
	case <-ch.ready:
	case <-gone:
	case <-t.C:
	}
	t.Stop()
	if r.Context().Err() != nil {
		return
	}
	mu.Lock()
	status, e, born, asked := ch.status, ch.refusal, ch.born, ch.asked
	mu.Unlock()
	if status != 200 && e != nil && e.hls { // the provider answered with HLS: the channel's HLS address, here
		mu.Lock()
		tsIsHLS[key] = true
		mu.Unlock()
		lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).
			Msg("a provider answered a channel asked for as MPEG-TS with HLS; the player is sent to the channel's HLS")
		sendOn(w, r, hlsAddress(rt.orig))
		return
	}
	if status != 200 {
		lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Int("status", status).
			Msg("a channel could not be opened; the player is told why")
		switch {
		case e != nil && e.status >= 400 && e.status < 600: // the provider's own answer, passed on
			answer(w, e.status, e.kind, string(rt.f.hideLogin(e.text)))
		case status == 0:
			answer(w, 504, "", "")
		case status >= 400 && status < 600:
			answer(w, status, "", "")
		default:
			answer(w, 502, "", "")
		}
		return
	}
	rc := http.NewResponseController(w)
	defer context.AfterFunc(r.Context(), func() { rc.SetWriteDeadline(time.Now()) })() // a blocked write gives up on hang-up
	// Sent as the provider sends it: not chunked, ended by closing the connection. (Go's server reads
	// "Transfer-Encoding: identity" as exactly that, and does not send the header itself.)
	w.Header().Set("Content-Type", "video/mp2t")
	mu.Lock()
	for k, v := range ch.hdr { // the provider's own headers for this stream, as a player straight from it gets them
		w.Header()[k] = append([]string(nil), v...)
	}
	mu.Unlock()
	w.Header().Set("Transfer-Encoding", "identity")
	w.Header().Set("Connection", "close")
	w.WriteHeader(200)
	rc.Flush()
	mu.Lock()
	rd.cut = func() { rc.SetWriteDeadline(time.Now()) }
	mu.Unlock()
	started = true
	tw := &tuneWatch{pid: -1}
	if first {
		lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Float64("first_video_s", round1(born-asked)).
			Msgf("%s started channel %s (%s), first video in %.1f s", rd.who, rd.id, hostOf(provider), born-asked)
	} else {
		lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).
			Msgf("%s joined channel %s (%s)", rd.who, rd.id, hostOf(provider))
	}
	for {
		mu.Lock()
		if rd.dropped { // too slow: cut the connection, as the Python did
			mu.Unlock()
			panic(http.ErrAbortHandler)
		}
		if len(rd.q) > 0 {
			data := rd.q[0]
			rd.q[0], rd.q = nil, rd.q[1:]
			rd.n -= len(data)
			rd.given = max(0, rd.given-len(data))
			if ch.held { // (its source waits for this reader to catch up: see yield)
				ch.nudge()
			}
			mu.Unlock()
			began := mono()
			n, err := w.Write(data)
			if err == nil {
				err = rc.Flush()
			}
			rd.written.Add(int64(n))
			if err == nil && n > 0 && !tw.done {
				tw.see(data, rd, rt.f.name)
			}
			if err == nil && n > 0 {
				vw.see(data, began, mono(), rd, rt.f.name)
			}
			if err != nil {
				mu.Lock()
				dropped := rd.dropped
				mu.Unlock()
				if dropped {
					panic(http.ErrAbortHandler)
				}
				select {
				case <-gone:
				case <-time.After(50 * time.Millisecond): // (the hang-up is usually seen a moment later)
					why = "the line to the player broke"
				}
				return
			}
			continue
		}
		if rd.over {
			why = "its channel ended"
			mu.Unlock()
			return
		}
		mu.Unlock()
		select {
		case <-rd.wake:
		case <-gone:
			return
		}
	}
}
