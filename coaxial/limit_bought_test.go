package main

import (
	"strings"
	"testing"
)

// Two meanings of the connections typed in, kept apart. "The account allows N" is the user's fact about the
// account (f.bought) and holds whatever stay_under_limit says; "Coaxial keeps the account under N" is the
// option (f.limit(), 0 when it is off). The refusal's wording needs the second.

// The refusal for the limit names a number only while Coaxial keeps the account under it: with stay_under_limit
// off, the number typed in is still there but nothing was refused for it (a wait for a cut stream ran out), so
// the words must not say "All 2 connections ... are in use".
func TestRefusalNamesTheNumberOnlyWhileTheLimitIsKept(t *testing.T) {
	for _, c := range []struct {
		name     string
		bought   int
		on       bool
		want, no string
	}{
		{"two, kept", 2, true, "All 2 connections your provider allows are in use", "has not closed"},
		{"one, kept", 1, true, "The one connection your provider allows is in use", "has not closed"},
		{"two, stay_under_limit off", 2, false, "has not closed", "All 2"},
		{"one, stay_under_limit off", 1, false, "has not closed", "The one connection"},
		{"none, kept", 0, true, "has not closed", "All 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &front{name: "P", base: "http://198.51.100.21:80", bought: c.bought, limitOn: c.on}
			r := f.refusal("192.0.2.41", what{"vod", "9"}, "limit")
			if r == nil || !strings.Contains(string(r.text), c.want) || strings.Contains(string(r.text), c.no) {
				t.Errorf("the refusal reads %q, want it to say %q and not %q", r.text, c.want, c.no)
			}
		})
	}
}
