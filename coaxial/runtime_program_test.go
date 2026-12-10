package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The image holds no copy of gluetun. Its program is downloaded at the container's start, and it expects what
// gluetun's own image puts around it: default settings and OpenVPN under names such as openvpn2.7. Those are read
// from the downloaded image's description, and its OpenVPN names are given the closest OpenVPN installed here.

// rpOpenVPN: for this test, the OpenVPN programs installed here are stand-ins saying these versions (file name ->
// version). An empty map: none is installed.
func rpOpenVPN(t *testing.T, have map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, v := range have {
		// (OpenVPN 2.5 and 2.6 end --version with 1; gluetun allows it, so must this)
		os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"OpenVPN "+v+" x86_64-alpine-linux-musl [SSL]\"\nexit 1\n"), 0o755)
	}
	old := openvpnDir
	openvpnDir = dir
	t.Cleanup(func() { openvpnDir = old })
	return dir
}

// rpAbout: an image description shaped like gluetun's own (its OpenVPN steps and its environment, abridged),
// for this machine's processor (ARCH).
const rpAbout = `{"architecture":"ARCH","os":"linux","config":{"Env":["PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
"VPN_SERVICE_PROVIDER=pia","VPN_TYPE=openvpn","OPENVPN_VERSION=2.7","HEALTH_SERVER_ADDRESS=127.0.0.1:9999"],
"Labels":{"org.opencontainers.image.version":"latest"}},"history":[{"created_by":"/bin/sh -c #(nop) ADD file:x in / "},
{"created_by":"RUN |4 VERSION=latest /bin/sh -c apk add --no-cache --update -l wget &&     apk add --no-cache --update -X \"https://dl-cdn.alpinelinux.org/alpine/v3.17/main\" openvpn\\~2.5 &&     mv /usr/sbin/openvpn /usr/sbin/openvpn2.5 &&     apk del openvpn &&     apk add --no-cache --update openvpn ca-certificates iptables iptables-legacy tzdata &&     mv /usr/sbin/openvpn /usr/sbin/openvpn2.7 &&     mkdir /gluetun # buildkit"},
{"created_by":"COPY /tmp/gobuild/entrypoint /gluetun-entrypoint # buildkit"}]}`

// rpImage: gluetun's image as rpAbout describes it, with a stand-in program for this machine, under tag.
func rpImage(t *testing.T, f *fakeRegistry, tag string) string {
	t.Helper()
	kind, known := elfMachine[runtime.GOARCH]
	if !known {
		t.Skip("no ELF machine number known for " + runtime.GOARCH)
	}
	return cvgImage(f, tag, strings.ReplaceAll(rpAbout, "ARCH", runtime.GOARCH),
		cvgTar([2]string{programName, string(fakeProgram(byte(kind[0]), kind[1], minProgram+300))}))
}

func TestRuntimeProgramReadsWhatItsImageGives(t *testing.T) {
	var a imageAbout
	if err := json.Unmarshal([]byte(rpAbout), &a); err != nil {
		t.Fatal(err)
	}
	if got := a.openvpn(); !reflect.DeepEqual(got, []string{"openvpn2.5", "openvpn2.7"}) {
		t.Errorf("the OpenVPN names the image gives: %v", got)
	}
	if got := a.env(); len(got) != 5 || !slices.Contains(got, "VPN_TYPE=openvpn") || !slices.Contains(got, "HEALTH_SERVER_ADDRESS=127.0.0.1:9999") {
		t.Errorf("the image's environment: %v", got)
	}
	// a later gluetun that renames OpenVPN (2.8, 3.0) is read the same way: no number is assumed
	a = imageAbout{}
	json.Unmarshal([]byte(strings.NewReplacer("2.7", "3.0", "2.5", "2.8").Replace(rpAbout)), &a) // (ARCH left in: not read here)
	if got := a.openvpn(); !reflect.DeepEqual(got, []string{"openvpn2.8", "openvpn3.0"}) {
		t.Errorf("renamed: %v", got)
	}
	if got := (imageAbout{}).env(); got == nil || len(got) != 0 {
		t.Errorf("no environment: %#v", got)
	}
}

