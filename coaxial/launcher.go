// The launcher: the container's first process. It reads settings.json, starts gluetun (the VPN) with its
// settings, starts the proxy part once the VPN is up, and serves the web interface. The proxy part is a
// second copy of this program, so it can be started again by itself: saving new provider settings does not
// drop the VPN. It never runs unless the VPN of this run has come up, and it is stopped before the VPN is.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// insideSocket: where the launcher asks the proxy part what is playing (never on the network). (A native build
// puts it in a folder of its own: an address starting with @ exists on Linux only.)
var insideSocket = "@coaxial-proxy"

const (
	// downloadingNote: what the page says while no copy of the VPN program is in yet (see ensureProgram).
	downloadingNote = "Downloading the VPN program (gluetun). Hold on: the VPN starts as soon as it is in."
)

//go:embed ui
var uiFiles embed.FS

// exit ends the program (a test puts its own in its place).
var exit = os.Exit

func main() {
	mode := ""
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	exit(mainCode(mode))
}

// mainCode: what the program does for its first argument, and the code it ends with.
func mainCode(mode string) int {
	if nativeMain != nil {
		if code, done := nativeMain(mode); done {
			return code
		}
	}
	switch mode {
	case "":
		code := runLauncher()
		logFlush()
		return code
	case "proxy":
		stop, sig := make(chan struct{}), make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		go func() { <-sig; close(stop) }()
		code := runProxy(os.Stdin, stop)
		logFlush()
		return code
	case "socks": // the SOCKS5 part, in place of the proxy part in SOCKS5 mode (socks.go)
		stop, sig := make(chan struct{}), make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		go func() { <-sig; close(stop) }()
		code := runSocks(os.Stdin, stop)
		logFlush()
		return code
	case "healthcheck":
		return healthcheck()
	case "version":
		fmt.Println(version)
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: coaxial [proxy | socks | healthcheck | version]")
	return 2
}

// child: a program the launcher started.
type child struct {
	cmd     *exec.Cmd
	done    chan struct{}
	stopped bool      // stopped on purpose
	ever    bool      // (the VPN) came up at least once
	prog    string    // (the VPN) the build it runs (its digest, "" for the built-in one)
	pin     string    // (the VPN) the server Coaxial chose and named for this start ("" for none)
	at      time.Time // (the VPN) when this program was started
}

type launcher struct {
	dir, file string
	work      sync.Mutex // one change at a time
	quit      chan int
	whereBusy atomic.Bool // a tellWhereAside is at it

	mu               sync.Mutex // everything below
	set              *settings  // nil: no usable settings.json yet
	problem          string     // why not
	vpn, proxy       *child
	vpnKey, proxyKey string // the settings each was started with
	proxyIn          string // what the proxy part is started with: proxyKey and the log detail
	vpnEnv           []string
	ctlKey           string // for gluetun's control page, made up at each start of the VPN ("" = set by the user: not ours to use)
	vpnUp            bool
	vpnUpAt          time.Time // when the VPN last came up (handed to the proxy part: see locked_to_address)
	vpnLink          int       // the index of the VPN's interface when last seen up (0: not known)
	vpnNote          string
	vpnUps           int       // how often the VPN was seen coming up (tellWhere reads gluetun's record again after each)
	where            whereTold // what the proxy part was last told about the exit address (tellWhere)
	whereOwn         string    // the address the proxy part looked up itself, as it last reported it, and when it learned it
	whereOwnAt       time.Time
	ui               *http.Server
	uiPort           int
	prog             program   // the VPN program in use (gluetunfetch.go)
	progAsked        time.Time // when the registry was last asked for it, for which tag, and what came of it
	progTag          string
	progDigest       string
	progOK           bool
	updDigest        string // the newest program the registry names (checked hourly), when, and what went wrong
	updAt            time.Time
	updErr           string
	updFailed        string // the newer program an update could not fetch: not tried again by itself
	pick             picked // the VPN server chosen by trying them (pick.go), when, and the one being tried now
	pickAt           time.Time
	probing          bool                  // a ping round is running (probe.go)
	probeAsked       bool                  // ...and one was asked for from the page
	probeQuiet       bool                  // the running round was not asked for: it stops when anything starts to play
	probePage        bool                  // the running round was asked for from the page (it may not count toward a move)
	probeHalted      bool                  // ...and it did stop so (its pings are not counted)
	probeKey         string                // the settings the rounds below were for
	probeAt          time.Time             // the last round of every server
	probeInUseAt     time.Time             // the last round of the one in use
	probeList        []probeResult         // the last round, best first
	probeFloor       map[string]probeFloor // each server's lowest ping over the last day
	probeLossy       map[string]bool       // each server lost pings in the last round
	probeSkip        map[string]time.Time  // servers that would not connect, and when
	better           *probeResult          // a server clearly better than the one in use, why, and for how many rounds
	betterWhy        string
	betterRuns       int
	pickTry          string
	pickLoaded       bool
	book             *serverBook  // the record of every server checked, as kept on disk (record.go)
	bookMu           sync.Mutex   // one writer of its file at a time
	betterGo         bool         // the VPN moves to better at the next chance (the stay/move rule says so)
	rival            *probeResult // the best other server of the record, whatever the rule says ("Switch now")
	stayText         string       // the last check's decision, in plain words
	probeAnswered    int          // how many servers answered in the last full check, and how long it took
	probeTook        time.Duration
	playAt           time.Time // when the proxy part was last asked what it carried, and when that was last written
	playSaved        time.Time
	playDirty        bool
	pickBusy         bool
	vtBusy           bool      // a VPN test runs or waits to (vpntest.go): no server move or VPN update from the page
	vtState          *vtLaunch // its launcher side: waiting for a check or a move, or why it could not start
	retryGen         int       // which retry is due: a start, or a newer retry, makes an earlier one void (retryLater)
}

func configDir() string {
	if d := os.Getenv("COAXIAL_CONFIG"); d != "" {
		return d
	}
	return "/config"
}

func runLauncher() int {
	l := &launcher{dir: configDir(), quit: make(chan int, 4)}
	l.file = filepath.Join(l.dir, "settings.json")
	say("Coaxial %s", version)
	if socksPort = socksFromEnv(); socksPort != 0 {
		say("SOCKS5 mode (COAXIAL_MODE): a SOCKS5 proxy on port %d, out through the VPN; no IPTV providers", socksPort)
	}
	os.MkdirAll(l.dir, 0o755)
	s, err := loadSettings(l.file)
	switch {
	case os.IsNotExist(err):
		sample := filepath.Join(l.dir, "settings.sample.json")
		if _, e := os.Stat(sample); e != nil {
			if e := os.WriteFile(sample, []byte(sampleSettings), 0o644); e != nil {
				warn("could not write %s: %v", sample, e)
			}
		}
		l.problem = "There is no settings.json yet"
		say("no settings.json yet: fill the settings in on the web interface, or copy settings.sample.json to settings.json and edit it")
	case err != nil:
		l.problem = "settings.json could not be read: " + err.Error()
		warn("SETTINGS PROBLEM: %s", l.problem)
	default:
		l.set = s
		setLogLevel(s.UI.LogLevel)
		for _, e := range s.validate() {
			warn("SETTINGS PROBLEM: %s: %s", e.Field, e.Message)
		}
	}
	l.uiPort = defaultUIPort
	at := s
	if at == nil {
		at = emptySettings() // (no usable settings.json: the port Docker opens for the page, see parse)
	}
	if n, ok := at.UI.Port.number(); ok && !ownPorts[n] {
		l.uiPort = n
	}
	if err := l.listenUI(l.uiPort); err != nil {
		warn("the web interface could not open port %d: %v", l.uiPort, err)
		return 1
	}
	say("WEB INTERFACE: open http://<this machine's address>:%d in a web browser", l.uiPort)
	oldBinGone(l.dir)
	go func() {
		l.ensureProgram()
		l.apply()
	}()
	go l.watchVPN()
	go l.watchProgram()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	code := 0
	select {
	case <-sig:
		say("told to stop")
	case code = <-l.quit:
	}
	l.work.Lock() // (kept: nothing is started again)
	l.stopProxy()
	l.stopVPN()
	return code
}

// gluetunEnv: gluetun's environment: this container's own, this program's, then the settings. (gluetun's defaults
// come from the image its copy was downloaded from: programEnv, at the start.)
func (l *launcher) gluetunEnv(s *settings) (env []string, key string, names []string) {
	set := map[string]string{
		"HTTP_CONTROL_SERVER_ADDRESS": "127.0.0.1:8000", // gluetun's own control page stays inside the container
		// gluetun's server lists, and the updates it makes to them, are kept in the settings folder
		"STORAGE_SERVERS_DIRECTORY_PATH": filepath.Join(l.dir, "gluetun", "servers") + "/",
		// A fixed WireGuard packet size, gluetun's own default for years. Left to find the size by itself, gluetun
		// can settle on one some part of the path will not carry; a full-size packet lost at the start of a
		// channel's opening burst stalls it until it is sent again. Set WIREGUARD_MTU under vpn.extra to change it.
		"WIREGUARD_MTU": "1320",
		// gluetun downloads its DNS block lists through the tunnel every DNS_UPDATE_PERIOD (24h in its image),
		// whatever plays (rule 1). Off: the lists are fetched when gluetun starts its name server, and no more.
		// Set DNS_UPDATE_PERIOD under vpn.extra to have them updated on a timer.
		"DNS_UPDATE_PERIOD": "0",
		// gluetun's image has it stop and start the tunnel whenever one of its own checks fails, whatever plays
		// (rule 1). Off: gluetun still checks and reports, and Coaxial starts a dead tunnel again itself, only
		// when no video moves (vpnmend.go). Set HEALTH_RESTART_VPN to on under vpn.extra to leave it to gluetun.
		"HEALTH_RESTART_VPN": "off",
		// What gluetun sends through the tunnel by itself is kept as small as it can be (rule 1). Each one can be
		// set otherwise under vpn.extra. Its look-up of its own newest version at api.github.com, off.
		"VERSION_INFORMATION": "off",
		// Its health checks cannot be turned off: a ping every minute and a connection every 5 minutes. The ping
		// goes to one address (the image names two), its kind stays a ping ("dns" would look up names). The
		// connection goes to an address and a port, not a name, and not to 443: gluetun's tcpTLSCheck
		// (internal/healthcheck/checker.go, v3.41.3 L209-245 and master 9399ae5 L216-252) dials it as given
		// (an address needs no name look-up) and starts TLS only for a port of 443 (v3.41.3 L223, 9399ae5
		// L230). The image's cloudflare.com:443,github.com:443 is two look-ups and two TLS handshakes.
		"HEALTH_SMALL_CHECK_TYPE": "icmp",
		"HEALTH_ICMP_TARGET_IPS":  "1.1.1.1",
		"HEALTH_TARGET_ADDRESSES": "1.1.1.1:53",
		// DNS block lists: gluetun's image has the malicious-site list on, which is downloaded through the
		// tunnel each time gluetun starts its name server. Coaxial blocks nothing by name. Off; each can be set
		// under vpn.extra.
		"BLOCK_MALICIOUS":    "off",
		"BLOCK_ADS":          "off",
		"BLOCK_SURVEILLANCE": "off",
		// Servers of its own Coaxial never uses, and port forwarding, which asks the VPN service on a timer.
		// (A gluetun that does not know one of these names, BORINGPOLL_GLUETUNCOM before 9399ae5, never reads it.)
		"HTTPPROXY":             "off",
		"SHADOWSOCKS":           "off",
		"VPN_PORT_FORWARDING":   "off",
		"BORINGPOLL_GLUETUNCOM": "off",
	}
	theirs := s.vpnEnv()
	// WireGuard: a keepalive every 25 s, as VPN services' own WireGuard files have it. It is sent only when
	// nothing else went out for that long, so it adds nothing while video flows, and keeps the way back open
	// through routers that forget a quiet connection. (gluetun's image: 0, none.)
	if strings.EqualFold(strings.TrimSpace(or(theirs["VPN_TYPE"], os.Getenv("VPN_TYPE"))), "wireguard") {
		set["WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL"] = "25s"
		// gluetun's health checks cannot be turned off, and with WireGuard they need not leave the container:
		// its ping and its connection go to this container's own loopback (the ping listens on every
		// interface and its connection is a plain one, tied to no interface, internal/healthcheck at v3.41.3
		// and 9399ae5; gluetun's firewall lets loopback through; 127.0.0.1:8000 is its own control page, a
		// port other than 443, so no TLS). Nothing of gluetun's then goes through the tunnel (rule 1). Whether
		// the tunnel is alive is read from WireGuard itself instead, its last handshake (handshakeFresh,
		// wgfresh.go), which sends nothing. Each can still be set otherwise under vpn.extra.
		set["HEALTH_ICMP_TARGET_IPS"] = "127.0.0.1"
		set["HEALTH_TARGET_ADDRESSES"] = "127.0.0.1:8000"
	}
	for k, v := range theirs {
		set[k] = v
		names = append(names, k)
	}
	sort.Strings(names)
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, mine := set[k]; !mine && !strings.HasPrefix(k, "COAXIAL_") {
			env = append(env, kv)
		}
	}
	var keys []string
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+set[k])
		key += k + "=" + set[k] + "\n"
	}
	tag, _ := s.gluetunVersion()
	key += "gluetun_version=" + tag + "\n" // (not one of gluetun's variables, but a change of it starts the VPN again)
	return env, key, names
}

