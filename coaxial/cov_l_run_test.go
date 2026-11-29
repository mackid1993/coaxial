package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// cvlClient: a web client that keeps no connection open after an answer.
func cvlClient() *http.Client {
	return &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
}

// cvlGet: one GET, its status and body ("", 0 when nothing answered).
func cvlGet(url string) (int, string, http.Header) {
	r, err := cvlClient().Get(url)
	if err != nil {
		return 0, "", nil
	}
	defer r.Body.Close()
	data, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(data), r.Header
}

// cvlBusyPort: a port held open for the length of the test, so nothing else can listen on it.
func cvlBusyPort(t *testing.T) int {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// cvlStdout: what do prints on the standard output.
func cvlStdout(t *testing.T, do func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stdout
	os.Stdout = w
	got := make(chan string, 1)
	go func() { data, _ := io.ReadAll(r); got <- string(data) }()
	func() {
		defer func() { os.Stdout = was; w.Close() }()
		do()
	}()
	out := <-got
	r.Close()
	return out
}

// cvlSocket stands in for the proxy part on its inside socket for the length of the test, and gives back the
// paths asked for so far.
func cvlSocket(t *testing.T, h http.HandlerFunc) (asked func() []string) {
	ln, err := net.Listen("unix", insideSocket)
	if err != nil {
		t.Skip("the proxy part's socket is in use here")
	}
	var mu sync.Mutex
	var paths []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.RequestURI())
		mu.Unlock()
		h(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, paths...)
	}
}

// cvlScript writes a shell script that stands in for a program, and gives back its path.
func cvlScript(t *testing.T, body string) string {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no shell here")
	}
	file := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(file, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return file
}

// The settings folder is COAXIAL_CONFIG when that is set, else /config.
func TestCovLConfigDir(t *testing.T) {
	t.Setenv("COAXIAL_CONFIG", "/somewhere/else")
	if got := configDir(); got != "/somewhere/else" {
		t.Errorf("configDir() = %q with COAXIAL_CONFIG set", got)
	}
	t.Setenv("COAXIAL_CONFIG", "")
	if got := configDir(); got != "/config" {
		t.Errorf("configDir() = %q with COAXIAL_CONFIG unset, want /config", got)
	}
}

// "coaxial version" prints the version and nothing else.
func TestCovLMainVersion(t *testing.T) {
	was := os.Args
	defer func() { os.Args = was }()
	os.Args = []string{"coaxial", "version"}
	code := cvlExit(t)
	if out := cvlStdout(t, main); out != version+"\n" || *code != 0 {
		t.Errorf("coaxial version printed %q and ended with %d, want %q and 0", out, *code, version+"\n")
	}
}

// cvlExit puts a stand-in in place of the program's exit for this test: the code main ends with (-1: it has not).
func cvlExit(t *testing.T) *int {
	t.Helper()
	code, was := -1, exit
	exit = func(c int) { code = c }
	t.Cleanup(func() { exit = was })
	return &code
}

// Started with no argument the program is the launcher, and ends with the launcher's code.
func TestCovLMainIsTheLauncher(t *testing.T) {
	was := os.Args
	defer func() { os.Args = was }()
	os.Args = []string{"coaxial"}
	t.Setenv("COAXIAL_CONFIG", t.TempDir())
	t.Setenv("COAXIAL_UI_PORT", strconv.Itoa(cvlBusyPort(t)))
	code := cvlExit(t)
	main()
	if *code != 1 {
		t.Errorf("coaxial with the page's port in use ended with %d, want 1", *code)
	}
}

// "coaxial healthcheck" ends with the health check's code: 1 when the page does not answer.
func TestCovLMainHealthcheck(t *testing.T) {
	t.Setenv("COAXIAL_CONFIG", t.TempDir())
	t.Setenv("COAXIAL_UI_PORT", strconv.Itoa(freePort(t)))
	code := -1
	if out := cvlStdout(t, func() { code = mainCode("healthcheck") }); code != 1 || out != "the web interface does not answer\n" {
		t.Errorf("coaxial healthcheck with no page ended with %d and printed %q, want 1 and that the page does not answer", code, out)
	}
}

// "coaxial proxy" reads its settings from standard input: with none it says so and ends with 2.
func TestCovLMainProxyWithoutSettings(t *testing.T) {
	log := captureLog(t)
	was := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	os.Stdin = r
	defer func() { os.Stdin = was; r.Close() }()
	if code := mainCode("proxy"); code != 2 {
		t.Errorf("coaxial proxy with no settings ended with %d, want 2", code)
	}
	if !strings.Contains(log.String(), "the proxy part could not read its settings") {
		t.Errorf("the log does not say the settings could not be read: %s", log.String())
	}
}

