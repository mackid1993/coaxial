package main

import (
	"errors"
	"testing"
)

// Coaxial restarted while a channel played, so neither account was read (no login while anything plays, on any
// provider). Then a movie played on one provider: no live channel open, and both providers were shown "Down"
// while one was serving the movie through Coaxial and the other answered the channel-name fetch. A provider
// whose answers through Coaxial are good is up; one whose last answer was bad is not; and one heard from too
// long ago falls back to the account read.
func TestProviderServingWithoutAChannelIsUp(t *testing.T) {
	const name = "upfix-prov"
	defer func() {
		answersMu.Lock()
		delete(lastGood, name)
		delete(lastBad, name)
		answersMu.Unlock()
	}()
	if serving(name) {
		t.Fatal("a provider never heard from counts as serving")
	}
	a := &askLog{kind: "media", provider: name}
	a.answered(302, 0) // a movie: the provider sends the player on to its storage server
	if !serving(name) {
		t.Fatal("a 302 for a movie does not count as the provider serving")
	}
	a.answered(206, 0)
	if !serving(name) {
		t.Fatal("a 206 from the storage server does not count")
	}
	a.answered(404, 0) // (one missing item says nothing about the provider)
	if !serving(name) {
		t.Fatal("a 404 for one item made the provider count as not serving")
	}
	a.answered(503, 0)
	if serving(name) {
		t.Fatal("a provider whose last answer was 503 still counts as serving")
	}
	a.answered(200, 0)
	a.failed(errors.New("dial tcp: connection refused"), false, 0)
	if serving(name) {
		t.Fatal("a provider that stopped answering still counts as serving")
	}
	a.answered(200, 0)
	if !serving(name) {
		t.Fatal("a good answer after a bad one does not count again")
	}
	answersMu.Lock()
	lastGood[name] = mono() - accountEvery - 1
	answersMu.Unlock()
	if serving(name) {
		t.Fatal("a provider last heard from more than half an hour ago still counts as serving")
	}
	if k := apiKind("&action=get_live_streams"); k == apiKind("") {
		t.Errorf("the channel-name fetch is logged as the account read: %q", k)
	}
}
