// fetchservers: the WireGuard servers of every VPN service, from gluetun's published data
// (github.com/qdm12/gluetun-servers, MIT), written into a folder for a native build to carry.
//
//	go run ./internal/fetchservers nativeservers
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const base = "https://raw.githubusercontent.com/qdm12/gluetun-servers/main/pkg/servers/"

func get(name string) ([]byte, error) {
	c := &http.Client{Timeout: 2 * time.Minute}
	r, err := c.Get(base + url.PathEscape(name))
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %d", name, r.StatusCode)
	}
	return io.ReadAll(io.LimitReader(r.Body, 64<<20))
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: fetchservers <folder>")
		os.Exit(2)
	}
	dir := os.Args[1]
	data, err := get("manifest.json")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(data, &manifest); err != nil {
		fmt.Fprintln(os.Stderr, "manifest:", err)
		os.Exit(1)
	}
	var names []string
	for k := range manifest {
		if k != "version" {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	old, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range old {
		os.Remove(f)
	}
	kept := 0
	for _, name := range names {
		var m struct {
			Filepath string `json:"filepath"`
		}
		if json.Unmarshal(manifest[name], &m) != nil || m.Filepath == "" {
			continue
		}
		data, err := get(filepath.Base(m.Filepath))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		var f struct {
			Version   int               `json:"version"`
			Timestamp int64             `json:"timestamp"`
			Servers   []json.RawMessage `json:"servers"`
		}
		if err := json.Unmarshal(data, &f); err != nil {
			fmt.Fprintln(os.Stderr, name+":", err)
			os.Exit(1)
		}
		var keep []json.RawMessage
		for _, s := range f.Servers {
			var e struct {
				VPN string `json:"vpn"`
			}
			if json.Unmarshal(s, &e) == nil && strings.EqualFold(e.VPN, "wireguard") {
				keep = append(keep, s)
			}
		}
		if len(keep) == 0 {
			continue
		}
		f.Servers = keep
		out, _ := json.Marshal(f)
		if err := os.WriteFile(filepath.Join(dir, name+".json"), out, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("%-12s %5d WireGuard servers\n", name, len(keep))
		kept++
	}
	if kept == 0 {
		fmt.Fprintln(os.Stderr, "no service has WireGuard servers: not what gluetun publishes")
		os.Exit(1)
	}
}