// Anything else is answered with how the program is used, and 2.
func TestCovLMainUnknownArgument(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = w
	code := mainCode("nonsense")
	os.Stderr = was
	w.Close()
	said, _ := io.ReadAll(r)
	r.Close()
	if code != 2 || !strings.Contains(string(said), "usage: coaxial [proxy | healthcheck | version]") {
		t.Errorf("coaxial nonsense ended with %d and said %q, want 2 and how it is used", code, said)
	}
}

// At the first start there is no settings.json: a sample is written beside it and the log says what to do.
// When the page's port cannot be opened the launcher says so and ends with 1.
func TestCovLRunLauncherNoSettings(t *testing.T) {
	log := captureLog(t)
	dir := t.TempDir()
	n := cvlBusyPort(t)
	t.Setenv("COAXIAL_CONFIG", dir)
	t.Setenv("COAXIAL_UI_PORT", strconv.Itoa(n))
	if code := runLauncher(); code != 1 {
		t.Errorf("runLauncher() = %d with the page's port in use, want 1", code)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "settings.sample.json")); string(data) != sampleSettings {
		t.Errorf("the sample settings were not written: %q", data)
	}
	if len(linesWith(log.String(), "no settings.json yet")) != 1 {
		t.Errorf("the log does not say there is no settings.json:\n%s", log)
	}
	if len(linesWith(log.String(), "could not open port "+strconv.Itoa(n))) != 1 {
		t.Errorf("the log does not say the port could not be opened:\n%s", log)
	}
}

// A sample that cannot be written is said in the log, and is no reason to stop there.
func TestCovLRunLauncherSampleNotWritable(t *testing.T) {
	log := captureLog(t)
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "no", "such", "folder", "file"), filepath.Join(dir, "settings.sample.json")); err != nil {
		t.Skip("no symbolic links here")
	}
	n := cvlBusyPort(t)
	t.Setenv("COAXIAL_CONFIG", dir)
	t.Setenv("COAXIAL_UI_PORT", strconv.Itoa(n))
	if code := runLauncher(); code != 1 {
		t.Errorf("runLauncher() = %d with the page's port in use, want 1", code)
	}
	if len(linesWith(log.String(), "could not write", "settings.sample.json")) != 1 {
		t.Errorf("the log does not say the sample could not be written:\n%s", log)
	}
	if len(linesWith(log.String(), "no settings.json yet")) != 1 {
		t.Errorf("the launcher did not go on after the sample failed:\n%s", log)
	}
}

// A settings.json that cannot be read is called a settings problem in the log.
func TestCovLRunLauncherUnreadableSettings(t *testing.T) {
	log := captureLog(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"player": nope`), 0o600)
	n := cvlBusyPort(t)
	t.Setenv("COAXIAL_CONFIG", dir)
	t.Setenv("COAXIAL_UI_PORT", strconv.Itoa(n))
	if code := runLauncher(); code != 1 {
		t.Errorf("runLauncher() = %d with the page's port in use, want 1", code)
	}
	if len(linesWith(log.String(), "SETTINGS PROBLEM: settings.json could not be read")) != 1 {
		t.Errorf("the log does not say settings.json could not be read:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(dir, "settings.sample.json")); err == nil {
		t.Error("a sample was written though a settings.json is there")
	}
}

// With a settings.json whose VPN part is not filled in, the launcher serves the page on the port saved, starts
// no VPN, says why on the page, and ends with 0 when it is told to stop.
func TestCovLRunLauncherUntilToldToStop(t *testing.T) {
	log := captureLog(t)
	dir := t.TempDir()
	n := freePort(t)
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"ui":{"port":`+strconv.Itoa(n)+`},"vpn":{"type":"wireguard"}}`), 0o600)
	t.Setenv("COAXIAL_CONFIG", dir)
	t.Setenv("COAXIAL_UI_PORT", "")
	mine := make(chan os.Signal, 8) // (the signal sent below never ends the test program)
	signal.Notify(mine, syscall.SIGTERM)
	defer signal.Stop(mine)
	done := make(chan int, 1)
	go func() { done <- runLauncher() }()
	base := "http://127.0.0.1:" + strconv.Itoa(n)
	code, body := 0, ""
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && code == 0; time.Sleep(20 * time.Millisecond) {
		code, body, _ = cvlGet(base + "/healthz")
	}
	if code != 503 || body != "the VPN is not up\n" {
		t.Errorf("/healthz answered %d %q, want 503 and that the VPN is not up", code, body)
	}
	if code, body, _ := cvlGet(base + "/api/status"); code != 200 || !strings.Contains(body, "The VPN is not started: the VPN settings have a problem (vpn.") {
		t.Errorf("/api/status answered %d %s, want the reason the VPN is not started", code, body)
	}
	time.Sleep(300 * time.Millisecond) // (the launcher is waiting for its signal by now)
	stopped := -1
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && stopped < 0; {
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {
		case stopped = <-done:
		case <-time.After(200 * time.Millisecond):
		}
	}
	if stopped != 0 {
		t.Fatalf("runLauncher() = %d after it was told to stop, want 0 (-1: it did not stop)", stopped)
	}
	if len(linesWith(log.String(), "SETTINGS PROBLEM: vpn.")) == 0 {
		t.Errorf("the log does not name the VPN settings problem:\n%s", log)
	}
	if len(linesWith(log.String(), "WEB INTERFACE: open", ":"+strconv.Itoa(n)+" ")) != 1 {
		t.Errorf("the log does not say where the page is:\n%s", log)
	}
	if len(linesWith(log.String(), "told to stop")) != 1 {
		t.Errorf("the log does not say it was told to stop:\n%s", log)
	}
}

