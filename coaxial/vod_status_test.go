package main

import (
	"bytes"
	"net/http"
	"testing"
)

// A movie or an episode played through Coaxial is on the status page: which device, which provider, the item's
// number, how long and how much, and its provider counts as up while it serves it.
func TestFilmIsOnTheStatusPage(t *testing.T) {
	film := bytes.Repeat([]byte{0x47, 1, 2, 3}, 1<<18) // 1 MB
	prov := newFakeProv(t, true, func(fp *fakeProv, w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/series/realU/realP/1736452.mkv" {
			w.Header().Set("Content-Type", "video/x-matroska")
			w.Write(film)
			return true
		}
		return false
	})
	f, base := limFront(t, prov, "ts", "", advanced{})
	mu.Lock()
	fronts[f.port] = f // (the provider as the status page lists it)
	keptWhere, keptPing := keptValues["where"], keptValues["ping"]
	keptValues["where"] = &keptValue{at: mono(), value: map[string]any{"ip": "192.0.2.1"}}
	keptValues["ping"] = &keptValue{at: mono(), value: 20.0}
	mu.Unlock()
	defer func() {
		mu.Lock()
		keptValues["where"], keptValues["ping"] = keptWhere, keptPing
		delete(films, "192.0.2.95")
		delete(fronts, f.port)
		delete(accounts, f.port)
		mu.Unlock()
	}()
	if status, _, got := fxcGet(t, base, "192.0.2.95", "/series/tv/easy/1736452.mkv"); status != 200 || len(got) != len(film) {
		t.Fatalf("the episode was answered %d, %d bytes", status, len(got))
	}
	d := statusData()
	var row map[string]any
	for _, p := range d["playing"].([]any) {
		if m := p.(map[string]any); m["device"] == "192.0.2.95" {
			row = m
		}
	}
	if row == nil {
		t.Fatalf("an episode just played and the status page lists nothing for its device: %v", d["playing"])
	}
	if row["format"] != "VOD" || row["channel_name"] != "Episode" || row["channel_id"] != "1736452" || row["provider"] != f.name {
		t.Errorf("the episode's row: %v; want VOD, Episode, 1736452, %s", row, f.name)
	}
	if mb, _ := row["mb_sent"].(float64); mb < 0.9 {
		t.Errorf("the row says %v MB sent; 1 MB was", row["mb_sent"])
	}
	for _, p := range d["providers"].([]any) {
		if m := p.(map[string]any); m["name"] == f.name && m["up"] != true {
			t.Errorf("the provider served the episode a moment ago and is shown down")
		}
	}
}
