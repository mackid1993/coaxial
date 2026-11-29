package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// The shared live path, three things a player has straight at a provider and must have through this proxy too:
// a paused player is not cut off, a radio channel keeps its audio type and its plain audio, and a channel that
// is not MPEG-TS can be opened by a second device.

// fxaStream: bytes off to off+n of an endless stream of MPEG-TS packets with no programme in them (PID 0x1fff),
// each one different, so a byte left out, repeated or moved shows.
func fxaStream(off, n int) []byte {
	skip := off % 188
	out := make([]byte, 0, skip+n+188)
	for i := uint64(off / 188); len(out) < skip+n; i++ {
		var p [188]byte
		p[0], p[1], p[2], p[3] = 0x47, 0x1f, 0xff, 0x10|byte(i&0x0f)
		binary.BigEndian.PutUint64(p[4:], i)
		for k := 12; k < 188; k++ {
			p[k] = byte(i*31 + uint64(k)*7)
		}
		out = append(out, p[:]...)
	}
	return out[skip : skip+n]
}

// fxaFeed: what the stand-in provider's channel did: how often it was asked, how many of its streams are open,
// and the bytes it has sent. stop: it sends no more (its stream stays open).
type fxaFeed struct {
	asks, open atomic.Int32
	sent       atomic.Int64
	stop       atomic.Bool
}

// fxaProvider: a stand-in provider with one live channel: an opening burst of 3 s of video, then rate bytes a
// second, a tenth of a second of it every tenth. Like a real provider it sends as fast as its connection takes:
// when nothing is read at the other end, its send waits.
func fxaProvider(t *testing.T, id string, rate int) (*fakeProv, *fxaFeed) {
	fd := &fxaFeed{}
	fp := newFakeProv(t, false, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/live/realU/realP/"+id+".ts" {
			return false
		}
		fd.asks.Add(1)
		fd.open.Add(1)
		defer fd.open.Add(-1)
		w.Header().Set("Content-Type", "video/mp2t")
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for off, n := 0, 3*rate; ; n = rate / 10 {
			if !fd.stop.Load() {
				if _, err := w.Write(fxaStream(off, n)); err != nil {
					return true
				}
				w.(http.Flusher).Flush()
				off += n
				fd.sent.Store(int64(off))
			}
			select {
			case <-r.Context().Done():
				return true
			case <-tick.C:
			}
		}
	})
	return fp, fd
}

// fxaStill: whether the provider sent nothing at all for this long.
func fxaStill(fd *fxaFeed, d time.Duration) bool {
	was := fd.sent.Load()
	time.Sleep(d)
	return fd.sent.Load() == was
}

// fxaDevice: one device's connection. It reads only when the test tells it to, as a player that can be paused.
type fxaDevice struct {
	resp   *http.Response
	cancel context.CancelFunc
	asked  time.Time
	first  time.Duration // from its ask to its first byte
	got    int
	head   []byte // the first bytes it was sent (up to 16 KB)
}