// gluetun's control page set otherwise in the settings is left alone: no key is made up for it. And a VPN
// program that ends after the VPN had come up ends the launcher with 1, so the container starts again whole.
func TestCovLVPNProgramEndsAfterItConnected(t *testing.T) {
	log := captureLog(t)
	old := builtinProgram
	builtinProgram.Path = cvlScript(t, "exec sleep 30")
	defer func() { builtinProgram = old }()
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram}
	l.work.Lock()
	l.startVPN([]string{"HTTP_CONTROL_SERVER_ADDRESS=127.0.0.1:9"}, []string{"SOME_NAME"}, "builtin")
	l.work.Unlock()
	l.mu.Lock()
	c, key, env := l.vpn, l.ctlKey, l.vpnEnv
	l.mu.Unlock()
	if c == nil {
		t.Fatal("the VPN program did not start")
	}
	defer c.cmd.Process.Kill()
	if key != "" {
		t.Errorf("a key was made up (%q) for a control page set otherwise in the settings", key)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "HTTP_CONTROL_SERVER_AUTH_DEFAULT_ROLE=") {
			t.Errorf("the VPN program was given %s for a control page that is not ours", kv)
		}
	}
	l.mu.Lock()
	c.ever = true // the VPN came up
	l.mu.Unlock()
	c.cmd.Process.Kill()
	select {
	case code := <-l.quit:
		if code != 1 {
			t.Errorf("the launcher ends with %d, want 1", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the launcher was not told to end when the connected VPN program ended")
	}
	l.mu.Lock()
	gone, up, note := l.vpn == nil, l.vpnUp, l.vpnNote
	l.mu.Unlock()
	if !gone || up || note != "" {
		t.Errorf("after the VPN program ended: forgotten %v, up %v, note %q", gone, up, note)
	}
	if len(linesWith(log.String(), "the VPN program stopped (", "); stopping")) != 1 {
		t.Errorf("the log does not say the VPN program stopped:\n%s", log)
	}
}

// Stopping nothing does nothing. A program that does not end when asked is killed after the wait.
func TestCovLStopKillsWhatDoesNotEnd(t *testing.T) {
	l := &launcher{quit: make(chan int, 4)}
	begun := time.Now()
	l.stop(nil, 5*time.Second)
	if took := time.Since(begun); took > time.Second {
		t.Errorf("stopping nothing took %v", took)
	}
	cmd := exec.Command(cvlScript(t, "trap '' TERM\nwhile :; do sleep 1; done"))
	if err := cmd.Start(); err != nil {
		t.Skip("the stand-in program does not start here")
	}
	c := &child{cmd: cmd, done: make(chan struct{})}
	go func() { cmd.Wait(); close(c.done) }()
	time.Sleep(300 * time.Millisecond) // (it ignores the signal by now)
	begun = time.Now()
	l.stop(c, 400*time.Millisecond)
	if took := time.Since(begun); took < 400*time.Millisecond || took > 3*time.Second {
		t.Errorf("the stop took %v, want the 400 ms wait and then the kill", took)
	}
	if !c.stopped {
		t.Error("the program is not noted as stopped on purpose")
	}
	st, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !st.Signaled() || st.Signal() != syscall.SIGKILL {
		t.Errorf("the program ended as %v, want killed", cmd.ProcessState)
	}
}

// The proxy part is handed when the VPN came up and the time zone, and nothing of the VPN's own settings.
func TestCovLProxyPartIsToldWhenTheVPNCameUp(t *testing.T) {
	l, starts := vrProxyLauncher(t, "run")
	t.Setenv("TZ", "UTC")
	l.vpnUpAt = time.Unix(1700000000, 0)
	l.work.Lock()
	l.startProxy()
	l.work.Unlock()
	l.mu.Lock()
	c := l.proxy
	l.mu.Unlock()
	if c == nil {
		t.Fatal("the proxy part was not started")
	}
	if !vrWaitStarts(starts, 1, 5*time.Second) {
		t.Error("the proxy part did not run")
	}
	env := "\n" + strings.Join(c.cmd.Env, "\n") + "\n"
	for _, want := range []string{"\nCOAXIAL_VPN_UP_AT=1700000000\n", "\nTZ=UTC\n", "\nCOAXIAL_NAMES_FILE=" + filepath.Join(l.dir, "names.json") + "\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("the proxy part was not given %q:%s", strings.TrimSpace(want), env)
		}
	}
}

