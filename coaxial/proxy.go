package main

// relay-proxy branch: a player's live MPEG-TS (/ts) is served by net/http/httputil.ReverseProxy, one provider
// connection per channel, passed straight through and flushed on every write. Coaxial's admission (limits,
// one per channel, refusals) still runs first. Sharing sits on top: what the proxy reads from the provider is
// also fed to the channel (teeBody), so a second player on the channel joins it (ch.join, the reader write loop
// in live) instead of opening a second provider connection. When the player that opened it hangs up while
// others watch, the provider connection is read on into the channel until the last of them leaves.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// followTransport: asks the provider and follows its redirects here, so a player never gets a redirect to a
// host outside Coaxial. A redirect may not lead to this machine or a home network (guardKey, checked at dial).
type followTransport struct {
	rt  http.RoundTripper
	ask *askLog // the provider's answer, for the log (as fetch logs it)
}

func (t followTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	req = req.Clone(ctx)
	req.RequestURI = "" // (set on the player's request it was copied from; a client request may not have it)
	client := &http.Client{Transport: t.rt, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return &refused{status: 502}
		}
		*r = *r.WithContext(context.WithValue(r.Context(), guardKey{}, true)) // a redirect may not lead home
		return nil
	}}
	var timed atomic.Bool
	began := time.Now()
	tm := time.AfterFunc(connectWait+secs(headerWait), func() { timed.Store(true); cancel() })
	resp, err := client.Do(req)
	tm.Stop()
	if err != nil {
		cancel()
		var r *refused
		if errors.As(err, &r) {
			t.ask.failed(r, false, time.Since(began))
			return nil, r
		}
		if timed.Load() {
			t.ask.failed(timeoutError{}, false, time.Since(began))
			return nil, timeoutError{}
		}
		t.ask.failed(err, req.Context().Err() != nil && !timed.Load(), time.Since(began))
		return nil, err
	}
	t.ask.answered(resp.StatusCode, time.Since(began))
	b := &idleBody{ReadCloser: resp.Body, cancel: cancel}
	b.wait.Store(int64(secs(liveQuiet))) // a stream that sends nothing for liveQuiet is ended, as before
	resp.Body = b
	return resp, nil
}

var proxyTransport http.RoundTripper = plainTransport

// countBody: counts what the provider sent (and so the player was sent) and how the stream ended.
type countBody struct {
	io.ReadCloser
	rd  *reader
	eof atomic.Bool
}

func (c *countBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.rd.written.Add(int64(n))
	if err == io.EOF {
		c.eof.Store(true)
	}
	return n, err
}

// teeBody: the provider's stream as the proxy reads it, also handed to the channel (its ring and joiners).
type teeBody struct {
	io.ReadCloser
	ch     *channel
	st     *streamStats // the provider's silences and the stream's end, logged as tsSource logs them
	once   sync.Once
	ended  sync.Once
	last   error
	handed atomic.Bool // read on into the channel after the opener left (Close)
}

// over: the provider's stream is over, for the log (once).
func (t *teeBody) over() {
	t.ended.Do(func() {
		err := t.last
		if err == io.EOF {
			err = nil
		}
		t.st.end(t.ch.ctx, err)
	})
}

func (t *teeBody) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	if err != nil && t.last == nil {
		t.last = err
	}
	if n > 0 {
		t.st.got(n)
		d := append([]byte(nil), p[:n]...) // (the proxy reuses its buffer)
		mu.Lock()
		if !t.ch.done {
			t.ch.feed(d)
		}
		mu.Unlock()
	}
	return n, err
}

// Close: the proxy is done with the stream (its player left, or the stream ended). While other players are on
// the channel the provider connection is kept and read on into the channel until the channel is let go.
func (t *teeBody) Close() error {
	var err error
	t.once.Do(func() {
		mu.Lock()
		// Kept while the channel is: with others on it, or (nobody on it) for the player that asks again in
		// its first seconds, as leave decides (proxyLive), the way the old relay kept it.
		keep := !t.ch.done && t.ch.ctx.Err() == nil && t.last == nil
		mu.Unlock()
		if !keep {
			err = t.ReadCloser.Close()
			t.over()
			return
		}
		t.handed.Store(true)
		go func() {
			buf := make([]byte, 64<<10)
			for {
				if _, e := t.Read(buf); e != nil {
					break
				}
				mu.Lock()
				done := t.ch.done
				mu.Unlock()
				if done {
					break
				}
			}
			t.ReadCloser.Close()
			t.over()
			mu.Lock()
			t.ch.finish()
			mu.Unlock()
		}()
	})
	return err
}