func TestRuntimeProgramClosestOpenVPN(t *testing.T) {
	have := map[string]string{"/s/openvpn": "2.6.14", "/s/openvpn2.4": "2.4.12"}
	for want, pick := range map[string]string{
		"2.6": "/s/openvpn", "2.7": "/s/openvpn", "2.5": "/s/openvpn", // (2.4 and 2.6 as near to 2.5: the newer)
		"2.4": "/s/openvpn2.4", "2.3": "/s/openvpn2.4", "3.0": "/s/openvpn", "1.9": "/s/openvpn",
	} {
		if got := closestOpenVPN(want, have); got != pick {
			t.Errorf("OpenVPN %s: %s, want %s", want, got, pick)
		}
	}
	if got := closestOpenVPN("2.7", map[string]string{"/s/openvpn": "2.7.1"}); got != "/s/openvpn" {
		t.Errorf("the only one: %q", got)
	}
}

// The names a copy expects lead to the closest OpenVPN here, and they run. With no OpenVPN installed, the copy is
// refused before it is ever started (runsHere). A copy that names none needs nothing.
func TestRuntimeProgramOpenVPNLinks(t *testing.T) {
	rpOpenVPN(t, map[string]string{"openvpn": "2.6.14"})
	old := tryProgram
	tryProgram = func(string) error { return nil }
	t.Cleanup(func() { tryProgram = old })
	p := program{Path: filepath.Join(t.TempDir(), programName), OpenVPN: []string{"openvpn2.5", "openvpn2.7", "../evil", "openvpn/x"}}
	dir, err := openvpnLinks(p)
	if err != nil || dir != filepath.Join(filepath.Dir(p.Path), "path") {
		t.Fatalf("links: %q, %v", dir, err)
	}
	for _, name := range []string{"openvpn2.5", "openvpn2.7"} {
		if v, err := openvpnVersion(filepath.Join(dir, name)); err != nil || v != "2.6.14" {
			t.Errorf("%s: %q, %v", name, v, err)
		}
	}
	if list, _ := os.ReadDir(dir); len(list) != 2 {
		t.Errorf("%d links made, want only the two OpenVPN names", len(list))
	}
	if err := runsHere(p); err != nil {
		t.Errorf("a copy whose OpenVPN runs here: %v", err)
	}
	rpOpenVPN(t, map[string]string{})
	if err := runsHere(p); err == nil || !strings.Contains(err.Error(), "no OpenVPN") {
		t.Errorf("no OpenVPN installed: %v", err)
	}
	if dir, err := openvpnLinks(program{Path: p.Path}); dir != "" || err != nil {
		t.Errorf("a copy that names no OpenVPN: %q, %v", dir, err)
	}
}

