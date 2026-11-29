package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tryProgram: a program that answers and leaves with 0 runs here; one that leaves with an error, is not there,
// or does not answer in 10 s does not.
func TestCovGTryProgram(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) string {
		file := filepath.Join(dir, name)
		os.WriteFile(file, []byte("#!/bin/sh\n"+body+"\n"), 0o755)
		return file
	}
	if err := tryProgram(script("good", `[ "$1 $2" = "format-servers -help" ] || exit 9; exit 0`)); err != nil {
		t.Errorf("a program that answers: %v", err)
	}
	var left *exec.ExitError
	if err := tryProgram(script("bad", "exit 3")); !errors.As(err, &left) || left.ExitCode() != 3 {
		t.Errorf("a program that leaves with 3: %v", err)
	}
	if err := tryProgram(filepath.Join(dir, "none")); err == nil {
		t.Errorf("a program that is not there runs")
	}
	began := time.Now()
	err := tryProgram(script("slow", "exec sleep 40"))
	if took := time.Since(began); err == nil || err.Error() != "it did not answer in 10 s" || took < 9*time.Second || took > 20*time.Second {
		t.Errorf("a program that does not answer: %v after %v", err, took)
	}
}

// cvgWeb: a registry stand-in that answers each path with what its function says.
func cvgWeb(t *testing.T, paths map[string]http.HandlerFunc) *fetcher {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := paths[r.URL.Path]; h != nil {
			h(w, r)
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	return &fetcher{ctx: context.Background(), client: srv.Client(), reg: registry{"fake/r/g", srv.URL, srv.URL + "/token", "r/g"}}
}

func cvgSays(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(text)) }
}

// cvgCut: says it sends data and total bytes, sends data alone and hangs up.
func cvgCut(data []byte, total int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(total))
		w.Write(data)
	}
}

func cvgErr(t *testing.T, what string, err error, part string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		t.Errorf("%s: got %v, want an error with %q", what, err, part)
	}
}

// What a registry can answer wrong, one small answer at a time.
func TestCovGFetcherSmallAnswers(t *testing.T) {
	zeros := "sha256:" + strings.Repeat("0", 64)
	f := cvgWeb(t, map[string]http.HandlerFunc{
		"/cut":                    cvgCut([]byte("0123456789"), 100),
		"/big":                    cvgSays(strings.Repeat("x", 100)),
		"/token":                  cvgSays(`{"access_token":"abc"}`),
		"/v2/r/g/manifests/notag": cvgSays(`{}`),
		"/v2/r/g/blobs/" + zeros:  cvgSays(`not what was asked for`),
	})
	if r, err := f.get("http://198.51.100.1/\x7f", ""); r != nil || err == nil {
		t.Errorf("an address that cannot be asked: %v, %v", r, err)
	}
	_, _, err := f.small(f.reg.base+"/cut", "", 1000)
	cvgErr(t, "an answer that breaks off", err, "EOF")
	_, _, err = f.small(f.reg.base+"/big", "", 10)
	cvgErr(t, "an answer past the limit", err, "the answer is too large")
	if f.bytes != 0 {
		t.Errorf("%d bytes counted for answers that were refused", f.bytes)
	}
	if err := f.login(); err != nil || f.bearer != "abc" {
		t.Errorf("a token named access_token: %v, %q", err, f.bearer)
	}
	_, _, err = f.manifest("notag")
	cvgErr(t, "a tag with no digest named", err, "the registry named no sha256 digest for the tag")
	_, err = f.blob(zeros, 1000)
	cvgErr(t, "a blob that is not what its digest says", err, "a blob does not match its digest")
	_, err = f.blob("sha256:"+strings.Repeat("1", 64), 1000)
	cvgErr(t, "a blob the registry does not have", err, "answered 404")

	f = cvgWeb(t, map[string]http.HandlerFunc{"/token": cvgSays(`{}`)})
	cvgErr(t, "an answer with no token", f.login(), "no token in the registry's answer")
	if f.bearer != "" {
		t.Errorf("a token was taken from an answer without one: %q", f.bearer)
	}
}

