#!/bin/sh
# Runs every test on Alpine 3.25 with Alpine's own packages: the Go compiler, Python and
# libraries the installer uses on the server (apk, never pip). Run by the "Alpine 3.25"
# workflow as:  docker run --rm -v "$PWD:/src" alpine:3.25 sh /src/.github/alpine/unit.sh
set -eu
cd /src
pkgs() { sed -n "s/^$1=\"\(.*\)\"$/\1/p" "$2"; }
core=$(pkgs PACKAGES alpine/core/setup.sh)
disk=$(pkgs DISK_PACKAGES alpine/core/setup.sh)
test -n "$core" && test -n "$disk"
echo "--- apk add (as alpine/*/setup.sh do)"
apk add --no-cache $core $disk py3-django nginx samba samba-common-tools \
    go build-base py3-httpx shellcheck >/dev/null
echo "Alpine $(cat /etc/alpine-release) · $(go version) · $(python3 --version) · Django $(python3 -c 'import django; print(django.get_version())')"
python3 -IB -c "import fastapi, uvicorn, psutil, aiohttp, websockets, django, httpx"

echo "--- system agent: build and test exactly as alpine/core/setup.sh does"
(
    cd system-agent
    export CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod
    unformatted=$(gofmt -l .)
    [ -z "$unformatted" ] || { echo "Not gofmt-formatted (run: cd system-agent && gofmt -w .):"; echo "$unformatted"; exit 1; }
    go vet ./...
    go test ./...
    go build -trimpath -ldflags='-s -w' -o /tmp/agent ./cmd/valkyrie-agent
    # The race detector needs cgo (musl is supported on amd64).
    CGO_ENABLED=1 go test -race ./...
)

echo "--- Backend API and gateway (Alpine's FastAPI, aiohttp, psutil)"
( cd backend && python3 -B -m unittest discover -s tests )
( cd backend/gateway && python3 -B -m unittest test_portal )

echo "--- Homepage (Alpine's Django)"
( cd homepage && python3 -B -m compileall -q . >/dev/null && python3 -B -m django check --settings=homepage.settings && python3 -B -m unittest )

echo "--- Installer scripts (BusyBox sh, as on the server)"
find alpine -type f \( -name '*.sh' -o -name '*.openrc' -o -name '*-openrc' \) -exec sh -c 'for f do sh -n "$f" || exit 1; done' sh {} +
sh -n get.sh
sh -n alpine/core/wifi-awake.start
shellcheck -S warning -s sh alpine/*.sh alpine/*/setup.sh get.sh alpine/core/wifi-awake.start
sh alpine/test_get.sh
sh alpine/test_settings.sh
sh alpine/console/test_avahi_ipv6.sh
python3 -B alpine/console/test_https_run.py
sh alpine/core/test-source-layout.sh
echo "All tests passed on Alpine $(cat /etc/alpine-release)."
