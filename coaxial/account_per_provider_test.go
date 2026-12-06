package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Coaxial started while a channel of one provider played. The account of the OTHER provider, which nothing was
// playing on, was never read ("no login while anything plays"), so the page showed it down until its channel
// names were fetched by hand. Each provider's account is read unless something of THAT provider plays.
func TestAccountReadWaitsOnlyForItsOwnProvider(t *testing.T) {
	var hitsA, hitsB atomic.Int32
	serve := func(n *atomic.Int32) *httptest.Server {
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"user_info":{"auth":1,"status":"Active"}}`)
		}))
		s.Listener = publicListener(t)
		s.Start()
		return s
	}
	a, b := serve(&hitsA), serve(&hitsB)
	defer a.Close()
	defer b.Close()
	const portA, portB = "18791", "18792"
	pl := player{User: "tv", Password: "easy"}
	ch := &channel{key: "/ts " + a.URL + " acct 1", provider: a.URL,
		readers: map[*reader]bool{{kind: "MPEG-TS", who: "192.0.2.7", port: portA, id: "1"}: true}}
	mu.Lock()
	keptChannels, keptRows, keptFilms := channels, hlsRows, films
	channels, hlsRows, films = map[string]*channel{ch.key: ch}, map[string]*hlsRow{}, map[string]*film{}
	fronts[portA] = newFront(provider{Name: "A", URL: a.URL, User: "u", Password: "p", Port: portA, LiveTV: "ts"}, pl)
	fronts[portB] = newFront(provider{Name: "B", URL: b.URL, User: "u", Password: "p", Port: portB, LiveTV: "ts"}, pl)
	delete(accounts, portA)
	delete(accounts, portB)
	delete(lastPlayedOn, portA)
	delete(lastPlayedOn, portB)
	mu.Unlock()
	defer func() {
		mu.Lock()
		for _, p := range []string{portA, portB} {
			delete(fronts, p)
			delete(accounts, p)
			delete(lastPlayedOn, p)
		}
		channels, hlsRows, films = keptChannels, keptRows, keptFilms
		mu.Unlock()
	}()
	gotB := account(portB, 3*time.Second)
	if hitsB.Load() != 1 || gotB == nil || gotB["answer"] != 200 {
		t.Errorf("a channel of provider A plays and provider B's account was not read (%d reads, %v)", hitsB.Load(), gotB)
	}
	account(portA, 500*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	if n := hitsA.Load(); n != 0 {
		t.Errorf("a channel of provider A plays and A was logged in to %d time(s)", n)
	}
}