// cvgTar: a tar file (not gzipped) of the files given, in that order.
func cvgTar(files ...[2]string) []byte {
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, f := range files {
		w.WriteHeader(&tar.Header{Name: f[0], Mode: 0o755, Size: int64(len(f[1])), Typeflag: tar.TypeReg})
		w.Write([]byte(f[1]))
	}
	w.Close()
	return buf.Bytes()
}

// A layer that cannot be read, is not named whole, is not there or breaks off is refused, and nothing is kept.
func TestCovGLayerRefused(t *testing.T) {
	whole := append(cvgTar([2]string{"etc/x", "x"}), make([]byte, 64<<10)...)
	digest := "sha256:" + sumHex(whole)
	f := cvgWeb(t, map[string]http.HandlerFunc{"/v2/r/g/blobs/" + digest: cvgCut(whole[:len(whole)-(60<<10)], len(whole))})
	dir := t.TempDir()
	_, err := f.layer(descriptor{MediaType: "application/x-zstd", Digest: digest, Size: 10}, dir)
	cvgErr(t, "a layer packed another way", err, "packed in a way this program cannot read")
	_, err = f.layer(descriptor{MediaType: "application/vnd.oci.image.layer.v1.tar", Digest: "sha256:short", Size: 10}, dir)
	cvgErr(t, "a layer with no digest", err, "has no size or digest")
	_, err = f.layer(descriptor{MediaType: "application/vnd.oci.image.layer.v1.tar", Digest: digest, Size: 0}, dir)
	cvgErr(t, "a layer with no size", err, "has no size or digest")
	if f.blobs != 0 {
		t.Errorf("%d layers were asked for that could not be used", f.blobs)
	}
	_, err = f.layer(descriptor{MediaType: "application/vnd.oci.image.layer.v1.tar", Digest: "sha256:" + strings.Repeat("2", 64), Size: 10}, dir)
	cvgErr(t, "a layer the registry does not have", err, "answered 404")
	found, err := f.layer(descriptor{MediaType: "application/vnd.oci.image.layer.v1.tar", Digest: digest, Size: int64(len(whole))}, dir)
	cvgErr(t, "a layer that breaks off", err, "the download broke off")
	if all, _ := os.ReadDir(dir); found != "" || len(all) != 0 {
		t.Errorf("after refused layers: found %q, %d files kept", found, len(all))
	}
}

// What a layer can hold in place of the program.
func TestCovGUnpackProgram(t *testing.T) {
	dir := t.TempDir()
	small := strings.Repeat("p", 1000)
	for what, c := range map[string]struct {
		raw  []byte
		gz   bool
		part string
	}{
		"not gzipped though it says so": {cvgTar([2]string{"etc/x", "x"}), true, "a layer could not be unpacked"},
		"not a tar file":                {bytes.Repeat([]byte("x"), 2048), false, "a layer could not be unpacked"},
		"the program taken out":         {cvgTar([2]string{".wh." + programName, ""}), false, "the image removes its own program"},
		"a program far too small":       {cvgTar([2]string{"etc/x", "x"}, [2]string{"./" + programName, small}), false, "not a plain file of a plausible size (1000 bytes)"},
	} {
		found, err := unpackProgram(bytes.NewReader(c.raw), c.gz, dir)
		cvgErr(t, what, err, c.part)
		if found != "" {
			t.Errorf("%s: a file was kept: %s", what, found)
		}
	}
	if found, err := unpackProgram(bytes.NewReader(cvgTar([2]string{"etc/x", "x"}, [2]string{"bin/" + programName, small})), false, dir); found != "" || err != nil {
		t.Errorf("a layer without the program: %q, %v", found, err)
	}
	prog := string(fakeProgram(2, 62, minProgram+10))
	if found, err := unpackProgram(bytes.NewReader(cvgTar([2]string{programName, prog})), false, filepath.Join(dir, "none")); found != "" || err == nil {
		t.Errorf("a folder that is not there: %q, %v", found, err)
	}
	// the layer ends in the middle of the program
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	w.WriteHeader(&tar.Header{Name: programName, Mode: 0o755, Size: int64(len(prog)), Typeflag: tar.TypeReg})
	w.Write([]byte(prog[:5000]))
	found, err := unpackProgram(bytes.NewReader(buf.Bytes()[:4000]), false, dir)
	cvgErr(t, "a program cut short", err, "the program could not be unpacked")
	if found == "" || filepath.Dir(found) != dir {
		t.Errorf("a program cut short: the file to remove was not named (%q)", found)
	}
	os.Remove(found)
	if all, _ := os.ReadDir(dir); len(all) != 0 {
		t.Errorf("%d files were left behind", len(all))
	}
}

