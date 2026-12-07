//go:build native

// The command line of a native build. Plain words, no dashes:
//
//	coaxial setup      asks how Coaxial is used and on which ports, writes coaxial.json, offers to install the service
//	coaxial run        runs Coaxial here, in this terminal (what the service runs)
//	coaxial install    installs the service (starts at boot) and puts coaxial on the PATH
//	coaxial uninstall  removes the service and the PATH link (settings are kept)
//	coaxial start | stop | restart | status | logs
//	coaxial update     installs the newest release; coaxial update check only looks
//	coaxial url        the web page's address
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// startup: coaxial.json, next to the program: what Docker's .env holds for the image.
type startup struct {
	Mode          string `json:"mode"` // iptv or socks5
	UIPort        int    `json:"ui_port"`
	SocksPort     int    `json:"socks_port,omitempty"`
	ProviderPorts []int  `json:"provider_ports,omitempty"` // (setup's suggestion for the providers' ports: they are set in the page)
}

const (
	defSocks    = 1080
	defProvider = 8095
)

func startupFile() string { return filepath.Join(home(), "coaxial.json") }

func loadStartup() (*startup, error) {
	data, err := os.ReadFile(startupFile())
	if err != nil {
		return nil, err
	}
	st := &startup{}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("%s could not be read: %v", startupFile(), err)
	}
	if st.UIPort == 0 {
		st.UIPort = defaultUIPort
	}
	return st, nil
}

// ANSI styling, as corten-matrix's CLI does it, in Coaxial's yellow. Cleared on a non-terminal or with NO_COLOR.
var (
	cAccent = "\x1b[38;2;255;214;10m" // #FFD60A, the page's accent
	cDim    = "\x1b[2m"
	cBold   = "\x1b[1m"
	cReset  = "\x1b[0m"
)

func init() {
	if fi, _ := os.Stdout.Stat(); fi == nil || (fi.Mode()&os.ModeCharDevice) == 0 || os.Getenv("NO_COLOR") != "" {
		cAccent, cDim, cBold, cReset = "", "", "", ""
	}
}

func helpText() string {
	var b strings.Builder
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "  %s%s📺 coaxial%s  %sIPTV through a VPN · %s · experimental%s\n\n", cBold, cAccent, cReset, cDim, version, cReset)
	fmt.Fprintf(&b, "  %sUsage:%s coaxial <command>\n\n", cDim, cReset)
	rows := [][2]string{
		{"setup", "IPTV proxy or SOCKS5, and the ports (re-run to change them)"},
		{"run", "run coaxial in this terminal"},
		{"install", "start coaxial automatically, and put it on your PATH"},
		{"uninstall", "remove the service (your settings stay)"},
		{"start", "start the service"},
		{"stop", "stop the service"},
		{"restart", "restart the service"},
		{"status", "is it running, and where is the page"},
		{"logs", "follow the log"},
		{"update", "install the newest coaxial"},
		{"update check", "only look for a newer coaxial"},
		{"url", "the web page's address"},
		{"version", "this version"},
		{"help", "show this help"},
	}
	for _, r := range rows {
		fmt.Fprintf(&b, "    %s%-14s%s %s%s%s\n", cAccent, r[0], cReset, cDim, r[1], cReset)
	}
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "  %sEverything lives in %s:%s\n", cDim, home(), cReset)
	fmt.Fprintf(&b, "  %scoaxial.json (from setup), config/ (settings, VPN server lists)%s%s\n\n", cDim, logNote(), cReset)
	return b.String()
}

func runCLI(cmd string, args []string) int {
	switch cmd {
	case "", "help", "-h", "--help":
		fmt.Fprint(stdout, helpText())
		return 0
	case "run":
		return runNative()
	case "setup":
		return setup(os.Stdin)
	case "install":
		return serviceInstall()
	case "uninstall":
		return serviceUninstall()
	case "start", "stop", "restart":
		return serviceCtl(cmd)
	case "status":
		return status()
	case "logs":
		return followLogs()
	case "update":
		if len(args) > 0 && args[0] == "check" {
			return updateCheck()
		}
		return updateNow()
	case "url":
		fmt.Fprintln(stdout, pageURL())
		return 0
	}
	fmt.Fprintf(stderr, "coaxial: unknown command %q\n\n", cmd)
	fmt.Fprint(stderr, helpText())
	return 2
}

