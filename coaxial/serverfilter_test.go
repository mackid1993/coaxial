package main

import (
	"strings"
	"testing"
)

// A service that marks its kinds of server only by category (as NordVPN's list does): standard servers, P2P
// ones, dedicated-address ones and ones that enter in another country.
func nordLike() []serverEntry {
	return []serverEntry{
		{VPN: "wireguard", Country: "United States", City: "New York", Hostname: "us1.example", Categories: []string{"Standard VPN servers", "P2P"}, IPs: []string{"192.0.2.1"}},
		{VPN: "wireguard", Country: "United States", City: "New York", Hostname: "us2.example", Categories: []string{"P2P", "Standard VPN servers"}, IPs: []string{"192.0.2.2"}},
		{VPN: "wireguard", Country: "United States", City: "New York", Hostname: "us3.example", Categories: []string{"Dedicated IP"}, IPs: []string{"192.0.2.3"}},
		{VPN: "wireguard", Country: "United States", City: "New York", Hostname: "ca-us4.example", Categories: []string{"Double VPN"}, IPs: []string{"192.0.2.4"}},
		{VPN: "wireguard", Country: "United States", City: "New York", Hostname: "us5.example", Dedicated: true, Categories: []string{"Standard VPN servers"}, IPs: []string{"192.0.2.5"}},
		{VPN: "wireguard", Country: "United States", City: "Buffalo", Hostname: "us6.example", Categories: []string{"Standard VPN servers"}, IPs: []string{"192.0.2.6"}},
		{VPN: "openvpn", TCP: true, UDP: true, Country: "United States", City: "New York", Hostname: "us1.example", Categories: []string{"Standard VPN servers"}, IPs: []string{"192.0.2.1"}},
	}
}

func hostsOf(c []candidate) string {
	var s []string
	for _, x := range c {
		s = append(s, x.name)
	}
	return strings.Join(s, " ")
}

// The server picker tries only servers gluetun would connect to with the settings, whatever narrows the list.
func TestCandidatesFollowGluetunsFilter(t *testing.T) {
	env := map[string]string{"VPN_SERVICE_PROVIDER": "nordvpn", "VPN_TYPE": "wireguard", "SERVER_COUNTRIES": "United States", "SERVER_CITIES": "New York"}
	// No category asked for: no dedicated-address server (it takes only its buyer's account) and no server that
	// enters in another country (slower by design).
	if got := hostsOf(candidatesFrom(nordLike(), env)); got != "us1.example us2.example" {
		t.Errorf("New York, no category: %q, want the two standard servers", got)
	}
	env["SERVER_CATEGORIES"] = "Standard VPN servers"
	if got := hostsOf(candidatesFrom(nordLike(), env)); got != "us1.example us2.example us5.example" {
		t.Errorf("standard category: %q (gluetun lets a marked dedicated server through when categories are set)", got)
	}
	env["SERVER_CATEGORIES"] = "Double VPN"
	if got := hostsOf(candidatesFrom(nordLike(), env)); got != "ca-us4.example" {
		t.Errorf("Double VPN asked for: %q", got)
	}
	env["SERVER_CATEGORIES"] = "dedicated ip"
	if got := hostsOf(candidatesFrom(nordLike(), env)); got != "us3.example" {
		t.Errorf("dedicated asked for (any case): %q", got)
	}
}

