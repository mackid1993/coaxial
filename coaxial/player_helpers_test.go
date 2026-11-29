package main

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// Helpers of the tests that play through the proxy as a player does.

// tsHLSGet: one ask by device dev, the way a player makes it: sent elsewhere, it follows, working the new
// address out from the one just asked. An address that is not the proxy's fails the test.
func tsHLSGet(t *testing.T, dev, addr string) (status int, data []byte, kind, at string) {
	t.Helper()
	home, _ := url.Parse(addr)
	for hop := 0; hop < 6; hop++ {
		u, err := url.Parse(addr)
		if err != nil || u.Host != home.Host {
			t.Fatalf("the player was given the address %q, which does not lead to the proxy (%s)", addr, home.Host)
		}
		req, _ := http.NewRequest("GET", addr, nil)
		req.Header.Set("X-Dev", dev)
		resp, err := devClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		if loc := resp.Header.Get("Location"); isRedirect(resp.StatusCode) && loc != "" {
			resp.Body.Close()
			next, err := u.Parse(loc)
			if err != nil {
				t.Fatalf("sent on to an address the player cannot read: %q", loc)
			}
			addr = next.String()
			continue
		}
		data, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, data, resp.Header.Get("Content-Type"), addr
	}
	t.Fatalf("the player was sent from one address to the next 6 times and never answered")
	return
}

// tsHLSList: a playlist's MEDIA-SEQUENCE and the addresses of its pieces, as written.
func tsHLSList(text string) (seq int, names []string) {
	seq = -1
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"); ok {
			seq, _ = strconv.Atoi(v)
		} else if line != "" && !strings.HasPrefix(line, "#") {
			names = append(names, line)
		}
	}
	return seq, names
}

// cutPkt: one MPEG-TS packet, its payload padded out with 0xff (adaptation field af, if any).
func cutPkt(pid int, start bool, af, payload []byte) []byte {
	p := []byte{0x47, byte(pid >> 8 & 0x1f), byte(pid), 0x10}
	if start {
		p[1] |= 0x40
	}
	if af != nil {
		p[3] = 0x30
		p = append(p, byte(len(af)))
		p = append(p, af...)
	}
	p = append(p, payload...)
	for len(p) < 188 {
		p = append(p, 0xff)
	}
	return p[:188]
}