func streamRun(name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

const pathLink = "/usr/local/bin/coaxial"

// offerAddToPath: a link in /usr/local/bin so coaxial works as a bare command (as corten-matrix does: no shell
// files edited; sudo only if the folder is not writable).
func offerAddToPath(self string) {
	if self == pathLink {
		return
	}
	if p, err := exec.LookPath("coaxial"); err == nil && p != "" {
		if real, err := filepath.EvalSymlinks(p); err == nil && real == self {
			return // already on PATH
		}
	}
	if !stdinAsk.yes(fmt.Sprintf("  Add 'coaxial' to your PATH (link %s)?", pathLink), true) {
		return
	}
	os.Remove(pathLink)
	if os.Symlink(self, pathLink) == nil {
		fmt.Fprintln(stdout, "  coaxial is on your PATH")
		return
	}
	c := exec.Command("sudo", "ln", "-sf", self, pathLink)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if c.Run() == nil {
		fmt.Fprintln(stdout, "  coaxial is on your PATH")
		return
	}
	fmt.Fprintf(stdout, "  run by hand: sudo ln -sf %s %s\n", self, pathLink)
}

// removeFromPath: the link install made, if it is ours (points at this program).
func removeFromPath() {
	if target, err := os.Readlink(pathLink); err != nil || target != realExe() {
		return
	}
	if os.Remove(pathLink) != nil {
		_ = exec.Command("sudo", "rm", "-f", pathLink).Run()
	}
}

// runNative: `coaxial run`: the launcher, with the settings coaxial.json gives (as the image's .env does).
func runNative() int {
	st, err := loadStartup()
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintln(stderr, "coaxial: not set up yet. Run: coaxial setup")
		} else {
			fmt.Fprintln(stderr, "coaxial:", err)
		}
		return 1
	}
	cfg := filepath.Join(home(), "config")
	os.MkdirAll(cfg, 0o700)
	os.Setenv("COAXIAL_CONFIG", cfg)
	os.Setenv("COAXIAL_UI_PORT", strconv.Itoa(st.UIPort))
	suggestedPorts = st.ProviderPorts
	if st.Mode == "socks5" {
		os.Setenv("COAXIAL_MODE", "socks5")
		os.Setenv("COAXIAL_SOCKS_PORT", strconv.Itoa(or0(st.SocksPort, defSocks)))
	} else {
		os.Setenv("COAXIAL_MODE", "iptv")
	}
	setRunDir(runDirFor(cfg))
	os.MkdirAll(runDir, 0o700)
	if os.Getuid() == 0 { // (the proxy part runs as nobody then, and talks over these sockets)
		os.Chown(runDir, 65534, 65534)
	}
	logToFile()
	code := runLauncher()
	logFlush()
	return code
}

func or0(n, d int) int {
	if n == 0 {
		return d
	}
	return n
}

// ---- setup ------------------------------------------------------------------------------------------------

type asker struct {
	in  *bufio.Reader
	out io.Writer
}

// stdinAsk: every question asks through this one reader (two readers on one input each take part of it).
var stdinAsk = &asker{in: bufio.NewReader(os.Stdin), out: stdout}

func (a *asker) line(q, def string) string {
	if def != "" {
		fmt.Fprintf(a.out, "%s [%s]: ", q, def)
	} else {
		fmt.Fprintf(a.out, "%s: ", q)
	}
	s, err := a.in.ReadString('\n')
	atLineStart()
	if s = strings.TrimSpace(s); s == "" && (err == nil || def != "") {
		return def
	}
	if err != nil && s == "" {
		fmt.Fprintln(a.out)
		os.Exit(1) // (input ended: nothing written)
	}
	return s
}

