//go:build native && darwin

// The service on macOS, as corten-matrix does it: a LaunchAgent in ~/Library/LaunchAgents that runs
// `coaxial run` as you, from login, and starts it again whenever it ends (also after an update). No sudo, no
// root. The log goes to coaxial.log next to the program.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const label = "com.mackid1993.coaxial"

func plistPath() string {
	return filepath.Join(os.Getenv("HOME"), "Library", "LaunchAgents", label+".plist")
}

func logPath() string { return filepath.Join(home(), "coaxial.log") }

func logNote() string { return ", coaxial.log (the service's log; or: coaxial logs)" }

func gui() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// watchParent: macOS has no parent-death signal. A part whose launcher is gone ends by itself.
func watchParent() {
	parent := os.Getppid()
	go func() {
		for range time.Tick(time.Second) {
			if os.Getppid() != parent {
				os.Exit(0)
			}
		}
	}()
}

// logToFile: launchd writes the program's output into coaxial.log (StandardOutPath); nothing to do here.
func logToFile() {}

// runDirFor: the private sockets' folder (inside the settings folder, which is the user's own).
func runDirFor(cfg string) string { return filepath.Join(cfg, "run") }

func xmlEsc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

func plistBody(self string) string {
	dir := filepath.Dir(self)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>run</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>WorkingDirectory</key><string>%s</string>
  <key>EnvironmentVariables</key><dict><key>COAXIAL_SERVICE</key><string>1</string></dict>
  <key>SoftResourceLimits</key><dict><key>NumberOfFiles</key><integer>65536</integer></dict>
  <key>HardResourceLimits</key><dict><key>NumberOfFiles</key><integer>65536</integer></dict>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, label, xmlEsc(self), xmlEsc(dir), xmlEsc(logPath()), xmlEsc(logPath()))
}

// serviceInstall: the LaunchAgent written and loaded, as corten-matrix's install-service does.
func serviceInstall() int {
	self := realExe()
	offerAddToPath(self)
	plist := plistPath()
	os.MkdirAll(filepath.Dir(plist), 0o755)
	_ = exec.Command("launchctl", "bootout", gui()+"/"+label).Run()
	_ = exec.Command("launchctl", "unload", plist).Run()
	if err := os.WriteFile(plist, []byte(plistBody(self)), 0o644); err != nil {
		fmt.Fprintln(stderr, "coaxial: write launchd plist:", err)
		return 1
	}
	if exec.Command("launchctl", "bootstrap", gui(), plist).Run() != nil {
		if err := streamRun("launchctl", "load", "-w", plist); err != nil {
			fmt.Fprintf(stdout, "\nCould not load the service. Run coaxial by hand: %s run\n", self)
			return 1
		}
	}
	_ = exec.Command("launchctl", "kickstart", "-k", gui()+"/"+label).Run()
	fmt.Fprintf(stdout, "\ncoaxial is running as a service, and starts again whenever you log in.\nWeb page: %s\nLog: coaxial logs (%s)\n", pageURL(), logPath())
	return 0
}

func serviceUninstall() int {
	plist := plistPath()
	_ = exec.Command("launchctl", "unload", "-w", plist).Run()
	_ = exec.Command("launchctl", "bootout", gui()+"/"+label).Run()
	_ = os.Remove(plist)
	// Report what is true: a plist left there reloads at login.
	if _, err := os.Stat(plist); err == nil {
		fmt.Fprintf(stdout, "The coaxial service could NOT be removed: %s still exists.\n", plist)
		fmt.Fprintf(stdout, "Remove it by hand:\n  launchctl bootout %s/%s ; rm -f %s\n", gui(), label, plist)
		return 1
	}
	removeFromPath()
	fmt.Fprintf(stdout, "The coaxial service is removed. Your settings are still in %s.\n", home())
	return 0
}

func serviceInstalled() bool {
	_, err := os.Stat(plistPath())
	return err == nil
}

// serviceCtl: start, stop, restart, as corten-matrix's serviceCtlOne does on a Mac.
func serviceCtl(action string) int {
	if !serviceInstalled() {
		fmt.Fprintln(stderr, "coaxial: the service is not installed (coaxial install), or run it with: coaxial run")
		return 1
	}
	plist := plistPath()
	var err error
	switch action {
	case "start":
		err = streamRun("launchctl", "load", "-w", plist)
	case "stop":
		err = streamRun("launchctl", "unload", "-w", plist)
	case "restart":
		err = streamRun("launchctl", "kickstart", "-k", gui()+"/"+label)
	}
	if err != nil {
		return 1
	}
	return 0
}

func serviceStatus() string {
	if !serviceInstalled() {
		return "Service: not installed (coaxial install)"
	}
	out, err := exec.Command("launchctl", "list", label).Output()
	if err != nil {
		return "Service: installed, stopped (coaxial start)"
	}
	if strings.Contains(string(out), `"PID" =`) {
		return "Service: running"
	}
	return "Service: loaded, not running"
}

func followLogs() int {
	if _, err := os.Stat(logPath()); err != nil {
		fmt.Fprintln(stderr, "coaxial: no log yet at", logPath())
		return 1
	}
	if streamRun("tail", "-n", "100", "-F", logPath()) != nil {
		return 1
	}
	return 0
}
