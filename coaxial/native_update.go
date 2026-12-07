//go:build native

// Updates of a native build: once a day Coaxial asks its GitHub releases for a newer version (straight, not
// through the VPN: it is about Coaxial, not a provider). The page shows it where the Docker image shows a newer
// gluetun, and "Update now" there, or `coaxial update`, installs it: the release's archive for this system (a zip on macOS, a .tar.gz on Linux) is
// downloaded, checked against the release's SHA-256 list, and its program put in place of this one in one rename.
// Then the service starts the new one. Nothing is installed unasked.
package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// releasesURL: the newest release of Coaxial (a variable for the tests).
var releasesURL = "https://api.github.com/repos/mackid1993/coaxial/releases/latest"

const checkEvery = 24 * time.Hour

type release struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// assetName: the release file for this system.
func assetName() string {
	if runtime.GOOS == "darwin" {
		return "coaxial-macos-universal.zip"
	}
	return "coaxial-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
}

var stampRe = regexp.MustCompile(`^v\d{4}\.\d{2}\.\d{2}\.\d{4}$`)

// newer: release tag a is a later Coaxial than version b (versions are build times, vYYYY.MM.DD.HHMM).
func newer(a, b string) bool {
	if !stampRe.MatchString(a) {
		return false
	}
	return !stampRe.MatchString(b) || a > b
}

func latestRelease(ctx context.Context) (*release, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", releasesURL, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "coaxial/"+version)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.New("GitHub could not be reached")
	}
	defer r.Body.Close()
	if r.StatusCode == 404 {
		return nil, errors.New("no release of Coaxial is published yet")
	}
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub answered %d", r.StatusCode)
	}
	var rel release
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&rel); err != nil {
		return nil, errors.New("GitHub's answer could not be read")
	}
	return &rel, nil
}

func download(ctx context.Context, address string, limit int64) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", address, nil)
	req.Header.Set("User-Agent", "coaxial/"+version)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("%s answered %d", address, r.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("the download is larger than any release of Coaxial")
	}
	return data, err
}

// install: the release's program for this system, checked, put in place of this one (file: the program file).
func install(ctx context.Context, rel *release, file string) error {
	var archiveURL, sumsURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case assetName():
			archiveURL = a.URL
		case "SHA256SUMS":
			sumsURL = a.URL
		}
	}
	if archiveURL == "" || sumsURL == "" {
		return fmt.Errorf("release %s has no %s with its SHA256SUMS", rel.Tag, assetName())
	}
	sums, err := download(ctx, sumsURL, 1<<20)
	if err != nil {
		return err
	}
	want := ""
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 && strings.TrimPrefix(f[1], "*") == assetName() {
			want = strings.ToLower(f[0])
		}
	}
	if want == "" {
		return fmt.Errorf("SHA256SUMS of %s does not list %s", rel.Tag, assetName())
	}
	data, err := download(ctx, archiveURL, 200<<20)
	if err != nil {
		return err
	}
	if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != want {
		return fmt.Errorf("%s does not match its SHA-256 in the release: not installed", assetName())
	}
	prog, err := programIn(assetName(), data)
	if err != nil {
		return err
	}
	tmp := file + ".new"
	if err := os.WriteFile(tmp, prog, 0o755); err != nil {
		return fmt.Errorf("the new program could not be written next to this one: %s", plain(err))
	}
	if out, err := exec.Command(tmp, "version").Output(); err != nil || strings.TrimSpace(string(out)) == "" {
		os.Remove(tmp)
		return errors.New("the new program does not run on this system: not installed")
	}
	if err := os.Rename(tmp, file); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// nativeCheckUpdate: checkProgram in a native build. The launcher's timer asks every 3 hours; GitHub is asked once
// a day of those (the button asks at once).
func (l *launcher) nativeCheckUpdate(who string) map[string]any {
	l.mu.Lock()
	recent := !l.updAt.IsZero() && time.Since(l.updAt) < checkEvery
	l.mu.Unlock()
	if who == "hourly" && recent {
		return l.programUpdate()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rel, err := latestRelease(ctx)
	l.mu.Lock()
	l.updAt = time.Now()
	if err != nil {
		l.updErr = plain(err)
		l.mu.Unlock()
		say("update check (%s): %s", who, plain(err))
		return l.programUpdate()
	}
	l.updErr, l.updDigest = "", version
	if newer(rel.Tag, version) {
		l.updDigest = rel.Tag
	}
	l.mu.Unlock()
	if newer(rel.Tag, version) {
		say("update check (%s): Coaxial %s is out (this is %s); update from the web page or with: coaxial update", who, rel.Tag, version)
	} else {
		say("update check (%s): this is the newest Coaxial (%s)", who, version)
	}
	return l.programUpdate()
}

// underService: started by the service (systemd or launchd), which starts it again when it ends.
func underService() bool { return os.Getenv("COAXIAL_SERVICE") == "1" }

// nativeUpdateNow: "Update now" on the page: the newer Coaxial is installed, then this one ends and the
// service starts the new one (the page warned that what plays stops).
func (l *launcher) nativeUpdateNow(w http.ResponseWriter) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	rel, err := latestRelease(ctx)
	if err == nil && !newer(rel.Tag, version) {
		err = errors.New("this is already the newest Coaxial")
	}
	if err == nil {
		say("update: installing Coaxial %s, asked for from the web interface", rel.Tag)
		err = install(ctx, rel, realExe())
	}
	l.mu.Lock()
	p := l.prog
	l.mu.Unlock()
	prog := map[string]string{"version": p.Version, "source": p.Source, "digest": short(p.Digest)}
	if err != nil {
		warn("update: %s", plain(err))
		writeJSON(w, 200, map[string]any{"ok": false, "message": "Coaxial was not updated: " + plain(err), "program": prog, "update": l.programUpdate()})
		return
	}
	msg := "Coaxial " + rel.Tag + " is installed. Coaxial is starting again; the page comes back in a few seconds."
	if !underService() {
		msg = "Coaxial " + rel.Tag + " is installed. Start Coaxial again (coaxial run) to use it."
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": msg, "program": prog, "update": l.programUpdate()})
	if underService() {
		say("update: Coaxial %s installed; stopping so the service starts it", rel.Tag)
		time.AfterFunc(time.Second, func() { l.quit <- 0 })
	}
}

// programIn: the coaxial program inside a release archive (a .zip or a .tar.gz), read here: no unzip or tar
// program is needed on the machine.
func programIn(name string, data []byte) ([]byte, error) {
	var prog []byte
	switch {
	case strings.HasSuffix(name, ".zip"):
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if filepath.Base(f.Name) == "coaxial" && !f.FileInfo().IsDir() {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				prog, err = io.ReadAll(io.LimitReader(rc, 300<<20))
				rc.Close()
				if err != nil {
					return nil, err
				}
			}
		}
	case strings.HasSuffix(name, ".tar.gz"):
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			if filepath.Base(h.Name) == "coaxial" && h.Typeflag == tar.TypeReg {
				if prog, err = io.ReadAll(io.LimitReader(tr, 300<<20)); err != nil {
					return nil, err
				}
			}
		}
	default:
		return nil, fmt.Errorf("%s is not a .zip or a .tar.gz", name)
	}
	if len(prog) < 1<<20 {
		return nil, fmt.Errorf("%s holds no coaxial program", name)
	}
	return prog, nil
}
