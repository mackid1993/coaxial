package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cvgSettings(t *testing.T) *settings {
	t.Helper()
	s := &settings{}
	if err := s.parse([]byte(`{"player":{"user":"tv","password":"pw"},"providers":[{"name":"One","url":"http://198.51.100.7","user":"u","password":"p","port":8101,"connections":1,"live_tv":"ts"}],"ui":{"port":8195},"vpn":{"service_provider":"fakevpn","type":"wireguard"}}`)); err != nil {
		t.Fatal(err)
	}
	if errs := s.validate(); len(errs) != 0 {
		t.Fatalf("the starting settings are refused: %v", errs)
	}
	return s
}

func cvgHas(errs []fieldError, field, part string) bool {
	for _, e := range errs {
		if e.Field == field && strings.Contains(e.Message, part) {
			return true
		}
	}
	return false
}

// A settings file written by hand: a port given as null, VPN values given as null, true, false or a number.
func TestCovGSettingsParseForms(t *testing.T) {
	t.Setenv("COAXIAL_UI_PORT", "")
	s := &settings{}
	err := s.parse([]byte(`{"ui":{"port":null},"vpn":{"a":null,"b":true,"c":false,"n":7,"note_set":true,"extra":{"X":true,"Y":null,"Z":"z"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.UI.Port != "8195" {
		t.Errorf("a port of null: %q, want the default 8195", s.UI.Port)
	}
	if v, set := s.VPN.Vars["a"]; v != "" || !set {
		t.Errorf("a value of null: %q (set %v), want it empty and kept", v, set)
	}
	if s.VPN.Vars["b"] != "on" || s.VPN.Vars["c"] != "off" || s.VPN.Vars["n"] != "7" {
		t.Errorf("true, false and 7 were read as %q, %q and %q", s.VPN.Vars["b"], s.VPN.Vars["c"], s.VPN.Vars["n"])
	}
	if _, set := s.VPN.Vars["note_set"]; set {
		t.Errorf("the page's own note (note_set) was read as a setting")
	}
	if s.VPN.Extra["X"] != "on" || s.VPN.Extra["Y"] != "" || s.VPN.Extra["Z"] != "z" || len(s.VPN.Extra) != 3 {
		t.Errorf("extra: %v", s.VPN.Extra)
	}
	if err := s.parse([]byte(`{"vpn":{"extra":null}}`)); err != nil || len(s.VPN.Extra) != 0 {
		t.Errorf("extra given as null: %v, %v", err, s.VPN.Extra)
	}
	for text, want := range map[string]string{
		`{"vpn":"x"}`:                     "",
		`{"vpn":{"a":[1]}}`:               "vpn.a must be a single value",
		`{"vpn":{"extra":5}}`:             "vpn.extra must be a list of names and values",
		`{"vpn":{"extra":{"A":{"b":1}}}}`: "vpn.extra.A must be a single value",
		`{not json`:                       "",
	} {
		err := (&settings{}).parse([]byte(text))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want an error with %q", text, err, want)
		}
	}
}

// What validate refuses, each with the field it is about.
func TestCovGSettingsValidateRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		change      func(s *settings)
		field, part string
	}{
		"a page port that is no number": {func(s *settings) { s.UI.Port = "abc" }, "ui.port", "port must be a number from 1 to 65535"},
		"a username over two lines":     {func(s *settings) { s.Providers[0].User = "a\nb" }, "providers[0].user", "broken over two lines"},
		"a VPN name with =":             {func(s *settings) { s.VPN.Vars["a=b"] = "x" }, "vpn.a=b", "not a setting's name"},
		"a VPN value with a zero byte":  {func(s *settings) { s.VPN.Vars["k"] = "a\x00b" }, "vpn.k", "cannot be a variable's value"},
		"an OpenVPN option that runs":   {func(s *settings) { s.VPN.Vars["openvpn_flags"] = "--verb 3 --up /tmp/x" }, "vpn.openvpn_flags", "does not pass on OpenVPN options that run programs"},
	} {
		s := cvgSettings(t)
		c.change(s)
		if errs := s.validate(); len(errs) != 1 || !cvgHas(errs, c.field, c.part) {
			t.Errorf("%s: got %v, want one refusal for %s with %q", name, errs, c.field, c.part)
		}
	}
}

// With no saved settings nothing is kept or explained; a password typed in is never replaced by the saved one.
func TestCovGSettingsKeepSecretsEdges(t *testing.T) {
	s := cvgSettings(t)
	s.Player.Password, s.Providers[0].Password = "", ""
	s.keepSecrets(nil)
	if s.Player.Password != "" || s.Providers[0].Password != "" {
		t.Errorf("with nothing saved, passwords appeared: %q, %q", s.Player.Password, s.Providers[0].Password)
	}
	errs := []fieldError{{"providers[0].password", "a provider needs an address, a port, a username and a password"}}
	s.whyNoPassword(nil, errs)
	if !strings.Contains(errs[0].Message, "a provider needs") {
		t.Errorf("with nothing saved, the message was changed: %q", errs[0].Message)
	}

	old := cvgSettings(t)
	old.Providers[0].Password = "saved"
	old.Providers = append(old.Providers, old.Providers[0])
	old.Providers[1].Name, old.Providers[1].URL, old.Providers[1].Password = "Two", "http://198.51.100.8", "saved-two"
	now := cvgSettings(t)
	now.Providers[0].Password = "typed"
	now.Providers = append(now.Providers, now.Providers[0])
	now.Providers[1].Name, now.Providers[1].URL, now.Providers[1].Password = "Two", "http://198.51.100.8", ""
	now.keepSecrets(old)
	if now.Providers[0].Password != "typed" {
		t.Errorf("a password typed in became %q", now.Providers[0].Password)
	}
	if now.Providers[1].Password != "saved-two" {
		t.Errorf("a password left empty became %q, want the saved one", now.Providers[1].Password)
	}
}

// A settings file that is missing or damaged is an error, never empty settings; a save that cannot be written
// leaves the file as it was and nothing beside it.
func TestCovGSettingsLoadAndSaveFail(t *testing.T) {
	dir := t.TempDir()
	if s, err := loadSettings(filepath.Join(dir, "none.json")); s != nil || !os.IsNotExist(err) {
		t.Errorf("a missing file: %v, %v", s, err)
	}
	file := filepath.Join(dir, "settings.json")
	os.WriteFile(file, []byte(`{"player":`), 0o600)
	if s, err := loadSettings(file); s != nil || err == nil {
		t.Errorf("a damaged file: %v, %v", s, err)
	}
	s := cvgSettings(t)
	if err := s.save(file); err != nil {
		t.Fatal(err)
	}
	good, _ := os.ReadFile(file)
	back, err := loadSettings(file)
	if err != nil || back.Providers[0].Password != "p" || back.Player.User != "tv" {
		t.Fatalf("what was saved does not load: %v, %v", back, err)
	}
	s.Providers[0].OldCatchUp = make(chan int) // (cannot be written as JSON)
	if err := s.save(file); err == nil {
		t.Errorf("settings that cannot be written were saved")
	}
	s = cvgSettings(t)
	if err := s.save(filepath.Join(dir, "no-such-folder", "settings.json")); err == nil {
		t.Errorf("a save into a folder that does not exist gave no error")
	}
	if now, _ := os.ReadFile(file); string(now) != string(good) {
		t.Errorf("a failed save changed the file")
	}
	if all, _ := os.ReadDir(dir); len(all) != 1 {
		t.Errorf("a failed save left %d files in the folder, want the settings file alone", len(all))
	}
}
