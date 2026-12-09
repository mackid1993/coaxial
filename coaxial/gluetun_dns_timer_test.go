package main

import (
	"strings"
	"testing"
)

// startedWith: what gluetun is started with for these settings: its image's defaults (given here as its
// Dockerfile has them), then Coaxial's own and the settings' over them.
func startedWith(t *testing.T, s *settings) map[string]string {
	t.Helper()
	l := &launcher{dir: t.TempDir()}
	env, _, _ := l.gluetunEnv(s)
	defaults := []string{"DNS_UPDATE_PERIOD=24h", "BLOCK_MALICIOUS=on", "HEALTH_RESTART_VPN=on", "UPDATER_PERIOD=0"}
	got := map[string]string{}
	for _, kv := range programEnv(defaults, env, "") {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	return got
}

// Rule 1, and a default nobody chose (incident 3). gluetun's image sets DNS_UPDATE_PERIOD=24h: every 24 hours
// after it started, gluetun downloads its DNS block lists through the tunnel, whatever plays, and nothing in
// Coaxial's log shows it. gluetun was started with that default. Now the timer is off (0), as its server-list
// updater is; the lists are still fetched once when gluetun starts its name server. A value the user sets
// still wins, and nothing else gluetun is handed changes.
func TestGluetunBlockListTimerIsOff(t *testing.T) {
	s := &settings{}
	if err := s.parse([]byte(sampleSettings)); err != nil {
		t.Fatal(err)
	}
	got := startedWith(t, s)
	if got["DNS_UPDATE_PERIOD"] != "0" {
		t.Errorf("gluetun is started with DNS_UPDATE_PERIOD=%s: it downloads its block lists through the tunnel on that timer, playing or not", got["DNS_UPDATE_PERIOD"])
	}
	for k, want := range map[string]string{"HEALTH_RESTART_VPN": "on", "BLOCK_MALICIOUS": "on", "UPDATER_PERIOD": "0"} {
		if got[k] != want {
			t.Errorf("gluetun is started with %s=%s, not %s as before", k, got[k], want)
		}
	}
	// Set by the user under vpn.extra, or as a setting of its own under vpn: theirs is used.
	s.VPN.Extra["DNS_UPDATE_PERIOD"] = "12h"
	if got := startedWith(t, s)["DNS_UPDATE_PERIOD"]; got != "12h" {
		t.Errorf("DNS_UPDATE_PERIOD=12h under vpn.extra, and gluetun is started with %s", got)
	}
	delete(s.VPN.Extra, "DNS_UPDATE_PERIOD")
	s.VPN.Vars["dns_update_period"] = "6h"
	if got := startedWith(t, s)["DNS_UPDATE_PERIOD"]; got != "6h" {
		t.Errorf("dns_update_period 6h under vpn, and gluetun is started with %s", got)
	}
}