// apply brings what runs in line with the settings: the VPN is started again only if its own settings
// changed; the proxy part only if the player or provider settings did.
func (l *launcher) apply() { l.applyIf(false, nil) }

// applyIf is apply. again: the VPN is started again even if its settings are the same (to take another
// program). mayStop, when given, is asked right before anything is stopped: after the registry was asked
// through the VPN and after any wait for another change to finish, both of which can take seconds. When it
// says no, nothing is stopped or started and applyIf returns false. Every stop nobody asked for (a server
// move, an update, an undo) looks at what plays there, not only before.
func (l *launcher) applyIf(again bool, mayStop func() bool) bool {
	l.work.Lock()
	defer l.work.Unlock()
	l.mu.Lock()
	s := l.set
	l.mu.Unlock()
	want := s != nil
	if want {
		for _, e := range s.validate() {
			want = want && !strings.HasPrefix(e.Field, "vpn.")
		}
	}
	var env, names []string
	key, pkey, pin := "", "", ""
	if want {
		env, key, names = l.gluetunEnv(s)
		pkey, pin = proxyFor(s)
		if server := l.pickOverride(s); server != "" { // the server chosen by trying them, or the one being tried
			env = append(env, server)
			key += "picked " + server + "\n"
		}
	}
	l.mu.Lock()
	l.proxyIn = pin // (the log detail may have changed alone: the next start of the proxy part is given it)
	vpnSame := !again && key == l.vpnKey && (l.vpn != nil || !want)
	proxySame := pkey == l.proxyKey
	l.mu.Unlock()
	if !vpnSame && want {
		tag, _ := s.gluetunVersion()
		l.askBeforeStop(tag)
	}
	if mayStop != nil && (!vpnSame || !proxySame) && !mayStop() {
		return false
	}
	if !vpnSame {
		l.stopProxy()
		l.stopVPN()
		l.mu.Lock()
		l.vpnKey = key
		l.mu.Unlock()
		if want {
			tag, _ := s.gluetunVersion()
			l.startVPN(env, names, tag)
		}
	}
	if !proxySame {
		l.stopProxy()
		l.mu.Lock()
		l.proxyKey = pkey
		l.mu.Unlock()
	}
	l.startProxy()
	return true
}

