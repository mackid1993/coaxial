<p align="center">
  <img src="assets/coaxial-icon.svg" width="88" alt="">
  &nbsp;&nbsp;
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/coaxial-wordmark-dark.svg">
    <img src="assets/coaxial-wordmark-light.svg" width="360" alt="coaxial">
  </picture>
</p>

<!--
> [!WARNING]
> **coaxial is no longer actively maintained.** The code is provided as is. You are free to fork it, remix it and
> rework it however you like under its MIT license, but the developer will not be maintaining it regularly from here on.
-->

> [!IMPORTANT]
> **HLS support was removed for stability.** coaxial takes your providers' MPEG-TS and passes it on as it comes. Set
> your players to MPEG-TS. HLS is passed along only where a provider has nothing else, and a player that asks for HLS
> on its own is named on the status page so you can switch it. See [Use MPEG-TS](#use-mpeg-ts-hls-is-unsupported).

coaxial puts your IPTV providers behind a VPN without installing anything on your devices. It is one container that
runs the VPN ([gluetun](https://github.com/qdm12/gluetun)) for you, downloaded from gluetun's own registry when the
container first starts: one image, one folder, one settings file. Your players log
in to coaxial with one login that you choose, instead of logging in to the provider. The part of coaxial that talks to
your providers is started only after the VPN is up.

What it does:

- **One VPN for every device.** TVs, phones and media servers need no VPN app. They reach the providers through
  coaxial, and coaxial reaches them through the VPN.
- **One provider connection per channel.** Every device watching or recording the same live channel shares one
  connection to the provider, so a second TV on a channel does not use up a second connection.
- **The stream is passed on as the provider sends it.** coaxial is a proxy, not a player. It does not rewrite the
  video, hold it back or reconnect on a player's behalf: what your provider sends is what your player gets.
- **A close, healthy VPN server, and no hopping.** Pick your cities and, when nothing is playing, coaxial pings every
  server in them every 3 hours, keeps a record of what each check found, and moves only when another server has been
  clearly better for a while or the one in use is dropping packets. It moves only once nothing is playing, or when you
  press `Switch now`.
- **The VPN client stays current.** A newer gluetun is downloaded, checked and installed by itself when nothing is
  playing, and undone if the VPN does not connect with it.
- **Your provider login stays private.** Players only ever see the login you chose for them.
- **Set up in a web page.** No files to edit, and a status page that shows what is playing and where the VPN comes out.
- **Or a SOCKS5 proxy through the VPN.** Set `MODE=socks5` and the same container becomes a SOCKS5 proxy, for apps
  that want one when your VPN service offers none. Your app's proxy is then `socks5://<this machine>:1080`. See
  [SOCKS5 mode](#socks5-mode).

## Contents

- [Docker, macOS or Linux](#docker-macos-or-linux)
  - [Docker (recommended)](#docker-recommended)
  - [macOS and Linux, without Docker (experimental)](#macos-and-linux-without-docker-experimental)
- [Use MPEG-TS. HLS is unsupported](#use-mpeg-ts-hls-is-unsupported)
- [Read this first: there is no login](#read-this-first-there-is-no-login)
- [Run it](#run-it)
- [Run it without Docker (macOS and Linux)](#run-it-without-docker-macos-and-linux)
  - [Commands](#commands)
- [SOCKS5 mode](#socks5-mode)
  - [How the proxy is built](#how-the-proxy-is-built)
- [The web page](#the-web-page)
- [settings.json](#settingsjson)
- [Advanced options (per provider)](#advanced-options-per-provider)
- [Choosing the VPN server](#choosing-the-vpn-server)
- [Testing your VPN](#testing-your-vpn)
  - [Four VPN services, and how each one failed](#four-vpn-services-and-how-each-one-failed)
  - [What actually matters](#what-actually-matters)
  - [The Test VPN page](#the-test-vpn-page)
  - [Testing by hand](#testing-by-hand)
- [VPN client updates](#vpn-client-updates)
- [How it behaves](#how-it-behaves)
- [The log](#the-log)
- [Versions and builds](#versions-and-builds)
- [Acknowledgments](#acknowledgments)
- [License](#license)

## Docker, macOS or Linux

coaxial comes two ways: as a Docker image, and as a program you run straight on a Mac or a Linux machine. The
proxy, the web page, the settings, the server picker and the status page are the same code in both. What differs is
the VPN underneath.

### Docker (recommended)

**This is the main way to run coaxial, and the one that gets the most testing.** Everything else in this README is
written for it. The VPN is [gluetun](https://github.com/qdm12/gluetun), the most widely used VPN container, inside the
container's own network: nothing on the machine changes, and nothing in the container can get out except through
the tunnel.

- **Every VPN service gluetun supports**, over WireGuard or OpenVPN.
- **gluetun's firewall.** If the tunnel drops, nothing leaves the container until it is back.
- **The VPN client updates itself**, once nothing is playing, and is undone if it does not connect.
- **Runs anywhere Docker does:** Unraid, a Synology, a Linux server, or Docker on a Mac or Windows PC.

### macOS and Linux, without Docker (experimental)

For people who would rather not run Docker. Download the file for your system from the
[releases](https://github.com/mackid1993/coaxial/releases) (a zip for macOS, a `.tar.gz` for Linux: `tar xzf` it),
and run `./coaxial setup` in the folder it makes. Step by step, and every command: [Run it without
Docker](#run-it-without-docker-macos-and-linux).

The VPN here is not gluetun: it is WireGuard built into the program
([wireguard-go](https://git.zx2c4.com/wireguard-go) on [gVisor](https://gvisor.dev)'s network stack), using gluetun's
own server lists. It makes no network interface, needs no administrator rights and no VPN app, and does not touch
the machine's own traffic: only coaxial's connections to your providers go through the tunnel. With the tunnel down,
those connections fail; they never go out over your home connection instead.

What you give up compared with Docker:

- **WireGuard only.** No OpenVPN, so only services that offer WireGuard: NordVPN, Proton VPN, Mullvad, Surfshark,
  Windscribe, AirVPN, IVPN, FastestVPN, or your own WireGuard server (`custom`).
- **Less testing.** It is checked on every build, through a real tunnel to a stand-in VPN server and provider, on
  both systems. Docker has months of everyday use behind it; this does not yet.
- **No firewall of its own.** It does not need one (the proxy has no other way out), but it is a different design
  from gluetun's.
- **Plain DNS inside the tunnel**, to your VPN service's DNS servers (`DNS_UPSTREAM_PLAIN_ADDRESSES` under the VPN's
  extra variables) or else Cloudflare's. Lookups never reach your home connection's DNS. gluetun can encrypt DNS too.
- **IPv4 only** inside the tunnel.
- **Updates when you ask.** coaxial checks GitHub once a day and the web page says when a newer version is out.
  `Update now`, or `coaxial update`, downloads it, checks it against the release's checksums and starts it. Nothing
  installs by itself.

**macOS:** a universal program (Apple silicon and Intel), signed and notarized. `coaxial install` adds a LaunchAgent,
so coaxial starts when you log in and comes back if it ever stops; no administrator password is needed. For a Mac
that should run it with nobody logged in, turn on automatic login. The log is `coaxial.log` next to the program.

**Linux:** amd64 and arm64. `coaxial install` adds a systemd service: a user service that starts at boot (lingering
is turned on for you), or a system service where there is no user session, such as an LXC container or root. To pick
the closest VPN server, coaxial pings without administrator rights; some systems do not allow that by default, and
`coaxial setup` prints the one line that does. The log is `coaxial.log` next to the program.

On both, the log is kept to 30 MB: it starts a new file past 10 MB and keeps the two before it, as the Docker image
does.

## Use MPEG-TS. HLS is unsupported

coaxial is built and tested for **MPEG-TS**. Set each provider's `Live format` to MPEG-TS and your players to match.
A live channel is then one plain stream from the provider, shared by every device on it. Nearly every provider
offers it.

**HLS is unsupported.** It remains as a courtesy for the rare provider or player that offers nothing else, and it
comes as it is. Choose it only when you have no alternative. If it stalls, freezes or will not play, there is
nothing to fix on coaxial's side, and reports about it will not be worked on: the remedy is MPEG-TS.

**Why.** This is not a verdict on HLS. Straight from a provider to a player, HLS works well. It is a poor fit for
a proxy, and here is the reason:

- **MPEG-TS is one continuous stream.** A proxy can carry it without understanding it: bytes come in, bytes go
  out. There is nothing to interpret, so there is very little that can go wrong.
- **HLS is a conversation.** The player re-reads a playlist every few seconds and asks for each few seconds of
  video separately. That playlist is a list of addresses, and every one of them has to be rewritten so the player
  stays inside the VPN. Behind it the provider keeps a session that the proxy has to remember and keep alive.
- **That puts a proxy inside decisions that belong to the player:** when a playlist that has stopped moving
  counts as stalled, when to give up and tune again, what to do when a session ends. Every player answers those
  differently, and a proxy that guesses on its behalf is wrong for some of them. Other relays show the same
  thing: they either hand HLS to a separate program such as FFmpeg, or carry a large amount of repair code for it.

coaxial keeps its HLS handling to the minimum a VPN needs: the addresses are pointed back at it, devices on a
channel share one session, and a session that has died is replaced. The video itself is never touched. If you
use it anyway, expect this:

- coaxial passes the provider's playlists and video pieces along exactly as they come, so how it plays is up to
  the provider and the player.
- Each device downloads the video pieces for itself. Only the session at the provider is shared.
- A recorder or player that asks an HLS provider for MPEG-TS gets it a few seconds at a time, as each piece arrives.
- Keep all the devices on a provider in the format it is set to. A player that asks a MPEG-TS provider for HLS is
  passed straight to the provider's own HLS, as a connection of its own, and the status page names it in a red
  banner for a day after its last such ask: set that player to MPEG-TS.

The settings page asks before it switches a provider to HLS and says the same.

## Read this first: there is no login

coaxial has no authentication at all. Anyone who can reach its web page can change every setting. Anyone who can reach
a provider port can open the status page on it and can try the player login.

- Only run it in an environment you fully control and trust.
- Keep it on your own network. Never forward its ports from the internet.
- Your provider logins, VPN keys and passwords are stored in `settings.json`, in the folder you mount, as plain text.
  They cannot be hashed, because coaxial has to send them on to the provider and the VPN service.
- Protect that file and that folder. Only the account that runs the container should be able to read them. When the
  web page saves the file, it is written readable by its owner only (mode 600). A file you write by hand keeps the
  permissions you gave it.

## Run it

Put the two files below in a folder, name the second one `.env`, and start it with `docker compose up -d`. Both are
also in this repository as [`compose.yaml`](compose.yaml) and [`.env.example`](.env.example).

<details>
<summary><code>compose.yaml</code></summary>

```yaml
# coaxial: IPTV through a VPN, in one container.
# Providers and VPN settings are entered in the web page and kept in config/settings.json.
# The ports Docker opens are set in .env, next to this file. You never edit ports here.
services:
  coaxial:
    image: ghcr.io/mackid1993/coaxial:latest
    container_name: coaxial
    restart: unless-stopped
    cap_add:
      - NET_ADMIN                     # the built-in VPN needs it
    devices:
      - /dev/net/tun:/dev/net/tun     # the built-in VPN needs it
    volumes:
      - ./config:/config              # the one bind mount: settings.json and the VPN's files
    environment:                      # all set in .env
      - COAXIAL_UI_PORT=${UI_PORT:-8195}        # the page's port until one is saved in the page
      - COAXIAL_MODE=${MODE:-iptv}              # iptv, or socks5 for a SOCKS5 proxy through the VPN
      - COAXIAL_SOCKS_PORT=${SOCKS_PORT:-1080}  # socks5 mode only
    logging:
      options:                        # the log writes a line for every request: keep at most 3 x 10 MB
        max-size: "10m"
        max-file: "3"
    ports:
      # Twenty slots, PORT_1 to PORT_20, filled from .env. A slot left out of .env opens nothing new
      # (it falls back to PORT_1, which is already open). To add a provider port, add one PORT_n line
      # to .env. Any free port, in any order.
      - "${PORT_1}:${PORT_1}"
      - "${PORT_2:-${PORT_1}}:${PORT_2:-${PORT_1}}"
      - "${PORT_3:-${PORT_1}}:${PORT_3:-${PORT_1}}"
      - "${PORT_4:-${PORT_1}}:${PORT_4:-${PORT_1}}"
      - "${PORT_5:-${PORT_1}}:${PORT_5:-${PORT_1}}"
      - "${PORT_6:-${PORT_1}}:${PORT_6:-${PORT_1}}"
      - "${PORT_7:-${PORT_1}}:${PORT_7:-${PORT_1}}"
      - "${PORT_8:-${PORT_1}}:${PORT_8:-${PORT_1}}"
      - "${PORT_9:-${PORT_1}}:${PORT_9:-${PORT_1}}"
      - "${PORT_10:-${PORT_1}}:${PORT_10:-${PORT_1}}"
      - "${PORT_11:-${PORT_1}}:${PORT_11:-${PORT_1}}"
      - "${PORT_12:-${PORT_1}}:${PORT_12:-${PORT_1}}"
      - "${PORT_13:-${PORT_1}}:${PORT_13:-${PORT_1}}"
      - "${PORT_14:-${PORT_1}}:${PORT_14:-${PORT_1}}"
      - "${PORT_15:-${PORT_1}}:${PORT_15:-${PORT_1}}"
      - "${PORT_16:-${PORT_1}}:${PORT_16:-${PORT_1}}"
      - "${PORT_17:-${PORT_1}}:${PORT_17:-${PORT_1}}"
      - "${PORT_18:-${PORT_1}}:${PORT_18:-${PORT_1}}"
      - "${PORT_19:-${PORT_1}}:${PORT_19:-${PORT_1}}"
      - "${PORT_20:-${PORT_1}}:${PORT_20:-${PORT_1}}"
      - "${UI_PORT:-8195}:${UI_PORT:-8195}"   # the settings and status page
```

</details>

<details>
<summary><code>.env</code></summary>

```
# coaxial: the ports Docker opens for it. Copy this file to .env, change or add a line,
# then run: docker compose up -d
# Provider logins and VPN settings are NOT here: they are entered in the web page.

# ---- Ports for IPTV providers -------------------------------------------------
# One line per port: PORT_1, PORT_2, ... up to PORT_20. Any free port on this
# machine, in any order; they need not be next to each other. To add a provider,
# add the next PORT_n line, run docker compose up -d, then pick that port for it
# in the web page.
PORT_1=8095
PORT_2=8096

# ---- Port for the settings and status page -------------------------------------
UI_PORT=8195

# ---- SOCKS5 mode (leave these out for the IPTV proxy) ---------------------------
# MODE=socks5 turns coaxial into a SOCKS5 proxy whose way out is the VPN, with no
# providers and no player login. Set PORT_1 to the same port as SOCKS_PORT so
# Docker opens it, and leave out the other PORT_n lines. Your app's proxy is then:
#   socks5://<this machine's address>:1080
# (SOCKS5 only: an app set to http:// or https:// is refused, and the log says why)
# MODE=socks5
# SOCKS_PORT=1080
```

</details>

Ports are set in `.env`, never in the compose file. Each provider needs its own. To add one, add the next `PORT_n` line
(up to `PORT_20`), run `docker compose up -d` again, and pick that port for the provider in the web page.

Open `http://<this machine>:8195` (or the `UI_PORT` you set in `.env`). Enter your VPN and provider settings and save.
In each player, add an Xtream login with the address `http://<this machine>:<the provider's port>` and the player login
you chose.

## Run it without Docker (macOS and Linux)

Experimental: see [Docker, macOS or Linux](#docker-macos-or-linux) for what this build gives up. Download the file for
your system from the [latest release](https://github.com/mackid1993/coaxial/releases/latest), unpack it where you want
coaxial to live, and run `coaxial setup` in the folder it makes. Everything coaxial keeps stays in that folder.

**macOS** (Apple silicon and Intel):

```
cd ~
curl -LO https://github.com/mackid1993/coaxial/releases/latest/download/coaxial-macos-universal.zip
unzip coaxial-macos-universal.zip
cd coaxial-macos
./coaxial setup
```

**Linux** (use `arm64` in place of `amd64` on a Raspberry Pi or another ARM machine):

```
cd ~
curl -LO https://github.com/mackid1993/coaxial/releases/latest/download/coaxial-linux-amd64.tar.gz
tar xzf coaxial-linux-amd64.tar.gz
cd coaxial
./coaxial setup
```

`setup` asks how you use coaxial (the IPTV proxy, or a SOCKS5 proxy), then the ports: for the IPTV proxy, how many
providers and a port for each, and a port for the web page. It suggests a port at every step (8095, 8096, ... for
providers, 8195 for the page, 1080 for SOCKS5); press Enter to take it. It writes your answers to `coaxial.json`, then
offers to install coaxial as a service, so it starts by itself from then on, and to put `coaxial` on your PATH.

Then open `http://<this machine>:8195` (or the page port you chose; `coaxial url` prints it), enter your VPN and
provider settings and save, as with Docker. In each player, add an Xtream login with the address
`http://<this machine>:<the provider's port>` and the player login you chose. To change the ports later, run
`coaxial setup` again, then `coaxial restart`.

The folder after setup:

- `coaxial`: the program.
- `coaxial.json`: your answers to `setup`.
- `config/`: `settings.json` (the same file as the Docker image's) and the VPN services' server lists.
- `coaxial.log`: the log, kept to 30 MB.

### Commands

| Command | What it does |
|---|---|
| `coaxial setup` | Asks IPTV proxy or SOCKS5, and the ports, and writes `coaxial.json`. Offers to install the service. Run it again to change your answers. |
| `coaxial run` | Runs coaxial in this terminal until you press Ctrl-C. Use it to try coaxial before installing the service. |
| `coaxial install` | Installs the service and starts it. macOS: a LaunchAgent, which starts when you log in. Linux: a systemd service, which starts at boot (a user service, or a system service in an LXC container or as root). Offers to link `coaxial` into `/usr/local/bin` so it works from any folder. |
| `coaxial uninstall` | Stops and removes the service and the `/usr/local/bin` link. Your folder and settings stay. |
| `coaxial start` | Starts the service. |
| `coaxial stop` | Stops the service. |
| `coaxial restart` | Restarts the service (after `coaxial setup`, for example). |
| `coaxial status` | Whether the service is running, and the web page's address. |
| `coaxial logs` | Shows the last 100 lines of the log and follows it. Ctrl-C to leave. |
| `coaxial update` | Installs the newest coaxial from GitHub: checks it against the release's checksums, puts it in place of this one and restarts the service. The web page's `Update now` does the same. |
| `coaxial update check` | Only says whether a newer coaxial is out. coaxial also checks once a day by itself, and the web page shows it. |
| `coaxial url` | Prints the web page's address. |
| `coaxial version` | Prints this version. |
| `coaxial help` | Lists these commands. |

Commands that change the service (`install`, `uninstall`, `start`, `stop`, `restart`) need no administrator password
on a Mac. On Linux they may ask for your password through `sudo` when the service is a system one. Linking into
`/usr/local/bin` may ask for it on either.

## SOCKS5 mode

Some apps take a proxy instead of an Xtream login, and many VPN services (Proton VPN among them) offer none of
their own. With `MODE=socks5`, the same coaxial image becomes a proxy whose way out is the VPN, with the same VPN
client, the same server picking and the same web page. There are no providers and no player login in this mode.
It speaks SOCKS5 only.

**The address to put in your app:**

```
socks5://<this machine's address>:1080
```

- **`socks5://`** (or `socks5h://`, which also sends names to look up inside the VPN).
- **SOCKS5 only.** An app set to `http://`, `https://` or `socks4://` is refused, and the log says so once a minute.
  There is no HTTP proxy: an app whose proxy setting takes only `http://` needs another proxy.
- **No username or password.** Leave those fields empty.
- **The web page shows it.** The Status view shows the exact address with a `Copy` button, built from the address you
  opened the page at. Settings shows it too.

**Set it up.** In `.env`:

```
MODE=socks5
SOCKS_PORT=1080
PORT_1=1080
UI_PORT=8195
```

`PORT_1` must equal `SOCKS_PORT`, so Docker opens that port; leave out the other `PORT_n` lines. Run
`docker compose up -d`, open the web page, fill in the VPN and save. To go back to the IPTV proxy, remove `MODE`
and `SOCKS_PORT` and put your provider ports back in `PORT_n`; the providers saved in `settings.json` are kept in
both modes.

How it behaves:

- **TCP only.** It offers SOCKS5 CONNECT, which is what apps use for web and video traffic. SOCKS5 BIND and UDP
  are refused.
- **An idle connection is kept; a dead one is found by TCP.** A connection with nothing moving stays open for as
  long as the app and the server keep it. A server that has gone away without closing is noticed by TCP itself in
  about 25 to 30 seconds (keepalive probes and an unacknowledged-data limit), and when the VPN comes back up on a
  new link every open connection is closed at once, so apps connect again straight away.
- **No login, like the rest of coaxial.** Keep the port on your own network and never forward it from the
  internet. The container itself (127.0.0.1, where the VPN's name service lives) cannot be reached through it.
- **What counts as playing is traffic:** any byte through the proxy in the last 30 seconds. The server check,
  the look for a newer VPN client and a move to a better server wait until nothing has gone through for about five
  and a half minutes (30 seconds plus the usual 5 minutes), a VPN client update for about ten and a half, and each
  looks again right before it acts. A connection left open with nothing moving does not count, so a move can cut
  it; the app connects again.
- **The Status view shows the tunnel only.** Where connections go is never listed on the page. The log names
  them at the `everything` level.

### How the proxy is built

The proxy is not written for coaxial: it is [go-socks5](https://github.com/things-go/go-socks5) (MIT), the things-go
project's maintained version of Armon Dadgar's original `armon/go-socks5`, used unchanged. It is a Go module pinned in
`coaxial/go.mod` to release `v0.1.4` (commit `c55bfd8f4a5b`), and `coaxial/go.sum` holds the checksum of that exact
source: every build downloads it and refuses to build if one byte differs. It never moves on its own. To take a newer
one: `go get github.com/things-go/go-socks5@<version or commit>` in `coaxial/`, run the tests, commit. Only CONNECT is
turned on.

What coaxial adds is only the door in front of it: a client that does not speak SOCKS5 is refused and told why in the
log; connections go out through a dialer that goes through the VPN, refuses the container itself and gives every
connection the TCP dead-peer settings above; every byte either way counts as traffic for the server picking above;
and a VPN relink closes every connection. See `ACKNOWLEDGMENTS.md` for the authors and license.

## The web page

**Status** shows whether the VPN is up, where it comes out (city, country, IP address, network, ping), each provider
(with `Enter how many connections you bought` under one that has no number yet), what is playing right now, and the
coaxial version. It also has the gluetun version with `Check for updates` and the chosen VPN server with
`Check servers now`, and `Switch now` when a better server is found. An open Status view loads itself again when the coaxial version
changes, unless settings are unsaved. When the VPN does not come up, Status says why: a `settings.json` that could
not be read, VPN settings coaxial refused, or a VPN client that stopped before it connected.

**Test VPN** runs a one-time test of how well your VPN carries a provider's live TV (see [Testing your VPN](#testing-your-vpn)).

**Test VPN** runs a one-time test of how well your VPN carries a provider's live TV (see [Testing your VPN](#testing-your-vpn)).

On the first start, Settings opens on a setup panel. If a `settings.json` is there but cannot be read, the panel says
so, and warns that finishing setup replaces the file. **Settings** has:

- **Providers.** Add them, remove them, and reorder them with the up and down arrows. A new port is tried before
  saving: coaxial listens on it for 8 seconds and the page tries to reach it from your browser. If that fails, the page
  does not save and tells you to add a `PORT_n` line for it to `.env`. Ports are tried again after a save.
  Each provider needs `Connections you bought`: how many connections your plan allows. coaxial never opens more than
  this, and the page does not save a provider without it. `Live format` is MPEG-TS unless you change it; choosing
  HLS asks first (see [Use MPEG-TS. HLS is unsupported](#use-mpeg-ts-hls-is-unsupported)). Each provider also
  has `Advanced options`, closed until you open it (see below).
- **VPN.** The service and the connection type. WireGuard takes a private key and addresses. OpenVPN takes a username
  and a password. Then where to connect: countries, cities, regions, servers by hostname and servers by name. All of
  these are drop-downs filled from gluetun's own server lists. The two server lists show only the servers gluetun
  would connect to with your settings as they stand: the places you picked, the connection type, and anything else
  that narrows gluetun's list, extra VPN variables included (`SERVER_CATEGORIES`, `OWNED_ONLY`, `ISP` and so on).
  You can also type. `Refresh server list` has gluetun fetch a new list now, which needs the VPN to be running.
- **Extra VPN variables.** Free-form names and values for any other gluetun variable, except the few coaxial refuses
  (see `vpn.extra` below).
- **Player login**, the port of the web page, and the **Log detail** (see [The log](#the-log)).

Saving player, provider or port settings restarts only the proxy. Saving VPN settings reconnects the VPN. Either one
cuts off live channels that are playing. Changing only the log detail restarts nothing: it applies at once. A saved password or key is never shown again: leave the field empty to keep
it. A provider's saved password is kept only while its address stays the same.

## settings.json

The page writes `settings.json` in the mounted folder (`./config` in the example). You can also edit it by hand and
restart the container. If the file is missing at start, coaxial writes `settings.sample.json` beside it.

```json
{
  "player": { "user": "tv", "password": "choose-your-own" },
  "providers": [
    { "name": "Example", "url": "https://provider.example", "user": "...", "password": "...", "port": 8095, "connections": 2, "live_tv": "ts" }
  ],
  "ui": { "port": 8195, "log_level": "detailed" },
  "vpn": {
    "service_provider": "mullvad",
    "type": "wireguard",
    "wireguard_private_key": "...",
    "wireguard_addresses": "10.64.0.2/32",
    "server_countries": "",
    "server_cities": "",
    "update_hours": 0,
    "gluetun_version": "latest",
    "extra": { "ANY_GLUETUN_VARIABLE": "value" }
  }
}
```

| Setting | What it is |
| --- | --- |
| `player` | The login you type into every player. Letters, digits, `-` and `_` only. The username cannot be `live`, `movie`, `series` or `timeshift`. |
| `providers` | One entry per provider: a name, its address (`http://name` or `https://name`, optionally `:port`, with nothing after it), the login it gave you, the port your players use for it, and `live_tv`. A name is up to 40 letters, digits, spaces, `-`, `.` or `_`, starts with a letter or digit, and is not used by another provider. The provider's username and password cannot contain `/` or a line break. Ports 53, 8000 and 9999 and the web page's port cannot be used. |
| `connections` | How many connections you bought from this provider: a whole number from 1 to 999. coaxial never opens more than this (see `stay_under_limit`) and never asks the provider for it. The page does not save a provider without it. A provider without it still runs, but no limit is kept and Status asks you to enter it. An older file with `connections` under `advanced` has it moved here (0 there meant no limit, and turns `stay_under_limit` off). |
| `live_tv` | `ts`: your players watch live TV as MPEG-TS. Use this. `hls` is for a provider or player that offers nothing else, and is unsupported. |
| `advanced` | Options some providers need, all off but `stay_under_limit`. Left out, the defaults apply. See [Advanced options](#advanced-options-per-provider). |
| `ui.port` | The port of the web page and of the health check. If left out, `UI_PORT` from `.env` (8195 if that is not set either). If you change it, change `UI_PORT` in `.env` to match. |
| `ui.log_level` | How much goes into the log: `everything`, `detailed` (also when left out), `normal` or `quiet`. See [The log](#the-log). |
| `vpn` | gluetun's settings. Every key but `extra`, `update_hours` and `gluetun_version` is a gluetun variable written in small letters: `wireguard_private_key` is `WIREGUARD_PRIVATE_KEY`, `service_provider` and `type` are `VPN_SERVICE_PROVIDER` and `VPN_TYPE`. The VPN service must be set. |
| `vpn.update_hours` | How often, in hours, gluetun refreshes its list of your VPN service's servers by itself (its `UPDATER_PERIOD`). 0, never, if left out: gluetun downloads the list through the VPN on its own timer whatever is playing, so coaxial leaves it off and `Refresh server list` does it when you ask. Set a number to turn it on anyway. |
| `vpn.gluetun_version` | Which gluetun program runs: `latest` (also when left out) or a tag of gluetun's image such as `v3.41.3` to stay on one version. `latest` keeps the VPN program patched: a newer build is taken only once nothing has played for a while. (`builtin`, from earlier versions, reads as `latest`: the image holds no copy of gluetun.) |
| `WIREGUARD_MTU` (under `vpn.extra`) | WireGuard's packet size. coaxial sets 1320, gluetun's long-standing default, so the tunnel never depends on a size found at start. Set a number here only if your VPN service asks for one. |
| `HEALTH_RESTART_VPN` (under `vpn.extra`) | Whether gluetun restarts the tunnel by itself when one of its own checks fails. coaxial sets `off`: gluetun does that whatever is playing, and a check can fail while the tunnel works. coaxial restarts a dead tunnel itself, only when no video is moving (see [the VPN server](#choosing-the-vpn-server)). Set `on` to hand it back to gluetun; coaxial then leaves it alone. |
| What gluetun sends by itself | coaxial keeps it small, whatever plays: `VERSION_INFORMATION=off` (no look-up at api.github.com), one ping address (`HEALTH_ICMP_TARGET_IPS=1.1.1.1`, `HEALTH_SMALL_CHECK_TYPE=icmp`), a 5-minute health check that only opens a connection, with no name look-up and no TLS (`HEALTH_TARGET_ADDRESSES=1.1.1.1:53`), `HTTPPROXY`, `SHADOWSOCKS`, `VPN_PORT_FORWARDING` and `BORINGPOLL_GLUETUNCOM` off, and for WireGuard a keepalive every 25 s (`WIREGUARD_PERSISTENT_KEEPALIVE_INTERVAL=25s`, sent only when nothing else went out for that long). Each can be set otherwise under `vpn.extra`; given in the container's own environment it is replaced. |
| `vpn.extra` | Any other gluetun variable under its own name, such as `OPENVPN_PROTOCOL`. It is applied last, so it wins over the settings above. Refused here and under `vpn`, because anyone who can reach the web page could use them: gluetun's `..._COMMAND` variables, OpenVPN options that run programs (such as `--up`) in `OPENVPN_FLAGS`, `HTTP_CONTROL_SERVER_*` settings other than `HTTP_CONTROL_SERVER_LOG`, and values on more than one line (except the OpenVPN certificate and keys). |

gluetun keeps its server lists in `gluetun/servers` in the mounted folder, so they survive a restart.

## Advanced options (per provider)

Most providers need none of these. If something goes wrong, find it below and turn on what it points to. They are
under `Advanced options` on each provider in Settings, and under `advanced` in that provider's entry in `settings.json`.

| Having trouble? | Turn on |
| --- | --- |
| A recording stops when someone rewinds, or plays the same channel from earlier | One connection per channel |
| Someone gets kicked off when another TV starts watching | Stay under my connection limit |
| Two TVs on the same movie keep stopping each other | One connection per movie or episode |
| Nothing plays for a while after the VPN changes server | My provider locks my account to one address |
| Channels list fine but will not play | Send an app name to my provider |
| The guide or channel list fails or is slow when several TVs start | Share list and guide downloads |
| Your account gets warned or blocked after watching movies | Limit movie download speed |

- **Stay under my connection limit** (`stay_under_limit`, on by default). coaxial does not open more streams than the
  connections you bought (`Connections you bought` on the provider, `connections` in `settings.json`), so nobody gets
  kicked off. Turn it off only if your provider has no limit.
- **One connection per channel** (`one_per_channel`, off). Only one stream of each channel at a time, live or catch-up.
  Rewinding a channel someone else is watching or recording waits until they finish. An older `settings.json` with
  `"catch_up_while_live": "refuse"` gets this turned on.
- **One connection per movie or episode** (`one_per_item`, off). Only one TV plays a movie or episode at a time.
- **My provider locks my account to one address** (`locked_to_address`, off). coaxial does not switch VPN servers on its
  own, and after a switch new streams wait `address_wait_seconds` (90) so the provider can let go of the old address.
- **Send an app name to my provider** (`send_app_name`, off). Every request to the provider names the app in `app_name`
  instead of the player's own. The page lists common player apps, each written the way that app really sends it, and `Custom...` for any other name. Plain
  text, up to 200 characters.
- **Share list and guide downloads** (`share_lists`, off). The channel lists and the guide are downloaded once and the
  same copy goes to every TV for `share_minutes` (10).
- **Limit movie download speed** (`limit_movie_speed`, off). Movies and episodes download no faster than `movie_mbps`
  Mbit/s (100), so it looks like normal watching. Set it above the movie's own bitrate, or it stops to buffer: 100 suits
  4K remuxes; 20 is enough for most plain 1080p movies.

<details>
<summary>The defaults in <code>settings.json</code></summary>

```json
"advanced": {
  "stay_under_limit": true,
  "one_per_channel": false, "one_per_item": false,
  "locked_to_address": false, "address_wait_seconds": 90,
  "send_app_name": false, "app_name": "",
  "share_lists": false, "share_minutes": 10,
  "limit_movie_speed": false, "movie_mbps": 100
}
```

</details>

## Choosing the VPN server

gluetun picks one of the matching servers at random, near or far, busy or not. coaxial pings every one of them
instead, keeps a record of what every check found, and keeps you on a close, healthy one without cutting off anything
that plays. It moves only when another server has been clearly better for a while: it does not hop from one server
to the next because one check made another look good.

If you name a server in the settings, coaxial uses that one and leaves it alone. If you pick one or more cities and
leave both server boxes empty, coaxial chooses the server for you. It does not do this for the `custom` service.

- **A city is required.** With only a country or a region picked, gluetun picks a server at random, as before.
- **Every server that fits is checked.** That means every server gluetun would connect to with your settings, by
  gluetun's own rules: the cities you picked, the connection type, and anything else that narrows its list, extra
  VPN variables included (`SERVER_CATEGORIES`, `OWNED_ONLY`, `STREAM_ONLY`, `ISP` and the rest). The same rule fills
  the server lists on the page, so a server coaxial picks is always one gluetun accepts. Servers that are slower by
  design are left out unless asked for: secure core, Tor, free and multihop servers unless the matching `..._ONLY`
  setting is on, and servers a service marks only by category (NordVPN's Double VPN and Onion Over VPN) unless
  `SERVER_CATEGORIES` names them. A dedicated-address server is never picked unless `SERVER_CATEGORIES` asks for it,
  as in gluetun.
- **Checking is pinging, not connecting.** Each server gets 60 pings, 0.35 seconds apart, all servers at once, so a
  round takes about 24 seconds however many servers there are. Pings go no faster because some services (Proton,
  NordVPN) drop pings sent faster than about 4 a second, which would read as loss. It needs no login and no
  connection to the servers, sends about 6 KB per server, and goes out the way the VPN's own packets do, outside
  the tunnel, so each server is measured as the VPN would reach it. The VPN in use is not touched.
- **What a round measures.** For each server: how many pings were lost, the middle answer time, how much the answer
  times spread (jitter), its lowest answer time over the last day (its distance), and how far the middle answer sits
  above that lowest one (time spent waiting at a busy server). A server that lost 5% or more, and at least 3 pings,
  in two rounds running counts as bad.
- **The load, on NordVPN.** NordVPN publishes how busy each of its servers is, in percent. coaxial reads that from
  `api.nordvpn.com` once per check, right after the pings and also outside the tunnel, and never while something
  plays. If it cannot be read, the check goes by the pings alone. The load is not part of the score or the rank.
- **The record.** What every check found is kept in `gluetun/servers-<service>.json` in the mounted folder (for
  example `servers-nordvpn.json`): every server checked in the last 30 days (one not seen for 30 days leaves the
  record, unless it is a chosen server), with its last check, its values smoothed over
  the checks (a new check counts 30%, so one odd round cannot swing a server), its score and rank; the server chosen
  for each set of settings, since when and why, with the last moves; and the last 40 checks with what was decided.
  It is plain JSON you can read. If it is missing or damaged, coaxial starts a new one. A record written by a newer
  build is kept beside it (`servers-<service>.json.v<version>`) and a new one is started.
- **The score.** Lower is better: `100 x (smoothed loss in 2% steps) + smoothed middle answer time in ms + a quarter
  of the smoothed jitter`. Lost pings come first, because lost packets are what hurts video; one stray ping in 60 is
  not a difference. A server not checked for 2 days starts over, and only servers measured in the last check are
  ranked, so none wins on old numbers.
- **How often.** Every 3 hours, and only once nothing has played or recorded for 10 minutes. While anything plays,
  nothing is pinged: pinging during playback was followed by spinners, twice. Servers in one city rarely change places, and a
  frequent sweep of a VPN service's servers from one address can look like scanning to it, so every 3 hours is
  enough. `Check servers now` runs a round at any time; its numbers show at once, but toward a move it counts only
  when it comes about 3 hours after the last check that counted, so pressing it cannot bring a move on.
- **When coaxial moves you.**
  - When no server is chosen yet for your settings: to the best of the first check. A chosen server that is missing
    from one check's list stays; it is left when it is missing from two checks running, or when gluetun no longer
    knows it.
  - When the one in use is bad (it lost pings in two rounds running, or does not answer): to the best healthy one,
    at the next moment nothing plays. If every other server lost pings in the same check, the trouble is on your
    side of the line, and it stays. The same when a quarter or more of all servers (3 at least) lost pings in one
    check: that loss is your own line, so in that check no server counts as better for losing fewer pings, and the
    one in use is not counted as losing pings.
  - When another server has been *clearly* better in 3 of the last 4 checks, the last one included, and the one in
    use has been in use for a day. On NordVPN a server is also better when yours has a load of 50% or more and the
    other at most 0.4 times that, with pings no worse beyond the margin below. Otherwise clearly better means by more than a margin, both on that check's own numbers and
    on the smoothed scores. The margin is the largest of 2 ms, a tenth of your server's answer time, and three
    times how much the two servers' own numbers wander from check to check (yours counts for no more than the
    other's, or 0.67 ms, so a server that turns erratic is not harder to leave). So where every server answers in about
    5 ms, a server 3 ms closer check after check is moved to, and one that is 1 ms closer, or closer every other
    check, never is. A server in use that gets 30 ms worse for good is left after 3 checks (a day after it was
    chosen at the soonest); a lasting step is not taken for noise.
  - Never more than once a day by itself, unless the server in use is bad or has left the list of servers.
  coaxial moves by itself only once nothing has played or recorded for 10 minutes. `Switch now` on the Status view
  moves at once to the best other server of the record, whatever the rule says; it asks first because anything
  playing stops for a few seconds.
- **Staying put is normal.** Servers in one city are usually within a few milliseconds of each other, and which one
  answers quickest changes from round to round. coaxial does not chase that. The Status view says after each check
  why it stays or moves, for example `stays: us1234 is 0.3 ms quicker (4.8 ms against 5.1 ms), less than the 2.0 ms
  that counts as a real difference here`, and the log has one line per check with the same text.
- **Naming a server for a while loses nothing.** The choice is kept per set of settings. If you name a server in the
  settings and later empty the box again, coaxial goes back to the server it had chosen for your cities, with no new
  pick. Only a server gluetun no longer knows, or one coaxial chose that stops connecting, is dropped; a server you
  named that does not connect leaves your cities' choice as it was.
- **What a stream saw, as a record only.** For live MPEG-TS, coaxial adds to the record of the server in use the
  hours of video it carried, how often delivery to a player fell more than 2 seconds behind, and the longest wait
  for video. The Status view shows it. It moves nothing: a provider having a bad night would otherwise be blamed on
  whichever server is in use.
- **If the new server does not connect** within 45 seconds, coaxial goes back to the one before and leaves the new
  one out for an hour.
- **The firewall.** gluetun's firewall lets nothing leave outside the tunnel but the VPN's own packets. coaxial adds
  one rule to it: outgoing pings that carry gluetun's own mark, on the container's network card. Nothing else is let
  out, and the answers come back under gluetun's own rule for answers.
- **The choice is saved** in the record (above). When the container starts, it goes straight to that server, so you
  can watch right away. A `gluetun/pick.json` left by an older version is taken over once and removed.
- **What counts as playing.** A live channel open on any device, a device that asked for an HLS playlist in the last
  30 seconds, and a movie, episode or catch-up until a minute after its last part was sent. The same rule decides when
  a VPN client update may install (below). In [SOCKS5 mode](#socks5-mode) it is traffic: any byte through the proxy
  in the last 30 seconds.
- **`Check servers now`** on the Status view runs a round right away. It never reconnects anything.
- **A provider locked to one address.** Once a server is chosen, coaxial does not move by itself; `Switch now` still
  works.
- If the chosen server stops connecting for 2 minutes, coaxial drops its choice and lets gluetun pick. If gluetun's
  health check fails while video still goes through the tunnel, the server is kept: the check can fail on a busy
  machine while the tunnel works, and starting the VPN again would cut what plays. Once no video has gone through for
  30 seconds, the choice is dropped as above.
- **A tunnel that stops working is restarted by coaxial, never under a stream.** gluetun checks its tunnel by itself
  and, left to its default, restarts it whenever a check fails, even while video is coming through. coaxial switches
  that off and decides for itself: once gluetun's health check has failed for 90 seconds (30 for a tunnel that is made
  but has not been up since it was started) and no video has reached a player for 30 seconds, it has gluetun stop and
  start the tunnel. If that does not help it tries again after 1 minute, then 2, then every 5. While video still
  arrives, or the proxy does not answer, nothing is restarted, and the log says why. This needs gluetun v3.41.0 or
  newer: an older version named in `vpn.gluetun_version` ignores `HEALTH_RESTART_VPN` and still restarts the tunnel by
  itself. A `HEALTH_RESTART_VPN` given in the container's own environment (compose) is replaced by coaxial's `off`;
  `vpn.extra` is where to set it.
- **The pinging** is done by [pro-bing](https://github.com/prometheus-community/pro-bing) (MIT), the ping library of
  the Prometheus project. See `ACKNOWLEDGMENTS.md`.

## Testing your VPN

A VPN can pass every speed test and still freeze live TV. coaxial was built and tuned over a few weeks of real
viewing in late 2026, in one household, against one IPTV provider, through gluetun with WireGuard, on four VPN
services in turn. Every one of them looked fine on paper. They behaved very differently on a television. What
follows is what was seen, so that a stall is not blamed on the wrong thing, and then the test coaxial now runs to
tell a good VPN from a bad one in three minutes.

These are observations, not recommendations. Your provider, your city and the servers you land on will differ,
and a VPN service can change from one month to the next. Test your own.

### Four VPN services, and how each one failed

**Windscribe (the first one tried).** Every number was good: 11 ms to a Washington server, 450 to 640 Mbit/s,
no lost pings, video pieces arriving in a quarter of a second. On the screen, channels froze or spun shortly after
tuning, again and again, over several days. A Toronto server froze within 30 seconds of tuning. It was dropped.
In fairness, coaxial was young then and had a freeze of its own (several players opening one channel at once, which
a provider that keeps one session per channel answers by ending the older ones), so not every freeze of that week
was Windscribe's. But the lesson held: a speed test, a ping and a fast first piece say nothing about whether video
keeps coming for an hour.

**Proton VPN (the longest run, about three weeks).** This one did the most damage, because it was the hardest to
see. On a long stream the connection would go completely silent: no data, no lost packets, no error, nothing in
any counter, for 10 to 15 seconds, then carry on as if nothing had happened. It happened roughly every minute or so,
on any channel. Players spun. A larger player buffer did not save it. Pings and speed
tests looked fine throughout. Because nothing failed and nothing was lost, every stall looked like something
else: the provider pausing, the player, the proxy. coaxial collected a fair amount of rescue code during those
weeks that was really fighting the VPN, and much of it was later taken out. The pattern matches gluetun's open
issue about Proton WireGuard connections stalling (#3507). Proton also drops pings sent faster than about four a
second, which reads as packet loss to anything that pings quickly.

**Mullvad (one day).** Much better than Proton. On its own (owned) New York server: 8 ms, no lost pings, 1 ms of
jitter, about 730 Mbit/s. In about 75 minutes of live TV there was one visible spinner, and a capture of the
stream at the time showed silent stretches of 10 to 12 seconds with nothing at all arriving: the same kind of
stall as Proton's, far rarer. Setup notes: Mullvad refuses gluetun's `STREAM_ONLY` filter, WireGuard needs its
addresses filled in, and the private key must be pasted again when switching services (see below).

**NordVPN (the one that held).** No visible stall in hours of live TV, including through a 17-second pause from
the provider itself and through coaxial being restarted under a playing channel (the player's buffer covered both).
What made it look good is not its speed, which was no better than the others, but that its connections never went
quiet on their own: video kept arriving ahead of real time, minute after minute. On the Test VPN page (below) it
kept the video at least 6 seconds ahead of real time for the whole test on channels sent with a head start, run
after run, with 0 to 1% of pings lost and about 5 ms to the server. Setup notes: set `SERVER_CATEGORIES=Standard VPN servers`, because Dedicated IP and Double VPN servers need
add-ons and gluetun skips them otherwise; like Proton, Nord drops pings sent faster than about four a second, so
coaxial paces its own.

**One thing that was not any VPN's fault.** The same provider's movie and episode servers send in bursts of 20 to
60 MB/s with silences of 5 to 13 seconds between them, measured straight from home with no VPN and no proxy at all.
Live channels do the same in smaller lumps every few seconds. A player that keeps only a few seconds in hand
freezes on that whatever the VPN. That is the provider's normal behavior, not a stall.

**Switching services.** When you change a WireGuard key, paste the new one. Leaving the field blank keeps the old
key, and the tunnel then never connects (gluetun's log shows 0 bytes received from every server).

### What actually matters

The difference between those four never showed in a speed test or a ping. It showed in one thing: **whether video
kept arriving ahead of real time on a long stream**. In order of importance:

1. **Video kept ahead of real time.** A player plays from what it has in hand. While delivery stays ahead of the
   video's own clock, the player is fine whatever happens in between. If delivery falls behind for long enough to
   empty the player's buffer, the picture stops. This is the one number that separates a good VPN from a bad one.
2. **Silences, judged by what they do.** Every provider sends in lumps, with healthy pauses of 15 seconds and more.
   A pause is harmless if the video stays ahead through it. A VPN that stalls shows up as silences that make
   delivery fall behind.
3. **Lost pings and jitter to the VPN server.** A few percent lost becomes retransmits and stutter; a delay that
   swings widely makes everything uneven.
4. **Speed against what the channel needs**, and in particular how far above it the VPN can go: that is the room to
   catch up after a pause. And how long a channel takes to send its first video.

### The Test VPN page

The **Test VPN** page measures those things against your own provider, through your own VPN, in about three
minutes. There is one button per provider, with a small field next to it: type a channel's number or part of its
name there to test that channel, or leave it empty for a channel picked at random. When a run finishes while the page is
open, the field is filled with the number of the channel that was played, so pressing the button again repeats the
same channel; clear it for a random one. Here is exactly what happens when you press the button.

**Before it starts**, the page tells you what it is about to do and asks you to confirm: it will log in to the
provider once, use one line of your account for about three minutes, and play the channel as MPEG-TS whatever the
provider's `Live format` is. Make sure nothing is watching or recording on that provider. coaxial can only see what
goes through it: if some device uses the provider directly, the test may cut it off or be refused.

1. **It waits for anything that would spoil it.** If coaxial is checking the VPN servers or moving to another
   server at that moment, the page says so ("Waiting for the server check to finish") and the test starts right
   after. It will not start while anything plays on that provider.
2. **From then on it has the VPN to itself.** No server check, no server move and no VPN client update runs until
   the test ends, by itself or from the page (those buttons say a test is running). For coaxial's own timed work
   the test counts as something playing.
3. **It fetches the provider's channel list**, through the VPN: one login and the list, the same as `Refresh
   channel names`.
4. **It takes your channel, or rolls the dice.** With the field empty, the list is shuffled and the test takes the
   first channel, so every run is a fair sample of the provider. A channel gets 8 seconds to answer and 15 seconds
   to send its first video. Channels that do not (an event channel with no event on, a channel off the air) are
   passed over and the next one is tried, up to five. The page lists the ones it skipped and why. With a channel
   typed in the field, that channel is played and no other: a number (with or without a `#` in front, as the page
   prints it) is taken as the channel's number in the
   provider's list, anything else as part of a name (capitals do not matter). If several names fit, the first
   one by channel number is used and the page says which. If none fits, or the channel does not play, the test
   says so and plays nothing.
5. **It plays the channel for 3 minutes through the VPN**, reading it as a player would, as fast as it comes. It
   reads through ordinary pauses; only 30 seconds with nothing at all ends it (and that is reported as the stall it
   is). If the channel's own clock starts over during the test (a 24/7 channel moving to its next episode), the
   measurement cannot run across it, so that channel is dropped and another one is played.
6. **Meanwhile it pings the VPN server in use 100 times**, from outside the tunnel, about three a second (paced, so a
   service that drops fast pings does not read as lossy). The server is the one coaxial chose, or the one named in
   the settings (its address comes from the service's server list), or the address given in the settings for a
   server of your own (an IPv4 address: coaxial pings IPv4 only). Where the settings leave the choice among several servers to the VPN client, coaxial does
   not know which one is in use, and the page says the pings were not made and why.
7. **It stops at once if something else needs the line.** If anything starts playing on that provider during the
   test, the test gives the line up within a second and says so.

**What it measures from the stream:**

- **How far the video is ahead of real time.** Every MPEG-TS channel carries its own clock (the PCR). The test
  adds up how much of that clock has arrived and compares it with the wall clock, from 10 seconds in (after the
  channel's opening burst has settled) to the end, a silence still running at the end included. It reports the
  lowest point, and how many times and by how much delivery fell behind real time (up to 2 seconds behind is
  timing slack and is not counted). How far ahead a channel starts is the provider's side: a channel in use
  usually opens with a burst of many seconds, while one nobody was watching is often started up when asked for,
  slow to its first video and with little or no head start, reading about 0 seconds ahead as each part comes, on
  any VPN. The same channel can do either from one run to the next. So a small lead is never marked down; a run
  under 3 seconds ahead at its lowest is told as one with little or no head start, with the advice to run it
  again on the same channel or on one that is in use.
- **Every silence:** each stretch with nothing arriving, the longest, and how many lasted 5 and 10 seconds or more.
- **Speed:** the average and the peak (in one-second steps), against the channel's own rate (its bytes over its
  own clock), and whether over the whole read the channel arrived slower than it plays.
- **Time to first video:** from asking for the channel to its first data. This is mostly the provider and the
  channel (one nobody was watching takes longer to start), so it is shown and never counts against the result.

**How it judges them:**

| Check | Good | Weak spot | Problem |
| --- | --- | --- | --- |
| Video kept ahead of real time | never more than 2 seconds behind real time (with little or no head start too) | fell more than 2 and up to 5 seconds behind: a player that started playing at once would have paused that long | fell more than 5 seconds behind, or nothing arrived for 20 seconds or more, or the read ended on a stall |
| Silences | every other case | delivery fell behind and the longest silence was 5 seconds or more | 20 seconds or more with nothing arriving (most players give up on a connection by then), or the read ended on a stall |
| Speed | arrived at least as fast as it plays (97% or more of its pace over the whole read) | | arrived slower than it plays |
| Time to first video | 2 s or less (over 2 s: shown, not marked) | | |
| VPN server | under 2% of pings lost, jitter 10 ms or less | 2 to 5% lost, or jitter over 10 ms | 5% or more lost, or jitter over 30 ms |

The peak speed is shown and not marked: a channel the provider sends evenly never arrives faster than it plays, on
any VPN. A VPN server that answers none of the pings fails the test outright: it cannot be measured, and the page
says so. The overall verdict is the worst of the marked checks: the channel "played well through your VPN", "with
some weak spots", or "did not play well". What is only shown never pulls it down. Every weak spot and problem
says that the test reads through the VPN only and cannot tell a late provider from a slow VPN. Silences are
judged as they are shown, in whole seconds (19.5 seconds reads 20 seconds or more). A read ended on a stall when
nothing arrived for 30 seconds and the test gave the connection up, or when the connection ended after 20 seconds
or more of nothing; a channel the provider ends during a shorter pause is judged on its numbers.

**Reading the result.** The test sees one channel on its way through your VPN. It cannot see the provider without
the VPN, so it cannot always tell which of the two was late: it says what arrived and what that usually means. One
channel can have a bad moment of its own, and the provider's servers have bad minutes too. If a result surprises
you, run it again: on the same channel first (the field already holds its number; a channel that was just played
often starts faster and with more of a head start), then on another. A VPN that really stalls does it on every
channel, every time.

### Testing by hand

- **Pings to the VPN server:** `ping -c 100 -i 0.35 <server>` from a machine on the VPN; look at the loss and the
  spread (mdev), not only the average. Some services drop pings sent faster than about four a second.
- **A long read of a real channel:** `curl -s -o /dev/null -w '%{speed_download}\n' --max-time 300 <channel URL>`
  through the VPN, or watch a channel for half an hour and write down every freeze with the time.
- **Same channel, same time, two VPN servers or services:** the only fair comparison. A channel can be bad on its
  own for a while; a VPN that stalls does it on every channel.

## VPN client updates

gluetun is published only as a container image, and its program is one file in that image. coaxial's image holds no
copy of it: coaxial fetches that file itself, so a new gluetun never needs a new coaxial image.

- **The first start downloads it.** Until it is in, the VPN does not start and the web page says "Downloading the VPN
  program (gluetun). Hold on". It is tried again every 30 seconds until it is in. This happens even before the VPN
  settings are filled in, because the page lists the VPN services from it.

- **At every start of the container**, before the VPN is started, coaxial asks gluetun's image what the tag in
  `vpn.gluetun_version` (`latest` unless you set another) is now: at `ghcr.io/qdm12/gluetun` first, and at
  `qmcgaw/gluetun` on Docker Hub if that fails. If it does not have that build yet, it downloads the layer that holds
  the program for this machine's processor. The VPN is not up yet, so this request does not go through it. When the
  VPN is started again for a settings change or another server, the registry is asked again only if the last answer
  is over 6 hours old (10 minutes after a failed one), and then before the VPN is stopped, through the VPN.
- **The download is checked** against the registry's own SHA-256 checksums, over HTTPS: each manifest against its
  digest, and the layer against the digest and size in the manifest. The file must be a program for this processor and
  must answer a harmless command before it is used, and the OpenVPN it expects must run here (see below). No
  signature is checked. This is the same trust you place in
  `docker pull`: in the registry and in the publisher's account.
- **It is kept** in `gluetun/programs` in the mounted folder: the build in use and the one before it. If the registry
  cannot be reached, a check fails or the new program does not run, coaxial uses the last good copy. The look-up and
  download get two minutes at most. (Earlier versions kept copies in `gluetun/bin`; that folder is removed.)
- **While it runs**, coaxial asks the registry every 3 hours whether a newer build is out, only once nothing has
  played for 10 minutes, and Status says so. It skips it while the VPN is down or servers are being tried. `Check for updates` asks at once. Neither reconnects the VPN.
- **A newer build installs by itself, but only when nothing is playing.** Once no one has watched or recorded anything
  for 10 minutes, coaxial restarts the VPN with the new build.
- **If the VPN does not connect** within 2 minutes on the new build, coaxial goes back to the build before it and skips
  the new one (`gluetun/programs/skip.json`), also after a restart, until another is out or you click `Update now`. The
  same goes for a new build taken when the container starts: if the VPN has never connected with it and stays down for
  2 minutes, coaxial goes back to the build it last connected with.
- **`Update now`** appears when a newer build is out. It asks you first, because the VPN reconnects and anything
  playing stops. If the newer build cannot be downloaded, nothing is changed and the VPN stays connected. A newer
  build is also taken whenever the container starts again.
- **A newer build that cannot run here is never installed.** It is checked before the VPN is stopped; if it fails, the
  VPN stays as it is and the log says so. It is not tried again by itself until a newer one is out.
- **To stay on one version**, set `vpn.gluetun_version` to a tag such as `v3.41.3`. coaxial then looks only at that tag.

The downloaded program runs with the VPN's privileges. Every start of the VPN logs which program runs and why, on a
line containing `VPN program:`. Only gluetun's own program is fetched. The system tools it relies on (`openvpn`,
`iptables`, CA certificates) are Alpine's own packages in coaxial's image, the ones gluetun's image installs, and change
only when the image is rebuilt. What else gluetun's program expects is read from the description of the image it came
from, at download, so no gluetun version is assumed:

- **Its default settings** are that image's environment. They are given to the program first, and the settings above
  go over them.
- **Its OpenVPN** is found under a name with its version (`openvpn2.7`). Each name it expects leads to the closest
  OpenVPN installed here: the same major version with the nearest minor one, else the newest. So a gluetun that moves
  to a newer OpenVPN keeps running on the one this image has.

## How it behaves

- **One provider connection per live channel.** On a `ts` provider, every device watching or recording a channel
  shares one MPEG-TS stream. A device that joins a channel already open is handed about 10 seconds of it at once,
  from a point where a decoder can begin, and from then on gets video as it arrives. On an `hls` provider, the
  provider is asked for a channel once and every player's playlist comes from that one session.
- **Nothing is held back or changed.** Video goes to a player the moment it arrives from the provider, with the
  provider's own timing and timestamps. coaxial keeps no cushion and paces nothing, so a recording that stops on the
  minute has everything up to that minute.
- **Mixed formats.** On an `hls` provider, a recorder or player that asks for MPEG-TS is fed from the players' one
  HLS session: each piece is handed on whole the moment it has been fetched. If the provider's pieces start numbering
  their streams afresh (another packager, an advert), they are handed on under the numbers the reader started with,
  so recorders carry on. The other way round is not converted: on a `ts` provider, a player that asks for a live
  channel as HLS is passed the provider's own HLS for it, which the provider counts as a connection of its own.
  coaxial never makes an HLS playlist itself.
- **A channel the provider only has as HLS.** If a provider answers a channel asked for as MPEG-TS with HLS, coaxial
  sends the player to that channel's HLS, so the channel plays as it would straight at the provider.
- **When a provider ends a channel.** coaxial closes the channel for every device on it, just as the provider's own
  connection would have ended for a player straight at it. Players reconnect by themselves, and the first one back
  opens the channel again for the others to share. A live MPEG-TS channel that sends nothing for 25 seconds counts
  as ended. coaxial does not reconnect in a player's place, so a recorder that does not reconnect by itself ends its
  recording there, as it would without coaxial.
- **When an HLS connection goes quiet.** A connection to a provider can stop sending without closing. An HLS
  playlist or piece of video that sends nothing for 8 seconds is asked for again at once on a new connection, and a
  piece that stopped part way is fetched on from where it stopped, so the player gets it whole. A quiet playlist
  never opens the channel again at the provider.
- **When a live HLS session gets stuck.** A player that only reloads its playlist keeps the session it has, and
  gets the provider's playlist as it is. When a device tunes a channel again and the session coaxial remembers for
  it has not moved for 15 seconds (or three of its target durations, if that is longer), coaxial opens the channel
  again at the provider, as the player would have done straight at it. Nothing else changes a session under a
  player.
- **24/7 channels and new episodes.** Some channels play one file after another, and the provider starts each file's
  clock over or ends the stream between them. coaxial passes on whatever the provider does. What a player does there
  is what it does straight at the provider.
- **Changing channel.** A channel nobody is on any more is let go before the next one is asked for, and the provider
  gets a tenth of a second to see it, so one-connection accounts can change channel. A channel in its first seconds is
  kept for 0.4 seconds after its last reader leaves, because players often hang up and ask again while tuning.
- **Pausing, and slow devices.** A device that is alone on its channel and stops reading, such as a paused player,
  is not cut off: coaxial stops reading the provider until the device carries on, as happens straight at a
  provider. How long a provider keeps such a connection is up to the provider. With two or more devices on a
  channel, one that falls more than 16 MB behind for 15 seconds, or 64 MB at any moment, is cut off, so it cannot
  hold the others up. Up to 100 live streams are sent at once, all channels together.
- **Radio.** A radio channel that is plain audio keeps its audio type and is sent as plain audio.
- **Redirects stay inside the VPN.** When a provider sends a player to another server, coaxial rewrites the address so
  the player comes back to coaxial for it. Addresses in playlists, logos and posters in the provider's lists, and the
  pictures in the guide are pointed back the same way. coaxial refuses such an address if it leads to this machine or
  a home network.
- **Your provider login stays private.** Players log in with the player login, and coaxial puts the provider's login
  in its place on the way out. On the way back, the provider's login is replaced with the player login wherever it
  appears: in playlists, redirects, error pages and the account details apps ask for. The account details also name
  coaxial's address as the server, so apps build their stream addresses through coaxial.
- **Movies, series, catch-up and the guide** are passed on as they come, seeking included. Older apps that log in
  through `panel_api.php` work too. Certificates are not checked, as most players do not check them either.
- **Xtream logins only.** A provider's ready-made M3U link (`get.php`) is refused: its addresses skip the VPN.
- **What cannot be passed on.** Two things a player can do straight at a provider do not work through coaxial,
  because the networking code it is built on refuses them: a server that answers in the old Shoutcast way
  (`ICY 200 OK`), and a channel the provider sends on to an address that is not http or https, such as
  `rtmp://`. Both are rare.
- **If the VPN fails.** If the VPN program stops before it has connected, the web page stays up and the VPN is started
  again after 30 seconds. If it stops after it had connected, coaxial exits so that Docker restarts the container.
- **Kept apart.** The part that talks to your providers runs as an unprivileged user and is never given the VPN
  settings. Saving provider settings restarts only that part, so the VPN stays connected.
- **Health check.** Docker shows the container as healthy when it is set up, the VPN is up and the provider part
  answers.
- **Test VPN page.** See [Testing your VPN](#testing-your-vpn).
- **Status page.** `http://<this machine>:<any provider's port>/status` is a plain page with the VPN's exit address,
  each provider's account status and what is playing (live channels, and movies and episodes). A provider's account
  is read only once nothing has played for 10 minutes, on any provider; until then a provider serving video shows as
  up and one not read yet as not checked. The exit address is the one the VPN program (gluetun) found when its tunnel came up, read inside the container:
  coaxial sends nothing through the VPN for it. Where there is no such record (a native build, or a gluetun control
  page you set up yourself under `vpn.extra`), coaxial looks the address up at `ipinfo.io` through the VPN, and only once
  nothing has played for 10 minutes. The VPN ping is measured whenever nothing is playing, and never while something is. Until then the last answer is shown
  with its age. Channel names come from each
  provider's channel list: fetched once a day after an hour with nothing playing, or with the button on the provider's
  card, and kept in `names.json` in the config folder.
- **The log.** See [The log](#the-log).

## The log

Read it with `docker logs coaxial`. coaxial's lines have `coaxial:` in them; the others are the VPN's own. Each line is
the time in UTC, a level (`DBG`, `INF`, `WRN`, `ERR`), a sentence, and the facts as `key=value`:

```
2026-11-25T01:20:00Z INF coaxial: 192.0.2.20 started channel 1234 (provider.example), first video in 0.8 s channel=1234 device=192.0.2.20 first_video_s=0.8 provider=Example
2026-11-25T01:31:12Z WRN coaxial: the provider sent nothing for 17 s on channel 1234, then carried on channel=1234 device=192.0.2.20 provider=Example seconds=17.2
2026-11-25T01:40:03Z WRN coaxial: the provider answered 403 (forbidden) channel=5678 device=192.0.2.21 kind=stream ms=212 provider=Example status=403
2026-11-25T01:40:09Z WRN coaxial: background: provider account read for the status page answered 429 (too many requests) kind="provider account read for the status page" ms=95 provider=Example status=429
```

Problems are `WRN` lines, so `docker logs coaxial 2>&1 | grep WRN` shows them all: every request a provider answered
with an error (403, 404, 429, 5xx and so on) or did not answer, whatever it was for (a channel, a movie, catch-up, a
list, the guide, the login), with what was asked (kind and number, never the address or the login), for which device
and how long it took; and every live channel that got nothing from its provider for 15 seconds or more. Pauses of a
few seconds between a provider's lumps of video are normal and never logged.

`Log detail` in the web page (`ui.log_level` in `settings.json`) sets how much is written. It applies at once,
without a restart:

| Log detail | What is written |
| --- | --- |
| Everything | Detailed, plus one line for every video piece sent to a player and every time a live playlist moves on. A lot of lines: for finding a problem, not for every day. |
| Detailed (the default) | Everything below, plus each answer from a provider, each stream's end (why, how long, MB, the longest pause), a line every 10 minutes per channel playing, and what coaxial asks on its own (status page account reads, VPN server pings, the VPN program's update check, the public address look-up), marked `background:`. |
| Normal | Who watches what, channels starting and stopping, one line per request, and every problem. |
| Quiet | Problems only. |

A line for every video piece of an HLS stream is written only at Everything, or at any level when the piece failed
or took 2 seconds or more to send. How long a live playlist stood still before it moved on is written at Detailed
when it is longer than 1.5 of its target durations, and at Normal when it is longer than the three target durations
a player keeps in hand. The compose file keeps Docker's log to at most three
files of 10 MB each (`logging:` in `compose.yaml`), so the log never fills the disk; keep that block if you write
your own compose file.

## Versions and builds

A version is the time the image was built, in UTC: `vYYYY.MM.DD.HHMM`. It is stamped into the program at build time and
shown on the web page and in the first line of the log. The workflow in `.github/workflows/docker-build.yml` rebuilds
the image on the 1st of every month, without a cache, so it takes in the newest Go and Alpine images. It builds for
amd64 and arm64 and pushes to GitHub's container registry under this repository's name, tagged `latest` and with the
version. Started by hand, it takes a `tag` to use in place of `latest` and a `fresh` box to build without the cache.
A push to the repository does not start it.

## Acknowledgments

See [ACKNOWLEDGMENTS.md](ACKNOWLEDGMENTS.md).

## License

[MIT](LICENSE)