func fxaOpen(t *testing.T, base, dev, path string, hdr ...string) *fxaDevice {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", base+path, nil)
	req.Header.Set("X-Dev", dev)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	d := &fxaDevice{cancel: cancel, asked: time.Now()}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true, ReadBufferSize: 4096}}).Do(req)
	if err != nil {
		t.Fatalf("%s asked for %s: %v", dev, path, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 {
		t.Fatalf("%s asked for %s and was answered %d", dev, path, resp.StatusCode)
	}
	d.resp = resp
	return d
}

// read: the device reads all it is sent, for this long or until it has upTo bytes in all (0: no such end).
// check: every byte must be the next one of fxaStream. It returns the longest it waited for bytes, and an error
// when its stream ended, sent a wrong byte, or sent nothing for 10 s past the time given.
func (d *fxaDevice) read(dur time.Duration, upTo int, check bool) (time.Duration, error) {
	stuck := time.AfterFunc(dur+10*time.Second, d.cancel)
	defer stuck.Stop()
	buf := make([]byte, 256<<10)
	var longest time.Duration
	for end, last := time.Now().Add(dur), time.Now(); time.Now().Before(end) && (upTo == 0 || d.got < upTo); {
		most := len(buf)
		if upTo > 0 {
			most = min(most, upTo-d.got)
		}
		n, err := d.resp.Body.Read(buf[:most])
		if n > 0 {
			if d.got == 0 {
				d.first = time.Since(d.asked)
			}
			if check && !bytes.Equal(buf[:n], fxaStream(d.got, n)) {
				return longest, fmt.Errorf("after %d bytes it was sent bytes the provider did not send there", d.got)
			}
			if len(d.head) < 16384 {
				d.head = append(d.head, buf[:min(n, 16384-len(d.head))]...)
			}
			d.got += n
			longest, last = max(longest, time.Since(last)), time.Now()
		}
		if err != nil {
			return longest, fmt.Errorf("its stream ended after %d bytes: %v", d.got, err)
		}
	}
	return longest, nil
}

const fxaRate = 4 << 20 // bytes a second (a high-rate channel, so that a paused reader is far behind in seconds)

// A player on a channel of its own that is paused stops reading. Straight at the provider nothing happens: the
// connection fills up and waits, and the player carries on when it is resumed. Through this proxy the provider
// was read on at full speed, and once the player was far enough behind it was cut off as "too slow". Now the
// channel's only reader is not cut: the provider's connection is left unread until the reader has caught up.
// The wait here lasts longer than liveQuiet, which must not take it for the provider going quiet.
func TestFixLoneReaderPausedIsNotCutOff(t *testing.T) {
	fp, fd := fxaProvider(t, "941", fxaRate)
	log := captureLog(t)
	_, base := advFront(t, fp, "ts", advanced{})
	d := fxaOpen(t, base, "192.0.2.60", "/live/tv/easy/941.ts")
	if _, err := d.read(3*time.Second, 0, true); err != nil {
		t.Fatalf("before the pause: %v", err)
	}
	time.Sleep(43 * time.Second) // the player is paused for 45 s
	if !fxaStill(fd, 2*time.Second) {
		t.Errorf("the provider's connection was still read at the end of a 45 s pause, with %d MB sent", fd.sent.Load()>>20)
	}
	if n := fd.open.Load(); n != 1 {
		t.Errorf("the provider has %d streams open at the end of the pause, want the one", n)
	}
	if _, err := d.read(5*time.Second, 0, true); err != nil {
		t.Fatalf("a player paused for 45 s was cut off: %v", err)
	}
	fd.stop.Store(true) // the provider sends no more: everything it sent must have reached the player, in order
	for !fxaStill(fd, 500*time.Millisecond) {
	}
	sent := int(fd.sent.Load())
	if _, err := d.read(20*time.Second, sent, true); err != nil {
		t.Fatalf("reading on after the pause: %v", err)
	}
	if d.got != sent {
		t.Errorf("the player was sent %d bytes of the %d the provider sent", d.got, sent)
	}
	if sent < 15*fxaRate {
		t.Errorf("the provider sent only %d MB in all: the test did not run as meant", sent>>20)
	}
	if n := fd.asks.Load(); n != 1 {
		t.Errorf("the provider was asked %d times, want once", n)
	}
	if lines := linesWith(log.String(), "too slow to keep up"); len(lines) != 0 {
		t.Errorf("a paused player alone on its channel was taken for too slow: %v", lines)
	}
	if lines := linesWith(log.String(), "the provider sent nothing for"); len(lines) != 0 {
		t.Errorf("the time the provider was not read was logged as the provider being quiet: %v", lines)
	}
}

// With two devices on a channel nothing is different from before: the one that stops reading is cut by the old
// rule, and the other gets its video the whole time, never held up by the first.
func TestFixPausedReaderWithAnotherOnTheChannelIsCutAsBefore(t *testing.T) {
	fp, fd := fxaProvider(t, "942", fxaRate)
	log := captureLog(t)
	_, base := advFront(t, fp, "ts", advanced{})
	paused := fxaOpen(t, base, "192.0.2.61", "/live/tv/easy/942.ts")
	if _, err := paused.read(3*time.Second, 0, true); err != nil {
		t.Fatalf("the first device: %v", err)
	}
	other := fxaOpen(t, base, "192.0.2.62", "/live/tv/easy/942.ts")
	type result struct {
		longest time.Duration
		err     error
	}
	done := make(chan result, 1)
	go func() {
		longest, err := other.read(32*time.Second, 0, false)
		done <- result{longest, err}
	}()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && len(linesWith(log.String(), "too slow to keep up", "192.0.2.61")) == 0; {
		time.Sleep(100 * time.Millisecond)
	}
	if n := len(linesWith(log.String(), "too slow to keep up", "192.0.2.61")); n != 1 {
		t.Errorf("the device that stopped reading was cut %d times in 35 s, want once", n)
	}
	res := <-done
	if res.err != nil {
		t.Errorf("the device that kept reading: %v", res.err)
	}
	if res.longest > 1500*time.Millisecond {
		t.Errorf("the device that kept reading waited %.1f s for video while the other one read nothing", res.longest.Seconds())
	}
	if other.got < 25*fxaRate {
		t.Errorf("the device that kept reading was sent %d MB in 32 s of a channel of %d MB a second", other.got>>20, fxaRate>>20)
	}
	if n := len(linesWith(log.String(), "too slow to keep up", "192.0.2.62")); n != 0 {
		t.Errorf("the device that kept reading was taken for too slow %d times", n)
	}
	if n := fd.asks.Load(); n != 1 {
		t.Errorf("the provider was asked %d times, want once", n)
	}
}

// A second device asks for a channel whose only reader is paused, while the provider's connection is left
// unread for that reader. It gets its start at once and live video from then on, over the same provider
// connection, and the paused device is from then on a slow reader among others: cut by the old rule.
func TestFixSecondDeviceJoinsAPausedChannel(t *testing.T) {
	fp, fd := fxaProvider(t, "943", fxaRate)
	log := captureLog(t)
	_, base := advFront(t, fp, "ts", advanced{})
	paused := fxaOpen(t, base, "192.0.2.63", "/live/tv/easy/943.ts")
	if _, err := paused.read(3*time.Second, 0, true); err != nil {
		t.Fatalf("the first device: %v", err)
	}
	held := false // the channel waits for its paused reader: its stream is open at the provider and not read
	for end := time.Now().Add(40 * time.Second); time.Now().Before(end) && !held && fd.open.Load() == 1; {
		held = fxaStill(fd, 1500*time.Millisecond)
	}
	if !held || fd.open.Load() != 1 || fd.asks.Load() != 1 {
		t.Fatalf("the paused device's channel was not kept waiting for it: waiting %v, %d streams open at the provider, asked %d times, %d MB sent",
			held, fd.open.Load(), fd.asks.Load(), fd.sent.Load()>>20)
	}
	was := fd.sent.Load()
	joiner := fxaOpen(t, base, "192.0.2.64", "/live/tv/easy/943.ts")
	longest, err := joiner.read(10*time.Second, 0, false)
	if err != nil {
		t.Fatalf("the second device: %v", err)
	}
	if joiner.first > 2*time.Second {
		t.Errorf("the second device got its first video after %.1f s", joiner.first.Seconds())
	}
	if longest > 1500*time.Millisecond {
		t.Errorf("the second device waited %.1f s for video", longest.Seconds())
	}
	if more := fd.sent.Load() - was; more < 5*fxaRate {
		t.Errorf("the provider sent %d MB in the 10 s after the second device came: the channel was not live for it", more>>20)
	}
	if n := fd.asks.Load(); n != 1 {
		t.Errorf("the provider was asked %d times, want once: the second device shares the channel", n)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end) && len(linesWith(log.String(), "too slow to keep up", "192.0.2.63")) == 0; {
		time.Sleep(100 * time.Millisecond)
	}
	if n := len(linesWith(log.String(), "too slow to keep up", "192.0.2.63")); n != 1 {
		t.Errorf("the paused device, with another device on its channel, was cut %d times, want once", n)
	}
	if n := len(linesWith(log.String(), "too slow to keep up", "192.0.2.64")); n != 0 {
		t.Errorf("the second device was taken for too slow %d times", n)
	}
}

// fxaRadio: a stand-in provider with a radio channel (95) that is plain MP3 audio, not MPEG-TS. Asked with
// Icy-MetaData: 1 it says so in its answer and puts a metadata block into the audio every 4096 bytes, as radio
// servers do. It notes what each ask said about metadata, for the channel and for a film (7).
func fxaRadio(t *testing.T) (fp *fakeProv, liveAsk, filmAsk *atomic.Value, asks *atomic.Int32) {
	liveAsk, filmAsk, asks = &atomic.Value{}, &atomic.Value{}, &atomic.Int32{}
	frame := append([]byte{0xff, 0xfb, 0x90, 0x00}, bytes.Repeat([]byte{0x55}, 413)...)
	var audio []byte
	for len(audio) < 4096 {
		audio = append(audio, frame...)
	}
	meta := append([]byte{2}, []byte(fmt.Sprintf("%-32s", "StreamTitle='A Song';"))...)
	fp = newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/movie/realU/realP/7.mp4":
			filmAsk.Store(r.Header.Get("Icy-MetaData"))
			return false // (the stand-in's ordinary film)
		case "/live/realU/realP/95.ts":
			icy := r.Header.Get("Icy-MetaData")
			liveAsk.Store(icy)
			asks.Add(1)
			w.Header().Set("Content-Type", "audio/mpeg")
			if icy == "1" {
				w.Header()["icy-metaint"] = []string{"4096"}
			}
			for {
				w.Write(audio[:4096])
				if icy == "1" {
					w.Write(meta)
				}
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					return true
				case <-time.After(100 * time.Millisecond): // 40 KB a second
				}
			}
		}
		return false
	})
	return
}

