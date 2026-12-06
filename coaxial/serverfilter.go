// Which servers gluetun will connect to with the settings as they are. The page's server lists and the
// server picker both go by this one rule, so they never offer or pick a server that gluetun then refuses
// ("no server found"). It follows gluetun's own filter (filterServer in gluetun's internal/storage/filter.go,
// MIT licensed) and reads the settings it reads (ServerSelection.read in its configuration/settings), for every
// service: whatever narrows gluetun's list narrows these lists too.
package main

import (
	"strconv"
	"strings"
)

// selection: gluetun's server selection, read from its variables as gluetun reads them.
type selection struct {
	vpn, protocol                                  string
	countries, regions, cities, isps, names, hosts []string
	categories                                     []string
	numbers                                        []string
	owned, free, multiHop, stream, secureCore, tor bool
	portForward                                    bool
}

// csvOf: a list variable under its name or gluetun's older names (the first one set wins, as in gluetun).
func csvOf(env map[string]string, keys ...string) []string {
	for _, k := range keys {
		if v, ok := env[k]; ok && strings.TrimSpace(v) != "" {
			var out []string
			for _, s := range strings.Split(v, ",") {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
			return out
		}
	}
	return nil
}

func onOf(env map[string]string, keys ...string) bool {
	for _, k := range keys {
		if v, ok := env[k]; ok && strings.TrimSpace(v) != "" {
			return isOn(v)
		}
	}
	return false
}

func selectionFrom(env map[string]string) selection {
	sel := selection{vpn: strings.ToLower(strings.TrimSpace(env["VPN_TYPE"])),
		protocol: strings.ToLower(strings.TrimSpace(env["OPENVPN_PROTOCOL"]))}
	if sel.vpn == "" {
		sel.vpn = "openvpn" // gluetun's own default
	}
	if sel.protocol == "" {
		sel.protocol = strings.ToLower(strings.TrimSpace(env["PROTOCOL"])) // (its older name)
	}
	countryKeys := []string{"SERVER_COUNTRIES", "COUNTRY"}
	if strings.EqualFold(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"]), "cyberghost") {
		countryKeys = append(countryKeys, "REGION")
	}
	sel.countries = csvOf(env, countryKeys...)
	sel.regions = csvOf(env, "SERVER_REGIONS", "REGION")
	sel.cities = csvOf(env, "SERVER_CITIES", "CITY")
	sel.isps = csvOf(env, "ISP")
	sel.names = csvOf(env, "SERVER_NAMES", "SERVER_NAME")
	sel.hosts = csvOf(env, "SERVER_HOSTNAMES", "SERVER_HOSTNAME")
	sel.numbers = csvOf(env, "SERVER_NUMBER")
	sel.categories = csvOf(env, "SERVER_CATEGORIES")
	sel.owned = onOf(env, "OWNED_ONLY", "OWNED")
	sel.free = onOf(env, "FREE_ONLY")
	sel.multiHop = onOf(env, "MULTIHOP_ONLY")
	sel.stream = onOf(env, "STREAM_ONLY")
	sel.secureCore = onOf(env, "SECURE_CORE_ONLY")
	sel.tor = onOf(env, "TOR_ONLY")
	sel.portForward = onOf(env, "PORT_FORWARD_ONLY")
	return sel
}

// oneOf: no list, or the value is in it (gluetun compares without case).
func oneOf(value string, list []string) bool {
	if len(list) == 0 {
		return true
	}
	for _, x := range list {
		if strings.EqualFold(value, x) {
			return true
		}
	}
	return false
}

// anyOf: no list, or one of the values is in it.
func anyOf(values, list []string) bool {
	if len(list) == 0 {
		return true
	}
	for _, v := range values {
		if oneOf(v, list) {
			return true
		}
	}
	return false
}

// dedicated: a server that only takes the account its address was sold to. gluetun marks it ("dedicated"); a
// service's list from before that mark names it only by category.
func (s serverEntry) dedicated() bool {
	return s.Dedicated || oneOf("dedicated ip", s.Categories) && len(s.Categories) > 0
}

// accepts: gluetun would connect to this server with this selection. withNames: also go by the servers named
// (off for the page's lists of names, which are where they are picked).
func (sel selection) accepts(s serverEntry, withNames bool) bool {
	kind := strings.ToLower(s.VPN)
	if kind != "" && kind != sel.vpn && !(sel.vpn == "amneziawg" && kind == "wireguard") {
		return false
	}
	if kind == "openvpn" && (s.TCP || s.UDP) { // (lists that say nothing of protocols are left alone)
		if sel.protocol == "tcp" && !s.TCP || sel.protocol != "tcp" && !s.UDP {
			return false
		}
	}
	if sel.multiHop && !s.MultiHop || sel.free && !s.Free || sel.stream && !s.Stream || sel.owned && !s.Owned ||
		sel.portForward && !s.PortForward || sel.secureCore && !s.SecureCore || sel.tor && !s.Tor {
		return false
	}
	if !oneOf(s.Country, sel.countries) || !anyOf(s.Categories, sel.categories) {
		return false
	}
	if s.dedicated() && len(sel.categories) == 0 && (len(sel.hosts) == 0 || !withNames) {
		return false // (asked for only by category, or by naming the server)
	}
	number := ""
	if s.Number > 0 {
		number = strconv.Itoa(s.Number)
	}
	if !oneOf(s.Region, sel.regions) || !oneOf(s.City, sel.cities) || !oneOf(s.ISP, sel.isps) || !oneOf(number, sel.numbers) {
		return false
	}
	return !withNames || oneOf(s.ServerName, sel.names) && oneOf(s.Hostname, sel.hosts)
}