// A proxy part that cannot be started (here: it runs without privileges and may not reach the program) is said
// in the log, and none is noted as running.
func TestCovLProxyPartCannotStart(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("only as root is the proxy part started as another user")
	}
	self, err := os.Executable()
	if err != nil {
		t.Skip("the test program cannot be found")
	}
	st, err := os.Stat(filepath.Dir(self))
	if err != nil {
		t.Skip("the test program's folder cannot be read")
	}
	os.Chmod(filepath.Dir(self), 0o700) // only root may enter
	t.Cleanup(func() { os.Chmod(filepath.Dir(self), st.Mode().Perm()) })
	log := captureLog(t)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram}
	l.vpn, l.vpnUp, l.proxyKey = &child{done: make(chan struct{}), ever: true}, true, "{}"
	l.work.Lock()
	l.startProxy()
	l.work.Unlock()
	l.mu.Lock()
	c := l.proxy
	l.mu.Unlock()
	if c != nil {
		l.stopProxy()
		t.Fatal("the proxy part started though it may not reach its program")
	}
	if len(linesWith(log.String(), "the proxy part could not be started")) != 1 {
		t.Errorf("the log does not say the proxy part could not be started:\n%s", log)
	}
}

// A names file that cannot be opened is said in the log, and none is handed over.
func TestCovLNamesFileCannotBeOpened(t *testing.T) {
	log := captureLog(t)
	if f := namesOpen(filepath.Join(t.TempDir(), "no", "such", "folder")); f != nil {
		f.Close()
		t.Error("a names file was opened in a folder that is not there")
	}
	if len(linesWith(log.String(), "the channel names file could not be opened", "names will not be kept")) != 1 {
		t.Errorf("the log does not say the names file could not be opened:\n%s", log)
	}
}

// When the VPN comes up under a proxy part that already runs, the proxy part is told the VPN changed.
func TestCovLWatchTellsProxyPartTheVPNCameUp(t *testing.T) {
	yes, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no program here to stand in for the health check")
	}
	asked := cvlSocket(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })
	log := captureLog(t)
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: program{Path: yes, Source: "builtin"}}
	l.vpn, l.proxy = &child{done: make(chan struct{})}, &child{done: make(chan struct{})}
	t.Cleanup(func() { l.mu.Lock(); l.vpn, l.proxy = nil, nil; l.mu.Unlock() }) // (the loop then idles)
	go l.watchVPN()
	told := false
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && !told; time.Sleep(20 * time.Millisecond) {
		for _, p := range asked() {
			told = told || p == "/vpn-changed"
		}
	}
	if !told {
		t.Errorf("the proxy part was not told the VPN came up; asked: %v", asked())
	}
	l.mu.Lock()
	up, at := l.vpnUp, l.vpnUpAt
	l.mu.Unlock()
	if !up || time.Since(at) > 10*time.Second {
		t.Errorf("the VPN is noted as up %v since %v, want up since just now", up, at)
	}
	if len(linesWith(log.String(), "the VPN is up")) != 1 {
		t.Errorf("the log does not say the VPN is up:\n%s", log)
	}
}

