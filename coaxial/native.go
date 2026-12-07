//go:build native

// A native build (go build -tags native): Coaxial as a program on a Mac or a Linux machine, without Docker.
// The launcher, the proxy part, the page, the server picker and the settings are the ones the Docker image
// runs. Only the VPN differs: in place of gluetun, a VPN part of this same program runs WireGuard inside
// itself (wireguard-go on gVisor's network stack). It makes no network interface, needs no administrator rights
// and leaves the machine's own network as it is: only what Coaxial sends to providers goes through the tunnel.
//
//	launcher (coaxial run)
//	 ├─ VPN part (this program, COAXIAL_ROLE=vpn): the tunnel; a private socket that connects through it
//	 └─ proxy part (coaxial proxy) or SOCKS5 part (coaxial socks): every connection out goes over that socket
//
// The folder the program is in holds everything: coaxial.json (what coaxial setup asked: mode and ports),
// config/ (settings.json, the server lists, the chosen server) and, on a Mac, coaxial.log.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

func init() {
	nativeVPN = true
	vpnTypes = []string{"wireguard"}
	nativeMain = nativeMainCode
	programFor = (*launcher).nativeProgram
	pingIP = pingUnprivileged
	allowPings = func() error { return nil } // (no firewall of gluetun's to let pings through)
	providerDial = nativeProviderDial
	socksDial = nativeSocksDial
	lookupIPAddr = nativeLookup
	partEnv = func(string) []string { return []string{"COAXIAL_RUN=" + runDir} }
	controlTransport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", ctlSocket())
	}}
	nativeCheck = (*launcher).nativeCheckUpdate
	nativeUpdate = (*launcher).nativeUpdateNow
}

// runDir: the folder of the private sockets the parts talk over (see setRunDir).
var runDir string

func dialSocket() string { return filepath.Join(runDir, "dial.sock") }
func ctlSocket() string  { return filepath.Join(runDir, "vpn.sock") }

// setRunDir: the sockets' folder. A socket's path is limited to about 100 characters (104 bytes on a Mac),
// so a folder deep in the file system is swapped for one under the system's temporary folder, named after it.
func setRunDir(dir string) {
	if dir == "" {
		dir = filepath.Join(configDir(), "run")
	}
	if len(filepath.Join(dir, "proxy.sock")) > 100 {
		sum := sha256.Sum256([]byte(dir))
		dir = filepath.Join(os.TempDir(), "coaxial-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:4]))
	}
	runDir = dir
	insideSocket = filepath.Join(dir, "proxy.sock")
}

// exePath: the program file itself, links followed, worked out once when the program starts. Asked later, a
// program started through the /usr/local/bin link that uninstall has just removed would find only the link's
// folder, and report its settings there.
var exePath = sync.OnceValue(func() string {
	self, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		return real
	}
	return self
})

// home: the folder the program file is in: coaxial.json and config/ live there.
func home() string { return filepath.Dir(exePath()) }

// realExe: the program file itself (links followed).
func realExe() string { return exePath() }

// nativeMainCode: the native build's commands and parts, ahead of the ones the Docker image has.
func nativeMainCode(mode string) (int, bool) {
	exePath()                               // (now, before anything can remove the link this was started through)
	if os.Getenv("COAXIAL_ROLE") == "vpn" { // the VPN part, started by the launcher in gluetun's place
		setRunDir(os.Getenv("COAXIAL_RUN"))
		watchParent()
		switch mode {
		case "":
			code := runVPNPart()
			logFlush()
			return code, true
		case "healthcheck": // (the launcher's look at the VPN, as it asks gluetun's own health check)
			return vpnHealthcheck(), true
		}
		return 2, true
	}
	switch mode {
	case "proxy", "socks": // the parts the launcher starts: as in the container, with the sockets moved
		setRunDir(os.Getenv("COAXIAL_RUN"))
		os.Remove(insideSocket) // (a socket file left by a part that was killed)
		watchParent()
		return 0, false
	case "version", "healthcheck":
		return 0, false
	}
	return runCLI(mode, os.Args[min(2, len(os.Args)):]), true
}