// A radio channel's audio type is the provider's: answered as video/mp2t, some players read the audio with the
// wrong reader. The device that opens the channel and one that comes later both get it.
func TestFixRadioKeepsItsAudioType(t *testing.T) {
	fp, _, _, _ := fxaRadio(t)
	_, base := advFront(t, fp, "ts", advanced{})
	first := fxaOpen(t, base, "192.0.2.65", "/live/tv/easy/95.ts")
	if kind := first.resp.Header.Get("Content-Type"); kind != "audio/mpeg" {
		t.Errorf("the first device was told the radio channel is %q, want the provider's audio/mpeg", kind)
	}
	if _, err := first.read(3*time.Second, 0, false); err != nil {
		t.Fatalf("the first device: %v", err)
	}
	second := fxaOpen(t, base, "192.0.2.66", "/live/tv/easy/95.ts")
	if kind := second.resp.Header.Get("Content-Type"); kind != "audio/mpeg" {
		t.Errorf("the second device was told the radio channel is %q, want the provider's audio/mpeg", kind)
	}
	if _, err := second.read(2*time.Second, 8192, false); err != nil || second.got == 0 {
		t.Errorf("the second device was sent %d bytes: %v", second.got, err)
	}
}

// A player's Icy-MetaData header is not sent on for a live channel: the provider's answer header that says
// where the metadata blocks are is not passed back, and the stream is shared, so the player (and every other
// device on the channel) would get blocks inside its audio that it cannot tell from audio. A film is not
// shared: its ask carries the player's headers as before.
func TestFixRadioIsNotAskedForMetadata(t *testing.T) {
	fp, liveAsk, filmAsk, asks := fxaRadio(t)
	_, base := advFront(t, fp, "ts", advanced{})
	d := fxaOpen(t, base, "192.0.2.67", "/live/tv/easy/95.ts", "Icy-MetaData", "1")
	if _, err := d.read(5*time.Second, 12000, false); err != nil {
		t.Fatalf("the radio channel: %v", err)
	}
	if got, _ := liveAsk.Load().(string); got != "" || asks.Load() != 1 {
		t.Errorf("the provider was asked %d times for the radio channel, with Icy-MetaData %q; want once, without it", asks.Load(), got)
	}
	if n := bytes.Count(d.head, []byte("StreamTitle")); n != 0 {
		t.Errorf("the player was sent %d metadata blocks inside its audio, with no header that says where they are (icy-metaint %q)",
			n, d.resp.Header.Get("icy-metaint"))
	}
	film := fxaOpen(t, base, "192.0.2.67", "/movie/tv/easy/7.mp4", "Icy-MetaData", "1")
	if _, err := film.read(5*time.Second, 1000, false); err != nil {
		t.Fatalf("the film: %v", err)
	}
	if got, _ := filmAsk.Load().(string); got != "1" {
		t.Errorf("the ask for a film reached the provider with Icy-MetaData %q, want the player's own \"1\"", got)
	}
}