// gluetun's environment: its image's defaults, then this container's, Coaxial's and the settings' over them,
// and its OpenVPN links first on PATH.
func TestRuntimeProgramEnv(t *testing.T) {
	got := programEnv([]string{"PATH=/a:/b", "VPN_TYPE=openvpn", "HEALTH_SERVER_ADDRESS=127.0.0.1:9999"},
		[]string{"VPN_TYPE=wireguard", "TZ=America/New_York"}, "/config/gluetun/programs/x/path")
	want := []string{"PATH=/config/gluetun/programs/x/path:/a:/b", "VPN_TYPE=wireguard", "HEALTH_SERVER_ADDRESS=127.0.0.1:9999", "TZ=America/New_York"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("env:\n%v\nwant\n%v", got, want)
	}
	if got := programEnv(nil, []string{"A=1"}, ""); !reflect.DeepEqual(got, []string{"A=1"}) {
		t.Errorf("no defaults, no links: %v", got)
	}
	if got := programEnv(nil, nil, "/l"); !reflect.DeepEqual(got, []string{"PATH=/l:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}) {
		t.Errorf("no PATH given: %v", got)
	}
}

// A download keeps what its image gives with the copy, and a start of the VPN hands gluetun that environment.
func TestRuntimeProgramDownloadKeepsItsNeeds(t *testing.T) {
	f := newFakeRegistry(t)
	cvgRegistries(t, cvgRuns, f.reg())
	rpOpenVPN(t, map[string]string{"openvpn": "2.6.14"})
	rpImage(t, f, "rp")
	l := &launcher{dir: t.TempDir()}
	p := l.chooseProgram("rp")
	if p.Source != "downloaded" || !reflect.DeepEqual(p.OpenVPN, []string{"openvpn2.5", "openvpn2.7"}) || len(p.Env) != 5 {
		t.Fatalf("downloaded: %+v", p)
	}
	kept, err := cached(binDir(l.dir), p.Digest, runtime.GOARCH)
	if err != nil || !reflect.DeepEqual(kept.OpenVPN, p.OpenVPN) || !reflect.DeepEqual(kept.Env, p.Env) {
		t.Errorf("kept: %+v, %v", kept, err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(p.Path), "path", "openvpn2.7")); err != nil {
		t.Errorf("its OpenVPN link: %v", err)
	}
}

// What broke on Nov 29: a newer gluetun named an OpenVPN this image did not have under that name. It died at its
// start, the VPN was down for 2 minutes and the update was undone. Now it is checked before the VPN is stopped:
// the VPN is left running on the build it has, and the newer build is not tried again by itself.
func TestRuntimeProgramUpdateThatCannotRunHereLeavesTheVPNAlone(t *testing.T) {
	vrSocket(t) // (the proxy part answers: nothing plays)
	l, _, vpn, old, newer := vrUpdater(t)
	rpOpenVPN(t, map[string]string{}) // (this image has no OpenVPN the newer build can be given)
	info := filepath.Join(binDir(l.dir), strings.TrimPrefix(newer, "sha256:"), "info.json")
	var p program
	data, _ := os.ReadFile(info)
	json.Unmarshal(data, &p)
	p.OpenVPN = []string{"openvpn2.7"}
	writeWhole(info, p)
	b := captureLog(t)
	l.autoUpdate()
	l.mu.Lock()
	running, prog, failed := l.vpn, l.prog.Digest, l.updFailed
	l.mu.Unlock()
	select {
	case <-vpn.done:
		t.Fatalf("the VPN was stopped for a build that cannot run here")
	default:
	}
	if running != vpn || prog != old || failed != newer {
		t.Errorf("after the update: VPN the same %v, program %s (want %s), left alone %s (want %s)",
			running == vpn, short(prog), short(old), short(failed), short(newer))
	}
	if got := linesWith(b.String(), "could not be had or does not run here; the VPN was left as it is"); len(got) != 1 {
		t.Errorf("the log says so %d times, want once:\n%s", len(got), b.String())
	}
	if got := linesWith(b.String(), "stopping the VPN"); len(got) != 0 {
		t.Errorf("the VPN was stopped: %v", got)
	}
}

// A first start with nothing kept and gluetun's registry out of reach: no VPN is started, the page says the
// program is downloading, and it is tried again until it is in; then the note goes and the VPN can start.
func TestRuntimeProgramFirstStartDownloadsAndSaysSo(t *testing.T) {
	f := newFakeRegistry(t)
	var open atomic.Bool
	f.open = open.Load
	rpImage(t, f, defaultGluetunVersion) // (no settings yet: the release Coaxial runs by default)
	rpOpenVPN(t, map[string]string{"openvpn": "2.6.14"})
	cvgRegistries(t, cvgRuns, f.reg())
	oldEvery := retryEvery
	retryEvery = 100 * time.Millisecond
	t.Cleanup(func() { retryEvery = oldEvery })
	l := &launcher{dir: t.TempDir(), quit: make(chan int, 4)} // (no settings yet: the program is fetched anyway)
	done := make(chan struct{})
	go func() { l.ensureProgram(); close(done) }()
	note := func() string { l.mu.Lock(); defer l.mu.Unlock(); return l.vpnNote }
	for end := time.Now().Add(5 * time.Second); note() != downloadingNote && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if note() != downloadingNote {
		t.Fatalf("no program and no registry: the page says %q", note())
	}
	l.startVPN(nil, nil, "latest")
	l.mu.Lock()
	started := l.vpn != nil
	l.mu.Unlock()
	if started || note() != downloadingNote {
		t.Errorf("a VPN start with no program: started %v, the page says %q", started, note())
	}
	open.Store(true) // (with nothing kept, a look-up that failed is not waited out for retryAfter)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the program was not downloaded once the registry answered")
	}
	l.mu.Lock()
	p := l.prog
	l.mu.Unlock()
	if p.Path == "" || p.Source != "downloaded" || note() != "" {
		t.Errorf("once it is in: %+v, the page says %q", p, note())
	}
}

// A "builtin" left in the settings by an earlier build reads as "latest" and is not a settings problem.
func TestRuntimeProgramBuiltinSettingReadsAsLatest(t *testing.T) {
	s := &settings{}
	s.parse([]byte(`{"vpn":{"service_provider":"custom","type":"wireguard","gluetun_version":"builtin"}}`))
	if tag, ok := s.gluetunVersion(); tag != "latest" || !ok {
		t.Errorf("builtin: %q %v", tag, ok)
	}
	for _, e := range s.validate() {
		if e.Field == "vpn.gluetun_version" {
			t.Errorf("builtin is a settings problem: %s", e.Message)
		}
	}
}
