package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func cvhShareFront(t *testing.T, base, prt string) (*front, *httptest.Server) {
	f := newFront(provider{Name: "CvH", URL: base, User: "u", Password: "p", Port: port(prt), LiveTV: "ts", Advanced: advanced{Share: true}},
		player{User: "tv", Password: "easy"})
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Cleanup(endShares)
	return f, srv
}

// cvhShareList: a provider that answers one list action with reply.
func cvhShareList(t *testing.T, action string, reply func(w http.ResponseWriter, r *http.Request)) *fakeProv {
	return newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("action") != action {
			return false
		}
		reply(w, r)
		return true
	})
}

func cvhDoneShare(key, text string, until float64) *shareEntry {
	e := &shareEntry{key: key, ready: make(chan struct{}), grew: make(chan struct{}), took: make(chan struct{}), readers: map[*shareReader]bool{},
		status: 200, header: http.Header{}, data: []byte(text), size: int64(len(text)), done: true, whole: true, until: until}
	close(e.ready)
	shareMem.Add(int64(len(text)))
	return e
}

func cvhShareHeld(key string) bool {
	shareMu.Lock()
	defer shareMu.Unlock()
	return shares[key] != nil
}

// A request whose query cannot be read is not shared (the provider reads a pair the key would leave out).
func TestCovHShareKeyUnreadableQuery(t *testing.T) {
	f := newFront(provider{Name: "CvH", URL: "http://198.51.100.7", User: "u", Password: "p", Port: "18701", LiveTV: "ts", Advanced: advanced{Share: true}},
		player{User: "tv", Password: "easy"})
	good := httptest.NewRequest("GET", "/player_api.php?action=get_series", nil)
	if k := shareKey(f, good); !strings.Contains(k, "/player_api.php?action=get_series") {
		t.Fatalf("a list's key is %q", k)
	}
	bad := httptest.NewRequest("GET", "/player_api.php?action=get_series", nil)
	bad.URL.RawQuery = "action=get_series&x=%zz"
	if k := shareKey(f, bad); k != "" {
		t.Errorf("a query that cannot be read was given the key %q, want none", k)
	}
}

// A copy whose time is up is not handed out: the list is downloaded again, and other copies past their time go too.
func TestCovHShareStaleCopyAskedAgain(t *testing.T) {
	fp := cvhShareList(t, "get_series", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[{"name":"new"}]`) })
	f, srv := cvhShareFront(t, fp.srv.URL, "18702")
	req := httptest.NewRequest("GET", "/player_api.php?username=tv&password=easy&action=get_series", nil)
	key := shareKey(f, req)
	other := "cvh other list"
	shareMu.Lock()
	shares[key] = cvhDoneShare(key, `[{"name":"old"}]`, mono()-1)
	shares[other] = cvhDoneShare(other, "old too", mono()-1)
	shareMu.Unlock()
	r, err := devClient.Get(srv.URL + "/player_api.php?username=tv&password=easy&action=get_series")
	if err != nil {
		t.Fatal(err)
	}
	if got := body(r); !strings.Contains(got, "new") || strings.Contains(got, "old") {
		t.Errorf("the player was given %q, want the list downloaded anew", got)
	}
	if n := fp.count(fp.hits, "/player_api.php?get_series"); n != 1 {
		t.Errorf("the provider was asked %d times, want 1", n)
	}
	if cvhShareHeld(other) {
		t.Errorf("another copy past its time was kept")
	}
}

// No more than shareKeep answers are kept: past that the one that ends soonest goes.
func TestCovHShareKeepsAtMost(t *testing.T) {
	fp := cvhShareList(t, "get_series", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[{"name":"new"}]`) })
	_, srv := cvhShareFront(t, fp.srv.URL, "18703")
	now := mono()
	shareMu.Lock()
	for i := 0; i <= shareKeep; i++ {
		k := "cvh kept " + strings.Repeat("i", i)
		shares[k] = cvhDoneShare(k, "x", now+1000+float64(i))
	}
	before := len(shares)
	shareMu.Unlock()
	r, err := devClient.Get(srv.URL + "/player_api.php?username=tv&password=easy&action=get_series")
	if err != nil {
		t.Fatal(err)
	}
	if got := body(r); !strings.Contains(got, "new") {
		t.Fatalf("the list came as %q", got)
	}
	shareMu.Lock()
	after := len(shares)
	shareMu.Unlock()
	if cvhShareHeld("cvh kept ") || !cvhShareHeld("cvh kept i") || after != before {
		t.Errorf("oldest kept=%v, next kept=%v, %d answers before and %d after: want the oldest let go for the new one",
			cvhShareHeld("cvh kept "), cvhShareHeld("cvh kept i"), before, after)
	}
}

