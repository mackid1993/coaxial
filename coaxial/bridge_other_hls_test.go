package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// On a provider set to HLS a device asks for a channel as MPEG-TS, which is made from the channel's HLS by
// joining its pieces. Three kinds of HLS cannot be joined that way: sound in a playlist of its own (the device
// silently got video with no sound), fMP4 pieces and locked pieces (the device got 502 after some seconds). In
// all three the device is sent to the channel's HLS address here, which is what the provider has. HLS made of
// whole MPEG-TS pieces is still turned into MPEG-TS.
func TestFixBridgeSendsWhatItCannotConvertToHLS(t *testing.T) {
	piece := func(pid int) []byte {
		var b []byte
		for i := 0; i < 300; i++ {
			b = append(b, cutPkt(pid, i == 0, nil, bytes.Repeat([]byte{0x11}, 100))...)
		}
		return b
	}
	media := func(prefix string) string {
		seq := time.Now().Unix() / 2
		s := fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:%d\n", seq)
		for i := int64(0); i < 4; i++ {
			s += fmt.Sprintf("#EXTINF:2,\n%s%d.ts\n", prefix, seq+i)
		}
		return s
	}
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		p := r.URL.Path
		pl := func(s string) bool {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, s)
			return true
		}
		switch {
		case p == "/live/realU/realP/120.m3u8": // video and sound as two playlists
			return pl("#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"English\",DEFAULT=YES,URI=\"/hls/120/audio.m3u8\"\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=3000000,CODECS=\"avc1.64001f,mp4a.40.2\",AUDIO=\"aud\"\n/hls/120/video.m3u8\n")
		case p == "/hls/120/video.m3u8":
			return pl(media("v"))
		case p == "/hls/120/audio.m3u8":
			return pl(media("a"))
		case strings.HasPrefix(p, "/hls/120/v"), strings.HasPrefix(p, "/hls/123/v"):
			w.Write(piece(0x100))
			return true
		case strings.HasPrefix(p, "/hls/120/a"):
			w.Write(piece(0x101))
			return true
		case p == "/live/realU/realP/121.m3u8": // fMP4
			return pl("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:1\n#EXT-X-MAP:URI=\"/hls/121/init.mp4\"\n#EXTINF:2,\n/hls/121/1.m4s\n#EXTINF:2,\n/hls/121/2.m4s\n")
		case p == "/live/realU/realP/122.m3u8": // locked (AES-128)
			return pl("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:1\n#EXT-X-KEY:METHOD=AES-128,URI=\"/hls/122/key.bin\"\n#EXTINF:2,\n/hls/122/1.ts\n#EXTINF:2,\n/hls/122/2.ts\n")
		case p == "/live/realU/realP/123.m3u8": // whole MPEG-TS pieces, video and sound together
			return pl(media("/hls/123/v"))
		}
		return false
	})
	_, base := limFront(t, prov, "hls", "", advanced{})
	for n, c := range []struct{ how, id string }{
		{"sound in a playlist of its own", "120"},
		{"fMP4 pieces", "121"},
		{"locked pieces", "122"},
	} {
		t.Run(c.how, func(t *testing.T) {
			dev := fmt.Sprintf("192.0.2.%d", 60+n)
			a := fxbGet(t, base, dev, "/live/tv/easy/"+c.id+".ts", 30*time.Second, 188*20)
			if a.status != 302 || a.loc != "/live/tv/easy/"+c.id+".m3u8" {
				t.Fatalf("the device was answered %d, Location %q, %d bytes of %q, after %.1f s; want 302 to the channel's HLS address",
					a.status, a.loc, len(a.body), a.kind, a.took.Seconds())
			}
			if a.took > 2*time.Second {
				t.Errorf("the device was answered after %.1f s; want at once", a.took.Seconds())
			}
			status, text, _, _ := tsHLSGet(t, dev, base+a.loc) // the device goes where it was sent
			if status != 200 || !strings.HasPrefix(string(text), "#EXTM3U") {
				t.Errorf("the channel's HLS: status %d, %q; want the provider's playlist", status, text)
			}
		})
	}
	t.Run("whole MPEG-TS pieces are still turned into MPEG-TS", func(t *testing.T) {
		a := fxbGet(t, base, "192.0.2.70", "/live/tv/easy/123.ts", 30*time.Second, 188*300)
		if a.status != 200 || !fxbIsTS(a.body) {
			t.Fatalf("the device was answered %d, Location %q, %d bytes; want 200 and MPEG-TS", a.status, a.loc, len(a.body))
		}
		if pid := int(a.body[1]&0x1f)<<8 | int(a.body[2]); pid != 0x100 {
			t.Errorf("the stream starts with a packet of pid %#x, want the piece's own (0x100)", pid)
		}
	})
}
