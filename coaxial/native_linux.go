//go:build native && linux

// The service on Linux, ported from corten-matrix's pkg/cli (its scope rules took many rounds of real installs to
// get right; they are kept as they are). A systemd USER unit normally (with lingering, so it survives logout and
// starts at boot), a SYSTEM unit where there is no user session bus: LXC containers, root, a console with no
// XDG_RUNTIME_DIR. An existing unit decides the scope, so a re-install updates it instead of adding a second
// one in the other scope; the bus probe only decides a fresh install. A unit this command did not write is never
// overwritten. The log goes to the journal.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

const unit = "coaxial.service"

// managedUnitMarker: the first line of every unit this command writes; the only thing that licenses overwriting one.
const managedUnitMarker = "# Managed by coaxial install. Do not hand-edit; this file is overwritten."

// watchParent: the parts end with the launcher through their parent-death signal (partAttr); nothing to watch.
func watchParent() {}

// logToFile: under systemd the log goes to the journal as it is.
func logToFile() {}

func logNote() string { return "\n  The service's log: coaxial logs (the journal)" }

// runDirFor: the private sockets' folder. As root (a system unit in an LXC), the proxy part runs as nobody and
// cannot enter the settings folder (0700, root's): the sockets go in /run/coaxial instead.
func runDirFor(cfg string) string {
	if os.Getuid() == 0 {
		return "/run/coaxial"
	}
	return filepath.Join(cfg, "run")
}

// effectiveHome: the invoking user's home under sudo, else $HOME (true root in an LXC keeps /root).
func effectiveHome() string {
	if os.Geteuid() == 0 {
		if su := os.Getenv("SUDO_USER"); su != "" && su != "root" {
			if u, err := user.Lookup(su); err == nil && u.HomeDir != "" {
				return u.HomeDir
			}
		}
	}
	h, _ := os.UserHomeDir()
	return h
}

// userUnitDir: $XDG_CONFIG_HOME/systemd/user when set, else ~/.config/systemd/user (systemd searches one, not both).
func userUnitDir(home string) string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "systemd", "user")
	}
	return filepath.Join(home, ".config", "systemd", "user")
}

func userBusReachable() bool {
	return exec.Command("systemctl", "--user", "show-environment").Run() == nil
}

// adoptUserBus: reach this user's systemd manager from a shell that did not export XDG_RUNTIME_DIR (an LXC
// console, lxc-attach), only when a user unit exists or the user lingers. Without it a user unit is invisible and
// install would add a second, system unit beside it.
func adoptUserBus() {
	if os.Getenv("XDG_RUNTIME_DIR") != "" || os.Getenv("SUDO_USER") != "" {
		return
	}
	dir := "/run/user/" + strconv.Itoa(os.Getuid())
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return
	}
	_, unitErr := os.Stat(filepath.Join(userUnitDir(effectiveHome()), unit))
	lingers := false
	if u, err := user.Current(); err == nil {
		_, lerr := os.Stat(filepath.Join("/var/lib/systemd/linger", u.Username))
		lingers = lerr == nil
	}
	if unitErr != nil && !lingers {
		return
	}
	os.Setenv("XDG_RUNTIME_DIR", dir)
	if !userBusReachable() {
		os.Unsetenv("XDG_RUNTIME_DIR")
	}
}

// systemdUnitExists: the unit is installed in that scope (asked without sudo: reading unit state needs none).
func systemdUnitExists(userScope bool, name string) bool {
	args := []string{}
	if userScope {
		args = append(args, "--user")
	}
	cmd := exec.Command("systemctl", append(args, "cat", "--no-pager", name)...)
	return cmd.Run() == nil
}

// linuxSystemctlFor: the systemctl mode for the unit: where it IS, and only when it is nowhere, the bus.
func linuxSystemctlFor(name string) (base []string, system bool) {
	hasUserBus := userBusReachable()
	if name != "" {
		if hasUserBus && systemdUnitExists(true, name) {
			return []string{"systemctl", "--user"}, false
		}
		if systemdUnitExists(false, name) {
			if os.Geteuid() == 0 {
				return []string{"systemctl"}, true
			}
			return []string{"sudo", "systemctl"}, true
		}
	}
	if hasUserBus {
		return []string{"systemctl", "--user"}, false
	}
	if os.Geteuid() == 0 {
		return []string{"systemctl"}, true // root in a container: the system bus directly
	}
	return []string{"sudo", "systemctl"}, true
}