// ensureProgram: at the container's start a copy of the VPN program is fetched if none is kept, whatever the
// settings say (the page lists the VPN services from it), and tried again every 30 s until one is in. Meanwhile
// the page says it is downloading. A copy that is kept is used as it is: the registry is asked once, at this
// start, as before, and a newer build is installed by the usual rules.
func (l *launcher) ensureProgram() {
	for {
		l.mu.Lock()
		tag := defaultGluetunVersion
		if l.set != nil {
			tag, _ = l.set.gluetunVersion()
		}
		l.mu.Unlock()
		l.work.Lock()
		os.MkdirAll(filepath.Join(l.dir, "gluetun"), 0o755)
		p := programFor(l, tag)
		l.work.Unlock()
		l.mu.Lock()
		if p.Path == "" {
			l.vpnNote = downloadingNote
		} else if l.vpnNote == downloadingNote {
			l.vpnNote = ""
		}
		l.mu.Unlock()
		if p.Path != "" {
			return
		}
		time.Sleep(retryEvery)
	}
}

// programFor: chooseProgram (a variable for the tests, which start a stand-in instead).
var programFor = (*launcher).chooseProgram

// retryApply: what a retry runs instead of apply, when set (the tests).
var retryApply func(*launcher)

// retryLater: apply again after retryEvery. Only the newest retry counts: a start, or a later retry, makes it
// void. Before, every failed start set a timer of its own, so an undone update that started the VPN while a
// retry was pending left two chains of starts running side by side (two starts 1-2 s apart every 30 s).
func (l *launcher) retryLater() {
	l.mu.Lock()
	l.retryGen++
	gen := l.retryGen
	l.mu.Unlock()
	time.AfterFunc(retryEvery, func() {
		l.mu.Lock()
		due := gen == l.retryGen
		l.mu.Unlock()
		switch {
		case !due:
		case retryApply != nil:
			retryApply(l)
		default:
			l.apply()
		}
	})
}

// dropPin: gluetun stopped before it connected while it was told to use the server Coaxial chose. A server
// list that no longer has that server refuses it ("the server name specified is not valid"): a newer gluetun
// brings a newer list, and it writes that list where the build before reads it too. The choice is dropped at
// once, so the next start lets gluetun choose within the places in the settings, and the next ping round picks
// again from the list as it is now. dropChoice's 2 minutes are as long as an update's own wait (updateWait), so
// waiting for it left a good build undone and skipped.
func (l *launcher) dropPin(pin string) {
	l.mu.Lock()
	saved, tried := l.pick.Env == pin, l.pickTry == pin
	if saved {
		if l.book != nil {
			l.book.unchoose(l.pick.Key, "gluetun would not start on it")
		}
		l.pick = picked{}
	}
	if tried {
		l.pickTry = ""
	}
	l.mu.Unlock()
	if saved {
		os.Remove(pickFile(l.dir)) // (one left by an older build must not bring the server back)
		l.saveBook()
	}
	if saved || tried {
		name := strings.TrimPrefix(strings.TrimPrefix(pin, "SERVER_NAMES="), "SERVER_HOSTNAMES=")
		warn("VPN server: gluetun would not start on the server chosen (%s); letting gluetun choose", name)
	}
}

// retryEvery: how soon a VPN that could not start (or a program not yet downloaded) is tried again.
var retryEvery = 30 * time.Second

// programEnv: gluetun's environment: the defaults of the image its copy came from (that image's own
// environment), then env over them (this container's, Coaxial's and the settings'), with the copy's OpenVPN
// links first on PATH.
func programEnv(defaults, env []string, links string) []string {
	at := map[string]int{}
	var out []string
	put := func(kv string) {
		k, _, _ := strings.Cut(kv, "=")
		if i, ok := at[k]; ok {
			out[i] = kv
		} else {
			at[k] = len(out)
			out = append(out, kv)
		}
	}
	for _, kv := range defaults {
		put(kv)
	}
	for _, kv := range env {
		put(kv)
	}
	if links != "" {
		path := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
		if i, ok := at["PATH"]; ok {
			path = strings.TrimPrefix(out[i], "PATH=")
		}
		put("PATH=" + links + ":" + path)
	}
	return out
}

func (l *launcher) startVPN(env, names []string, tag string) {
	l.mu.Lock()
	l.retryGen++ // (a start now: a retry still pending is void)
	l.mu.Unlock()
	os.MkdirAll(filepath.Join(l.dir, "gluetun"), 0o755)
	prog := programFor(l, tag)
	if prog.Path == "" { // nothing could be downloaded yet: the page says so, and it is tried again
		l.mu.Lock()
		l.vpnNote = downloadingNote
		l.mu.Unlock()
		l.retryLater()
		return
	}
	links, err := openvpnLinks(prog)
	if err != nil { // (checked when it was chosen: only if this image's OpenVPN went away since)
		warn("VPN program: the OpenVPN that gluetun %s names does not run here: %s", short(prog.Digest), plain(err))
	}
	// gluetun's control page listens inside the container only and wants a key for every request. A new key
	// is made up at each start and known only here (it is how "refresh the server list now" is asked for).
	ctlKey := ""
	mine := true
	for _, kv := range env {
		if strings.HasPrefix(kv, "HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE=") && kv != "HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE={}" ||
			strings.HasPrefix(kv, "HTTP_CONTROL_SERVER_ADDRESS=") && kv != "HTTP_CONTROL_SERVER_ADDRESS=127.0.0.1:8000" {
			mine = false // set otherwise in the settings: left alone
		}
	}
	if raw := make([]byte, 24); mine {
		if _, err := rand.Read(raw); err == nil {
			ctlKey = hex.EncodeToString(raw)
			role, _ := json.Marshal(map[string]string{"auth": "apikey", "apikey": ctlKey})
			var kept []string
			for _, kv := range env {
				if !strings.HasPrefix(kv, "HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE=") {
					kept = append(kept, kv)
				}
			}
			env = append(kept, "HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE="+string(role))
		}
	}
	pin := "" // the server Coaxial chose (pickOverride), when this start names it
	l.mu.Lock()
	for _, kv := range env {
		if kv != "" && (kv == l.pick.Env || kv == l.pickTry) {
			pin = kv
		}
	}
	l.mu.Unlock()
	env = programEnv(prog.Env, env, links)
	cmd := exec.Command(prog.Path)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // (what it starts stays in its session: see endSession)
	say("starting the VPN (gluetun); set from settings.json: %s", strings.Join(names, " "))
	c := &child{cmd: cmd, done: make(chan struct{}), prog: prog.Digest, pin: pin, at: time.Now()}
	if err := cmd.Start(); err != nil {
		warn("the VPN program could not be started: %v", err)
		l.mu.Lock()
		l.vpnNote = "The VPN program could not be started"
		l.mu.Unlock()
		return
	}
	l.mu.Lock()
	l.vpn, l.vpnEnv, l.vpnUp, l.vpnNote, l.ctlKey = c, env, false, "", ctlKey
	l.mu.Unlock()
	go func() {
		err := cmd.Wait()
		endSession(cmd.Process.Pid)
		close(c.done)
		l.mu.Lock()
		onPurpose, ever := c.stopped, c.ever
		if l.vpn == c {
			l.vpn, l.vpnUp = nil, false
		}
		if !onPurpose && !ever {
			l.vpnNote = "The VPN program stopped before it connected. Check the VPN settings; the container log has its reason"
		}
		l.mu.Unlock()
		switch {
		case onPurpose:
		case ever: // the VPN is gone: stop everything, so the container is started again whole
			say("the VPN program stopped (%v); stopping", err)
			l.quit <- 1
		default:
			// It never connected in this run (most often a setting gluetun refused). The web interface stays up
			// so the setting can be put right; nothing else runs. Tried again in 30 s, or when settings are saved.
			if c.pin != "" {
				l.dropPin(c.pin)
			}
			warn("the VPN program stopped before it connected (%v); check the VPN settings. Trying again in 30 s", err)
			l.retryLater()
		}
	}()
}

