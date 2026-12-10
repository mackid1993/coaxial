package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gluetunImage: the variables below as gluetun's own image sets them (its Dockerfile at v3.41.3; WIREGUARD_MTU
// as master leaves it, empty).
var gluetunImage = []string{
	"WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL=0", "WIREGUARD_MTU=", "VERSION_INFORMATION=on",
	"HEALTH_TARGET_ADDRESSES=cloudflare.com:443,github.com:443", "HEALTH_ICMP_TARGET_IPS=1.1.1.1,8.8.8.8",
	"HEALTH_SMALL_CHECK_TYPE=icmp", "HEALTH_RESTART_VPN=on", "HTTPPROXY=", "SHADOWSOCKS=off", "VPN_PORT_FORWARDING=off",
	"PUBLICIP_ENABLED=on", "BLOCK_MALICIOUS=on", "BLOCK_ADS=off", "BLOCK_SURVEILLANCE=off", "DNS_UPDATE_PERIOD=24h",
	"UPDATER_PERIOD=0",
}

// startedOver: what gluetun runs with for these settings, its image's defaults under Coaxial's and the settings'.
func startedOver(t *testing.T, s *settings) map[string]string {
	t.Helper()
	env, _, _ := (&launcher{dir: "/config"}).gluetunEnv(s)
	got := map[string]string{}
	for _, kv := range programEnv(gluetunImage, env, "") {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	return got
}

// quietEnv: what Coaxial hands gluetun so that it sends as little as it can through the tunnel by itself.
var quietEnv = map[string]string{
	"VERSION_INFORMATION":     "off",        // no look-up at api.github.com at the first tunnel-up
	"HEALTH_SMALL_CHECK_TYPE": "icmp",       // a ping, not name look-ups
	"HEALTH_ICMP_TARGET_IPS":  "1.1.1.1",    // one address, not two
	"HEALTH_TARGET_ADDRESSES": "1.1.1.1:53", // a bare connection: no name look-up, no TLS handshake
	"HTTPPROXY":               "off",
	"SHADOWSOCKS":             "off",
	"VPN_PORT_FORWARDING":     "off",
	"BORINGPOLL_GLUETUNCOM":   "off",
}

// Rule 1. gluetun's image has it look up its newest version at api.github.com, check its health against two
// names on 443 (two name look-ups and two TLS handshakes every 5 minutes) and ping two addresses. Coaxial hands
// it the smallest of each, a WireGuard keepalive (none in the image), and keeps what it set before. Each can
// still be set under vpn.extra, which wins; one set in the container's own environment is replaced, as
// HEALTH_RESTART_VPN already was. PUBLICIP_ENABLED is left alone: the status page reads gluetun's record of it.
func TestGluetunSendsLittleThroughTheTunnel(t *testing.T) {
	s := &settings{}
	if err := s.parse([]byte(sampleSettings)); err != nil {
		t.Fatal(err)
	}
	got := startedOver(t, s)
	want := map[string]string{"WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL": "25s",
		// as before
		"HEALTH_RESTART_VPN": "off", "WIREGUARD_MTU": "1320", "DNS_UPDATE_PERIOD": "0", "UPDATER_PERIOD": "0",
		"PUBLICIP_ENABLED": "on", "BLOCK_MALICIOUS": "off", "BLOCK_ADS": "off", "BLOCK_SURVEILLANCE": "off"}
	for k, v := range quietEnv {
		want[k] = v
	}
	// A WireGuard VPN (the sample's): gluetun's checks stay inside the container (TestGluetunChecksStayInsideForWireGuard).
	if isWireGuard([]string{"VPN_TYPE=" + s.vpnEnv()["VPN_TYPE"]}) {
		want["HEALTH_ICMP_TARGET_IPS"], want["HEALTH_TARGET_ADDRESSES"] = "127.0.0.1", "127.0.0.1:8000"
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("gluetun is started with %s=%q, want %q", k, got[k], v)
		}
	}
	for k := range want {
		if k == "UPDATER_PERIOD" || k == "PUBLICIP_ENABLED" || strings.HasPrefix(k, "BLOCK_") || k == "HEALTH_RESTART_VPN" || k == "WIREGUARD_MTU" || k == "DNS_UPDATE_PERIOD" {
			continue
		}
		s.VPN.Extra[k] = "theirs"
		if v := startedOver(t, s)[k]; v != "theirs" {
			t.Errorf("%s=theirs under vpn.extra, and gluetun is started with %s=%q", k, k, v)
		}
		delete(s.VPN.Extra, k)
	}
	s.VPN.Vars["health_target_addresses"] = "192.0.2.1:443"
	if v := startedOver(t, s)["HEALTH_TARGET_ADDRESSES"]; v != "192.0.2.1:443" {
		t.Errorf("health_target_addresses under vpn, and gluetun is started with %q", v)
	}
	delete(s.VPN.Vars, "health_target_addresses")
	t.Setenv("VPN_PORT_FORWARDING", "on")
	if v := startedOver(t, s)["VPN_PORT_FORWARDING"]; v != "off" {
		t.Errorf("VPN_PORT_FORWARDING=on in the container's environment, and gluetun is started with %q, not Coaxial's off", v)
	}
}

