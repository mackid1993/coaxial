# Coaxial: one Go program on plain Alpine. Standard library only, apart from pro-bing, which pings the VPN
# servers, and zerolog, which writes the log (see ACKNOWLEDGMENTS.md). Built in the stock Go image. The program
# is the container's first process: it downloads gluetun's program (the VPN) from gluetun's own registry when
# the container starts, starts it with the VPN settings from /config/settings.json, and the proxy once the VPN
# is up. No copy of gluetun is in this image.
FROM golang:alpine AS build
WORKDIR /src
COPY go.mod go.sum *.go VERSION bump-version.sh ./
COPY ui ./ui
COPY third_party ./third_party
# The version is the build time (UTC): vYYYY.MM.DD.HHMM. The workflow passes one stamp to every
# architecture as STAMP; a build made by hand stamps itself.
ARG STAMP=""
RUN if [ -n "$STAMP" ]; then printf '%s\n' "$STAMP" > VERSION; else sh bump-version.sh; fi
RUN CGO_ENABLED=0 GOFLAGS=-trimpath GOTOOLCHAIN=local go vet ./... && \
    CGO_ENABLED=0 GOFLAGS=-trimpath GOTOOLCHAIN=local go build -ldflags="-s -w" -o /coaxial .

# The system programs gluetun's program uses, as gluetun's own image installs them (Alpine's packages), except
# its second, older OpenVPN (2.5, from an Alpine release no longer maintained): every OpenVPN name a downloaded
# gluetun expects is given the closest OpenVPN here (openvpnLinks in gluetunfetch.go).
FROM alpine:latest
RUN apk add --no-cache --update openvpn ca-certificates iptables iptables-legacy tzdata wget && \
    rm -rf /var/cache/apk/* /etc/openvpn/*.sh /usr/lib/openvpn/plugins/openvpn-plugin-down-root.so && \
    deluser openvpn && \
    mkdir /gluetun
COPY --from=build /coaxial /usr/local/bin/coaxial
EXPOSE 8095 8096 8195
HEALTHCHECK --interval=10s --timeout=10s --start-period=30s --retries=3 CMD ["/usr/local/bin/coaxial", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/coaxial"]