// endSession: what the VPN program started and left running when it ended is stopped and collected. gluetun
// starts openvpn (in a process group of its own, so only the session finds it). When gluetun crashes or is
// killed, openvpn ran on beside the next one, started 30 s later, and once it ended it stayed a zombie for
// good: this program is the container's first process, and nothing else collects what is left to it.
func endSession(sid int) {
	for try := 0; try < 100; try++ {
		left := 0
		list, _ := os.ReadDir("/proc")
		for _, e := range list {
			pid, err := strconv.Atoi(e.Name())
			data, _ := os.ReadFile("/proc/" + e.Name() + "/stat")
			if err != nil || len(data) == 0 {
				continue
			}
			// after the name (in brackets, and it may hold anything): state, parent, group, session
			f := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
			if len(f) < 4 || f[3] != strconv.Itoa(sid) {
				continue
			}
			left++
			syscall.Kill(pid, syscall.SIGKILL)
			syscall.Wait4(pid, nil, syscall.WNOHANG, nil) // (collected here when it was left to this program)
		}
		if left == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (l *launcher) stop(c *child, wait time.Duration) {
	if c == nil {
		return
	}
	l.mu.Lock()
	c.stopped = true
	l.mu.Unlock()
	c.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-c.done:
	case <-time.After(wait):
		c.cmd.Process.Kill()
		<-c.done
	}
}

func (l *launcher) stopVPN() {
	l.mu.Lock()
	c := l.vpn
	l.mu.Unlock()
	if c != nil {
		say("stopping the VPN")
		l.stop(c, 8*time.Second)
	}
}

func (l *launcher) stopProxy() {
	l.mu.Lock()
	c := l.proxy
	l.proxy = nil
	l.mu.Unlock()
	if c != nil {
		say("stopping the proxy part")
		l.stop(c, 3*time.Second)
	}
}

// startProxy starts the proxy part if it should run and does not: only while the VPN of this run is up.
// (l.work held)
func (l *launcher) startProxy() {
	l.mu.Lock()
	ready, input := l.proxy == nil && l.proxyKey != "" && l.vpnUp, or(l.proxyIn, l.proxyKey)
	l.mu.Unlock()
	if !ready {
		return
	}
	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	part, what := "proxy", "the proxy part"
	if socksPort != 0 {
		part, what = "socks", "the SOCKS5 proxy"
	}
	cmd := exec.Command(self, part)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), os.Stdout, os.Stderr
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GOMEMLIMIT=384MiB"} // (no VPN key, no settings: it is handed what it needs)
	if socksPort != 0 {
		cmd.Env = append(cmd.Env, "COAXIAL_SOCKS_PORT="+strconv.Itoa(socksPort))
	} else {
		cmd.Env = append(cmd.Env, "COAXIAL_NAMES_FILE="+filepath.Join(l.dir, "names.json"))
	}
	l.mu.Lock()
	if !l.vpnUpAt.IsZero() {
		cmd.Env = append(cmd.Env, "COAXIAL_VPN_UP_AT="+strconv.FormatInt(l.vpnUpAt.Unix(), 10))
	}
	l.mu.Unlock()
	if tz := os.Getenv("TZ"); tz != "" {
		cmd.Env = append(cmd.Env, "TZ="+tz)
	}
	cmd.Env = append(cmd.Env, partEnv(l.dir)...)
	cmd.SysProcAttr = partAttr()
	if os.Getuid() == 0 { // it needs no privileges
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: 65534, Gid: 65534}
		if socksPort == 0 { // (channel names: the proxy part's only)
			namesHome(l.dir, 65534, 65534)
			if f := namesOpen(l.dir); f != nil {
				cmd.ExtraFiles = []*os.File{f} // (file 3 in the proxy part)
				cmd.Env = append(cmd.Env, "COAXIAL_NAMES_FD=3")
				defer f.Close() // (the proxy part holds its own once started)
			}
		}
	}
	c := &child{cmd: cmd, done: make(chan struct{})}
	endTries() // (a provider's port tried by the page a moment ago)
	say("starting %s", what)
	if err := cmd.Start(); err != nil {
		warn("%s could not be started: %v", what, err)
		return
	}
	l.mu.Lock()
	l.proxy = c
	l.mu.Unlock()
	go func() {
		err := cmd.Wait()
		close(c.done)
		l.mu.Lock()
		onPurpose := c.stopped
		if l.proxy == c {
			l.proxy = nil
		}
		l.mu.Unlock()
		if !onPurpose {
			warn("%s stopped by itself (%v); starting it again", what, err)
			time.AfterFunc(2*time.Second, func() { l.work.Lock(); defer l.work.Unlock(); l.startProxy() })
		}
	}()
}

// namesHome: the file the proxy part keeps its channel names in, made ready for it. The proxy part runs
// without privileges and the settings folder is root's, so it cannot make a file there: the launcher makes
// the file (empty, if there is none) and hands it over. It holds channel names only, no login.
func namesHome(dir string, uid, gid int) string {
	file := filepath.Join(dir, "names.json")
	if f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		f.Close()
		os.Chown(file, uid, gid)
	}
	return file
}

// namesOpen: the names file opened by the launcher and handed to the proxy part already open. A settings
// folder only its owner may enter (Unraid makes appdata folders root's, mode 0700) keeps the proxy part from
// reaching any file in it, its own included; an open file needs no way in. nil: it could not be opened.
func namesOpen(dir string) *os.File {
	f, err := os.OpenFile(filepath.Join(dir, "names.json"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		warn("the channel names file could not be opened (%v): names will not be kept between starts", err)
		return nil
	}
	return f
}

// lookAgain: how long after a failed look at the VPN the second look is taken (a variable for the tests).
var lookAgain = 2 * time.Second

// looksUp: one look at the VPN of child c (look: gluetun's own health check, a program started for the purpose
// with 5 s to answer). While the VPN was up, one look that fails is taken again a moment later before it counts.
// A single failed look used to call the VPN down: the log said "the VPN is down" and, two seconds later, "the
// VPN is up", with the tunnel never gone and every stream still running, and the proxy part was told the VPN
// had changed, which makes a provider that locks an account to one address wait as after a real change. A VPN
// that is really down fails the second look too. One that was not up yet gets no second look: nothing waits.
func (l *launcher) looksUp(c *child, look func() bool) bool {
	if look() {
		return true
	}
	l.mu.Lock()
	was := l.vpnUp && l.vpn == c
	l.mu.Unlock()
	if !was {
		return false
	}
	time.Sleep(lookAgain)
	return look()
}

// watchVPN asks gluetun's own health check whether the tunnel is up, and starts the proxy part when it is.
func (l *launcher) watchVPN() {
	for {
		l.mu.Lock()
		c, env, prog := l.vpn, l.vpnEnv, l.prog.Path
		l.mu.Unlock()
		up := false
		if c != nil {
			up = l.looksUp(c, func() bool {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, prog, "healthcheck") // (the same program that runs)
				cmd.Env = env
				// (and, for WireGuard, a handshake not too old: gluetun's own checks stay inside the
				// container, see gluetunEnv, so they cannot tell a dead tunnel)
				return cmd.Run() == nil && handshakeFresh(env)
			})
		}
		link := 0
		if up {
			link = tunnelLink()
		}
		if again := l.sawVPN(c, up, link); again { // (back up under the proxy part: its address may be new. A proxy part started now is told at its start)
			askProxy("/vpn-changed", 3*time.Second)
		}
		if up {
			l.work.Lock()
			l.startProxy()
			l.work.Unlock()
			// (8 s, a second at a time: an address not handed over yet is handed over as soon as it can be. Each
			// in its own goroutine, one at a time: a control page that hangs does not hold this loop)
			l.tellWhereAside()
			for i := 0; i < 8; i++ {
				time.Sleep(time.Second)
				l.tellWhereAside()
			}
		}
		time.Sleep(2 * time.Second)
	}
}

// tellWhereAside: tellWhere in a goroutine of its own, unless the last one is still at it (then nothing: the
// watch loop asks again a second later). gluetun's control page that hangs cost the watch loop the whole wait
// of each read, nine reads for each coming up.
func (l *launcher) tellWhereAside() {
	if !l.whereBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer l.whereBusy.Store(false)
		l.tellWhere()
	}()
}

// whereReadWait: how long gluetun's control page is given to answer for its record of the exit address. It
// answers from memory inside the container, in milliseconds (a variable for the tests).
var whereReadWait = 2 * time.Second

// whereTold: what the proxy part was last told about the exit address: for which tunnel (the VPN program, how
// often it had come up, since when), which proxy part, and since when an answer has been waited for.
type whereTold struct {
	vpn, proxy *child
	ups        int
	upAt       time.Time
	asked      time.Time // since when gluetun's record has been waited for, and for which coming up
	askedUps   int
}

