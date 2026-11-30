#!/bin/sh
# Does today's gluetun have everything it needs in this image? Coaxial's image holds no copy of gluetun: it
# downloads gluetun's program when the container runs, and gives it the system programs gluetun's own image has
# (see the Dockerfile). When gluetun starts needing something new, this fails and says what to add.
# The image build runs it on every build, the monthly one included; an image that fails it is never published.
#
#   .github/smoke/gluetun-deps.sh <image> [gluetun image, default qmcgaw/gluetun:latest]
set -u
IMAGE="${1:?usage: gluetun-deps.sh <image> [gluetun image]}"
GLUETUN="${2:-qmcgaw/gluetun:latest}"
NAME="coaxial-gluetun-$$"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/coaxial-check.XXXXXX")"
fail=0

cleanup() {
  docker rm -f "$NAME" >/dev/null 2>&1
  rm -rf "$TMP"
}
trap cleanup EXIT

say_fail() { echo "FAIL  $*"; fail=1; }

docker pull -q "$GLUETUN" >/dev/null || { echo "FAIL  could not pull $GLUETUN"; exit 1; }
echo "gluetun: $GLUETUN $(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$GLUETUN" 2>/dev/null)"

# 1. Every Alpine package gluetun's image installs is installed here too (versions aside: "openvpn~2.5" is
#    "openvpn"; the OpenVPN versions themselves are matched by Coaxial at run time).
packages() {
  docker run --rm --entrypoint cat "$1" /etc/apk/world | sed 's/[<>=~].*//' | grep -v '^$' | sort -u
}
packages "$GLUETUN" > "$TMP/theirs.pkg"
packages "$IMAGE" > "$TMP/ours.pkg"
for p in $(comm -23 "$TMP/theirs.pkg" "$TMP/ours.pkg"); do
  say_fail "gluetun's image installs the Alpine package \"$p\" and this image does not: add it to the apk add line in coaxial/Dockerfile"
done

# 2. Every program on gluetun's image PATH is here too, by name. Busybox's own commands are left out (both are
#    Alpine), and so are the OpenVPN names with a version (openvpn2.7): Coaxial links those to its OpenVPN.
programs() {
  docker run --rm --entrypoint /bin/sh "$1" -c \
    'for f in /usr/local/sbin/* /usr/local/bin/* /usr/sbin/* /usr/bin/* /sbin/* /bin/*; do
       [ -e "$f" ] && [ ! -d "$f" ] || continue
       case "$(readlink "$f")" in *busybox*) continue ;; esac
       echo "${f##*/}"
     done' | grep -Ev '^openvpn[0-9]+\.[0-9]+$' | sort -u
}
programs "$GLUETUN" > "$TMP/theirs.bin"
programs "$IMAGE" > "$TMP/ours.bin"
for p in $(comm -23 "$TMP/theirs.bin" "$TMP/ours.bin"); do
  say_fail "gluetun's image has the program \"$p\" and this image does not: find its Alpine package (apk info --who-owns) and add it to coaxial/Dockerfile"
done

# 3. The real thing: Coaxial in this image downloads today's gluetun from its registry and starts it, on a
#    WireGuard server that leads nowhere (an address no one answers). gluetun must get past its start (its
#    OpenVPN check, its firewall with this image's iptables) and keep running, waiting for a handshake. Nothing
#    plays and no provider is reached.
key() { head -c 32 /dev/urandom | base64; }
mkdir -p "$TMP/config"
cat > "$TMP/config/settings.json" <<EOF
{"player":{"user":"tv","password":"easy"},
 "providers":[{"name":"Check","url":"http://198.18.211.10:8080","user":"u","password":"p","port":"18095","connections":"1","live_tv":"ts"}],
 "vpn":{"service_provider":"custom","type":"wireguard","wireguard_private_key":"$(key)","wireguard_public_key":"$(key)",
        "wireguard_addresses":"10.64.0.2/32","wireguard_endpoint_ip":"198.18.211.99","wireguard_endpoint_port":"51820"}}
EOF
docker run -d --name "$NAME" --cap-add NET_ADMIN --device /dev/net/tun -v "$TMP/config:/config" "$IMAGE" >/dev/null \
  || { echo "FAIL  the image did not start"; exit 1; }
started=""
for i in $(seq 1 90); do
  if docker logs "$NAME" 2>&1 | grep -q "starting the VPN (gluetun)"; then started=1; break; fi
  sleep 1
done
[ -n "$started" ] || say_fail "Coaxial did not download and start gluetun within 90 s"
sleep 20 # (gluetun's own start: its checks, its firewall, the tunnel; then it waits for the server)
log="$(docker logs "$NAME" 2>&1)"
echo "$log" | grep "VPN program:" | head -3
if [ -n "$started" ] && ! docker exec "$NAME" pgrep -f gluetun-entrypoint >/dev/null 2>&1; then
  say_fail "gluetun stopped after its start in this image"
fi
for bad in "executable file not found" "not found in \$PATH" "does not run here" "stopped before it connected" "VPN program: none yet"; do
  if echo "$log" | grep -qF "$bad"; then say_fail "the log says: $(echo "$log" | grep -F "$bad" | head -1)"; fi
done
if [ $fail -ne 0 ]; then
  echo "---- the container's log ----"
  echo "$log" | tail -80
else
  echo "OK  today's gluetun has what it needs in this image"
fi
exit $fail