// Every other setting gluetun narrows by narrows the picker too.
func TestCandidatesOtherSettings(t *testing.T) {
	list := []serverEntry{
		{VPN: "wireguard", City: "New York", ServerName: "A", ISP: "Alpha", Number: 1, Owned: true, Stream: true},
		{VPN: "wireguard", City: "New York", ServerName: "B", ISP: "Beta", Number: 2, PortForward: true},
		{VPN: "openvpn", TCP: true, City: "New York", ServerName: "C"},
		{VPN: "openvpn", UDP: true, City: "New York", ServerName: "D"},
	}
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"VPN_TYPE": "wireguard", "SERVER_CITIES": "New York"}, "A B"},
		{map[string]string{"VPN_TYPE": "wireguard", "SERVER_CITIES": "New York", "ISP": "beta"}, "B"},
		{map[string]string{"VPN_TYPE": "wireguard", "SERVER_CITIES": "New York", "SERVER_NUMBER": "1"}, "A"},
		{map[string]string{"VPN_TYPE": "wireguard", "SERVER_CITIES": "New York", "OWNED_ONLY": "yes"}, "A"},
		{map[string]string{"VPN_TYPE": "wireguard", "SERVER_CITIES": "New York", "OWNED": "on"}, "A"},
		{map[string]string{"VPN_TYPE": "wireguard", "SERVER_CITIES": "New York", "STREAM_ONLY": "on"}, "A"},
		{map[string]string{"VPN_TYPE": "wireguard", "SERVER_CITIES": "New York", "PORT_FORWARD_ONLY": "on"}, "B"},
		{map[string]string{"VPN_TYPE": "wireguard", "CITY": "New York"}, "A B"},
		{map[string]string{"VPN_TYPE": "openvpn", "SERVER_CITIES": "New York"}, "D"},
		{map[string]string{"VPN_TYPE": "openvpn", "SERVER_CITIES": "New York", "OPENVPN_PROTOCOL": "tcp"}, "C"},
		{map[string]string{"VPN_TYPE": "wireguard", "SERVER_CITIES": "Chicago"}, ""},
	} {
		if got := hostsOf(candidatesFrom(list, c.env)); got != c.want {
			t.Errorf("%v: %q, want %q", c.env, got, c.want)
		}
	}
}

// A new category asks for a new choice; a choice made before categories counted is kept when none is set.
func TestPickKeyCategories(t *testing.T) {
	base := map[string]string{"VPN_SERVICE_PROVIDER": "nordvpn", "VPN_TYPE": "wireguard", "SERVER_CITIES": "New York"}
	before := pickKey(base)
	if before != "nordvpn|wireguard|||new york" {
		t.Errorf("key without categories changed: %q", before)
	}
	base["SERVER_CATEGORIES"] = "Standard VPN servers"
	if pickKey(base) == before {
		t.Errorf("a category set must call for a new choice")
	}
}

// The page's server lists: only what gluetun would connect to with the settings as they stand (an extra variable
// counts), never narrowed by the servers named themselves.
func TestServerListsFollowSettings(t *testing.T) {
	cvlKeepOptions(t)
	l := &launcher{dir: t.TempDir()}
	optionsMu.Lock()
	optionsKept, optionsKey = &vpnOptions{Updated: map[string]string{}}, "built in"
	optionsServers = map[string][]serverEntry{"nordvpn": nordLike()}
	optionsMu.Unlock()
	ask := func(body string) string {
		code, got, _ := cvlAsk(l.apiServers, "POST", "/api/vpn/servers", body)
		if code != 200 {
			t.Fatalf("%s: status %d", body, code)
		}
		return jsonText(got["hostnames"])
	}
	base := `"service_provider":"nordvpn","type":"wireguard","server_countries":"United States","server_cities":"New York"`
	if got := ask(`{` + base + `}`); got != `["ca-us4.example","us1.example","us2.example"]` {
		t.Errorf("no category: %s (a dedicated server only with a category or by name)", got)
	}
	if got := ask(`{` + base + `,"extra":{"SERVER_CATEGORIES":"Standard VPN servers"}}`); got != `["us1.example","us2.example","us5.example"]` {
		t.Errorf("standard category as an extra variable: %s", got)
	}
	if got := ask(`{` + base + `,"server_hostnames":"us1.example","extra":{"SERVER_CATEGORIES":"Standard VPN servers"}}`); got != `["us1.example","us2.example","us5.example"]` {
		t.Errorf("a server named does not narrow the list it is picked from: %s", got)
	}
	if got := ask(`{` + base + `,"type":"openvpn"}`); got != `["us1.example"]` {
		t.Errorf("OpenVPN: %s", got)
	}
	if code, _, _ := cvlAsk(l.apiServers, "POST", "/api/vpn/servers", `not json`); code != 400 {
		t.Errorf("unreadable settings: status %d, want 400", code)
	}
}