// whereWait: how long gluetun is given to have its record of the exit address, after its tunnel was seen up,
// before the proxy part is told there is none (a variable for the tests).
var whereWait = 30 * time.Second

// tellWhere hands the proxy part the address the VPN comes out at, as gluetun itself recorded it: gluetun looks
// its public address up once each time its tunnel comes up (its log line "Public IP address is ...") and
// answers with that record on its control page (GET /v1/publicip/ip), inside the container. Reading it sends
// nothing through the tunnel, so the status page can say where the VPN comes out while video plays without
// Coaxial asking anyone outside (rule 1). It is read once for each time the VPN came up and each start of the
// proxy part, not on a timer.
//
// Where there is no such record (a native build has no gluetun; the user set the control page up differently,
// so there is no key; the page does not answer the question; gluetun's own look-up failed or is switched
// off), the proxy part is told so, and looks the address up itself only when nothing has played for a quiet
// spell (see whereAmI). It is told too whether the tunnel is a new one: then what it knew is the old tunnel's.
func (l *launcher) tellWhere() {
	l.mu.Lock()
	c, p, up, ups, upAt, told := l.vpn, l.proxy, l.vpnUp, l.vpnUps, l.vpnUpAt, l.where
	own, ownAt := l.whereOwn, l.whereOwnAt
	l.mu.Unlock()
	if c == nil || p == nil || !up || told.vpn == c && told.proxy == p && told.ups == ups && told.upAt.Equal(upAt) {
		return
	}
	cameUp := told.vpn != c || !told.upAt.Equal(upAt) // (not: the same tunnel seen up again after a look that failed, or under a new proxy part)
	record, final := l.gluetunWhere()
	if record == "" && !final {
		l.mu.Lock()
		if l.where.asked.IsZero() || l.where.askedUps != ups {
			l.where.asked, l.where.askedUps = time.Now(), ups
		}
		waited := time.Since(l.where.asked)
		l.mu.Unlock()
		if waited < whereWait {
			return // (gluetun has not looked yet: asked again in a second)
		}
	}
	q := url.Values{}
	switch {
	case record != "":
		q.Set("v", record)
	case !cameUp && own != "": // the proxy part was started again on the same tunnel: what the one before it had looked up
		q.Set("v", own)
		q.Set("own", "1")
		q.Set("age", strconv.Itoa(int(time.Since(ownAt).Seconds())))
	}
	if cameUp {
		q.Set("up", "1")
	}
	if _, ok := askProxy("/exit-address?"+q.Encode(), 3*time.Second); !ok {
		return // (the proxy part does not listen yet: told at the next look)
	}
	l.mu.Lock()
	if cameUp {
		l.whereOwn, l.whereOwnAt = "", time.Time{}
	}
	l.where = whereTold{vpn: c, proxy: p, ups: ups, upAt: upAt}
	l.mu.Unlock()
	if record != "" {
		lg.Debug().Msg("the exit address on the status page is the VPN program's own record: nothing was asked through the VPN for it")
	} else if cameUp {
		lg.Debug().Msg("the VPN program has no record of the exit address: Coaxial looks it up itself, only when nothing plays")
	}
}

// gluetunWhere: gluetun's record of the exit address, in the words the pages use (ip, city, region, country as
// its two-letter code, org). "" when there is none; final: and asking again will not change that.
func (l *launcher) gluetunWhere() (record string, final bool) {
	l.mu.Lock()
	key := l.ctlKey
	l.mu.Unlock()
	if nativeVPN || key == "" {
		return "", true
	}
	data, status, err := l.askGluetunWait("GET", "/v1/publicip/ip", "", whereReadWait)
	if err != nil {
		return "", status != 0 // (answered with an error: an older gluetun, or a role that may not ask. No answer: perhaps not yet)
	}
	var in struct {
		IP           string `json:"public_ip"`
		City         string `json:"city"`
		Region       string `json:"region"`
		Country      string `json:"country"`
		Organization string `json:"organization"`
	}
	if json.Unmarshal(data, &in) != nil || in.IP == "" {
		return "", false // (empty until gluetun's own look-up has answered; emptied when its tunnel goes down)
	}
	out, _ := json.Marshal(map[string]string{"ip": in.IP, "city": in.City, "region": in.Region, "country": countryCode(in.Country), "org": in.Organization})
	return string(out), true
}

// sawVPN notes one look at the VPN of child c: up, and the index of its interface (0: not known). It returns
// whether the proxy part must be told the VPN came back up, its address perhaps new. gluetun makes the interface
// anew each time it connects, also when it reconnects by itself (its own health check failed, and with no
// server named it takes another one) within the few seconds between two looks here: a new index is that.
func (l *launcher) sawVPN(c *child, up bool, link int) (again bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.vpn != c {
		return false
	}
	if up && !l.vpnUp {
		say("the VPN is up")
		l.vpnUps++
		// Looks can fail with the VPN fine (the health check is a program started for each look, and on a busy
		// machine that can take too long, look after look). The same program on the same interface as before is
		// the tunnel that was there all along, its address the same: the proxy part has nothing to be told.
		if same := c != nil && c.ever && link != 0 && link == l.vpnLink; !same {
			l.vpnUpAt, again = time.Now(), l.proxy != nil
		}
	} else if up && link != 0 && l.vpnLink != 0 && link != l.vpnLink {
		l.vpnUpAt, again = time.Now(), l.proxy != nil
		l.vpnUps++
	} else if !up && l.vpnUp {
		warn("the VPN is down; gluetun lets nothing out until it is back")
	}
	l.vpnUp = up
	if up {
		l.vpnLink = link
		if c != nil {
			c.ever = true
		}
	}
	return again
}

// tunnelLink: the index of the VPN's own interface (a point-to-point one that is up), 0 while there is none.
func tunnelLink() int {
	list, _ := net.Interfaces()
	for _, i := range list {
		if i.Flags&net.FlagPointToPoint != 0 && i.Flags&net.FlagUp != 0 {
			return i.Index
		}
	}
	return 0
}

// ---------------------------------------------------------------------------
// The web interface: the page (embedded files) and its API
// ---------------------------------------------------------------------------

func (l *launcher) listenUI(n int) error {
	endTries() // (the page tries its new port just before it saves)
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(n))
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", l.healthz)
	mux.HandleFunc("/api/settings", l.apiSettings)
	mux.HandleFunc("/api/status", l.apiStatus)
	mux.HandleFunc("/api/vpn/options", l.apiOptions)
	mux.HandleFunc("/api/vpn/servers", l.apiServers)
	mux.HandleFunc("/api/vpn/server/pick", l.apiPick)
	mux.HandleFunc("/api/vpn/server/switch", l.apiSwitch)
	mux.HandleFunc("/api/vpn/refresh", l.apiRefresh)
	mux.HandleFunc("/api/vpn/program/check", l.apiProgramCheck)
	mux.HandleFunc("/api/vpn/program/update", l.apiProgramUpdate)
	mux.HandleFunc("/api/port/try", apiPortTry)
	mux.HandleFunc("/api/provider/names", l.apiNames)
	mux.HandleFunc("/api/vpntest", l.apiVPNTest)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 404, map[string]any{"ok": false}) })
	page, _ := fs.Sub(uiFiles, "ui")
	files := http.FileServer(http.FS(page))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: sameSite(mux), ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	l.mu.Lock()
	old := l.ui
	l.ui, l.uiPort = srv, n
	l.mu.Unlock()
	go srv.Serve(ln)
	if old != nil {
		time.AfterFunc(time.Second, func() { old.Close() })
	}
	return nil
}

