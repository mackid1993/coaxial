package main

// When a provider's own MPEG-TS stream (tsSource) starts its clock over in the middle of a connection (a 24/7
// channel moving on to its next episode, or a provider's server starting a stream over mid-show: the PCR, PTS
// and DTS go from some 1344 s back to under a second), the clock is carried on (clockFix): from the restart
// on, every timestamp gets one offset so that it follows on from the last one sent, and players never see
// time go backwards. Nothing is held or left out, and until a restart the provider's bytes pass byte for byte.
// MPEG-TS made from a provider's HLS (hlsSource) is passed on as it is made.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// untouchedStream: secs seconds on a clock that starts at 1344 s, then secs seconds of a new file on a clock
// that starts at 0.7 s. at: where the new file starts.
func untouchedStream(t *testing.T, seed uint64, secs int) (s *wreckStream, at int) {
	t.Helper()
	s = wreckBuild(seed, wreckPart{secs: secs, clock: 1344}, wreckPart{secs: secs, clock: 0.7, file: true})
	at = s.frames[s.parts[1]]
	jump, from, to := ecFirstJump(ecStamps(s.data))
	if jump < at || jump > at+3*188 || from < 1344 || to > 1.5 {
		t.Fatalf("the stream built for the test has no clock restart where it should (at byte %d: %.3f s, then %.3f s; the new file starts at byte %d)", jump, from, to, at)
	}
	return s, at
}

// Live MPEG-TS: a device that watches from the start reads the provider's stream byte for byte up to the
// clock's restart, and from there the same bytes with only the timestamps moved so the clock carries on; the
// provider is asked once. A device that joins before the restart reads the same from where it was started.
func TestClockUntouchedLive(t *testing.T) {
	for _, c := range []struct {
		name string
		cut  int
		edge bool
	}{
		{"the restart comes in the middle of a lump", -1, false},
		{"the restart comes at the start of a lump", -1, true},
		{"a read ends inside the packet the clock restarts in", 100, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, at := untouchedStream(t, 21, 20)
			p := &wreckProv{fd: wreckPlanned(s, wreckClockPlan(s, c.cut, c.edge))}
			base := wreckFront(t, p)
			p.start = time.Now()
			first, err := wreckWatch(base, "192.0.2.50")
			if err != nil {
				t.Fatalf("asking for the channel: %v", err)
			}
			time.Sleep(500 * time.Millisecond)
			late, err := wreckWatch(base, "192.0.2.51")
			if err != nil {
				first.stop()
				t.Fatalf("a second device asking for the channel: %v", err)
			}
			select {
			case <-p.finished:
				time.Sleep(1500 * time.Millisecond)
			case <-time.After(60 * time.Second):
				t.Errorf("the provider had not sent everything after 60 s")
			}
			first.stop()
			late.stop()
			if late.status != 200 {
				t.Fatalf("the second device: status %d", late.status)
			}
			if first.status != 200 {
				t.Fatalf("the channel: status %d", first.status)
			}
			p.mu.Lock()
			asked := len(p.asks)
			p.mu.Unlock()
			if asked != 1 {
				t.Errorf("the provider was asked %d times, want once", asked)
			}
			// What the device should read: the provider's stream with the clock carried on from the restart.
			var cf clockFix
			want := cf.fix(append([]byte(nil), s.data...), 0)
			if !bytes.Equal(want[:at], s.data[:at]) {
				t.Fatalf("the clock was moved before it started over")
			}
			if j, from, to := ecFirstJump(ecStamps(want)); j >= 0 {
				t.Fatalf("the clock still jumps at byte %d after it was carried on (%.3f s, then %.3f s)", j, from, to)
			}
			if !bytes.Equal(first.read, want) {
				t.Errorf("the device that watched from the start was not sent the provider's stream with its clock carried on (%d bytes, %d arrived): %s",
					len(want), len(first.read), diffAt(want, first.read))
			}
			if len(late.read) < 3*188 {
				t.Fatalf("the device that joined was sent %d bytes", len(late.read))
			}
			k := bytes.Index(s.data, late.read[:3*188])
			if k < 0 {
				t.Fatalf("the device that joined was not started at a place in the provider's stream")
			}
			if k >= at {
				t.Fatalf("the device that joined was started at byte %d, after the clock's restart at byte %d: nothing to test", k, at)
			}
			if !bytes.Equal(late.read, want[k:]) {
				t.Errorf("the device that joined at byte %d was not sent the stream with its clock carried on from there (%d bytes, %d arrived): %s",
					k, len(want)-k, len(late.read), diffAt(want[k:], late.read))
			}
		})
	}
}