// A live channel that is not MPEG-TS (here a Matroska stream: a header once, then clusters) cannot be started
// in the middle: a second device that was handed the newest seconds kept got clusters with no header and could
// not play. It gets a provider connection of its own, which starts with the header, as it would straight at
// the provider; the rules for the account's connections count it. A channel that is MPEG-TS is shared as before.
func TestFixNonTSChannelJoinerGetsTheHeader(t *testing.T) {
	header := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, []byte("EBML-HEADER-AND-TRACKS")...)
	fp := newFakeProv(t, false, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/live/realU/realP/163.ts" {
			return false // (164: the stand-in's ordinary MPEG-TS channel)
		}
		w.Header().Set("Content-Type", "video/x-matroska")
		w.Write(header)
		for {
			w.Write(append([]byte{0x1f, 0x43, 0xb6, 0x75}, bytes.Repeat([]byte{0x22}, 20000)...))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return true
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
	f, base := advFront(t, fp, "ts", advanced{})
	for i, id := range []string{"163", "164"} { // the first device on each channel plays on
		d := fxaOpen(t, base, fmt.Sprintf("192.0.2.%d", 70+i), "/live/tv/easy/"+id+".ts")
		go d.read(40*time.Second, 0, false)
	}
	time.Sleep(14 * time.Second) // (past the first seconds, in which a second device is handed all there is)
	other := fxaOpen(t, base, "192.0.2.72", "/live/tv/easy/163.ts")
	if _, err := other.read(5*time.Second, len(header), false); err != nil {
		t.Fatalf("the second device on the Matroska channel: %v", err)
	}
	if !bytes.Equal(other.head, header) {
		t.Errorf("the second device on a channel that is not MPEG-TS was sent a stream that starts %q, want the stream's header %q", other.head, header)
	}
	if kind := other.resp.Header.Get("Content-Type"); kind != "video/x-matroska" {
		t.Errorf("the second device was told the channel is %q, want the provider's video/x-matroska", kind)
	}
	if n := fp.count(fp.hits, "/live/realU/realP/163.ts"); n != 2 {
		t.Errorf("the provider was asked %d times for the channel that is not MPEG-TS, want once for each device", n)
	}
	shared := fxaOpen(t, base, "192.0.2.73", "/live/tv/easy/164.ts")
	if _, err := shared.read(5*time.Second, 188, false); err != nil || shared.head[0] != 0x47 {
		t.Fatalf("the second device on the MPEG-TS channel: %v", err)
	}
	if n, most := fp.count(fp.hits, "/live/realU/realP/164.ts"), fp.count(fp.most, "ch164"); n != 1 || most != 1 {
		t.Errorf("the provider was asked %d times for the MPEG-TS channel and had %d streams of it open at once, want one shared by both devices", n, most)
	}
	mu.Lock()
	n := len(f.conns())
	mu.Unlock()
	if n != 3 {
		t.Errorf("the account's rules count %d connections, want 3: two for the channel that is not MPEG-TS, one for the shared one", n)
	}
}