// sameSite: what changes something (any request but GET and HEAD) is taken from this page only. A browser
// names the site a request comes from, so another web site open in a browser on the network cannot press
// the page's buttons (restart the VPN, try servers, open ports). Programs such as curl name none and pass.
func sameSite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refuse := false
		switch site := r.Header.Get("Sec-Fetch-Site"); {
		case r.Method == "GET" || r.Method == "HEAD" || site == "same-origin" || site == "none":
		case site != "":
			refuse = true // cross-site or same-site
		default: // (an older browser says only where the page is: Origin)
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				refuse = err != nil || u.Host != r.Host
			}
		}
		if refuse {
			writeJSON(w, 403, map[string]any{"ok": false, "message": "Only Coaxial's own page can change it"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	w.Write(data)
}

// askProxy asks the proxy part (inside the container, over its own socket).
// apiNames: "refresh channel names" on a provider's card. The proxy part fetches that provider's live list now
// (one login and the list) and keeps the names. It is never refused: when something is playing the page warns
// first, and the user decides.
func (l *launcher) apiNames(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeJSON(w, 405, map[string]any{"ok": false})
		return
	}
	port := r.URL.Query().Get("port")
	if _, err := strconv.Atoi(port); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false})
		return
	}
	data, ok := askProxy("/names-refresh?port="+port, 110*time.Second)
	switch {
	case ok:
		var v struct {
			Channels int `json:"channels"`
		}
		json.Unmarshal(data, &v)
		writeJSON(w, 200, map[string]any{"ok": true, "channels": v.Channels})
	default:
		writeJSON(w, 502, map[string]any{"ok": false, "message": "The provider did not hand over its channel list."})
	}
}

func askProxy(path string, wait time.Duration) ([]byte, bool) {
	client := &http.Client{Timeout: wait, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", insideSocket)
		}}}
	r, err := client.Get("http://proxy" + path)
	if err != nil {
		return nil, false
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	return data, err == nil && r.StatusCode == 200
}

func (l *launcher) healthz(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	why := ""
	switch {
	case l.set == nil:
		why = "not set up"
	case l.vpn == nil || !l.vpnUp:
		why = "the VPN is not up"
	case l.proxy == nil:
		why = "the proxy part is not running"
	}
	l.mu.Unlock()
	if why == "" {
		if data, ok := askProxy("/healthz", 4*time.Second); !ok {
			why = "the proxy part does not answer"
		} else if strings.TrimSpace(string(data)) != "ok" {
			why = strings.TrimSpace(string(data))
		}
	}
	w.Header().Set("Content-Type", "text/plain")
	if why != "" {
		w.WriteHeader(503)
		io.WriteString(w, why+"\n")
		return
	}
	io.WriteString(w, "ok\n")
}

// healthcheck: the image's HEALTHCHECK. Healthy = set up, the VPN up, the proxy part answering.
func healthcheck() int {
	n := defaultUIPort
	s, err := loadSettings(filepath.Join(configDir(), "settings.json"))
	if err != nil {
		s = emptySettings() // (as runLauncher)
	}
	if p, ok := s.UI.Port.number(); ok && !ownPorts[p] {
		n = p
	}
	client := &http.Client{Timeout: 8 * time.Second}
	r, err := client.Get("http://127.0.0.1:" + strconv.Itoa(n) + "/healthz")
	if err != nil {
		fmt.Println("the web interface does not answer")
		return 1
	}
	defer r.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
	fmt.Print(string(data))
	if r.StatusCode != 200 {
		return 1
	}
	return 0
}

func (l *launcher) apiSettings(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	old := l.set
	l.mu.Unlock()
	switch r.Method {
	case "GET", "HEAD":
		m := emptySettings().masked()
		if old != nil {
			m = old.masked()
		} else if _, err := os.Stat(l.file); err == nil { // a settings.json is there that could not be read: saving replaces it
			l.mu.Lock()
			m["problem"] = l.problem
			l.mu.Unlock()
		}
		if socksPort != 0 { // (the page leaves out providers and the player login)
			m["mode"], m["socks_port"] = "socks5", socksPort
		}
		if nativeVPN {
			m["native"], m["ports"] = true, suggestedPorts
		}
		writeJSON(w, 200, m)
	case "PUT":
		fail := func(status int, errs ...fieldError) {
			writeJSON(w, status, map[string]any{"ok": false, "errors": errs})
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		s := &settings{}
		if err == nil {
			err = s.parse(data)
		}
		if err != nil {
			fail(400, fieldError{"", "The settings could not be read: " + err.Error()})
			return
		}
		s.keepSecrets(old)
		if errs := append(s.validate(), s.missingConnections()...); len(errs) > 0 {
			s.whyNoPassword(old, errs)
			fail(400, errs...)
			return
		}
		l.work.Lock() // (not in the middle of a change)
		_, key, _ := l.gluetunEnv(s)
		if server := l.pickOverride(s); server != "" { // (as apply works the key out: the server Coaxial chose is part of it)
			key += "picked " + server + "\n"
		}
		l.mu.Lock()
		vpnToo := key != l.vpnKey
		pkey, _ := proxyFor(s)
		proxyToo := vpnToo || pkey != l.proxyKey
		l.mu.Unlock()
		err = s.save(l.file)
		if err == nil {
			l.mu.Lock()
			l.set, l.problem = s, ""
			l.mu.Unlock()
		}
		l.work.Unlock()
		if err != nil {
			warn("settings.json could not be written: %v", err)
			fail(500, fieldError{"", "The settings could not be written to the settings folder"})
			return
		}
		say("settings saved from the web interface")
		if setLogLevel(s.UI.LogLevel); !proxyToo { // the proxy part keeps running: it is told the log detail
			go askProxy("/log-level?to="+url.QueryEscape(or(s.UI.LogLevel, logDetailed)), 5*time.Second)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "restarting": map[string]bool{"proxy": proxyToo, "vpn": vpnToo}})
		go func() {
			l.apply()
			l.mu.Lock()
			now := l.uiPort
			l.mu.Unlock()
			if n, _ := s.UI.Port.number(); n != now {
				if err := l.listenUI(n); err != nil {
					warn("the web interface could not move to port %d: %v", n, err)
				} else {
					say("WEB INTERFACE: now on port %d", n)
				}
			}
		}()
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeJSON(w, 405, map[string]any{"ok": false})
	}
}

func (l *launcher) apiStatus(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	s, up, note, running, problem, prog, started := l.set, l.vpnUp, l.vpnNote, l.proxy != nil, l.problem, l.prog, l.vpn != nil
	l.mu.Unlock()
	if (note == "" || note == downloadingNote) && !up && !started && s != nil {
		for _, e := range s.validate() {
			if strings.HasPrefix(e.Field, "vpn.") { // (apply does not start the VPN with these)
				why := "The VPN is not started: the VPN settings have a problem (" + e.Field + ": " + e.Message + ")"
				if note != "" { // (both: what to put right first, then that the program is still coming)
					why += ". " + note
				}
				note = why
				break
			}
		}
	}
	vpn := map[string]any{"up": up, "city": "", "country": "", "ip": "", "network": "", "ping_ms": 0, "address_from": "", "address_age_s": 0, "ping_age_s": 0, "program": map[string]string{
		"version": prog.Version, "source": prog.Source, "digest": short(prog.Digest), "fetched_at": prog.FetchedAt}}
	vpn["update"] = l.programUpdate()
	if p := l.pickStatus(); p != nil {
		vpn["server"] = p
	}
	if note != "" {
		vpn["note"] = note
	}
	if nativeVPN {
		vpn["native"] = true
	}
	out := map[string]any{"vpn": vpn, "providers": []any{}, "playing": []any{}, "version": version}
	if socksPort != 0 {
		out["mode"], out["socks_port"] = "socks5", socksPort
	}
	if problem != "" {
		out["problem"] = problem
	}
	var in struct {
		Providers, Playing []any
		City, Country, IP  string
		Network, Region    string
		Ping               int    `json:"ping_ms"`
		From               string `json:"address_from"`
		Age                int64  `json:"address_age_s"`
		PingAge            int64  `json:"ping_age_s"`
	}
	if data, ok := askProxy("/status", 8*time.Second); running && ok && json.Unmarshal(data, &in) == nil {
		if up {
			vpn["city"], vpn["country"], vpn["ip"], vpn["ping_ms"] = in.City, in.Country, in.IP, in.Ping
			vpn["network"] = in.Network
			vpn["address_from"], vpn["address_age_s"], vpn["ping_age_s"] = in.From, in.Age, in.PingAge
			// The page's own ping is held while something plays (rule 1). Until it has one, or when the last check of
			// the servers is more recent, the check's reading of the server in use is shown: its pings go beside
			// the tunnel, not through it.
			if ms, age, ok := l.checkPing(); ok && (in.Ping <= 0 || age < in.PingAge) {
				vpn["ping_ms"], vpn["ping_age_s"], vpn["ping_from"] = ms, age, "check"
			}
		}
		if in.From == "lookup" && in.IP != "" { // (kept for a proxy part started again on this tunnel: see tellWhere)
			own, _ := json.Marshal(map[string]string{"ip": in.IP, "city": in.City, "region": in.Region, "country": in.Country, "org": in.Network})
			l.mu.Lock()
			l.whereOwn, l.whereOwnAt = string(own), time.Now().Add(-time.Duration(in.Age)*time.Second)
			l.mu.Unlock()
		}
		if in.Providers != nil {
			out["providers"] = in.Providers
		}
		if in.Playing != nil {
			out["playing"] = in.Playing
		}
	} else if s != nil && socksPort == 0 { // the proxy part is not running: the providers as set up, none of them up
		list := []any{}
		for _, p := range s.Providers {
			list = append(list, map[string]any{"name": p.Name, "port": p.Port, "up": false, "live_tv": p.LiveTV, "channels_open": 0,
				"connections_missing": p.Connections == ""})
		}
		out["providers"] = list
	}
	writeJSON(w, 200, out)
}