// checkELF: an architecture not in the list is taken on its ELF mark; a big-endian program is read that way.
func TestCovGCheckELFOtherMachines(t *testing.T) {
	if err := checkELF(fakeProgram(2, 8, 64), "mips64"); err != nil {
		t.Errorf("an architecture not in the list: %v", err)
	}
	big := fakeProgram(2, 0, 64)
	big[5], big[18], big[19] = 2, 0, 22
	if err := checkELF(big, "s390x"); err != nil {
		t.Errorf("a big-endian s390x program: %v", err)
	}
	big[18], big[19] = 22, 0
	cvgErr(t, "a big-endian program read the wrong way round", checkELF(big, "s390x"), "another kind of processor")
}

// checkProgramFile: no file, a file far too small, a link, and a file that may not be read are all refused.
func TestCovGCheckProgramFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := checkProgramFile(filepath.Join(dir, "none"), "amd64"); !os.IsNotExist(err) {
		t.Errorf("no file: %v", err)
	}
	small := filepath.Join(dir, "small")
	os.WriteFile(small, fakeProgram(2, 62, 1000), 0o755)
	_, err := checkProgramFile(small, "amd64")
	cvgErr(t, "a file far too small", err, "not a plain file of a plausible size (1000 bytes)")
	good := filepath.Join(dir, "good")
	os.WriteFile(good, fakeProgram(2, 62, minProgram+10), 0o600)
	if sum, err := checkProgramFile(good, "amd64"); err != nil || sum != sumHex(fakeProgram(2, 62, minProgram+10)) {
		t.Fatalf("control: a good program: %q, %v", sum, err)
	}
	os.Symlink(good, filepath.Join(dir, "link"))
	_, err = checkProgramFile(filepath.Join(dir, "link"), "amd64")
	cvgErr(t, "a link to a program", err, "not a plain file")
	if os.Getuid() != 0 {
		return
	}
	os.Chmod(dir, 0o755)
	os.Chmod(filepath.Dir(dir), 0o755)
	asProxyPart(func() { _, err = checkProgramFile(good, "amd64") })
	if !os.IsPermission(err) {
		t.Errorf("a program another user may not read: %v", err)
	}
}

// A note or copy that cannot be written or read back is an error, not a silent success.
func TestCovGNotesAndCache(t *testing.T) {
	dir := t.TempDir()
	if err := writeWhole(filepath.Join(dir, "none", "x.json"), map[string]string{"a": "b"}); err == nil {
		t.Errorf("a note in a folder that is not there was written")
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	os.MkdirAll(filepath.Join(dir, strings.Repeat("a", 64)), 0o755)
	os.WriteFile(filepath.Join(dir, strings.Repeat("a", 64), "info.json"), []byte(`{"digest":"`+digest+`"}`), 0o644)
	_, err := cached(dir, digest, "amd64")
	cvgErr(t, "a copy whose note has no checksum", err, "its info.json is damaged")

	note := filepath.Join(dir, "skip.json")
	keepNote(note, []byte("as before"), true)
	if data, _ := os.ReadFile(note); string(data) != "as before" {
		t.Errorf("a note put back: %q", data)
	}
	keepNote(note, nil, false)
	if _, err := os.Stat(note); !os.IsNotExist(err) {
		t.Errorf("a note that was not there before is still there: %v", err)
	}
}

// cvgImage adds an image to the fake registry under tag: its description and its layers (plain tar files).
func cvgImage(f *fakeRegistry, tag, about string, layers ...[]byte) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	put := func(data []byte, media string) descriptor {
		d := "sha256:" + sumHex(data)
		f.blobs[d] = data
		return descriptor{Digest: d, Size: int64(len(data)), MediaType: media}
	}
	var ls []descriptor
	for _, l := range layers {
		ls = append(ls, put(l, "application/vnd.oci.image.layer.v1.tar"))
	}
	m, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mediaManifest, "config": put([]byte(about), ""), "layers": ls})
	return cvgManifest(f, tag, m)
}

