package main

import "testing"

// sampleAsRun: the settings of the sample file Coaxial writes at a first start, as someone who copied it to
// settings.json runs them: never saved from the page, so no advanced option is written in it.
func sampleAsRun(t *testing.T) *settings {
	t.Helper()
	s := &settings{}
	if err := s.parse([]byte(sampleSettings)); err != nil {
		t.Fatal(err)
	}
	if errs := s.validate(); len(errs) > 0 {
		t.Fatalf("the sample settings are refused: %v", errs)
	}
	return s
}

// The first save from the page on a settings file the page has not written before (the sample copied to
// settings.json, a file written by hand, one from before an advanced option existed). The page shows each
// advanced number left out as its default and sends that default back; the proxy part was started with the
// number left out, the two were compared as written, and the proxy part was started again: every stream on
// every provider was cut by a save that changed nothing, or only the log detail. TestSaveUnchangedRestartsNothing
// starts from settings the page wrote, where the numbers are already there.
func TestFirstSaveThatChangesNothingRestartsNothing(t *testing.T) {
	_, code, got := put(t, sampleAsRun(t), nil)
	if code != 200 {
		t.Fatalf("saved unchanged: %d %v", code, got)
	}
	if r, _ := got["restarting"].(map[string]any); r["proxy"] != false || r["vpn"] != false {
		t.Errorf("nothing was changed on the page and the save restarts %v", r)
	}
	// The same with only the log detail changed, which never restarts anything.
	defer setLogLevel(currentLogLevel())
	_, code, got = put(t, sampleAsRun(t), func(m map[string]any) { m["ui"].(map[string]any)["log_level"] = "quiet" })
	if r, _ := got["restarting"].(map[string]any); code != 200 || r["proxy"] != false || r["vpn"] != false {
		t.Errorf("only the log detail was changed and the save restarts %v (%d)", r, code)
	}
	// Control: a number that is really changed still starts the proxy part again.
	_, code, got = put(t, sampleAsRun(t), func(m map[string]any) {
		p := m["providers"].([]any)[0].(map[string]any)
		a := p["advanced"].(advanced)
		a.SlowMovies, a.MovieMbps = true, "50"
		p["advanced"] = a
	})
	if r, _ := got["restarting"].(map[string]any); code != 200 || r["proxy"] != true {
		t.Errorf("control: an advanced option was changed and the save restarts %v (%d)", r, code)
	}
}