// checkPing: the last check of the servers' reading of the server in use, in ms, and how many seconds ago.
func (l *launcher) checkPing() (ms int, age int64, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.probeAt.IsZero() || l.set == nil || l.probeKey != pickKey(l.set.vpnEnv()) {
		return 0, 0, false
	}
	for _, p := range l.probeList {
		if p.env == l.pick.Env && p.Median > 0 && p.Loss < 100 {
			return max(1, int(math.Round(p.Median))), int64(time.Since(l.probeAt).Seconds()), true
		}
	}
	return 0, 0, false
}

// ---------------------------------------------------------------------------
// What the page offers for the VPN: read when asked from gluetun's own server lists, so the choices follow
// gluetun's updates. The lists are one file per VPN service in gluetun's data folder, named in its
// manifest.json: {"version":N,"timestamp":N,"servers":[{"vpn":"wireguard","country":"","region":"","city":"",...}]}.
// Before gluetun has written them (it does at its first start), its own program is asked for the lists
// built into it.
// ---------------------------------------------------------------------------

type vpnOptions struct {
	Providers []string            `json:"providers"`
	Types     []string            `json:"types"`
	Countries map[string][]string `json:"countries"`
	Regions   map[string][]string `json:"regions"`
	Cities    map[string][]string `json:"cities"`
	Updated   map[string]string   `json:"updated"`    // each service's list: when its data was made (the list's own stamp)
	UpdatedAt string              `json:"updated_at"` // the same for the service in use, or else the newest
}

var (
	optionsMu   sync.Mutex
	optionsKey  string
	optionsKept *vpnOptions
)

type serverEntry struct {
	Country    string `json:"country"`
	Region     string `json:"region"`
	City       string `json:"city"`
	ServerName string `json:"server_name"`
	Hostname   string `json:"hostname"`
	// what picking a server goes by (pick.go)
	VPN         string   `json:"vpn"`
	SecureCore  bool     `json:"secure_core"`
	Tor         bool     `json:"tor"`
	Free        bool     `json:"free"`
	MultiHop    bool     `json:"multihop"`
	Stream      bool     `json:"stream"`
	PortForward bool     `json:"port_forward"`
	Owned       bool     `json:"owned"`
	IPs         []string `json:"ips"` // the server's addresses, pinged to rank it (probe.go)
	// what else gluetun's own filter goes by (serverfilter.go)
	ISP        string   `json:"isp"`
	Number     int      `json:"number"`
	Categories []string `json:"categories"`
	TCP        bool     `json:"tcp"`
	UDP        bool     `json:"udp"`
	Dedicated  bool     `json:"dedicated"`
}

// optionsServers: every service's servers as last read (set whole by readOptions, never changed after).
var optionsServers map[string][]serverEntry

func (l *launcher) serversDir() string {
	dir := filepath.Join(l.dir, "gluetun", "servers")
	l.mu.Lock()
	if l.set != nil {
		if d := l.set.vpnEnv()["STORAGE_SERVERS_DIRECTORY_PATH"]; d != "" {
			dir = d
		}
	}
	l.mu.Unlock()
	return dir
}

func (l *launcher) apiOptions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, l.optionsNow())
}

// apiServers: one service's servers by name and by hostname, for the page's lists. POST with the page's VPN
// settings as they stand (saved or not): only the servers gluetun would connect to with them, by the same rule
// as the server picker (selection.accepts), whatever setting or extra variable narrows the list. GET (older
// pages): narrowed to the countries, regions and cities given.
func (l *launcher) apiServers(w http.ResponseWriter, r *http.Request) {
	l.optionsNow()
	if r.Method == "POST" {
		var v vpnSettings
		if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&v); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "message": "The VPN settings could not be read"})
			return
		}
		env := (&settings{VPN: v}).vpnEnv()
		sel := selectionFrom(env)
		optionsMu.Lock()
		list := optionsServers[strings.ToLower(strings.TrimSpace(env["VPN_SERVICE_PROVIDER"]))]
		optionsMu.Unlock()
		sets := [2]map[string]bool{{}, {}}
		for _, s := range list {
			if !sel.accepts(s, false) {
				continue
			}
			for i, v := range [2]string{s.ServerName, s.Hostname} {
				if v != "" {
					sets[i][v] = true
				}
			}
		}
		out := [2][]string{{}, {}}
		for i := range sets {
			for v := range sets[i] {
				out[i] = append(out[i], v)
			}
			sort.Strings(out[i])
		}
		writeJSON(w, 200, map[string]any{"names": out[0], "hostnames": out[1]})
		return
	}
	q := r.URL.Query()
	picked := func(key string) map[string]bool {
		m := map[string]bool{}
		for _, s := range strings.Split(q.Get(key), ",") {
			if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
				m[s] = true
			}
		}
		return m
	}
	countries, regions, cities := picked("countries"), picked("regions"), picked("cities")
	optionsMu.Lock()
	list := optionsServers[strings.ToLower(strings.TrimSpace(q.Get("provider")))]
	optionsMu.Unlock()
	sets := [2]map[string]bool{{}, {}}
	for _, s := range list {
		if len(countries) > 0 && !countries[strings.ToLower(s.Country)] || len(regions) > 0 && !regions[strings.ToLower(s.Region)] ||
			len(cities) > 0 && !cities[strings.ToLower(s.City)] {
			continue
		}
		for i, v := range [2]string{s.ServerName, s.Hostname} {
			if v != "" {
				sets[i][v] = true
			}
		}
	}
	out := [2][]string{{}, {}}
	for i := range sets {
		for v := range sets[i] {
			out[i] = append(out[i], v)
		}
		sort.Strings(out[i])
	}
	writeJSON(w, 200, map[string]any{"names": out[0], "hostnames": out[1]})
}

// optionsNow: the server data as it is on disk now (read again only when a file changed).
func (l *launcher) optionsNow() *vpnOptions {
	dir := l.serversDir()
	key := "built in"
	if st, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
		key = dir + " " + st.ModTime().String()
		if list, err := os.ReadDir(dir); err == nil { // (an update rewrites one service's file)
			for _, e := range list {
				if info, err := e.Info(); err == nil {
					key += " " + strconv.FormatInt(info.ModTime().UnixNano(), 36)
				}
			}
		}
	}
	return l.options(dir, key)
}

