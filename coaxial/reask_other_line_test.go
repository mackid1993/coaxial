package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The same login written in twice is one account, and a channel is one connection on it whichever port its
// readers came in by: the second device joins the channel, and the provider is not asked for the same stream a
// second time (it would end the first).
func TestSameLoginOnTwoPortsIsOneChannel(t *testing.T) {
	fp := newFakeProv(t, false, nil)
	_, baseA := limFront(t, fp, "ts", "1", advanced{})
	fB := newFront(provider{Name: "Again", URL: fp.srv.URL, User: "realU", Password: "realP", Port: "18602", LiveTV: "ts",
		Connections: "1"}, player{User: "tv", Password: "easy"})
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = r.Header.Get("X-Dev") + ":5000"
		fB.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { srvB.CloseClientConnections(); srvB.Close() })
	a := ask(t, baseA, "192.0.2.1", "/live/tv/easy/12.ts")
	if a.StatusCode != 200 {
		t.Fatalf("the first device: %d", a.StatusCode)
	}
	defer a.Body.Close()
	b := ask(t, srvB.URL, "192.0.2.2", "/live/tv/easy/12.ts")
	if b.StatusCode != 200 {
		t.Fatalf("the second device, by the other port: %d %q", b.StatusCode, body(b))
	}
	defer b.Body.Close()
	if asked, most := fp.count(fp.hits, "/live/realU/realP/12.ts"), fp.count(fp.most, "ch12"); asked != 1 || most != 1 {
		t.Errorf("the provider was asked for the channel %d time(s) and had %d connection(s) for it at once, want 1 and 1", asked, most)
	}
}
