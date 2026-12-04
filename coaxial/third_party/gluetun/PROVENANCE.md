# gluetun's HTTP proxy, copied unchanged

The Go files in `httpproxy/` are gluetun's `internal/httpproxy` package, copied byte for byte from
[qdm12/gluetun](https://github.com/qdm12/gluetun) at commit
[`e344e62b620c880ec6ea5e8e271832269dbf61ee`](https://github.com/qdm12/gluetun/tree/e344e62b620c880ec6ea5e8e271832269dbf61ee/internal/httpproxy)
(`accept.go`, `auth.go`, `handler.go`, `http.go`, `https.go`, `logger.go`, `server.go`). They are under gluetun's MIT
license, in `httpproxy/LICENSE`. gluetun is the work of Quentin McGaw.

Why a copy and not gluetun's own running proxy: the gluetun program hard-codes its HTTP proxy's server timeouts
(1 s for request headers, 3 s for reads, which Go's server also uses as the idle limit of a kept connection) and
offers no setting for them. A player that keeps its connection between playlist reloads (ffmpeg) found it closed
and logged `Error reading HTTP response: End of file` on every reload. Coaxial runs this same code with its own
timeouts instead (`coaxial/socks.go`, `httpProxyStart`).

The commit is gluetun's `master`, not its last release (v3.41.3), because `https.go` on `master` carries the fix
that keeps the first byte a client sends after CONNECT (a TLS hello) from being lost.

To take a newer version: copy the same files from a newer gluetun commit unchanged, update the commit above and in
`ACKNOWLEDGMENTS.md`, and run the tests.