// The image's health check asks the page's /healthz on the port saved, prints its answer, and ends with 0 only
// when that answer is 200.
func TestCovLHealthcheck(t *testing.T) {
	status, text := 200, "ok\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(status)
		io.WriteString(w, text)
	}))
	defer srv.Close()
	_, n, _ := net.SplitHostPort(srv.Listener.Addr().String())
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"ui":{"port":`+n+`},"vpn":{"type":"wireguard"}}`), 0o600)
	t.Setenv("COAXIAL_CONFIG", dir)
	code := -1
	if out := cvlStdout(t, func() { code = healthcheck() }); code != 0 || out != "ok\n" {
		t.Errorf("healthy: healthcheck() = %d, printed %q, want 0 and ok", code, out)
	}
	status, text = 503, "the VPN is not up\n"
	if out := cvlStdout(t, func() { code = healthcheck() }); code != 1 || out != "the VPN is not up\n" {
		t.Errorf("VPN down: healthcheck() = %d, printed %q, want 1 and the reason", code, out)
	}
	// no settings.json: the port Docker opens for the page, where nothing answers
	t.Setenv("COAXIAL_CONFIG", t.TempDir())
	t.Setenv("COAXIAL_UI_PORT", strconv.Itoa(freePort(t)))
	if out := cvlStdout(t, func() { code = healthcheck() }); code != 1 || out != "the web interface does not answer\n" {
		t.Errorf("nothing there: healthcheck() = %d, printed %q, want 1 and that the page does not answer", code, out)
	}
}

// A VPN program stopped on purpose is no trouble: no note for the page, and the launcher goes on.
func TestCovLVPNProgramStoppedOnPurpose(t *testing.T) {
	log := captureLog(t)
	old := builtinProgram
	builtinProgram.Path = cvlScript(t, "exec sleep 30")
	defer func() { builtinProgram = old }()
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4), prog: builtinProgram}
	l.work.Lock()
	l.startVPN(nil, nil, "builtin")
	l.work.Unlock()
	l.mu.Lock()
	c, key := l.vpn, l.ctlKey
	l.mu.Unlock()
	if c == nil {
		t.Fatal("the VPN program did not start")
	}
	defer c.cmd.Process.Kill()
	if len(key) != 48 {
		t.Errorf("the key made up for gluetun's control page is %d letters, want 48", len(key))
	}
	l.stopVPN()
	time.Sleep(100 * time.Millisecond) // (what follows the program's end is done by now)
	l.mu.Lock()
	gone, note := l.vpn == nil, l.vpnNote
	l.mu.Unlock()
	if !gone || note != "" || len(l.quit) != 0 {
		t.Errorf("after the stop: forgotten %v, note %q, told to end %d times; want forgotten and no more", gone, note, len(l.quit))
	}
	if len(linesWith(log.String(), "stopping the VPN")) != 1 || len(linesWith(log.String(), "the VPN program stopped")) != 0 {
		t.Errorf("the log should say the VPN is stopped, and nothing of a VPN program that stopped by itself:\n%s", log)
	}
}

// The whole launcher: it starts the VPN program, sees the VPN come up, and when that program then ends by
// itself the launcher ends with 1, so the container is started again whole. (Runs about 6 s: the first look
// at the VPN is taken after 2 s.)
func TestCovLRunLauncherEndsWithTheVPNProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skip("the test program cannot be found")
	}
	dir := t.TempDir()
	if os.Getuid() == 0 { // the proxy part (this test program, as another user) must not start: it may not reach its program
		st, err := os.Stat(filepath.Dir(self))
		if err != nil {
			t.Skip("the test program's folder cannot be read")
		}
		os.Chmod(filepath.Dir(self), 0o700)
		t.Cleanup(func() { os.Chmod(filepath.Dir(self), st.Mode().Perm()) })
	} else { // (or it stands in for the proxy part: see vrProxyLauncher)
		os.WriteFile(filepath.Join(dir, "vr-proxy"), []byte("run\n"), 0o644)
	}
	log := captureLog(t)
	old := builtinProgram
	builtinProgram.Path = cvlScript(t, "if [ \"$1\" = \"healthcheck\" ]; then exit 0; fi\nsleep 4\nexit 1")
	defer func() { builtinProgram = old }()
	n := freePort(t)
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"ui":{"port":`+strconv.Itoa(n)+`},"vpn":{"service_provider":"fakevpn","type":"wireguard",
		"wireguard_private_key":"KEY","wireguard_addresses":"10.64.0.2/32","gluetun_version":"builtin"}}`), 0o600)
	t.Setenv("COAXIAL_CONFIG", dir)
	done := make(chan int, 1)
	go func() { done <- runLauncher() }()
	select {
	case code := <-done:
		if code != 1 {
			t.Errorf("runLauncher() = %d after the VPN program ended, want 1", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("the launcher did not end when its VPN program did:\n%s", log)
	}
	for _, want := range []string{"starting the VPN (gluetun)", "the VPN is up", "the VPN program stopped (exit status 1); stopping"} {
		if len(linesWith(log.String(), want)) != 1 {
			t.Errorf("the log does not say %q once:\n%s", want, log)
		}
	}
}