// hlsWindow: a live playlist of size pieces that moves on one piece each time it is read, ENDLIST at the end.
type hlsWindow struct {
	mu     sync.Mutex
	pieces [][]byte
	k      int
	size   int
}

func (w *hlsWindow) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	status, body := 200, []byte(nil)
	if r.URL.Path == "/p.m3u8" {
		end := min(len(w.pieces), w.k+w.size)
		var b strings.Builder
		fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:%d\n", w.k)
		for i := w.k; i < end; i++ {
			fmt.Fprintf(&b, "#EXTINF:0.5,\n%d.ts\n", i)
		}
		if end == len(w.pieces) {
			b.WriteString("#EXT-X-ENDLIST\n")
		} else {
			w.k++
		}
		body = []byte(b.String())
	} else if i := 0; func() bool { _, err := fmt.Sscanf(r.URL.Path, "/%d.ts", &i); return err == nil }() && i < len(w.pieces) {
		body = w.pieces[i]
	} else {
		status = 404
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

// hlsCut: data cut into pieces of about size bytes, each starting at a packet start (three 0x47 bytes 188
// apart), and also at cut (a new file starts a new piece; -1: no such cut).
func hlsCut(data []byte, size, cut int) [][]byte {
	isStart := func(p int) bool {
		return p+376 < len(data) && data[p] == 0x47 && data[p+188] == 0x47 && data[p+376] == 0x47
	}
	var out [][]byte
	for from := 0; from < len(data); {
		to := from + size
		for to < len(data) && !isStart(to) {
			to++
		}
		if cut > from && cut < to {
			to = cut
		}
		to = min(to, len(data))
		out = append(out, data[from:to])
		from = to
	}
	return out
}

func throughHLSBridge(t *testing.T, pieces [][]byte) []byte {
	t.Helper()
	src := hlsSource("http://hls.test/p.m3u8", "", &hlsWindow{pieces: pieces, size: 3})
	var out []byte
	if err := src(context.Background(), &channel{id: "audit"}, func(d []byte) bool { out = append(out, d...); return true }); err != nil {
		t.Fatal(err)
	}
	return out
}

// MPEG-TS made from a provider's HLS: the pieces come out as they went in, byte for byte, whether the clock's
// restart starts a new piece or comes inside one. (Every piece has the same program numbering, so nothing is
// renumbered either.) COAXIAL_REPLAY_TS names a recorded stream (never in the repository) that is sent through
// the same way.
func TestClockUntouchedHLSBridge(t *testing.T) {
	s, at := untouchedStream(t, 22, 6)
	for _, c := range []struct {
		name string
		cut  int
	}{
		{"the restart starts a new piece", at},
		{"the restart comes inside a piece", -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			pieces := hlsCut(s.data, 188*1200, c.cut)
			if out := throughHLSBridge(t, pieces); !bytes.Equal(out, s.data) {
				t.Errorf("%d pieces, %d bytes in, %d bytes out: the pieces were changed: %s", len(pieces), len(s.data), len(out), diffAt(s.data, out))
			}
		})
	}
	t.Run("a recorded stream", func(t *testing.T) {
		path := os.Getenv("COAXIAL_REPLAY_TS")
		if path == "" {
			t.Skip("COAXIAL_REPLAY_TS not set")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if out := throughHLSBridge(t, hlsCut(data, 4<<20, -1)); !bytes.Equal(out, data) {
			t.Errorf("recorded: the pieces were changed (%d bytes in, %d out): %s", len(data), len(out), diffAt(data, out))
		}
	})
}
