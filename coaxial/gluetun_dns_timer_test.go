package main

import (
	"os"
	"slices"
	"sort"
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
	for k, want := range map[string]string{"BLOCK_MALICIOUS": "off", "UPDATER_PERIOD": "0"} { // (block lists off: gluetunEnv)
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

// Rule 1, and another default nobody chose. gluetun's image sets HEALTH_RESTART_VPN=on: when one of gluetun's
// own checks of the tunnel fails, it stops and starts the tunnel, whatever plays. gluetun was started with that
// default. Now it is handed off: it still checks and reports, and Coaxial starts a dead tunnel again itself,
// only when no video moves (vpnmend.go). A value the user sets still wins, and of everything else gluetun is
// handed, Coaxial changes only what it changed before.
func TestGluetunDoesNotRestartTheTunnelByItself(t *testing.T) {
	s := &settings{}
	if err := s.parse([]byte(sampleSettings)); err != nil {
		t.Fatal(err)
	}
	got := startedWith(t, s)
	if got["HEALTH_RESTART_VPN"] != "off" {
		t.Errorf("gluetun is started with HEALTH_RESTART_VPN=%s: it restarts the tunnel when its own check fails, playing or not", got["HEALTH_RESTART_VPN"])
	}
	// What Coaxial itself sets or changes: everything gluetun is handed that is not this container's
	// environment, not the settings' and not left at the image's default.
	defaults := map[string]string{"DNS_UPDATE_PERIOD": "24h", "BLOCK_MALICIOUS": "on", "HEALTH_RESTART_VPN": "on", "UPDATER_PERIOD": "0"}
	theirs := s.vpnEnv()
	var own []string
	for k, v := range got {
		_, inEnv := os.LookupEnv(k)
		if _, set := theirs[k]; !set && !inEnv && defaults[k] != v {
			own = append(own, k)
		}
	}
	sort.Strings(own)
	if want := []string{"BLOCK_ADS", "BLOCK_MALICIOUS", "BLOCK_SURVEILLANCE", "BORINGPOLL_GLUETUNCOM", "DNS_UPDATE_PERIOD", "HEALTH_ICMP_TARGET_IPS", "HEALTH_RESTART_VPN", "HEALTH_SMALL_CHECK_TYPE",
		"HEALTH_TARGET_ADDRESSES", "HTTPPROXY", "HTTP_CONTROL_SERVER_ADDRESS", "SHADOWSOCKS", "STORAGE_SERVERS_DIRECTORY_PATH", "VERSION_INFORMATION",
		"VPN_PORT_FORWARDING", "WIREGUARD_MTU", "WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL"}; !slices.Equal(own, want) {
		t.Errorf("Coaxial sets %v of its own for gluetun; want %v and nothing else", own, want)
	}
	// Set by the user under vpn.extra, or as a setting of its own under vpn: theirs is used, and Coaxial then
	// leaves the restarting to gluetun (restartsItself).
	env := func() []string {
		var out []string
		for k, v := range startedWith(t, s) {
			out = append(out, k+"="+v)
		}
		return out
	}
	if restartsItself(env()) {
		t.Errorf("handed HEALTH_RESTART_VPN=off, gluetun is taken to restart the tunnel itself")
	}
	s.VPN.Extra["HEALTH_RESTART_VPN"] = "on"
	if got := startedWith(t, s)["HEALTH_RESTART_VPN"]; got != "on" || !restartsItself(env()) {
		t.Errorf("HEALTH_RESTART_VPN=on under vpn.extra: gluetun is started with %s, and taken to restart itself: %v", got, restartsItself(env()))
	}
	delete(s.VPN.Extra, "HEALTH_RESTART_VPN")
	s.VPN.Vars["health_restart_vpn"] = "yes"
	if got := startedWith(t, s)["HEALTH_RESTART_VPN"]; got != "yes" || !restartsItself(env()) {
		t.Errorf("health_restart_vpn yes under vpn: gluetun is started with %s, and taken to restart itself: %v", got, restartsItself(env()))
	}
	// gluetun's own words for off, and a start with no such variable at all (gluetun's default is on).
	for value, itself := range map[string]bool{"off": false, "OFF": false, "no": false, "false": false, "disabled": false, "0": false, "on": true, "yes": true, "true": true, "enabled": true, "1": true} {
		if got := restartsItself([]string{"A=b", "HEALTH_RESTART_VPN=" + value}); got != itself {
			t.Errorf("HEALTH_RESTART_VPN=%s: gluetun restarts by itself %v, want %v", value, got, itself)
		}
	}
	if !restartsItself([]string{"A=b"}) {
		t.Errorf("with no HEALTH_RESTART_VPN handed over, gluetun's own default (on) is not assumed")
	}
}
