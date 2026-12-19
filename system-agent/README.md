# Valkyrie System Agent

[Home](../README.md) · [Backend API](../backend/README.md) · [Install on Alpine](../alpine/services/README.md)

The independent Go system agent is a narrow privileged broker for the Valkyrie backend. It uses only the Go standard library. It currently implements fixed PAM password verification and read-only Docker inventory, plus two fixed root-peer-only power operations (reboot and poweroff). Arbitrary commands, arbitrary Docker forwarding and storage modification are not part of the agent interface.

## Source layout

| Path | Purpose |
| --- | --- |
| `go.mod` | Independent Go module |
| `cmd/valkyrie-agent/main.go` | Agent executable, Unix peer validation and fixed operations |
| `cmd/valkyrie-agent/main_test.go` | Mock PAM, Docker sanitization and operation allowlist and mocked power/peer authorization tests |

## Security boundary

The agent runs as root, with a private Unix socket `/run/valkyrie-agent/agent.sock` (0660, root:valapi) and Linux kernel peer UID validation. The unprivileged backend is the intended client. Docker requests use a fixed read-only endpoint and return a sanitized inventory. Password verification is bounded and rate-limited and invokes the existing fixed-account PAM helper via stdin. No browser request is forwarded blindly to the agent. The root-only internal power endpoint checks the kernel-supplied UID: the unprivileged API cannot call it. The existing trusted installer verifies the current password and checks its Compose/restore lock before sending a fixed action; when enabled, an agent failure is reported rather than falling back to a direct command.

Do not expose the socket over TCP, add a shell execution endpoint, or make its directory publicly accessible. The agent cannot be deployed automatically from a homepage release.

## Build and test

**On a Linux development computer**, from the repo root, with a Go compiler compatible with `go.mod`:

```sh
cd system-agent
export CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off
go test ./...
go vet ./...
go build -trimpath -ldflags='-s -w' -o /tmp/valkyrie-agent ./cmd/valkyrie-agent
```

This builds a standalone Linux executable; never run a development build as root on a production host. Tests exercise operation limits and mock or sanitized data, not real PAM credentials or privileged actions.

The [System Agent workflow](../.github/workflows/system-agent.yml) builds and tests the project independently of Python. It has read-only repository permission and does not publish or install the root service.

## Install or upgrade on Alpine

Follow [the Alpine integration guide](../alpine/services/README.md). The installer builds the agent from reviewed local sources, runs the Go tests, installs source and service configuration, then verifies the private API stack health and saves it to the boot USB. The installed executable remains `/etc/valkyrie-agent/agent`; status: `doas rc-service valkyrie-agent status`.

No reinstall is needed solely because the sources moved. To activate agent-backed power management, upgrade both `console` and `api` using a matching checkout. The installer verifies the root-only health endpoint without executing a power command.