// The keepalive is WireGuard's: an OpenVPN start (named, or not named at all: gluetun's own default is OpenVPN)
// is handed everything else the same, and no keepalive.
func TestGluetunKeepaliveOnlyForWireGuard(t *testing.T) {
	parse := func(vpn string) *settings {
		s := &settings{}
		if err := s.parse([]byte(`{"vpn":{"service_provider":"custom"` + vpn + `}}`)); err != nil {
			t.Fatal(err)
		}
		return s
	}
	wg := startedOver(t, parse(`,"type":"WireGuard"`))
	if wg["WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL"] != "25s" {
		t.Errorf("type WireGuard: keepalive %q, want 25s", wg["WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL"])
	}
	for _, vpn := range []string{`,"type":"openvpn"`, ``} {
		ovpn := startedOver(t, parse(vpn))
		if ovpn["WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL"] != "0" {
			t.Errorf("%q: gluetun is handed a keepalive %q", vpn, ovpn["WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL"])
		}
		for k, v := range quietEnv {
			if ovpn[k] != v {
				t.Errorf("%q: gluetun is started with %s=%q, want %q", vpn, k, ovpn[k], v)
			}
		}
		for k, v := range wg {
			if k != "WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL" && k != "VPN_TYPE" && k != "HEALTH_ICMP_TARGET_IPS" && k != "HEALTH_TARGET_ADDRESSES" && ovpn[k] != v {
				t.Errorf("%q: %s=%q, and %q for WireGuard", vpn, k, ovpn[k], v)
			}
		}
	}
}

// gluetun's "latest" is its newest build, published as it is made. With no version in the settings, the
// release v3.41.3 runs, is looked up for updates, and the page does not write it into the file (so a newer
// Coaxial's default still reaches it). A settings.json that has "latest" saved keeps it, through the page too.
func TestGluetunDefaultVersionIsARelease(t *testing.T) {
	f := newFakeRegistry(t)
	f.tags["v3.41.3"] = f.tags["single"]
	cvgRegistries(t, cvgRuns, f.reg())
	page := func(s *settings) *settings { // the page sends back what it was shown
		data, _ := json.Marshal(s.masked())
		back := &settings{}
		if err := back.parse(data); err != nil {
			t.Fatal(err)
		}
		return back
	}
	check := func(s *settings) any {
		l := &launcher{dir: t.TempDir(), set: s}
		return l.checkProgram("test")["newest"]
	}

	s := &settings{}
	if err := s.parse([]byte(sampleSettings)); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.gluetunVersion(); v != "v3.41.3" || !ok {
		t.Errorf("the sample, no version: %q", v)
	}
	if v, _ := page(s).gluetunVersion(); v != "v3.41.3" || page(s).VPN.Vars["gluetun_version"] != "" {
		t.Errorf("saved from the page, no version: %q, written as %q", v, page(s).VPN.Vars["gluetun_version"])
	}
	if got := check(s); got != short(f.tags["single"]) {
		t.Errorf("the update check with no version asked for %v, not v3.41.3 (%s)", got, short(f.tags["single"]))
	}
	if got := check(nil); got != short(f.tags["single"]) {
		t.Errorf("the update check with no settings yet asked for %v, not v3.41.3", got)
	}

	file := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(file, []byte(`{"vpn":{"service_provider":"custom","type":"wireguard","gluetun_version":"latest"}}`), 0o600)
	old, err := loadSettings(file)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := old.gluetunVersion(); v != "latest" {
		t.Errorf("\"latest\" saved: %q", v)
	}
	if v, _ := page(old).gluetunVersion(); v != "latest" {
		t.Errorf("\"latest\" saved, then saved from the page: %q", v)
	}
	if got := check(old); got != short(f.index) {
		t.Errorf("\"latest\" saved: the update check asked for %v, not latest (%s)", got, short(f.index))
	}
}