// cvgManifest: (f.mu held) a manifest of these bytes under tag.
func cvgManifest(f *fakeRegistry, tag string, data []byte) string {
	d := "sha256:" + sumHex(data)
	f.manifests[d] = data
	if tag != "" {
		f.tags[tag] = d
	}
	return d
}

// Images that cannot be used, each refused with its reason and nothing kept; and one with no version label.
func TestCovGFetchProgramRefusals(t *testing.T) {
	f := newFakeRegistry(t)
	amd := `{"architecture":"amd64","os":"linux"}`
	base := cvgTar([2]string{"etc/x", "x"})
	f.mu.Lock()
	cvgManifest(f, "junk", []byte("this is no manifest"))
	inner := cvgManifest(f, "", []byte("nor is this one"))
	idx, _ := json.Marshal(map[string]any{"manifests": []any{map[string]any{"digest": inner, "platform": map[string]string{"architecture": "amd64", "os": "linux"}}}})
	cvgManifest(f, "idxjunk", idx)
	cvgManifest(f, "empty", []byte(`{"schemaVersion":2}`))
	gone, _ := json.Marshal(map[string]any{"config": descriptor{Digest: "sha256:" + strings.Repeat("3", 64), Size: 5}, "layers": []descriptor{{Digest: "sha256:" + strings.Repeat("4", 64), Size: 5}}})
	cvgManifest(f, "noconfig", gone)
	f.mu.Unlock()
	cvgImage(f, "noprog", amd, base)
	cvgImage(f, "wrongcpu", amd, base, cvgTar([2]string{programName, string(fakeProgram(2, 183, minProgram+10))}))
	plainTag := cvgImage(f, "nolabel", amd, base, cvgTar([2]string{programName, string(fakeProgram(2, 62, minProgram+10))}))

	bin := filepath.Join(t.TempDir(), "bin")
	for tag, part := range map[string]string{
		"junk":     "the manifest could not be read",
		"idxjunk":  "the manifest could not be read",
		"empty":    "the manifest names no image",
		"noconfig": "answered 404",
		"noprog":   "no layer of the image holds /" + programName,
		"wrongcpu": "the downloaded program is refused",
	} {
		p, _, err := fetchProgram(context.Background(), f.Client(), f.reg(), tag, "amd64", bin)
		cvgErr(t, tag, err, part)
		if all, _ := os.ReadDir(bin); p.Path != "" || len(all) != 0 {
			t.Errorf("%s: a program was handed out (%q) or %d files were kept", tag, p.Path, len(all))
		}
	}
	file := filepath.Join(t.TempDir(), "a-file")
	os.WriteFile(file, []byte("x"), 0o644)
	_, _, err := fetchProgram(context.Background(), f.Client(), f.reg(), "nolabel", "amd64", filepath.Join(file, "bin"))
	cvgErr(t, "a settings folder that cannot be written", err, "not a directory")

	p, got, err := fetchProgram(context.Background(), f.Client(), f.reg(), "nolabel", "amd64", bin)
	if err != nil || p.Version != "nolabel" || p.Digest != plainTag || p.Source != "downloaded" || got.blobs != 1 {
		t.Fatalf("an image with no version label: %+v, %v", p, err)
	}
	if sum, err := checkProgramFile(p.Path, "amd64"); err != nil || sum != p.Sum {
		t.Errorf("the program kept is not the one sent: %v", err)
	}
}

