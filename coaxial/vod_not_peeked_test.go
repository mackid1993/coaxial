package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// A playlist at any address is pointed back (passPlaylist), but a movie or an episode its server calls video or
// audio is not looked into at all: it goes to the player byte for byte, its first bytes the moment they arrive,
// a Range answer with its own Content-Range, even when it happens to start with "#EXTM3U".
func TestFilmTypedAsVideoIsNotLookedInto(t *testing.T) {
	film := append([]byte("#EXTM3U and then video"), bytes.Repeat([]byte{0x47, 1, 2, 3}, 4096)...)
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/movie/realU/realP/55.mkv": // the first 5 bytes, then nothing for 3 s, then the rest
			w.Header().Set("Content-Type", "video/x-matroska")
			w.Write(film[:5])
			w.(http.Flusher).Flush()
			select {
			case <-time.After(3 * time.Second):
			case <-r.Context().Done():
				return true
			}
			w.Write(film[5:])
			return true
		case "/series/realU/realP/77.mp4": // a Range answer
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Range", "bytes 0-99/16406")
			w.WriteHeader(206)
			w.Write(film[:100])
			return true
		}
		return false
	})
	_, base := limFront(t, prov, "ts", "", advanced{})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/movie/tv/easy/55.mkv", nil)
	req.Header.Set("X-Dev", "192.0.2.90")
	began := time.Now()
	resp, err := devClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("the film's first 5 bytes reached the player %.1f s after it asked; its server sent them at once", took.Seconds())
	}
	rest, _ := io.ReadAll(resp.Body)
	if got := append(first, rest...); !bytes.Equal(got, film) || resp.Header.Get("Content-Type") != "video/x-matroska" {
		t.Errorf("the film was changed on its way: %d bytes, type %q (want %d bytes as sent, video/x-matroska)", len(got), resp.Header.Get("Content-Type"), len(film))
	}

	status, h, part := fxcGet(t, base, "192.0.2.91", "/series/tv/easy/77.mp4", "Range", "bytes=0-99")
	if status != 206 || h.Get("Content-Range") != "bytes 0-99/16406" || !bytes.Equal(part, film[:100]) {
		t.Errorf("a Range answer was answered %d, Content-Range %q, %d bytes; want 206 as the server sent it", status, h.Get("Content-Range"), len(part))
	}
}