// A player that gives up before the provider answers is told so, and the download goes on for the others.
func TestCovHShareCallerGoneBeforeAnswer(t *testing.T) {
	release := make(chan struct{})
	fp := cvhShareList(t, "get_series", func(w http.ResponseWriter, r *http.Request) { <-release; io.WriteString(w, `[{"name":"late"}]`) })
	f, _ := cvhShareFront(t, fp.srv.URL, "18704")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	key := "cvh gone before answer"
	resp, err := shared(ctx, f, key, fp.srv.URL+"/player_api.php?username=u&password=p&action=get_series", http.Header{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || resp != nil {
		t.Fatalf("got %v, %v; want the caller's own deadline", resp, err)
	}
	close(release)
	resp, err = shared(context.Background(), f, key, fp.srv.URL+"/player_api.php?username=u&password=p&action=get_series", http.Header{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := body(resp); !strings.Contains(got, "late") {
		t.Errorf("the next player was given %q", got)
	}
	if n := fp.count(fp.hits, "/player_api.php?get_series"); n != 1 {
		t.Errorf("the provider was asked %d times, want 1 (the download went on)", n)
	}
}

// A provider that cannot be reached: the player is told so, and nothing is kept.
func TestCovHShareProviderUnreachable(t *testing.T) {
	ln := publicListener(t)
	base := "http://" + ln.Addr().String()
	ln.Close()
	f, srv := cvhShareFront(t, base, "18705")
	r, err := devClient.Get(srv.URL + "/player_api.php?username=tv&password=easy&action=get_series")
	if err != nil {
		t.Fatal(err)
	}
	body(r)
	if r.StatusCode != 502 {
		t.Errorf("status %d, want 502", r.StatusCode)
	}
	req := httptest.NewRequest("GET", "/player_api.php?username=tv&password=easy&action=get_series", nil)
	eventually(t, func() bool { return !cvhShareHeld(shareKey(f, req)) }, "letting the failed download go")
}

// An answer packed in a way that cannot be read (or said to be packed and is not) is refused, not passed on.
func TestCovHSharePackedBadly(t *testing.T) {
	for i, enc := range []string{"gzip", "br"} {
		fp := cvhShareList(t, "get_series", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", enc)
			io.WriteString(w, "this is not packed at all, whatever the header says")
		})
		_, srv := cvhShareFront(t, fp.srv.URL, []string{"18706", "18707"}[i])
		r, err := devClient.Get(srv.URL + "/player_api.php?username=tv&password=easy&action=get_series")
		if err != nil {
			t.Fatal(err)
		}
		if got := body(r); r.StatusCode != 502 || strings.Contains(got, "not packed") {
			t.Errorf("%s: status %d, body %q; want 502 and none of the answer", enc, r.StatusCode, got)
		}
	}
}

// A download that breaks off part way: the player sees a broken answer, and the next one asks the provider again.
func TestCovHShareBrokenOff(t *testing.T) {
	fp := cvhShareList(t, "get_series", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		io.WriteString(w, `[{"name":"a"},`)
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond) // (the player has read what came by now)
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	})
	_, srv := cvhShareFront(t, fp.srv.URL, "18708")
	for i := 1; i <= 2; i++ {
		r, err := devClient.Get(srv.URL + "/player_api.php?username=tv&password=easy&action=get_series")
		if err == nil { // (an answer broken off before its heading is a broken answer too)
			b, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err == nil {
				t.Errorf("ask %d: %d bytes were given as a whole answer (%q), want a broken one", i, len(b), b)
			}
		}
		if n := fp.count(fp.hits, "/player_api.php?get_series"); n != i {
			t.Errorf("ask %d: the provider was asked %d times, want %d (nothing broken is kept)", i, n, i)
		}
	}
}

// A player that leaves while following a download stops waiting at once.
func TestCovHShareReaderLeavesMidDownload(t *testing.T) {
	release := make(chan struct{})
	fp := cvhShareList(t, "get_series", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "abc")
		w.(http.Flusher).Flush()
		<-release
	})
	defer close(release)
	f, _ := cvhShareFront(t, fp.srv.URL, "18709")
	ctx, cancel := context.WithCancel(context.Background())
	resp, err := shared(ctx, f, "cvh leaves", fp.srv.URL+"/player_api.php?username=u&password=p&action=get_series", http.Header{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make([]byte, 3)
	if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != "abc" {
		t.Fatalf("the first part came as %q, %v", got, err)
	}
	time.AfterFunc(100*time.Millisecond, cancel)
	began := time.Now()
	if n, err := resp.Body.Read(got); n != 0 || !errors.Is(err, context.Canceled) || time.Since(began) > 2*time.Second {
		t.Errorf("after leaving: %d bytes, %v, after %v; want its own cancel at once", n, err, time.Since(began))
	}
}

// The proxy part stops while a download nobody reads any more is under way: it is taken off the list at once and
// what it holds is let go when it ends.
func TestCovHShareLetGoWhileDownloading(t *testing.T) {
	release := make(chan struct{})
	fp := cvhShareList(t, "get_series", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "abc")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "def")
	})
	f, _ := cvhShareFront(t, fp.srv.URL, "18710")
	key := "cvh orphan"
	resp, err := shared(context.Background(), f, key, fp.srv.URL+"/player_api.php?username=u&password=p&action=get_series", http.Header{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	shareMu.Lock()
	e := shares[key]
	shareMu.Unlock()
	resp.Body.Close()
	endShares()
	state := func() (freed, done bool, held int) {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.freed, e.done, len(e.data)
	}
	if freed, done, held := state(); cvhShareHeld(key) || freed || done || held != 3 {
		t.Fatalf("while downloading: on the list %v, freed %v, done %v, %d bytes held; want off the list and still filling", cvhShareHeld(key), freed, done, held)
	}
	close(release)
	eventually(t, func() bool { freed, done, held := state(); return freed && done && held == 0 }, "letting the download go once it ended")
}

// An answer past the largest size kept is not taken any further.
func TestCovHShareTooLarge(t *testing.T) {
	e := &shareEntry{size: shareMax, grew: make(chan struct{}), took: make(chan struct{}), readers: map[*shareReader]bool{}}
	if e.write([]byte("x")) || e.size != shareMax || len(e.data) != 0 {
		t.Errorf("a byte past the limit was taken: size %d, %d bytes held", e.size, len(e.data))
	}
}

// With no temporary folder, a large download that nobody reads any more is let go, not read to its end.
func TestCovHSharePassedOnNobodyReads(t *testing.T) {
	t.Setenv("TMPDIR", "/nonexistent/coaxial-cvh-share")
	big := bytes.Repeat([]byte("0123456789abcdef"), 64<<10) // 1 MB
	gaveUp := make(chan bool, 1)
	fp := cvhShareList(t, "get_series", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 40; i++ {
			if _, err := w.Write(big); err != nil {
				gaveUp <- true
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		gaveUp <- false
	})
	f, _ := cvhShareFront(t, fp.srv.URL, "18711")
	key := "cvh nobody reads"
	resp, err := shared(context.Background(), f, key, fp.srv.URL+"/player_api.php?username=u&password=p&action=get_series", http.Header{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	shareMu.Lock()
	e := shares[key]
	shareMu.Unlock()
	eventually(t, func() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.pass }, "passing the large answer on")
	resp.Body.Close()
	select {
	case gave := <-gaveUp:
		if !gave {
			t.Errorf("the provider sent all 40 MB with nobody reading")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the download was neither ended nor finished")
	}
	eventually(t, func() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.done && !e.whole && e.freed }, "letting the download go")
	if cvhShareHeld(key) {
		t.Errorf("the download nobody could be given was kept")
	}
}

// cvhFillShm leaves about free bytes in /dev/shm (a small disk in memory) and points the temporary folder there.
func cvhFillShm(t *testing.T, free int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/dev/shm", &st); err != nil {
		t.Skip("no /dev/shm here")
	}
	have := int64(st.Bavail) * int64(st.Bsize)
	if have > 256<<20 || have < free+(1<<20) {
		t.Skipf("/dev/shm has %d MB free: not a small disk to fill", have>>20)
	}
	fill, err := os.CreateTemp("/dev/shm", "cvh-fill-*")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { fill.Close(); os.Remove(fill.Name()) })
	chunk := make([]byte, 1<<20)
	for left := have - free; left > 0; {
		n, err := fill.Write(chunk[:min(int64(len(chunk)), left)])
		left -= int64(n)
		if err != nil {
			break
		}
	}
	t.Setenv("TMPDIR", "/dev/shm")
}

// A full disk: the file for a large answer can be made but not written (at once, or once it has grown). Every
// player is still given the whole answer, and the next one asks the provider again.
func TestCovHShareFullDisk(t *testing.T) {
	for i, free := range []int64{1 << 20, 7 << 20} {
		t.Run(map[int]string{0: "at once", 1: "later"}[i], func(t *testing.T) {
			cvhFillShm(t, free)
			big := bytes.Repeat([]byte(`{"name":"x","stream_icon":"http://img.example/a.png"},`), 240000) // (about 13 MB)
			fp := cvhShareList(t, "get_vod_streams", func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte("["))
				w.Write(big)
				w.Write([]byte(`{}]`))
			})
			_, srv := cvhShareFront(t, fp.srv.URL, []string{"18712", "18713"}[i])
			for ask := 1; ask <= 2; ask++ {
				r, err := devClient.Get(srv.URL + "/player_api.php?username=tv&password=easy&action=get_vod_streams")
				if err != nil {
					t.Fatal(err)
				}
				b, err := io.ReadAll(r.Body)
				r.Body.Close()
				if g := string(b); err != nil || len(g) < len(big) || !strings.HasSuffix(g, "{}]") || strings.Count(g, "/__cdn/http/img.example/a.png") != 240000 {
					t.Errorf("ask %d: %d bytes of the large list (%v), want all of it", ask, len(g), err)
				}
				if n := fp.count(fp.hits, "/player_api.php?get_vod_streams"); n != ask {
					t.Errorf("ask %d: the provider was asked %d times, want %d (no copy could be kept)", ask, n, ask)
				}
			}
		})
	}
}