func cvgRegistries(t *testing.T, try func(string) error, regs ...registry) {
	oldRegs, oldTry := registries, tryProgram
	t.Cleanup(func() { registries, tryProgram = oldRegs, oldTry })
	registries, tryProgram = regs, try
}

func cvgRuns(string) error { return nil }

// A downloaded program that does not run here is thrown away, said so, and the built-in one runs.
func TestCovGChooseProgramThatDoesNotRun(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("the canned image is for amd64")
	}
	f := newFakeRegistry(t)
	cvgRegistries(t, func(string) error { return errors.New("cvg cannot run") }, f.reg())
	b := captureLog(t)
	l := &launcher{dir: t.TempDir(), prog: builtinProgram}
	p := l.chooseProgram("single")
	if p.Source != "builtin" || p.Path != gluetun || len(keptPrograms(binDir(l.dir))) != 0 || l.progOK {
		t.Errorf("chosen %+v, %d copies kept, look-up noted as good %v", p, len(keptPrograms(binDir(l.dir))), l.progOK)
	}
	if got := linesWith(b.String(), "does not run here and is not used: cvg cannot run"); len(got) != 1 {
		t.Errorf("the log says so %d times, want once", len(got))
	}
	if got := linesWith(b.String(), "the one built into the image", "its program does not run here"); len(got) != 1 {
		t.Errorf("the line of what was chosen does not give the reason:\n%s", b.String())
	}
}

// The copy checked a moment ago has lost its program: the registry is asked again and it is downloaded anew.
// With the registry out of reach and only a damaged copy kept, the built-in one runs and the log names the copy.
func TestCovGChooseProgramCopyGone(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("the canned image is for amd64")
	}
	f := newFakeRegistry(t)
	cvgRegistries(t, cvgRuns, f.reg())
	l := &launcher{dir: t.TempDir(), prog: builtinProgram}
	first := l.chooseProgram("single")
	if first.Source != "downloaded" {
		t.Fatalf("the first start: %+v", first)
	}
	os.Remove(first.Path)
	f.set("")
	p := l.chooseProgram("single")
	if _, err := os.Stat(p.Path); p.Source != "downloaded" || p.Digest != first.Digest || err != nil || f.asked["blob"] == 0 {
		t.Errorf("after its program was removed: %+v, %v, asked %v", p, err, f.asked)
	}

	os.WriteFile(filepath.Join(filepath.Dir(p.Path), "info.json"), []byte("{}"), 0o644)
	f.Close()
	b := captureLog(t)
	l.progAsked = time.Time{}
	p = l.chooseProgram("single")
	if p.Source != "builtin" {
		t.Errorf("no registry and a damaged copy: %+v", p)
	}
	if got := linesWith(b.String(), "the cached copy "+short(first.Digest)+" is not used: its info.json is damaged"); len(got) != 1 {
		t.Errorf("the damaged copy is named %d times in the log, want once:\n%s", len(got), b.String())
	}
}

