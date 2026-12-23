// The load of the VPN's servers, where the VPN service publishes it: NordVPN only. Read once per full check, right
// after its pings and from outside the tunnel as they are (only the name look-up is the container's own). Any
// failure or odd answer means the load is not known, and the check decides as it does without one (record.go).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	loadWait   = 8 * time.Second // all of it, however many cities
	loadMax    = 4 << 20         // bytes of one answer, at most (a big city's is about 30 KB)
	loadCities = 8               // cities asked for, at most
)

var loadAPI = "https://api.nordvpn.com/v1/servers"

// loadClient: connections with gluetun's mark, which leave outside the tunnel. A native build has no gluetun:
// its own connections are outside the tunnel already.
var loadClient = func() (*http.Client, error) {
	d := &net.Dialer{}
	if !nativeVPN {
		if err := allowOut("-p", "tcp", "--dport", "443"); err != nil {
			return nil, err
		}
		d.Control = func(_, _ string, c syscall.RawConn) (err error) {
			if cerr := c.Control(func(fd uintptr) { err = markSocket(int(fd), probeMark) }); cerr != nil {
				return cerr
			}
			return err
		}
	}
	return &http.Client{Transport: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true}}, nil
}

// addLoads puts the published load into got. quiet: a round nobody asked for (rule 1: nothing is asked once
// something plays, and an ask under way is dropped).
func addLoads(got []probeResult, cands []candidate, env map[string]string, quiet bool) {
	if !strings.EqualFold(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"]), "nordvpn") || quiet && !roundMayGoOn() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), loadWait)
	defer cancel()
	if quiet {
		go func() {
			for ctx.Err() == nil {
				select {
				case <-ctx.Done():
				case <-time.After(roundCheck):
					if !roundMayGoOn() {
						cancel()
					}
				}
			}
		}()
	}
	loads, err := nordLoads(ctx, env)
	if err != nil {
		lg.Debug().Msg("VPN server: the servers' load is not known in this check: " + plain(err))
		return
	}
	host := map[string]string{}
	for _, c := range cands {
		host[c.env] = c.host
	}
	for i := range got {
		got[i].Load = loads[host[got[i].env]]
	}
}

// nordLoads: the load of every server of the cities in the settings, by host name; all of them or an error.
func nordLoads(ctx context.Context, env map[string]string) (map[string]float64, error) {
	client, err := loadClient()
	if err != nil {
		return nil, err
	}
	get := func(address string, v any) error {
		req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
		if err != nil {
			return err
		}
		r, err := client.Do(req)
		if err != nil {
			return err
		}
		defer r.Body.Close()
		if r.StatusCode != 200 {
			return errors.New("answered " + r.Status)
		}
		return json.NewDecoder(io.LimitReader(r.Body, loadMax)).Decode(v)
	}
	var countries []struct {
		Name   string
		Cities []struct {
			ID   int
			Name string
		}
	}
	if err := get(loadAPI+"/countries", &countries); err != nil {
		return nil, err
	}
	in := func(list, name string) bool {
		for _, one := range strings.Split(list, ",") {
			if strings.EqualFold(strings.TrimSpace(one), name) {
				return true
			}
		}
		return false
	}
	loads, asked := map[string]float64{}, 0
	for _, c := range countries {
		for _, city := range c.Cities {
			if !in(env["SERVER_CITIES"], city.Name) || env["SERVER_COUNTRIES"] != "" && !in(env["SERVER_COUNTRIES"], c.Name) || asked == loadCities {
				continue
			}
			asked++
			q := url.Values{"filters[country_city_id]": {strconv.Itoa(city.ID)}, "filters[servers_technologies][identifier]": {"wireguard_udp"},
				"limit": {"2000"}, "fields[servers.hostname]": {""}, "fields[servers.load]": {""}, "fields[servers.status]": {""}}
			var servers []struct {
				Hostname, Status string
				Load             float64
			}
			if err := get(loadAPI+"?"+q.Encode(), &servers); err != nil {
				return nil, err
			}
			for _, s := range servers {
				if s.Status == "online" && s.Load > 0 && s.Load <= 100 {
					loads[strings.ToLower(s.Hostname)] = s.Load
				}
			}
		}
	}
	return loads, nil
}
