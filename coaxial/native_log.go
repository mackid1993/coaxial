//go:build native

// The log of a native build run as a service: coaxial.log next to the program, started anew past 10 MB, with the
// two before it kept (coaxial.log.1, coaxial.log.2): 30 MB at most, as the Docker image keeps its log. Everything
// the launcher and its parts log goes through one pipe into it (the parts inherit the launcher's output). A crash's
// output, on standard error, goes where the service sends it: coaxial.err.log on a Mac, the journal on Linux.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	logLimit = 10 << 20
	logKeep  = 3 // files in all: coaxial.log and two before it
)

func logPath() string { return filepath.Join(home(), "coaxial.log") }

// rotator: a file that is started anew past limit bytes, the older ones kept as file.1 ... file.(keep-1).
type rotator struct {
	mu    sync.Mutex
	path  string
	limit int64
	keep  int
	f     *os.File
	size  int64
}

func openRotator(path string, limit int64, keep int) (*rotator, error) {
	r := &rotator{path: path, limit: limit, keep: keep}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotator) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	r.f, r.size = f, 0
	if fi, err := f.Stat(); err == nil {
		r.size = fi.Size()
	}
	return nil
}

func (r *rotator) rotate() {
	r.f.Close()
	os.Remove(fmt.Sprintf("%s.%d", r.path, r.keep-1))
	for i := r.keep - 2; i >= 1; i-- {
		os.Rename(fmt.Sprintf("%s.%d", r.path, i), fmt.Sprintf("%s.%d", r.path, i+1))
	}
	os.Rename(r.path, r.path+".1")
	if r.open() != nil {
		r.f = nil
	}
}

func (r *rotator) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f != nil && r.size > 0 && r.size+int64(len(p)) > r.limit {
		r.rotate()
	}
	if r.f == nil {
		return len(p), nil // (the log could not be opened again: lost, never a stop)
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// logToFile: under the service, the program's output (and its parts') goes into the rotated coaxial.log.
func logToFile() {
	if !underService() {
		return
	}
	rot, err := openRotator(logPath(), logLimit, logKeep)
	if err != nil {
		fmt.Fprintln(os.Stderr, "coaxial: the log file could not be opened:", err)
		return
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return
	}
	unix.Dup2(int(pw.Fd()), 1) // (standard error is left where the service put it: a crash's last words outlive this program)
	pw.Close()
	go io.Copy(rot, pr)
}