// joiners: the readers fed from the channel's ring, not the proxy's own player. (mu held)
func (ch *channel) joiners() (n int) {
	for rd := range ch.readers {
		if !rd.tap {
			n++
		}
	}
	return
}

// finish: a proxied channel's stream has ended: its readers are told and it is gone. (mu held)
func (ch *channel) finish() {
	if ch.status == 0 {
		ch.status = 502
	}
	if !ch.done {
		ch.cancel()
		ch.done = true
		lastDrop[ch.provider] = mono()
	}
	if channels[ch.key] == ch {
		delete(channels, ch.key)
	}
	if ch.timer != nil {
		ch.timer.Stop()
		ch.timer = nil
	}
	ch.setReady()
	for rd := range ch.readers {
		if !rd.tap {
			rd.end(false)
		}
	}
}

// sharedTS: whether a /ts request joins a proxied channel that is open, instead of opening one.
func sharedTS(key string) bool {
	mu.Lock()
	defer mu.Unlock()
	c := channels[key]
	return c != nil && c.proxied && !c.done
}

var proxySeq atomic.Int64

// proxyLive: the /ts path of live, after the HLS check. Admission is as before; the stream is the proxy's.
// It answers true when another ask opened the channel in the meantime: the caller joins it instead.
func proxyLive(w http.ResponseWriter, r *http.Request, rt *route, key string, sent http.Header) (join bool) {
	provider, uri := rt.f.base, rt.uri
	mu.Lock()
	was := lastOpen[lineOf(provider, rt.f)]
	lastOpen[lineOf(provider, rt.f)] = opened{mono(), key}
	mu.Unlock()
	want := what{"ch", channelID(uri)}
	h, why := rt.f.admit(r.Context(), rt.client, want, false, key, nil)
	if h == nil {
		unOpen(lineOf(provider, rt.f), key, was)
		if why != "" {
			failed(w, rt.f.refusal(rt.client, want, why))
		}
		return false
	}
	defer h.release()
	target, err := url.Parse(provider + uri)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" || target.User != nil {
		answer(w, 502, "", "")
		return false
	}
	// The provider request lives as long as the channel, not this player: ch.cancel (drop, when the last reader
	// left) ends it. The channel is where the status page, playingNow, conns (advanced.go), drop (a replace) and
	// joiners find it. This player is its tap reader: served by the proxy, never queued.
	ctx, cancel := context.WithCancel(context.Background())
	rd := &reader{wake: make(chan struct{}, 1), who: rt.client, id: channelID(uri), port: rt.f.port, kind: "MPEG-TS", came: mono(), tap: true}
	mu.Lock()
	if c := channels[key]; c != nil && c.proxied && !c.done { // another ask opened it in the meantime: join it
		mu.Unlock()
		cancel()
		return true
	}
	if allReaders() >= readersMax {
		mu.Unlock()
		cancel()
		answer(w, 503, "", "Too many readers at once.\n")
		return false
	}
	uniq := key
	if channels[key] != nil { // (another player on the same channel: its own connection, its own entry)
		uniq = strings.Replace(key, " "+provider+" ", fmt.Sprintf(" %s #%d ", provider, proxySeq.Add(1)), 1)
	}
	ch := &channel{key: uniq, provider: provider, id: rd.id, owner: rt.f, readers: map[*reader]bool{rd: true},
		ready: make(chan struct{}), asked: mono(), moved: make(chan struct{}, 1), ctx: ctx, cancel: cancel, proxied: true}
	channels[uniq] = ch
	delete(holds, h) // (counted as the channel from here on)
	// A dropped reader (too slow, or let go) has its connection cut, as the old relay's were: with nobody else
	// on the channel by letting go of the provider's stream (the proxy then aborts the connection), else by
	// failing its next write.
	rc := http.NewResponseController(w)
	rd.cut = func() { // (mu held)
		rc.SetWriteDeadline(time.Now())
		if ch.joiners() == 0 {
			ch.cancel()
		}
	}
	mu.Unlock()
	// Registered before the wait for the provider (dropGap, and its answer): another ask for the channel in the
	// meantime joins this one (sharedTS) instead of opening a second provider stream.
	mu.Lock()
	wait := lastDrop[provider] + dropGap - mono()
	mu.Unlock()
	if err := sleep(r.Context(), math.Max(0, wait)); err != nil || r.Context().Err() != nil { // the player moved on
		mu.Lock()
		delete(ch.readers, rd)
		if ch.joiners() == 0 {
			ch.finish()
		}
		mu.Unlock()
		return false
	}
	st := newStreamStats(&askLog{kind: "stream", id: rd.id, device: rt.client, provider: rt.f.name})
	stampPlayed(mono())
	var body *countBody
	var tee *teeBody
	started := false
	// The player hung up while the proxy waits on the provider: with nobody else on the channel, let it go now.
	// One answered that has sent no video 5 s after it was asked for is given up (leave); one not answered yet
	// is kept for the player that asks again, as the old relay kept it.
	// One playing past its first seconds is let go at once too: the proxy may be waiting on the provider's next
	// bytes and would not see the player gone until then. A given-up channel leaves channels at once (drop), so
	// the player that asks again gets a new provider connection, not the dead one.
	var answered atomic.Bool // the provider answered the stream (before its first bytes, which set ch.hdr)
	stop := context.AfterFunc(r.Context(), func() {
		mu.Lock()
		defer mu.Unlock()
		if ch.joiners() > 0 || ch.done {
			return
		}
		lingered := func() { // kept a moment for the player that asks again, as leave keeps it
			time.AfterFunc(secs(linger), func() {
				mu.Lock()
				if ch.joiners() == 0 && !ch.done {
					ch.drop()
				}
				mu.Unlock()
			})
		}
		if ch.hasBorn {
			if mono()-ch.born >= 5 {
				ch.drop()
			} else {
				lingered()
			}
			return
		}
		if ch.hdr == nil && !answered.Load() { // not answered yet: slow and dead cannot be told apart
			lingered()
			return
		}
		if mono()-ch.asked >= 5 {
			ch.drop()
			return
		}
		time.AfterFunc(secs(5-(mono()-ch.asked)), func() {
			mu.Lock()
			if ch.joiners() == 0 && !ch.hasBorn {
				ch.drop()
			}
			mu.Unlock()
		})
	})
	defer stop()
	defer func() {
		mu.Lock()
		replaced := ch.done
		still := ch.joiners()
		if tee != nil && tee.handed.Load() {
			ch.leave(rd) // (the stream is read on for the others; the last of them lets it go)
		} else {
			delete(ch.readers, rd)
			ch.finish()
		}
		mu.Unlock()
		if tee != nil && !tee.handed.Load() {
			tee.over() // (once: the stream's end is logged however the channel ended)
		}
		stampPlayed(mono())
		why := "the line to the player broke"
		switch {
		case replaced && r.Context().Err() == nil:
			why = "its connection was given to another"
		case r.Context().Err() != nil:
			why = "the player hung up"
		case body != nil && body.eof.Load():
			why = "its channel ended"
		}
		if started {
			lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Float64("seconds", round1(mono()-rd.came)).
				Float64("mb", mb(rd.written.Load())).Str("reason", why).Int("still_on", still).
				Msgf("%s left channel %s after %s, %.1f MB sent: %s (%d still on it)", rd.who, rd.id, hms(mono()-rd.came), float64(rd.written.Load())/1048576, why, still)
		} else {
			lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Str("reason", why).Int("still_on", still).
				Msgf("a reader left after %d s, before any video: %s (%d still on its channel)", int64(mono()-rd.came), why, still)
		}
	}()
	rp := &httputil.ReverseProxy{
		Transport:     followTransport{rt: proxyTransport, ask: st.asking(false)},
		FlushInterval: -1, // every write goes to the player at once
		ErrorLog:      log.New(io.Discard, "", 0),
		Rewrite: func(pr *httputil.ProxyRequest) { // (no X-Forwarded headers: Rewrite adds none unless asked)
			pr.Out.URL = target
			pr.Out.Host = ""
			pr.Out.Header = sent.Clone()
			if pr.Out.Header.Get("User-Agent") == "" {
				pr.Out.Header["User-Agent"] = []string{""} // no Go-http-client name
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode != 200 && resp.StatusCode != 206 {
				text, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
				e := &refused{status: resp.StatusCode, kind: resp.Header.Get("Content-Type"), text: text}
				mu.Lock()
				ch.status, ch.refusal = e.status, e
				mu.Unlock()
				return e
			}
			if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "mpegurl") {
				e := &refused{status: 502, hls: true}
				mu.Lock()
				ch.status, ch.refusal = 502, e
				mu.Unlock()
				return e
			}
			// A playlist under another content type (as tsSource found it): sent to the channel's HLS as well.
			answered.Store(true)
			br := bufio.NewReaderSize(resp.Body, 65536)
			head, perr := br.Peek(7)
			if perr != nil && len(head) == 0 { // nothing came (given up, or the provider closed it)
				resp.Body.Close()
				return perr
			}
			if bytes.HasPrefix(head, []byte("#EXTM3U")) {
				resp.Body.Close()
				e := &refused{status: 502, hls: true}
				mu.Lock()
				ch.status, ch.refusal = 502, e
				mu.Unlock()
				return e
			}
			resp.Body = struct {
				io.Reader
				io.Closer
			}{br, resp.Body}
			out := passHeaders(resp.Header)
			if out.Get("Content-Type") == "" {
				out.Set("Content-Type", "video/mp2t")
			}
			// Sent as the provider sends it: not chunked, ended by closing the connection.
			out.Set("Transfer-Encoding", "identity")
			out.Set("Connection", "close")
			resp.Header = out
			resp.StatusCode, resp.ContentLength = 200, -1
			mu.Lock()
			ch.hdr = out.Clone()
			ch.hdr.Del("Transfer-Encoding")
			ch.hdr.Del("Connection")
			mu.Unlock()
			tee = &teeBody{ReadCloser: resp.Body, ch: ch, st: st}
			body = &countBody{ReadCloser: tee, rd: rd}
			resp.Body = body
			started = true
			lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Float64("first_video_s", round1(mono()-ch.asked)).
				Msgf("%s started channel %s (%s), first video in %.1f s", rd.who, rd.id, hostOf(provider), mono()-ch.asked)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			var e *refused
			switch {
			case errors.As(err, &e) && e.hls: // the provider answered with HLS: the channel's HLS address, here
				mu.Lock()
				tsIsHLS[key] = true
				mu.Unlock()
				lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).
					Msg("a provider answered a channel asked for as MPEG-TS with HLS; the player is sent to the channel's HLS")
				sendOn(w, r, hlsAddress(rt.orig))
			case r.Context().Err() != nil: // the player is gone: nobody to answer
			case errors.As(err, &e) && e.status >= 400 && e.status < 600:
				lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Int("status", e.status).
					Msg("a channel could not be opened; the player is told why")
				answer(w, e.status, e.kind, string(rt.f.hideLogin(e.text)))
			case errors.As(err, &e): // another answer with no video (a 204, a 3xx not followed): 502, as before
				lg.Info().Str("device", rd.who).Str("channel", rd.id).Str("provider", rt.f.name).Int("status", e.status).
					Msg("a channel could not be opened; the player is told why")
				answer(w, 502, "", "")
			case wentQuiet(err) || letGo(ch): // (let go before its first video: 504, as before)
				answer(w, 504, "", "")
			default:
				answer(w, 502, "", "")
			}
		},
	}
	rp.ServeHTTP(w, r.WithContext(ctx))
	if tee == nil { // (no stream: refused or failed; joiners waiting are told by finish)
		mu.Lock()
		if ch.status == 0 && !ch.done {
			ch.status = 502
		}
		e := ch.refusal
		mu.Unlock()
		if e != nil {
			st.end(ctx, e)
		}
	}
	return false
}

// letGo: the channel was let go (another channel took its place, or nobody waits for it). (mu not held)
func letGo(ch *channel) bool {
	mu.Lock()
	defer mu.Unlock()
	return ch.done || ch.ctx.Err() != nil
}
