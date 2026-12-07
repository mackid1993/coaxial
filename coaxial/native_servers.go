//go:build native

// The VPN services' server lists in a native build: gluetun's own, as published at github.com/qdm12/gluetun-servers
// (MIT), in the format and the folder the launcher already reads (readOptions, candidatesFrom). A copy of the
// WireGuard servers comes with the program (nativeservers/, fetched when it is built); "Refresh server list" and
// update_hours download them again, through the tunnel, as gluetun's updater does.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

//go:embed all:nativeservers
var builtInServers embed.FS

// serversBase: where gluetun's server data is published.
var serversBase = "https://raw.githubusercontent.com/qdm12/gluetun-servers/main/pkg/servers/"

// serversFile: one service's list as gluetun keeps it (everything kept as it is, the servers as raw entries).
type serversFile struct {
	Version   int               `json:"version"`
	Timestamp int64             `json:"timestamp"`
	Servers   []json.RawMessage `json:"servers"`
}

// wireguardOnly: the list with its WireGuard servers alone (a native build connects with nothing else).
func wireguardOnly(f *serversFile) {
	var keep []json.RawMessage
	for _, s := range f.Servers {
		var e struct {
			VPN string `json:"vpn"`
		}
		if json.Unmarshal(s, &e) == nil && strings.EqualFold(e.VPN, "wireguard") {
			keep = append(keep, s)
		}
	}
	f.Servers = keep
}

// storedStamp: the timestamp of a service's list kept in dir (0: none).
func storedStamp(dir, name string) int64 {
	var f struct {
		Timestamp int64 `json:"timestamp"`
	}
	data, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil || json.Unmarshal(data, &f) != nil {
		return 0
	}
	return f.Timestamp
}

// writeManifest: gluetun's manifest.json for every service list in dir (the launcher reads the paths in it).
func writeManifest(dir string) error {
	list, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	m := map[string]any{"version": 1}
	for _, f := range list {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		if name != "manifest" {
			m[name] = map[string]string{"filepath": f}
		}
	}
	return writeWhole(filepath.Join(dir, "manifest.json"), m)
}

// ensureServers: the lists that came with the program are put in dir where none is kept, or where the one kept
// is older (as gluetun merges its built-in lists with the ones it stored).
func ensureServers(dir string) {
	os.MkdirAll(dir, 0o755)
	entries, _ := fs.ReadDir(builtInServers, "nativeservers")
	changed := false
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		data, err := builtInServers.ReadFile("nativeservers/" + e.Name())
		var f serversFile
		if err != nil || json.Unmarshal(data, &f) != nil {
			continue
		}
		if f.Timestamp > storedStamp(dir, name) {
			if os.WriteFile(filepath.Join(dir, name+".json"), data, 0o644) == nil {
				changed = true
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); changed || err != nil {
		writeManifest(dir)
	}
}

// fetchServers: every service's WireGuard servers from gluetun's published data, written into dir. client: how
// to reach it (through the tunnel in the VPN part).
func fetchServers(ctx context.Context, client *http.Client, dir string) (int, error) {
	get := func(name string) ([]byte, error) {
		req, _ := http.NewRequestWithContext(ctx, "GET", serversBase+url.PathEscape(name), nil)
		r, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer r.Body.Close()
		if r.StatusCode != 200 {
			return nil, fmt.Errorf("%s answered %d", name, r.StatusCode)
		}
		return io.ReadAll(io.LimitReader(r.Body, 64<<20))
	}
	data, err := get("manifest.json")
	if err != nil {
		return 0, err
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(data, &manifest); err != nil {
		return 0, errors.New("gluetun's manifest could not be read")
	}
	var ver int
	if json.Unmarshal(manifest["version"], &ver) != nil || ver != 1 {
		return 0, fmt.Errorf("gluetun's server data is in a newer format (version %s) than this Coaxial reads", manifest["version"])
	}
	var names []string
	for k := range manifest {
		if k != "version" {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	n := 0
	for _, name := range names {
		var m struct {
			Filepath string `json:"filepath"`
		}
		if json.Unmarshal(manifest[name], &m) != nil || m.Filepath == "" {
			continue
		}
		data, err := get(filepath.Base(m.Filepath))
		if err != nil {
			return n, err
		}
		var f serversFile
		if err := json.Unmarshal(data, &f); err != nil {
			return n, fmt.Errorf("the list for %s could not be read", name)
		}
		wireguardOnly(&f)
		if len(f.Servers) == 0 {
			continue
		}
		if err := writeWhole(filepath.Join(dir, name+".json"), f); err != nil {
			return n, err
		}
		n++
	}
	return n, writeManifest(dir)
}

// startRefresh: gluetun's updater, as its control page starts it ("Refresh server list"). Through the tunnel.
func (v *vpnPart) startRefresh() {
	v.mu.Lock()
	if v.updating {
		v.mu.Unlock()
		return
	}
	v.updating, v.upd = true, "running"
	v.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			t := v.cur.Load()
			if t == nil {
				return nil, errors.New("not connected")
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := lookupIn(ctx, t, host)
			if err != nil {
				return nil, err
			}
			return t.net.DialContext(ctx, "tcp4", net.JoinHostPort(ips[0].String(), port))
		}}}
		n, err := fetchServers(ctx, client, v.dir)
		v.mu.Lock()
		v.updating = false
		if err != nil {
			v.upd = "crashed: " + plain(err)
			warn("VPN: the server lists could not be refreshed: %s", plain(err))
		} else {
			v.upd = "completed"
			say("VPN: server lists refreshed from gluetun's published data (%d services with WireGuard servers)", n)
		}
		v.mu.Unlock()
	}()
}

// updaterTimer: update_hours (gluetun's UPDATER_PERIOD): the lists refreshed on a timer, when set (off unless).
func (v *vpnPart) updaterTimer() {
	period, err := time.ParseDuration(strings.TrimSpace(v.env["UPDATER_PERIOD"]))
	if err != nil || period <= 0 {
		return
	}
	for range time.Tick(period) {
		v.startRefresh()
	}
}

// nativeProgram: the VPN program for a start: this program, as its VPN part. (programFor; l.work held)
func (l *launcher) nativeProgram(tag string) program {
	ensureServers(l.serversDir())
	p := program{Path: realExe(), Tag: tag, Version: version, Source: "built in", Digest: version,
		Env: []string{"COAXIAL_ROLE=vpn", "COAXIAL_RUN=" + runDir}}
	l.mu.Lock()
	first := l.prog.Path == ""
	l.prog = p
	l.progAsked, l.progTag, l.progOK, l.progDigest = time.Now(), tag, true, p.Digest
	l.mu.Unlock()
	if first {
		say("VPN: built-in WireGuard (this build of Coaxial, %s)", version)
	}
	return p
}
