package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Four ways a request ends that no other test acts out: a film cut to make room before its server answered, a
// request with no ask log whose server cannot be reached, a piece of video whose connection breaks in the very
// read that brought bytes, and a bridge whose pieces never come again.

// cvf2Wait: waits, up to d, until cond holds.
func cvf2Wait(d time.Duration, cond func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// A one-connection account. A device asks for a film whose server is slow to answer, then asks for another
// film before the first was answered. The first is cut to make room: its connection ends with no answer (not
// a made-up status), and the second film plays.
func TestCovF2FilmCutBeforeItsServerAnswered(t *testing.T) {
	log := captureLog(t)
	var asked1 atomic.Int32
	fp := newFakeProv(t, false, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/movie/realU/realP/901.mkv" {
			return false
		}
		asked1.Add(1)
		select { // a server that takes the request and does not answer
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
		return true
	})
	_, base := limFront(t, fp, "ts", "1", advanced{})
	type result struct {
		status int
		err    error
	}
	first := make(chan result, 1)
	go func() {
		req, _ := http.NewRequest("GET", base+"/movie/tv/easy/901.mkv", nil)
		req.Header.Set("X-Dev", "192.0.2.231")
		resp, err := devClient.Do(req)
		if err != nil {
			first <- result{0, err}
			return
		}
		resp.Body.Close()
		first <- result{resp.StatusCode, nil}
	}()
	if !cvf2Wait(5*time.Second, func() bool { return asked1.Load() == 1 }) {
		t.Fatalf("the provider was not asked for the first film")
	}
	second := ask(t, base, "192.0.2.231", "/movie/tv/easy/902.mkv")
	defer second.Body.Close()
	if second.StatusCode != 200 {
		t.Fatalf("the film the device asked for next: %d %q, want 200", second.StatusCode, body(second))
	}
	select {
	case r := <-first:
		if r.err == nil {
			t.Errorf("the film that was cut got an answer, status %d: its connection must end with none", r.status)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the film that was cut to make room is still waiting for its server")
	}
	if fp.count(fp.hits, "/movie/realU/realP/902.mkv") != 1 {
		t.Errorf("the provider was asked for the second film %d times, want 1", fp.count(fp.hits, "/movie/realU/realP/902.mkv"))
	}
	if !cvf2Wait(5*time.Second, func() bool {
		return len(linesWith(log.String(), "the request was called off", "192.0.2.231")) > 0
	}) {
		t.Errorf("the log has no line saying the cut film's request was called off")
	}
}

// An app looks at the provider's list with HEAD. The provider's server cannot be reached (connection refused):
// the app is answered 502 and the log says a server could not be reached.
func TestCovF2HeadOfListsServerUnreachable(t *testing.T) {
	log := captureLog(t)
	fp := newFakeProv(t, false, nil)
	_, base := limFront(t, fp, "ts", "", advanced{})
	fp.srv.CloseClientConnections()
	fp.srv.Close() // (nothing listens there now)
	req, _ := http.NewRequest("HEAD", base+"/player_api.php?username=tv&password=easy", nil)
	req.Header.Set("X-Dev", "192.0.2.232")
	resp, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("HEAD of the lists: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 502 {
		t.Errorf("HEAD of the lists with the provider unreachable: %d, want 502", resp.StatusCode)
	}
	if !cvf2Wait(5*time.Second, func() bool { return len(linesWith(log.String(), "a server could not be reached")) > 0 }) {
		t.Errorf("the log has no line \"a server could not be reached\"")
	}
}

// A piece of video is sent in chunks. The connection breaks right after the first chunk, so the read that
// fails also brought bytes. The rest is asked for from where it stopped and the player gets the whole piece,
// byte for byte, on one answer.
func TestCovF2PieceBrokenInTheReadThatBroughtBytes(t *testing.T) {
	packet := append([]byte{0x47}, bytes.Repeat([]byte{0xa5}, 187)...)
	whole := bytes.Repeat(packet, 1<<20/188)
	var ranged atomic.Value
	_, _, base := quietHLS(t, func(path string, n int, w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(path, ".ts") {
			return false
		}
		if n != 1 {
			ranged.Store(r.Header.Get("Range"))
			return false
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return false
		}
		// one good chunk of 188 bytes, then a chunk header that is not one, all in one write
		var b bytes.Buffer
		b.WriteString("HTTP/1.1 200 OK\r\nContent-Type: video/mp2t\r\nTransfer-Encoding: chunked\r\n\r\n")
		fmt.Fprintf(&b, "%x\r\n", len(packet))
		b.Write(packet)
		b.WriteString("\r\nZZ\r\n")
		conn.Write(b.Bytes())
		time.Sleep(200 * time.Millisecond)
		conn.Close()
		return true
	})
	status, list, _ := playerGet(t, base, "/live/tv/easy/44.m3u8")
	if status != 200 {
		t.Fatalf("playlist: %d", status)
	}
	done := within(t, secs(pieceWait+4), "the piece")
	status, data, _ := playerGet(t, base, pieceOf(t, list))
	done()
	if status != 200 || !bytes.Equal(data, whole) {
		t.Fatalf("piece: status %d, %d bytes, want the whole piece of %d bytes on one answer", status, len(data), len(whole))
	}
	if g, _ := ranged.Load().(string); g != fmt.Sprintf("bytes=%d-", len(packet)) {
		t.Errorf("the rest was asked for with Range %q, want \"bytes=%d-\"", g, len(packet))
	}
}

// A recorder reads MPEG-TS made from a channel's HLS. The video server starts answering 404 for every piece
// and never stops, while the playlist goes on listing new ones. The recorder is let go once no piece has come
// for 30 s: not within the first seconds (see TestBridgeCarriesOnAfterMissedPieces), and not left hanging.
func TestCovF2BridgeLetGoWhenNoPieceComes(t *testing.T) {
	piece := bytes.Repeat(append([]byte{0x47}, bytes.Repeat([]byte{0xa5}, 187)...), 500)
	start := time.Now()
	var bad atomic.Bool
	var lastGood atomic.Int64
	var refusedAsks atomic.Int32
	cdn := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, "/hlsr/tok2/") {
			return false
		}
		if strings.HasSuffix(r.URL.Path, ".m3u8") { // 1 s pieces, the newest three, one more each second
			n := int(time.Since(start).Seconds())
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:%d\n", 100+n)
			for i := 0; i < 3; i++ {
				fmt.Fprintf(w, "#EXTINF:1,\np%d.ts\n", 100+n+i)
			}
			return true
		}
		if bad.Load() {
			refusedAsks.Add(1)
			http.NotFound(w, r)
			return true
		}
		w.Header().Set("Content-Type", "video/mp2t")
		w.Write(piece)
		lastGood.Store(time.Now().UnixNano())
		return true
	})
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/live/realU/realP/45.m3u8" {
			return false
		}
		http.Redirect(w, r, cdn.srv.URL+"/hlsr/tok2/index.m3u8", 302)
		return true
	})
	_, base := limFront(t, prov, "hls", "", advanced{})
	rec := ask(t, base, "192.0.2.33", "/live/tv/easy/45.ts")
	defer rec.Body.Close()
	if rec.StatusCode != 200 {
		t.Fatalf("recorder: %d", rec.StatusCode)
	}
	d := drain(rec)
	d.flowing(t, "the recording before the pieces go missing", 3*time.Second)
	bad.Store(true)
	select {
	case <-d.done:
	case <-time.After(45 * time.Second):
		t.Fatalf("the recorder was still held 45 s after the last piece came")
	}
	took := time.Since(time.Unix(0, lastGood.Load())).Seconds()
	if took < 28 || took > 40 {
		t.Errorf("the recorder was let go %.1f s after the last piece came, want about 30 s", took)
	}
	if refusedAsks.Load() < 3 {
		t.Errorf("the video server refused only %d piece asks", refusedAsks.Load())
	}
	io.Copy(io.Discard, rec.Body)
}