func (a *asker) yes(q string, def bool) bool {
	d := "Y/n"
	if !def {
		d = "y/N"
	}
	for {
		switch strings.ToLower(a.line(q+" ("+d+")", "")) {
		case "":
			return def
		case "y", "yes":
			return true
		case "n", "no":
			return false
		}
	}
}

// port: a port number, suggested def, not one already taken (used: by an earlier answer).
func (a *asker) port(q string, def int, used map[int]bool) int {
	for {
		s := a.line(q, strconv.Itoa(def))
		n, err := strconv.Atoi(s)
		switch {
		case err != nil || n < 1 || n > 65535:
			fmt.Fprintln(a.out, "  A port is a number from 1 to 65535.")
		case used[n]:
			fmt.Fprintf(a.out, "  Port %d is already used above.\n", n)
		case ownPorts[n]:
			fmt.Fprintf(a.out, "  Port %d is kept for the VPN's own use. Pick another.\n", n)
		default:
			if ln, err := net.Listen("tcp", ":"+strconv.Itoa(n)); err != nil {
				if !a.yes(fmt.Sprintf("  Port %d is in use on this machine right now (by coaxial, if it is running). Use it anyway?", n), false) {
					continue
				}
			} else {
				ln.Close()
			}
			used[n] = true
			return n
		}
	}
}

func setup(stdin *os.File) int {
	a := stdinAsk
	old, _ := loadStartup()
	if old == nil {
		old = &startup{Mode: "iptv", UIPort: defaultUIPort}
	}
	fmt.Fprintf(stdout, "\n  %s%s📺 coaxial setup%s  %s%s · experimental%s\n\n", cBold, cAccent, cReset, cDim, version, cReset)
	fmt.Fprintln(stdout, "How will you use coaxial?")
	fmt.Fprintln(stdout, "  1. IPTV proxy: your players log in to coaxial, and coaxial reaches your IPTV providers through the VPN")
	fmt.Fprintln(stdout, "  2. SOCKS5 proxy: apps that take a SOCKS5 proxy send their traffic through the VPN")
	def := "1"
	if old.Mode == "socks5" {
		def = "2"
	}
	var choice string
	for choice != "1" && choice != "2" {
		choice = a.line("Choose 1 or 2", def)
	}
	st := &startup{Mode: "iptv"}
	used := map[int]bool{}
	if choice == "2" {
		st.Mode = "socks5"
		st.SocksPort = a.port("SOCKS5 port", or0(old.SocksPort, defSocks), used)
	} else {
		n := 0
		for n < 1 || n > 20 {
			n, _ = strconv.Atoi(a.line("How many IPTV providers", strconv.Itoa(max(1, len(old.ProviderPorts)))))
			if n < 1 || n > 20 {
				fmt.Fprintln(stdout, "  From 1 to 20.")
			}
		}
		for i := 0; i < n; i++ {
			sug := defProvider + i
			if i < len(old.ProviderPorts) {
				sug = old.ProviderPorts[i]
			}
			for used[sug] {
				sug++
			}
			st.ProviderPorts = append(st.ProviderPorts, a.port(fmt.Sprintf("Port for provider %d", i+1), sug, used))
		}
	}
	sug := or0(old.UIPort, defaultUIPort)
	for used[sug] {
		sug++
	}
	st.UIPort = a.port("Port for the web page", sug, used)
	if err := writeWhole(startupFile(), st); err != nil {
		fmt.Fprintln(stderr, "coaxial: could not write", startupFile()+":", err)
		return 1
	}
	if err := seedSettings(st); err != nil {
		fmt.Fprintln(stderr, "coaxial:", err)
		return 1
	}
	fmt.Fprintf(stdout, "\nSaved %s.\n", startupFile())
	pingCheck(stdout)
	if a.yes("\nStart coaxial now, and automatically from now on (installs a service)?", true) {
		return serviceInstall()
	}
	fmt.Fprintf(stdout, "\nStart it with: %s run    (or later: coaxial install)\nThen open %s\n", realExe(), pageURL())
	return 0
}

