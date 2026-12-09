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
> **Coaxial is no longer actively maintained.** The code is provided as is. You are free to fork it, remix it and
> rework it however you like under its MIT license, but the developer will not be maintaining it regularly from here on.
-->

> [!IMPORTANT]
> **HLS support was removed for stability.** Coaxial takes your providers' MPEG-TS and passes it on as it comes. Set
> your players to MPEG-TS. HLS is passed along only where a provider has nothing else, and a player that asks for HLS
> on its own is named on the status page so you can switch it. See [Use MPEG-TS](#use-mpeg-ts-hls-is-unsupported).

Coaxial puts your IPTV providers behind a VPN without installing anything on your devices. It is one container that
runs the VPN ([gluetun](https://github.com/qdm12/gluetun)) for you, downloaded from gluetun's own registry when the
container first starts: one image, one folder, one settings file. Your players log
in to Coaxial with one login that you choose, instead of logging in to the provider. The part of Coaxial that talks to
your providers is started only after the VPN is up.

What it does:

- **One VPN for every device.** TVs, phones and media servers need no VPN app. They reach the providers through
  Coaxial, and Coaxial reaches them through the VPN.
- **One provider connection per channel.** Every device watching or recording the same live channel shares one
  connection to the provider, so a second TV on a channel does not use up a second connection.
- **The stream is passed on as the provider sends it.** Coaxial is a proxy, not a player. It does not rewrite the
  video, hold it back or reconnect on a player's behalf: what your provider sends is what your player gets.
- **The closest healthy VPN server, kept up to date.** Pick your cities and, whenever nothing is playing, Coaxial
  pings every server in them once an hour and keeps you on the closest one that is not dropping packets. It moves only
  once nothing is playing, or when you press `Switch now`.
- **The VPN client stays current.** A newer gluetun is downloaded, checked and installed by itself when nothing is
  playing, and undone if the VPN does not connect with it.
- **Your provider login stays private.** Players only ever see the login you chose for them.
- **Set up in a web page.** No files to edit, and a status page that shows what is playing and where the VPN comes out.
- **Or a SOCKS5 proxy through the VPN.** Set `MODE=socks5` and the same container becomes a SOCKS5 proxy, for apps
  that want one when your VPN service offers none. Your app's proxy is then `socks5://<this machine>:1080`. See
  [SOCKS5 mode](#socks5-mode).

## Use MPEG-TS. HLS is unsupported

Coaxial is built and tested for **MPEG-TS**. Set each provider's `Live format` to MPEG-TS and your players to match.
A live channel is then one plain stream from the provider, shared by every device on it. Nearly every provider
offers it.

**HLS is unsupported.** It remains as a courtesy for the rare provider or player that offers nothing else, and it
comes as it is. Choose it only when you have no alternative. If it stalls, freezes or will not play, there is
nothing to fix on Coaxial's side, and reports about it will not be worked on: the remedy is MPEG-TS.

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

Coaxial keeps its HLS handling to the minimum a VPN needs: the addresses are pointed back at it, devices on a
channel share one session, and a session that has died is replaced. The video itself is never touched. If you
use it anyway, expect this:

- Coaxial passes the provider's playlists and video pieces along exactly as they come, so how it plays is up to
  the provider and the player.
- Each device downloads the video pieces for itself. Only the session at the provider is shared.
- A recorder or player that asks an HLS provider for MPEG-TS gets it a few seconds at a time, as each piece arrives.
- Keep all the devices on a provider in the format it is set to. A player that asks a MPEG-TS provider for HLS is
  passed straight to the provider's own HLS, as a connection of its own, and the status page names it in a red
  banner for a day after its last such ask: set that player to MPEG-TS.

The settings page asks before it switches a provider to HLS and says the same.

## Read this first: there is no login

Coaxial has no authentication at all. Anyone who can reach its web page can change every setting. Anyone who can reach
a provider port can open the status page on it and can try the player login.

- Only run it in an environment you fully control and trust.
- Keep it on your own network. Never forward its ports from the internet.
- Your provider logins, VPN keys and passwords are stored in `settings.json`, in the folder you mount, as plain text.
  They cannot be hashed, because Coaxial has to send them on to the provider and the VPN service.
- Protect that file and that folder. Only the account that runs the container should be able to read them. When the
  web page saves the file, it is written readable by its owner only (mode 600). A file you write by hand keeps the
  permissions you gave it.

## Run it

Put the two files below in a folder, name the second one `.env`, and start it with `docker compose up -d`. Both are
also in this repository as [`compose.yaml`](compose.yaml) and [`.env.example`](.env.example).

<details>
<summary><code>compose.yaml</code></summary>

```yaml
# Coaxial: IPTV through a VPN, in one container.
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
# Coaxial: the ports Docker opens for it. Copy this file to .env, change or add a line,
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
# MODE=socks5 turns Coaxial into a SOCKS5 proxy whose way out is the VPN, with no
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

## SOCKS5 mode

Some apps take a proxy instead of an Xtream login, and many VPN services (Proton VPN among them) offer none of
their own. With `MODE=socks5`, the same Coaxial image becomes a proxy whose way out is the VPN, with the same VPN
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
- **No login, like the rest of Coaxial.** Keep the port on your own network and never forward it from the
  internet. The container itself (127.0.0.1, where the VPN's name service lives) cannot be reached through it.
- **What counts as playing is traffic:** any byte through the proxy in the last 30 seconds. The hourly server
  check and a move to a better server wait until nothing has gone through for about five and a half minutes (30
  seconds plus the usual 5 minutes), a VPN client update for about ten and a half, and each looks again right
  before it acts. A connection left open with nothing moving does not count, so a move can cut
  it; the app connects again.
- **The Status view shows the tunnel only.** Where connections go is never listed on the page. The log names
  them at the `everything` level.

### How the proxy is built

The proxy is not written for Coaxial: it is [go-socks5](https://github.com/things-go/go-socks5) (MIT), the things-go
project's maintained version of Armon Dadgar's original `armon/go-socks5`, used unchanged. It is a Go module pinned in
`coaxial/go.mod` to release `v0.1.4` (commit `c55bfd8f4a5b`), and `coaxial/go.sum` holds the checksum of that exact
source: every build downloads it and refuses to build if one byte differs. It never moves on its own. To take a newer
one: `go get github.com/things-go/go-socks5@<version or commit>` in `coaxial/`, run the tests, commit. Only CONNECT is
turned on.

What Coaxial adds is only the door in front of it: a client that does not speak SOCKS5 is refused and told why in the
log; connections go out through a dialer that goes through the VPN, refuses the container itself and gives every
connection the TCP dead-peer settings above; every byte either way counts as traffic for the server picking above;
and a VPN relink closes every connection. See `ACKNOWLEDGMENTS.md` for the authors and license.

## The web page

**Status** shows whether the VPN is up, where it comes out (city, country, IP address, network, ping), each provider
(with `Enter how many connections you bought` under one that has no number yet), what is playing right now, and the
Coaxial version. It also has the gluetun version with `Check for updates` and the chosen VPN server with
`Check servers now`, and `Switch now` when a better server is found. An open Status view loads itself again when the Coaxial version
changes, unless settings are unsaved. When the VPN does not come up, Status says why: a `settings.json` that could
not be read, VPN settings Coaxial refused, or a VPN client that stopped before it connected.

**Test VPN** runs a one-time test of how well your VPN carries a provider's live TV (see [Testing your VPN](#testing-your-vpn)).

On the first start, Settings opens on a setup panel. If a `settings.json` is there but cannot be read, the panel says
so, and warns that finishing setup replaces the file. **Settings** has:

- **Providers.** Add them, remove them, and reorder them with the up and down arrows. A new port is tried before
  saving: Coaxial listens on it for 8 seconds and the page tries to reach it from your browser. If that fails, the page
  does not save and tells you to add a `PORT_n` line for it to `.env`. Ports are tried again after a save.
  Each provider needs `Connections you bought`: how many connections your plan allows. Coaxial never opens more than
  this, and the page does not save a provider without it. `Live format` is MPEG-TS unless you change it; choosing
  HLS asks first (see [Use MPEG-TS. HLS is unsupported](#use-mpeg-ts-hls-is-unsupported)). Each provider also
  has `Advanced options`, closed until you open it (see below).
- **VPN.** The service and the connection type. WireGuard takes a private key and addresses. OpenVPN takes a username
  and a password. Then where to connect: countries, cities, regions, servers by hostname and servers by name. All of
  these are drop-downs filled from gluetun's own server lists, and the two server lists narrow to the places you
  picked. You can also type. `Refresh server list` has gluetun fetch a new list now, which needs the VPN to be running.
- **Extra VPN variables.** Free-form names and values for any other gluetun variable, except the few Coaxial refuses
  (see `vpn.extra` below).
- **Player login**, the port of the web page, and the **Log detail** (see [The log](#the-log)).

Saving player, provider or port settings restarts only the proxy. Saving VPN settings reconnects the VPN. Either one
cuts off live channels that are playing. Changing only the log detail restarts nothing: it applies at once. A saved password or key is never shown again: leave the field empty to keep
it. A provider's saved password is kept only while its address stays the same.

## settings.json

The page writes `settings.json` in the mounted folder (`./config` in the example). You can also edit it by hand and
restart the container. If the file is missing at start, Coaxial writes `settings.sample.json` beside it.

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
| `connections` | How many connections you bought from this provider: a whole number from 1 to 999. Coaxial never opens more than this (see `stay_under_limit`) and never asks the provider for it. The page does not save a provider without it. A provider without it still runs, but no limit is kept and Status asks you to enter it. An older file with `connections` under `advanced` has it moved here (0 there meant no limit, and turns `stay_under_limit` off). |
| `live_tv` | `ts`: your players watch live TV as MPEG-TS. Use this. `hls` is for a provider or player that offers nothing else, and is unsupported. |
| `advanced` | Options some providers need, all off but `stay_under_limit`. Left out, the defaults apply. See [Advanced options](#advanced-options-per-provider). |
| `ui.port` | The port of the web page and of the health check. If left out, `UI_PORT` from `.env` (8195 if that is not set either). If you change it, change `UI_PORT` in `.env` to match. |
| `ui.log_level` | How much goes into the log: `everything`, `detailed` (also when left out), `normal` or `quiet`. See [The log](#the-log). |
| `vpn` | gluetun's settings. Every key but `extra`, `update_hours` and `gluetun_version` is a gluetun variable written in small letters: `wireguard_private_key` is `WIREGUARD_PRIVATE_KEY`, `service_provider` and `type` are `VPN_SERVICE_PROVIDER` and `VPN_TYPE`. The VPN service must be set. |
| `vpn.update_hours` | How often, in hours, gluetun refreshes its list of your VPN service's servers by itself (its `UPDATER_PERIOD`). 0, never, if left out: gluetun downloads the list through the VPN on its own timer whatever is playing, so Coaxial leaves it off and `Refresh server list` does it when you ask. Set a number to turn it on anyway. |
| `vpn.gluetun_version` | Which gluetun program runs: `latest` (also when left out) or a tag of gluetun's image such as `v3.41.3` to stay on one version. (`builtin`, from earlier versions, reads as `latest`: the image holds no copy of gluetun.) |
| `WIREGUARD_MTU` (under `vpn.extra`) | WireGuard's packet size. Coaxial sets 1320, gluetun's long-standing default, so the tunnel never depends on a size found at start. Set a number here only if your VPN service asks for one. |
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

- **Stay under my connection limit** (`stay_under_limit`, on by default). Coaxial does not open more streams than the
  connections you bought (`Connections you bought` on the provider, `connections` in `settings.json`), so nobody gets
  kicked off. Turn it off only if your provider has no limit.
- **One connection per channel** (`one_per_channel`, off). Only one stream of each channel at a time, live or catch-up.
  Rewinding a channel someone else is watching or recording waits until they finish. An older `settings.json` with
  `"catch_up_while_live": "refuse"` gets this turned on.
- **One connection per movie or episode** (`one_per_item`, off). Only one TV plays a movie or episode at a time.
- **My provider locks my account to one address** (`locked_to_address`, off). Coaxial does not switch VPN servers on its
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

gluetun picks one of the matching servers at random, near or far, busy or not. Coaxial pings every one of them
instead and keeps you on the closest healthy one, without cutting off anything that plays.

If you name a server in the settings, Coaxial uses that one and leaves it alone. If you pick one or more cities and
leave both server boxes empty, Coaxial chooses the server for you. It does not do this for the `custom` service.

- **A city is required.** With only a country or a region picked, gluetun picks a server at random, as before.
- **Every server that fits is checked.** That means every server in the cities you picked that fits your settings:
  the connection type, and `STREAM_ONLY`, `PORT_FORWARD_ONLY` and `OWNED_ONLY` when they are on. Secure core, Tor,
  free and multihop servers are left out unless the matching `..._ONLY` setting is on.
- **Checking is pinging, not connecting.** Each server gets 10 pings, a quarter of a second apart, all servers at
  once, so a round takes about 3 seconds however many servers there are. It needs no login and no connection to the
  servers, sends about 1 KB per server, and goes out the way the VPN's own packets do, outside the tunnel, so each
  server is measured as the VPN would reach it. The VPN in use is not touched, so nobody notices it.
- **What a round measures.** For each server: how many pings were lost, the middle answer time, how much the answer
  times spread (jitter), its lowest answer time over the last day (its distance), and how far the middle answer sits
  above that lowest one (time spent waiting at a busy server). Servers are ranked by lost pings first, then by answer
  time plus twice the jitter. A server that lost 10% or more in two rounds running counts as bad.
- **How often.** Once an hour, and only once nothing has played or recorded for 5 minutes. While anything plays, and
  for those 5 minutes after, nothing is pinged, so the network is left to the streams and to a viewer on the way back. Servers in one city rarely change places, and a constant sweep of a VPN
  service's servers from one address can look like scanning to it, so once an hour is enough.
  `Check servers now` runs a round at any time.
- **When Coaxial moves you.** When no server is chosen yet for your settings, when the one in use has been losing
  pings for two rounds running, or when another server has answered at least 15 ms sooner for two hourly rounds in a
  row. A server that is merely a few milliseconds closer is not worth a reconnect. Coaxial moves by itself only once
  nothing has played or recorded for 5 minutes; until then, the Status view shows the better server and a
  `Switch now` button, which asks first because anything playing stops for a few seconds.
- **Staying put is normal.** Servers in one city are usually within a few milliseconds of each other, and the one
  at the top of the ranking changes from round to round. Coaxial does not chase that: as long as the server in use
  is not losing pings and no other is 15 ms closer, it stays, so a good server can be kept for days.
- **If the new server does not connect** within 45 seconds, Coaxial goes back to the one before and leaves the new
  one out for an hour.
- **The firewall.** gluetun's firewall lets nothing leave outside the tunnel but the VPN's own packets. Coaxial adds
  one rule to it: outgoing pings that carry gluetun's own mark, on the container's network card. Nothing else is let
  out, and the answers come back under gluetun's own rule for answers.
- **The choice is saved** in `gluetun/pick.json` in the mounted folder. When the container starts, it goes straight to
  that server, so you can watch right away.
- **What counts as playing.** A live channel open on any device, a device that asked for an HLS playlist in the last
  30 seconds, and a movie, episode or catch-up until a minute after its last part was sent. The same rule decides when
  a VPN client update may install (below). In [SOCKS5 mode](#socks5-mode) it is traffic: any byte through the proxy
  in the last 30 seconds.
- **`Check servers now`** on the Status view runs a round right away. It never reconnects anything.
- **A provider locked to one address.** Once a server is chosen, Coaxial does not move by itself; `Switch now` still
  works.
- If the chosen server stops connecting for 2 minutes, Coaxial drops its choice and lets gluetun pick. If gluetun's
  health check fails while video still goes through the tunnel, the server is kept: the check can fail on a busy
  machine while the tunnel works, and starting the VPN again would cut what plays. Once no video has gone through for
  30 seconds, the choice is dropped as above.
- **The pinging** is done by [pro-bing](https://github.com/prometheus-community/pro-bing) (MIT), the ping library of
  the Prometheus project. See `ACKNOWLEDGMENTS.md`.

## Testing your VPN

A VPN can look fast in a speed test and still freeze live TV. A speed test measures a short burst; live TV needs
video to keep arriving, steadily, from your provider, for hours. Before you blame your provider, your player or
Coaxial, test the VPN against your provider.

### What matters, most important first

1. **Silent stalls on a long connection.** A connection goes quiet for 10 seconds or more with nothing arriving and
   nothing lost, then carries on. Players freeze on it. Speed tests and pings never show it: you only see it by
   keeping a real stream open for minutes and timing every gap.
2. **Video kept ahead of real time.** A player plays from what it has in hand. If delivery falls behind the
   video's own clock long enough to empty the player's buffer, the picture stops.
3. **Lost packets to the VPN server.** A few percent becomes retransmits and stutter.
4. **Jitter.** A steady delay is fine; one that swings widely is not.
5. **Speed through the tunnel** compared with what your channels need (about 5 Mbit/s for HD, 25 for 4K), and
   how long a channel takes to start.

One thing is not the VPN's doing: some providers' servers themselves send in bursts with silences of several
seconds between them, even with no VPN at all. A player needs enough of a buffer to ride that out.

### The Test VPN page

The web page has a **Test VPN** page with one button per provider. It tells you what it is about to do and asks
before it starts:

- it fetches the provider's channel list (one login and the list), through the VPN;
- it picks a channel at random from that list (another one if it does not play), so every run is a fair sample
  and not a channel you picked because it works;
- it plays that channel through the VPN for 3 minutes, measuring the silences, how far the video stays ahead of
  real time, the speed against what the channel needs, and how long the first video took;
- at the same time it pings the VPN server in use 100 times for lost pings and jitter.

It uses one line of your provider account for those 3 minutes, so it will not start while anything plays on that
provider, and it stops at once if something starts. Coaxial can only see what goes through it: if a device uses the
provider directly, the test may cut it off or be refused. The channel is always played as MPEG-TS, whatever the
provider's `Live format` is. No server check, server move or VPN update runs during the test; if one is under way
when you press the button, the test waits for it and then starts. A channel whose clock starts over during the test
(a 24/7 channel moving to its next episode) is dropped and another one is played. If the VPN server does not answer
pings at all, the test fails and says so: it cannot be tested accurately. Nothing goes to your provider outside the VPN. The result is a
short list in plain words: good, a weak spot, or a problem, with what each number means. One channel can have a
bad moment of its own, so if a result surprises you, run it again: it picks another channel.

### Testing by hand

- **Pings to the VPN server:** `ping -c 100 <server>` from a machine on the VPN; look at the loss and the spread
  (mdev), not just the average.
- **A long read of a real channel:** `curl -s -o /dev/null -w '%{speed_download}\n' --max-time 300 <channel URL>`
  through the VPN, or watch the channel for half an hour and note every freeze with the time.
- **Same channel, same time, two VPN servers or services:** the only fair comparison. A channel can be bad on its
  own for a while; a VPN that stalls does it on every channel.

### Notes from testing VPN services

These come from one household, one IPTV provider and a few weeks of real viewing in late 2026, through gluetun
with WireGuard. They are observations, not recommendations: your provider, city and servers will differ. They are
here so that a stall you see is not blamed on the wrong thing.

- **Windscribe:** the first service tried. Freezes and spinners came shortly after tuning, again and again, over
  several days, on a Washington server and a Toronto one, and it was dropped. Its speed tests looked fine (11 ms,
  450 to 640 Mbit/s, no lost pings), so the numbers did not show what the screen did. Coaxial was also younger
  then.
- **Proton VPN:** connections went silent for 10 to 15 s roughly every minute on long streams, with nothing
  arriving and nothing lost, and players spun. This matches gluetun's open issue about Proton WireGuard stalls
  (#3507).
- **Mullvad:** mostly steady. One visible stall in about 75 minutes; silent stretches of 10 to 12 s were seen on
  the stream. Mullvad refuses gluetun's `STREAM_ONLY` filter, and WireGuard needs its addresses filled in.
- **NordVPN:** no visible stall in several hours of live playback. Set `SERVER_CATEGORIES=Standard VPN servers`:
  Dedicated IP and Double VPN servers need add-ons, and gluetun skips them otherwise. Nord drops pings sent faster
  than about 4 a second, so Coaxial paces its pings.
- **Switching services:** when you change a WireGuard key, paste the new one. Leaving the field blank keeps the old
  key, and the tunnel then never connects (0 bytes received).

## VPN client updates

gluetun is published only as a container image, and its program is one file in that image. Coaxial's image holds no
copy of it: Coaxial fetches that file itself, so a new gluetun never needs a new Coaxial image.

- **The first start downloads it.** Until it is in, the VPN does not start and the web page says "Downloading the VPN
  program (gluetun). Hold on". It is tried again every 30 seconds until it is in. This happens even before the VPN
  settings are filled in, because the page lists the VPN services from it.

- **At every start of the container**, before the VPN is started, Coaxial asks gluetun's image what the tag in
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
  cannot be reached, a check fails or the new program does not run, Coaxial uses the last good copy. The look-up and
  download get two minutes at most. (Earlier versions kept copies in `gluetun/bin`; that folder is removed.)
- **While it runs**, Coaxial asks the registry once an hour whether a newer build is out, and Status says so. It asks
  only once nothing has played or recorded for 5 minutes, and skips it while the VPN is down or servers are being tried. `Check for updates` asks at once. Neither reconnects the VPN.
- **A newer build installs by itself, but only when nothing is playing.** Once no one has watched or recorded anything
  for 10 minutes, Coaxial restarts the VPN with the new build.
- **If the VPN does not connect** within 2 minutes on the new build, Coaxial goes back to the build before it and skips
  the new one (`gluetun/programs/skip.json`), also after a restart, until another is out or you click `Update now`. The
  same goes for a new build taken when the container starts: if the VPN has never connected with it and stays down for
  2 minutes, Coaxial goes back to the build it last connected with.
- **`Update now`** appears when a newer build is out. It asks you first, because the VPN reconnects and anything
  playing stops. If the newer build cannot be downloaded, nothing is changed and the VPN stays connected. A newer
  build is also taken whenever the container starts again.
- **A newer build that cannot run here is never installed.** It is checked before the VPN is stopped; if it fails, the
  VPN stays as it is and the log says so. It is not tried again by itself until a newer one is out.
- **To stay on one version**, set `vpn.gluetun_version` to a tag such as `v3.41.3`. Coaxial then looks only at that tag.

The downloaded program runs with the VPN's privileges. Every start of the VPN logs which program runs and why, on a
line containing `VPN program:`. Only gluetun's own program is fetched. The system tools it relies on (`openvpn`,
`iptables`, CA certificates) are Alpine's own packages in Coaxial's image, the ones gluetun's image installs, and change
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
  provider's own timing and timestamps. Coaxial keeps no cushion and paces nothing, so a recording that stops on the
  minute has everything up to that minute.
- **Mixed formats.** On an `hls` provider, a recorder or player that asks for MPEG-TS is fed from the players' one
  HLS session: each piece is handed on whole the moment it has been fetched. If the provider's pieces start numbering
  their streams afresh (another packager, an advert), they are handed on under the numbers the reader started with,
  so recorders carry on. The other way round is not converted: on a `ts` provider, a player that asks for a live
  channel as HLS is passed the provider's own HLS for it, which the provider counts as a connection of its own.
  Coaxial never makes an HLS playlist itself.
- **A channel the provider only has as HLS.** If a provider answers a channel asked for as MPEG-TS with HLS, Coaxial
  sends the player to that channel's HLS, so the channel plays as it would straight at the provider.
- **When a provider ends a channel.** Coaxial closes the channel for every device on it, just as the provider's own
  connection would have ended for a player straight at it. Players reconnect by themselves, and the first one back
  opens the channel again for the others to share. A live MPEG-TS channel that sends nothing for 20 seconds counts
  as ended. Coaxial does not reconnect in a player's place, so a recorder that does not reconnect by itself ends its
  recording there, as it would without Coaxial.
- **When an HLS connection goes quiet.** A connection to a provider can stop sending without closing. An HLS
  playlist or piece of video that sends nothing for 8 seconds is asked for again at once on a new connection, and a
  piece that stopped part way is fetched on from where it stopped, so the player gets it whole. A quiet playlist
  never opens the channel again at the provider.
- **When a live HLS session gets stuck.** A player that only reloads its playlist keeps the session it has, and
  gets the provider's playlist as it is. When a device tunes a channel again and the session Coaxial remembers for
  it has not moved for 15 seconds (or three of its target durations, if that is longer), Coaxial opens the channel
  again at the provider, as the player would have done straight at it. Nothing else changes a session under a
  player.
- **24/7 channels and new episodes.** Some channels play one file after another, and the provider starts each file's
  clock over or ends the stream between them. Coaxial passes on whatever the provider does. What a player does there
  is what it does straight at the provider.
- **Changing channel.** A channel nobody is on any more is let go before the next one is asked for, and the provider
  gets a tenth of a second to see it, so one-connection accounts can change channel. A channel in its first seconds is
  kept for 0.4 seconds after its last reader leaves, because players often hang up and ask again while tuning.
- **Pausing, and slow devices.** A device that is alone on its channel and stops reading, such as a paused player,
  is not cut off: Coaxial stops reading the provider until the device carries on, as happens straight at a
  provider. How long a provider keeps such a connection is up to the provider. With two or more devices on a
  channel, one that falls more than 16 MB behind for 15 seconds, or 64 MB at any moment, is cut off, so it cannot
  hold the others up. Up to 100 live streams are sent at once, all channels together.
- **Radio.** A radio channel that is plain audio keeps its audio type and is sent as plain audio.
- **Redirects stay inside the VPN.** When a provider sends a player to another server, Coaxial rewrites the address so
  the player comes back to Coaxial for it. Addresses in playlists, logos and posters in the provider's lists, and the
  pictures in the guide are pointed back the same way. Coaxial refuses such an address if it leads to this machine or
  a home network.
- **Your provider login stays private.** Players log in with the player login, and Coaxial puts the provider's login
  in its place on the way out. On the way back, the provider's login is replaced with the player login wherever it
  appears: in playlists, redirects, error pages and the account details apps ask for. The account details also name
  Coaxial's address as the server, so apps build their stream addresses through Coaxial.
- **Movies, series, catch-up and the guide** are passed on as they come, seeking included. Older apps that log in
  through `panel_api.php` work too. Certificates are not checked, as most players do not check them either.
- **Xtream logins only.** A provider's ready-made M3U link (`get.php`) is refused: its addresses skip the VPN.
- **What cannot be passed on.** Two things a player can do straight at a provider do not work through Coaxial,
  because the networking code it is built on refuses them: a server that answers in the old Shoutcast way
  (`ICY 200 OK`), and a channel the provider sends on to an address that is not http or https, such as
  `rtmp://`. Both are rare.
- **If the VPN fails.** If the VPN program stops before it has connected, the web page stays up and the VPN is started
  again after 30 seconds. If it stops after it had connected, Coaxial exits so that Docker restarts the container.
- **Kept apart.** The part that talks to your providers runs as an unprivileged user and is never given the VPN
  settings. Saving provider settings restarts only that part, so the VPN stays connected.
- **Health check.** Docker shows the container as healthy when it is set up, the VPN is up and the provider part
  answers.
- **Test VPN page.** See [Testing your VPN](#testing-your-vpn).
- **Status page.** `http://<this machine>:<any provider's port>/status` is a plain page with the VPN's exit address,
  each provider's account status and what is playing. The exit address is asked of `ipinfo.io` through the VPN. Channel names come from each
  provider's channel list: fetched once a day after an hour with nothing playing, or with the button on the provider's
  card, and kept in `names.json` in the config folder.
- **The log.** See [The log](#the-log).

## The log

Read it with `docker logs coaxial`. Coaxial's lines have `coaxial:` in them; the others are the VPN's own. Each line is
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
| Detailed (the default) | Everything below, plus each answer from a provider, each stream's end (why, how long, MB, the longest pause), a line every 10 minutes per channel playing, and what Coaxial asks on its own (status page account reads, VPN server pings, the VPN program's update check, the public address look-up), marked `background:`. |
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