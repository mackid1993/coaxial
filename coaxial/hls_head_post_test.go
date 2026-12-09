package main

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A HEAD or a POST for a live channel's MPEG-TS address is answered without asking the provider: either would
// cost the account a connection. The same look at the channel's HLS address was passed on: the channel was opened
// at the provider as HLS, a second stream of a channel the device was playing as MPEG-TS, and with "One
// connection per channel" on the device's own MPEG-TS stream was ended to make room for it. It is answered here
// now, like the MPEG-TS address: a HEAD with 200, any other method with 400, the provider asked nothing, and the
// stream that is playing left alone.
func TestHEADOfLivePlaylistAsksNothing(t *testing.T) {
	var opens atomic.Int32
	prov := newFakeProv(t, true, func(_ *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/live/realU/realP/") && strings.HasSuffix(r.URL.Path, ".m3u8") {
			opens.Add(1) // (every ask here opens a session)
			http.Redirect(w, r, "/hlsr/tok"+channelID(r.URL.Path)+"/index.m3u8", 302)
			return true
		}
		return false
	})
	const dev = "192.0.2.103"
	for _, one := range []bool{false, true} {
		_, base := limFront(t, prov, "ts", "5", advanced{OnePerChannel: one})
		for method, want := range map[string]int{"HEAD": 200, "POST": 400} {
			channel := map[string]string{"HEAD": "21", "POST": "22"}[method] // (a channel of its own each time)
			if one {
				channel = map[string]string{"HEAD": "23", "POST": "24"}[method]
			}
			view := ask(t, base, dev, "/live/tv/easy/"+channel+".ts")
			if view.StatusCode != 200 {
				t.Fatalf("the channel as MPEG-TS: %d", view.StatusCode)
			}
			d := drain(view)
			before := opens.Load()
			req, _ := http.NewRequest(method, base+"/live/tv/easy/"+channel+".m3u8", nil)
			req.Header.Set("X-Dev", dev)
			resp, err := devClient.Do(req)
			if err != nil {
				t.Fatalf("%s of the channel's HLS address: %v", method, err)
			}
			resp.Body.Close()
			ended := false
			select {
			case <-d.done:
				ended = true
			case <-time.After(400 * time.Millisecond):
			}
			if n := opens.Load() - before; n != 0 || ended || resp.StatusCode != want {
				t.Errorf("one connection per channel %v: a %s of the channel's HLS address was answered %d (want %d); the provider was asked for the channel as HLS %d times (want 0); the device's own MPEG-TS stream of the channel ended: %v (want false)",
					one, method, resp.StatusCode, want, n, ended)
			}
			d.close()
			<-d.done
			eventually(t, func() bool { // (the channel is let go before the next one is asked for)
				mu.Lock()
				defer mu.Unlock()
				for _, ch := range channels {
					if ch.id == channel && !ch.done {
						return false
					}
				}
				return true
			}, "channel "+channel+" closing")
		}
	}
}
