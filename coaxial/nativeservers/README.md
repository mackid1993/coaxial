# Server lists for the native builds

The WireGuard servers of each VPN service, from gluetun's published data
(https://github.com/qdm12/gluetun-servers, MIT, Copyright (c) 2026 Quentin McGaw). The native build
(`go build -tags native`) puts these files inside the program; Coaxial refreshes them at run time.

They are not kept in the repository. Fetch them before a native build:

    go run ./internal/fetchservers nativeservers