func (l *launcher) options(dir, key string) *vpnOptions {
	optionsMu.Lock()
	defer optionsMu.Unlock()
	l.mu.Lock()
	prog := l.prog.Path
	l.mu.Unlock()
	if key == "built in" && prog != "" { // (the program's own lists: read again once a copy is downloaded)
		key += " " + prog
	}
	if optionsKept == nil || optionsKey != key {
		optionsKept, optionsKey = readOptions(dir, !strings.HasPrefix(key, "built in"), prog), key
	}
	o := *optionsKept
	l.mu.Lock()
	using := ""
	if l.set != nil {
		using = strings.ToLower(l.set.vpnEnv()["VPN_SERVICE_PROVIDER"])
	}
	l.mu.Unlock()
	o.UpdatedAt = o.Updated[using]
	for _, t := range o.Updated {
		if o.Updated[using] == "" && t > o.UpdatedAt {
			o.UpdatedAt = t
		}
	}
	return &o
}

// askGluetun asks gluetun's own control page (inside the container, with this start's key).
func (l *launcher) askGluetun(method, path, body string) (string, error) {
	data, _, err := l.askGluetunBody(method, path, body)
	if err != nil {
		return "", err
	}
	var v struct{ Status, Outcome string }
	json.Unmarshal(data, &v)
	return v.Status + v.Outcome, nil
}

// askGluetunBody: the same, giving the whole answer and its status (0: no answer).
func (l *launcher) askGluetunBody(method, path, body string) ([]byte, int, error) {
	return l.askGluetunWait(method, path, body, 10*time.Second)
}

// askGluetunWait: askGluetunBody, with the page given wait to answer.
func (l *launcher) askGluetunWait(method, path, body string, wait time.Duration) ([]byte, int, error) {
	l.mu.Lock()
	key, running := l.ctlKey, l.vpn != nil
	l.mu.Unlock()
	if !running {
		return nil, 0, errors.New("The VPN is not running")
	}
	if key == "" {
		return nil, 0, errors.New("gluetun's control page was set up differently in the extra VPN variables, so Coaxial cannot use it")
	}
	req, _ := http.NewRequest(method, "http://127.0.0.1:8000"+path, strings.NewReader(body))
	req.Header.Set("X-API-Key", key)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := (&http.Client{Timeout: wait, Transport: controlTransport}).Do(req)
	if err != nil {
		return nil, 0, errors.New("gluetun's control page does not answer")
	}
	defer r.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if r.StatusCode != 200 {
		return nil, r.StatusCode, fmt.Errorf("gluetun's control page answered %d", r.StatusCode)
	}
	return data, 200, nil
}

// apiRefresh: "refresh the server list now", done by gluetun's own updater (PUT /v1/updater/status on its
// control page, the way its documentation gives). It fetches the list through the VPN, so the VPN must be up.
func (l *launcher) apiRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		writeJSON(w, 405, map[string]any{"ok": false, "message": "Use POST"})
		return
	}
	fail := func(msg string) { writeJSON(w, 200, map[string]any{"ok": false, "message": msg}) }
	if _, err := l.askGluetun("PUT", "/v1/updater/status", `{"status":"running"}`); err != nil {
		fail(err.Error())
		return
	}
	for end := time.Now().Add(90 * time.Second); ; {
		time.Sleep(time.Second)
		state, err := l.askGluetun("GET", "/v1/updater/status", "")
		switch {
		case err != nil:
			fail(err.Error())
		case state == "completed":
			dir := l.serversDir()
			st, _ := os.Stat(filepath.Join(dir, "manifest.json"))
			key := dir + " refreshed " + time.Now().String()
			if st == nil {
				key = "built in"
			}
			writeJSON(w, 200, map[string]any{"ok": true, "updated_at": l.options(dir, key).UpdatedAt})
		case state == "running" && time.Now().Before(end) && r.Context().Err() == nil:
			continue
		case state == "running":
			fail("gluetun is still updating its server list; look again in a minute")
		default:
			fail("gluetun could not update its server list (" + state + "); its reason is in the container log")
		}
		return
	}
}

func readOptions(dir string, stored bool, gluetun string) *vpnOptions {
	o := &vpnOptions{Providers: []string{}, Types: vpnTypes, Countries: map[string][]string{},
		Regions: map[string][]string{}, Cities: map[string][]string{}, Updated: map[string]string{}}
	servers := map[string][]serverEntry{}
	if stored {
		var manifest map[string]json.RawMessage
		data, _ := os.ReadFile(filepath.Join(dir, "manifest.json"))
		json.Unmarshal(data, &manifest)
		for name, raw := range manifest {
			var m struct {
				Filepath string `json:"filepath"`
			}
			if json.Unmarshal(raw, &m) != nil || m.Filepath == "" {
				continue // ("version")
			}
			var file struct {
				Timestamp int64         `json:"timestamp"`
				Servers   []serverEntry `json:"servers"`
			}
			data, _ := os.ReadFile(m.Filepath)
			json.Unmarshal(data, &file)
			servers[name] = file.Servers
			if file.Timestamp > 0 {
				o.Updated[name] = time.Unix(file.Timestamp, 0).UTC().Format(time.RFC3339)
			}
		}
	} else { // gluetun's own program lists the services it knows, and each one's servers
		help, _ := exec.Command(gluetun, "format-servers", "-help").CombinedOutput()
		for _, line := range strings.Split(string(help), "\n") {
			flag := strings.TrimSpace(line)
			if !strings.HasPrefix(line, "  -") || flag == "-format string" || flag == "-output string" {
				continue
			}
			var list []serverEntry
			var out bytes.Buffer
			cmd := exec.Command(gluetun, "format-servers", "-format", "json", flag)
			cmd.Stdout = &out
			if cmd.Run() == nil {
				json.Unmarshal(out.Bytes(), &list)
			}
			servers[strings.ReplaceAll(strings.TrimPrefix(flag, "-"), "-", " ")] = list
		}
	}
	optionsServers = servers // (optionsMu held by the caller)
	for name, list := range servers {
		o.Providers = append(o.Providers, name)
		sets := [3]map[string]bool{{}, {}, {}}
		for _, s := range list {
			for i, v := range [3]string{s.Country, s.Region, s.City} {
				if v != "" {
					sets[i][v] = true
				}
			}
		}
		for i, into := range [3]map[string][]string{o.Countries, o.Regions, o.Cities} {
			vals := []string{}
			for v := range sets[i] {
				vals = append(vals, v)
			}
			sort.Strings(vals)
			into[name] = vals
		}
	}
	sort.Strings(o.Providers)
	o.Providers = append(o.Providers, "custom") // (your own WireGuard or OpenVPN settings: gluetun keeps no list for it)
	for _, into := range [3]map[string][]string{o.Countries, o.Regions, o.Cities} {
		into["custom"] = []string{}
	}
	return o
}

// The ports apiPortTry listens on. Each is let go as soon as the proxy part starts or the page moves: the
// save that follows a try comes within its 8 seconds, and the port is wanted then.
var (
	triesMu sync.Mutex
	tries   = map[*http.Server]net.Listener{}
)

// endTries closes every port opened by apiPortTry.
func endTries() {
	triesMu.Lock()
	defer triesMu.Unlock()
	for srv, ln := range tries {
		ln.Close() // (itself too: a server that has not begun serving yet does not close it)
		srv.Close()
		delete(tries, srv)
	}
}

// apiPortTry: so the web page can tell, before saving, whether a port typed for a provider is one Docker
// publishes: this program cannot see Docker's settings, but it can listen on the port for a few seconds and
// let the page try to reach it from the browser. A port already in use here (a provider's own) is left alone.
func apiPortTry(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.URL.Query().Get("port"))
	if r.Method != "POST" || err != nil || n < 1 || n > 65535 {
		writeJSON(w, 400, map[string]any{"ok": false})
		return
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(n))
	if err != nil { // (in use: something of ours already answers there)
		writeJSON(w, 200, map[string]any{"ok": true, "listening": "already"})
		return
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		w.WriteHeader(204)
	})}
	triesMu.Lock()
	tries[srv] = ln
	triesMu.Unlock()
	go srv.Serve(ln)
	time.AfterFunc(8*time.Second, func() {
		triesMu.Lock()
		delete(tries, srv)
		triesMu.Unlock()
		srv.Close()
	})
	writeJSON(w, 200, map[string]any{"ok": true, "listening": "for 8 seconds"})
}