func existingUserUnit(home string) string {
	for _, dir := range []string{userUnitDir(home), filepath.Join(home, ".config", "systemd", "user")} {
		p := filepath.Join(dir, unit)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func systemdUnitBody(system bool, owner, self, wantedBy string) string {
	identity := ""
	if system && owner != "" {
		identity = "User=" + owner + "\n"
	}
	return fmt.Sprintf(`%s
[Unit]
Description=coaxial: IPTV providers through a VPN
After=network-online.target
Wants=network-online.target

[Service]
%sExecStart=%s run
WorkingDirectory=%s
Environment=COAXIAL_SERVICE=1
Restart=always
RestartSec=5
LimitNOFILE=65536

[Install]
WantedBy=%s
`, managedUnitMarker, identity, self, filepath.Dir(self), wantedBy)
}

func unitState(path string) (exists, managed bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	return true, strings.Contains(string(b), managedUnitMarker)
}

func unitOwner(path string) string {
	b, _ := os.ReadFile(path)
	owner := ""
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && strings.TrimSpace(k) == "User" {
			owner = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return owner
}

func serviceInstall() int {
	if _, err := exec.LookPath("systemctl"); err != nil {
		fmt.Fprintln(stderr, "coaxial: this system has no systemd; run coaxial with: coaxial run")
		return 1
	}
	adoptUserBus()
	self := realExe()
	offerAddToPath(self)
	base, system := linuxSystemctlFor(unit)
	if userUnit := existingUserUnit(effectiveHome()); system && userUnit != "" && !systemdUnitExists(false, unit) &&
		!(os.Geteuid() == 0 && os.Getenv("SUDO_USER") == "") {
		fmt.Fprintf(stdout, "coaxial is already installed as a user service (%s).\n", userUnit)
		fmt.Fprintln(stdout, "Installing a system service beside it would run a second coaxial on the same ports. Nothing was changed.")
		if os.Getenv("SUDO_USER") != "" {
			fmt.Fprintln(stdout, "To keep the user service, manage it without sudo: coaxial start | stop | restart")
		}
		fmt.Fprintf(stdout, "To switch to a system service, remove the user one first, as that user:\n  systemctl --user disable --now %s; rm -f %s\n", unit, userUnit)
		return 1
	}
	dir, wantedBy := userUnitDir(effectiveHome()), "default.target"
	if system {
		dir, wantedBy = "/etc/systemd/system", "multi-user.target"
	}
	path := filepath.Join(dir, unit)
	exists, managed := unitState(path)
	if exists && !managed {
		fmt.Fprintf(stdout, "Not writing %s: it was not made by coaxial install, so it is left alone.\n", path)
		fmt.Fprintln(stdout, "To replace it deliberately: coaxial uninstall && coaxial install")
		return 1
	}
	owner := ""
	if system {
		if exists {
			owner = unitOwner(path) // (kept: a re-install from another shell must not re-point it)
		} else if owner = os.Getenv("SUDO_USER"); owner == "" {
			if u, err := user.Current(); err == nil {
				owner = u.Username
			}
		}
		if owner == "" {
			owner = "root"
		}
	}
	body := systemdUnitBody(system, owner, self, wantedBy)
	if system && os.Geteuid() != 0 {
		_ = exec.Command("sudo", "mkdir", "-p", dir).Run()
		w := exec.Command("sudo", "tee", path)
		w.Stdin, w.Stderr = strings.NewReader(body), os.Stderr
		if err := w.Run(); err != nil {
			fmt.Fprintln(stderr, "coaxial: write systemd unit (sudo):", err)
			return 1
		}
	} else {
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			fmt.Fprintln(stderr, "coaxial: write systemd unit:", err)
			return 1
		}
	}
	if !system { // lingering: the user service survives logout and starts at boot
		if u, err := user.Current(); err == nil {
			if out, _ := exec.Command("loginctl", "show-user", u.Username, "-p", "Linger", "--value").Output(); strings.TrimSpace(string(out)) != "yes" {
				if exec.Command("loginctl", "enable-linger", u.Username).Run() != nil {
					_ = streamRun("sudo", "loginctl", "enable-linger", u.Username)
				}
			}
		}
	}
	run := func(args ...string) error {
		return streamRun(base[0], append(append([]string{}, base[1:]...), args...)...)
	}
	_ = run("daemon-reload")
	if err := run("enable", "--now", unit); err != nil {
		return 1
	}
	_ = run("restart", unit) // (an install over a running one takes this program)
	scope := "a user service"
	if system {
		scope = "a system service (as " + owner + ")"
	}
	fmt.Fprintf(stdout, "\ncoaxial runs as %s now, and starts at boot.\nWeb page: %s\nLog: coaxial logs\n", scope, pageURL())
	return 0
}

func serviceUninstall() int {
	adoptUserBus()
	removedAny := false
	for _, userScope := range []bool{true, false} {
		if !systemdUnitExists(userScope, unit) {
			continue
		}
		removedAny = true
		base := []string{"systemctl"}
		if userScope {
			base = append(base, "--user")
		} else if os.Geteuid() != 0 {
			base = []string{"sudo", "systemctl"}
		}
		_ = streamRun(base[0], append(append([]string{}, base[1:]...), "disable", "--now", unit)...)
		if userScope {
			os.Remove(filepath.Join(userUnitDir(effectiveHome()), unit))
		} else if os.Geteuid() != 0 {
			_ = exec.Command("sudo", "rm", "-f", "/etc/systemd/system/"+unit).Run()
		} else {
			os.Remove("/etc/systemd/system/" + unit)
		}
		_ = streamRun(base[0], append(append([]string{}, base[1:]...), "daemon-reload")...)
	}
	var leftover []string
	for _, userScope := range []bool{true, false} {
		if systemdUnitExists(userScope, unit) {
			leftover = append(leftover, map[bool]string{true: "user", false: "system"}[userScope])
		}
	}
	userPath := filepath.Join(userUnitDir(effectiveHome()), unit)
	_, statErr := os.Stat(userPath)
	switch {
	case len(leftover) > 0:
		fmt.Fprintf(stdout, "The coaxial service could NOT be fully removed: still present in the %s scope.\n", strings.Join(leftover, " and "))
		return 1
	case !userBusReachable() && statErr == nil:
		fmt.Fprintf(stdout, "Could not remove the user service: %s exists, but no user session bus is reachable from here.\n", userPath)
		fmt.Fprintf(stdout, "Remove it as that user, from a normal login:\n  systemctl --user disable --now %s && rm -f %s\n", unit, userPath)
		return 1
	case !removedAny:
		fmt.Fprintln(stdout, "No coaxial service was installed; nothing to remove.")
	default:
		fmt.Fprintf(stdout, "The coaxial service is removed. Your settings are still in %s.\n", home())
	}
	removeFromPath()
	return 0
}

func serviceInstalled() bool {
	adoptUserBus()
	return systemdUnitExists(true, unit) || systemdUnitExists(false, unit)
}

func serviceCtl(action string) int {
	adoptUserBus()
	if !serviceInstalled() {
		fmt.Fprintln(stderr, "coaxial: the service is not installed (coaxial install), or run it with: coaxial run")
		return 1
	}
	base, _ := linuxSystemctlFor(unit)
	if streamRun(base[0], append(append([]string{}, base[1:]...), action, unit)...) != nil {
		return 1
	}
	return 0
}

func serviceStatus() string {
	if !serviceInstalled() {
		return "Service: not installed (coaxial install)"
	}
	base, _ := linuxSystemctlFor(unit)
	if base[0] == "sudo" {
		base = base[1:] // (reading a unit's state needs no password)
	}
	out, _ := exec.Command(base[0], append(append([]string{}, base[1:]...), "is-active", unit)...).Output()
	return "Service: " + strings.TrimSpace(string(out))
}

func followLogs() int {
	adoptUserBus()
	base, system := linuxSystemctlFor(unit)
	args := []string{"-u", unit, "-n", "100", "-f"}
	if !system {
		args = []string{"--user-unit", unit, "-n", "100", "-f"}
	}
	_ = base
	if streamRun("journalctl", args...) != nil {
		return 1
	}
	return 0
}