// seedSettings: the ports setup asked for, in a settings.json that is already there: its page port, and its
// providers' ports in order. A new install has no settings.json yet: the page port comes from coaxial.json, and the
// providers' ports are offered when providers are added on the page.
func seedSettings(st *startup) error {
	file := filepath.Join(home(), "config", "settings.json")
	s, err := loadSettings(file)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("%s could not be read (%v); fix it or remove it, then run setup again", file, err)
	}
	s.UI.Port = port(strconv.Itoa(st.UIPort))
	if st.Mode != "socks5" {
		for i, n := range st.ProviderPorts {
			if i < len(s.Providers) {
				s.Providers[i].Port = port(strconv.Itoa(n))
			}
		}
	}
	return s.save(file)
}

// pingCheck: the server picker pings without administrator rights. Linux allows that only to the groups in
// net.ipv4.ping_group_range; this says how to allow it when this user's group is not in it.
func pingCheck(out io.Writer) {
	data, err := os.ReadFile("/proc/sys/net/ipv4/ping_group_range")
	if err != nil {
		return // (macOS: always allowed)
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return
	}
	lo, _ := strconv.Atoi(f[0])
	hi, _ := strconv.Atoi(f[1])
	if gid := os.Getgid(); gid >= lo && gid <= hi {
		return
	}
	fmt.Fprintln(out, "\nNote: this system does not let coaxial ping the VPN servers to find the closest one. To allow it:")
	fmt.Fprintln(out, `  echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/60-coaxial-ping.conf`)
	fmt.Fprintln(out, "  sudo sysctl --system")
	fmt.Fprintln(out, "Without it coaxial still works; it just lets the VPN pick a server in your city at random.")
}

// pageURL: the web page's address on this machine's network address.
func pageURL() string {
	n := defaultUIPort
	if st, err := loadStartup(); err == nil {
		n = st.UIPort
	}
	if s, err := loadSettings(filepath.Join(home(), "config", "settings.json")); err == nil {
		if p, ok := s.UI.Port.number(); ok {
			n = p
		}
	}
	host := "localhost"
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil { // (no packet is sent: it only picks the way out)
		host = c.LocalAddr().(*net.UDPAddr).IP.String()
		c.Close()
	}
	return "http://" + host + ":" + strconv.Itoa(n)
}

func status() int {
	running := serviceStatus()
	fmt.Fprintf(stdout, "%s%s📺 coaxial%s %s%s%s\n", cBold, cAccent, cReset, cDim, version, cReset)
	fmt.Fprintln(stdout, running)
	if _, err := loadStartup(); err != nil {
		fmt.Fprintln(stdout, "Not set up yet: run coaxial setup")
		return 0
	}
	fmt.Fprintln(stdout, "Web page:", pageURL())
	return 0
}

func updateCheck() int {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rel, err := latestRelease(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "coaxial:", plain(err))
		return 1
	}
	if newer(rel.Tag, version) {
		fmt.Fprintf(stdout, "coaxial %s is out (this is %s). Install it with: coaxial update\n", rel.Tag, version)
	} else {
		fmt.Fprintf(stdout, "This is the newest coaxial (%s).\n", version)
	}
	return 0
}

func updateNow() int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	rel, err := latestRelease(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "coaxial:", plain(err))
		return 1
	}
	if !newer(rel.Tag, version) {
		fmt.Fprintf(stdout, "This is the newest coaxial (%s).\n", version)
		return 0
	}
	file := realExe()
	fmt.Fprintf(stdout, "Installing coaxial %s (this is %s)...\n", rel.Tag, version)
	if err := install(ctx, rel, file); err != nil {
		if os.IsPermission(errors.Unwrap(err)) || strings.Contains(err.Error(), "permission denied") {
			fmt.Fprintln(stderr, "coaxial: the program's folder is not writable by you; run: sudo coaxial update")
			return 1
		}
		fmt.Fprintln(stderr, "coaxial:", plain(err))
		return 1
	}
	fmt.Fprintf(stdout, "coaxial %s is installed.\n", rel.Tag)
	if serviceInstalled() {
		fmt.Fprintln(stdout, "Restarting the service...")
		return serviceCtl("restart")
	}
	return 0
}
