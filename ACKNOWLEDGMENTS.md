# Acknowledgments

## ah4c

Coaxial carries two small functions from [ah4c](https://github.com/sullrich/ah4c), unchanged: `copyFlush` (a copy that
pushes every piece out as soon as it is written) and `readWithDeadline` (a read that gives up on a source that has gone
quiet). They are in `coaxial/passthrough.go`, under ah4c's notice, and do the copying whenever Coaxial passes a movie, a
series episode, catch-up, the guide or a video piece from a provider to a player. The script that stamps the version
at build time, `coaxial/bump-version.sh`, is also ah4c's, unchanged apart from one added comment line.

ah4c was originally written by Aman Karmani ([tmm1](https://github.com/tmm1)), and has since been
developed and maintained by Scott Ullrich ([sullrich](https://github.com/sullrich)), Scott Ueland
([bnhf](https://github.com/bnhf)) and [mackid1993](https://github.com/mackid1993). Thank you to all four.

ah4c's license, word for word:

```
Unless noted at the top of each file, Copyright 2023 Fancy Bits, LLC

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the “Software”), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED “AS IS”, WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
```

## gluetun

[gluetun](https://github.com/qdm12/gluetun) makes the VPN connection and keeps everything else from leaving the
container. It is the work of Quentin McGaw and is under the MIT license. No copy of it is in Coaxial's image: Coaxial
downloads gluetun's program from gluetun's own registry when the container runs (see "VPN client updates" in the
README).

gluetun's license, word for word:

```
MIT License

Copyright (c) 2018 Quentin McGaw

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

The native builds for macOS and Linux (`go build -tags native`, experimental) do not run gluetun. They carry and
refresh gluetun's server lists, published as [gluetun-servers](https://github.com/qdm12/gluetun-servers) under the same
MIT license (Copyright (c) 2026 Quentin McGaw), and follow gluetun's own WireGuard defaults for each VPN service (its
ports and interface addresses, from `internal/provider/*/connection.go` and `internal/configuration/settings/wireguard.go`).

## WireGuard and gVisor (native builds only)

The native builds make their WireGuard connection inside the program with [wireguard-go](https://git.zx2c4.com/wireguard-go)
(`golang.zx2c4.com/wireguard`, MIT, Copyright (C) 2017-2025 WireGuard LLC), on the network stack of
[gVisor](https://github.com/google/gvisor) (`gvisor.dev/gvisor`, Apache-2.0, Copyright The gVisor Authors), both unchanged
as Go modules pinned in `coaxial/go.mod`. They bring `golang.org/x/crypto` and `golang.org/x/time` from the Go project
(BSD-3-Clause) and `github.com/google/btree` (Apache-2.0). None of these is in the Docker image: the files that use them
are built only with the `native` tag. Their licenses come with each module; Apache-2.0's text is at
https://www.apache.org/licenses/LICENSE-2.0.

## go-socks5

In SOCKS5 mode, the SOCKS5 proxy is [go-socks5](https://github.com/things-go/go-socks5), unchanged, as a Go module
pinned in `coaxial/go.mod` to release v0.1.4 (commit `c55bfd8f4a5b`), with its checksum in `coaxial/go.sum`
(`coaxial/socks.go` hands it each SOCKS5 client). go-socks5 was written by Armon Dadgar
([armon](https://github.com/armon)) as `armon/go-socks5`, and is kept up by the
[things-go](https://github.com/things-go) project (thinkgos and its contributors). Thank you to all of them. It needs
one Go module that Coaxial already carries, `golang.org/x/net` (BSD-3-Clause, see pro-bing below).

go-socks5's license, word for word:

```
The MIT License (MIT)

Copyright (c) 2014 Armon Dadgar

Permission is hereby granted, free of charge, to any person obtaining a copy of
this software and associated documentation files (the "Software"), to deal in
the Software without restriction, including without limitation the rights to
use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of
the Software, and to permit persons to whom the Software is furnished to do so,
subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS
FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR
COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER
IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN
CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
```

## pro-bing

Coaxial pings the VPN servers with [pro-bing](https://github.com/prometheus-community/pro-bing), unchanged, as a Go
module (`coaxial/probe.go`). pro-bing is the ping library of the Prometheus project, kept by the Prometheus
community, and grew out of Cameron Sparr's go-ping. Thank you to its authors. It brings four small Go modules with it:
`golang.org/x/net`, `golang.org/x/sync` and `golang.org/x/sys` from the Go project (BSD-3-Clause) and
`github.com/google/uuid` (BSD-3-Clause).

pro-bing's license, word for word:

```
The MIT License (MIT)

Copyright 2022 The Prometheus Authors
Copyright 2016 Cameron Sparr and contributors.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## zerolog

Coaxial writes its log with [zerolog](https://github.com/rs/zerolog), unchanged, as a Go module (`coaxial/logging.go`).
zerolog is the work of Olivier Poitrey and its contributors, under the MIT license. It brings two small Go modules
with it, `github.com/mattn/go-colorable` and `github.com/mattn/go-isatty`, both by Yasuhiro Matsumoto and under the MIT
license.

zerolog's license, word for word:

```
MIT License

Copyright (c) 2017 Olivier Poitrey

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## flag-icons

The country flag that the web page shows next to the VPN's exit country is from
[flag-icons](https://github.com/lipis/flag-icons) by Panayiotis Lipiridis ([lipis](https://github.com/lipis)). The
files in `coaxial/ui/flags/` are its 4x3 set, unchanged. flag-icons is under the MIT license.

flag-icons' license, word for word:

```
The MIT License (MIT)

Copyright (c) 2013 Panayiotis Lipiridis

Permission is hereby granted, free of charge, to any person obtaining a copy of
this software and associated documentation files (the "Software"), to deal in
the Software without restriction, including without limitation the rights to
use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies
of the Software, and to permit persons to whom the Software is furnished to do
so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