// newest: the first registry that answers names the build; when none does, every one's reason is given.
func TestCovGNewestAndCheck(t *testing.T) {
	f := newFakeRegistry(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	dead := registry{"fake/gone", gone.URL, gone.URL + "/token", "r/g"}
	gone.Close()
	cvgRegistries(t, cvgRuns, dead, f.reg())
	d, from, err := newest("latest")
	if err != nil || d != f.index || from != "fake/r/g" {
		t.Errorf("the second registry answers: %q from %q, %v", d, from, err)
	}
	_, _, err = newest("nosuchtag")
	cvgErr(t, "no registry has the tag", err, "fake/gone: no token")
	cvgErr(t, "no registry has the tag", err, "fake/r/g: ")
	cvgErr(t, "no registry has the tag", err, "answered 404")

	// the page's check: an error is shown and logged; with "builtin" nothing is asked and nothing is newer
	b := captureLog(t)
	l := &launcher{dir: t.TempDir(), prog: builtinProgram}
	registries = []registry{dead}
	out := l.checkProgram("cvg")
	if out["error"] == "" || out["available"] != false || out["checked_at"] == "" {
		t.Errorf("a check that failed: %v", out)
	}
	if got := linesWith(b.String(), "update check (cvg) failed: fake/gone: no token"); len(got) != 1 {
		t.Errorf("the failed check is in the log %d times, want once", len(got))
	}
	registries = []registry{f.reg()}
	f.set("")
	fakeServers(t, l) // (gluetun_version is "builtin")
	l.updDigest, l.updErr = f.index, "an older error"
	out = l.checkProgram("cvg")
	if out["available"] != false || out["newest"] != "" || out["error"] != "" || out["checked_at"] == "" || f.asked["token"] != 0 {
		t.Errorf("a check with the built-in program: %v, asked %v", out, f.asked)
	}
}

// The page's "check now" and "update now": only a POST does anything; during a server move the last answer is
// given and the registry left alone; else the registry is asked and a newer build shown.
func TestCovGProgramButtons(t *testing.T) {
	f := newFakeRegistry(t)
	cvgRegistries(t, cvgRuns, f.reg())
	l := &launcher{dir: t.TempDir(), prog: builtinProgram, quit: make(chan int, 4), pickLoaded: true}
	rec := httptest.NewRecorder()
	l.apiProgramCheck(rec, httptest.NewRequest("GET", "/api/program/check", nil))
	if rec.Code != 405 || cvgAnswer(t, rec)["ok"] != false {
		t.Errorf("a GET of check now: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	l.apiProgramUpdate(rec, httptest.NewRequest("GET", "/api/program/update", nil))
	if rec.Code != 405 || cvgAnswer(t, rec)["ok"] != false || f.asked["token"] != 0 {
		t.Errorf("a GET of update now: %d %s, asked %v", rec.Code, rec.Body.String(), f.asked)
	}
	l.pickBusy = true
	rec = httptest.NewRecorder()
	l.apiProgramCheck(rec, httptest.NewRequest("POST", "/api/program/check", nil))
	a := cvgAnswer(t, rec)
	if up, _ := a["update"].(map[string]any); rec.Code != 200 || a["ok"] != true || up["checked_at"] != "" || f.asked["token"] != 0 {
		t.Errorf("check now during a server move: %d %s, asked %v", rec.Code, rec.Body.String(), f.asked)
	}
	l.pickBusy = false
	rec = httptest.NewRecorder()
	l.apiProgramCheck(rec, httptest.NewRequest("POST", "/api/program/check", nil))
	a = cvgAnswer(t, rec)
	if up, _ := a["update"].(map[string]any); rec.Code != 200 || a["ok"] != true || up["newest"] != short(f.index) || up["available"] != true || up["checked_at"] == "" || up["error"] != "" {
		t.Errorf("check now: %d %s", rec.Code, rec.Body.String())
	}

	// update now with the built-in program: the VPN is started again and the answer says what runs
	fakeServers(t, l)
	bin := binDir(l.dir)
	os.MkdirAll(bin, 0o755)
	writeWhole(filepath.Join(bin, "skip.json"), map[string]string{"digest": f.index})
	rec = httptest.NewRecorder()
	l.apiProgramUpdate(rec, httptest.NewRequest("POST", "/api/program/update", nil))
	a = cvgAnswer(t, rec)
	if prog, _ := a["program"].(map[string]any); rec.Code != 200 || a["ok"] != true || prog["source"] != "builtin" || a["update"] == nil {
		t.Errorf("update now: %d %s", rec.Code, rec.Body.String())
	}
	if skipped(bin) != "" {
		t.Errorf("update now left a build marked as left alone: %s", skipped(bin))
	}
}
