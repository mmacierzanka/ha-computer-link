# ha-pc-agent

Lets Home Assistant shut down this computer after a countdown that the user can see and cancel. The Home Assistant side lives in a separate repository, `ha-pc-agent-integration`.

## Architecture

- `ha-pc-agentd` (Go): system service running as the unprivileged `ha-pc-agent` account. Serves the API on the network and on a local Unix socket.
- `ha-pc-agent-tray` (C++, Qt 6 Widgets, KNotifications): tray icon, notification and settings window in the user session. Knows only the local API, so other GUIs can be added.
- **`docs/api.md` is the contract** between them and with Home Assistant. Change it first, then the code.
- The computer never connects to Home Assistant.
- systemd-logind owns the countdown (`ScheduleShutdown`, `CancelScheduledShutdown`), not the daemon. A daemon crash doesn't stop it and `shutdown -c` cancels it too.
- Must work on any distribution with Linux 6.5, systemd 257 and polkit 124, and for the GUI Qt 6.8 and KDE Frameworks 6, or newer.
- Code, docs, examples and tests stay generic: no details of a particular developer's machine or network (distribution, host and interface names, paths, addresses).

## Fixed names

| What | Value |
|---|---|
| Go module | `github.com/mmacierzanka/ha-pc-agent` |
| Application ID (desktop file, icon) | `io.github.mmacierzanka.ha-pc-agent` |
| polkit action | `io.github.mmacierzanka.ha-pc-agent.configure` |
| systemd unit | `ha-pc-agentd.service` |
| Service account | `ha-pc-agent` |
| Default port | `8127` |
| Socket | `/run/ha-pc-agent/agent.sock` |
| Configuration | `/var/lib/ha-pc-agent/config.json`, mode 0600, written by the daemon |
| Recommended certificate directory | `/etc/ha-pc-agent/tls/` |
| Packages | `ha-pc-agent` (daemon), `ha-pc-agent-tray` (GUI, depends on the daemon) |

## Layout and build

| Path | Contents | Build |
|---|---|---|
| `cmd/ha-pc-agentd`, `internal/` | daemon | `go build -ldflags "-X main.version=$VERSION" -o build/ha-pc-agentd ./cmd/ha-pc-agentd` with `CGO_ENABLED=0` |
| `gui/` | GUI with its desktop, autostart, icon and notification files | `cmake -S gui -B build/gui -DAPP_VERSION=$VERSION && cmake --build build/gui`, installed by `cmake --install` |
| `packaging/systemd`, `packaging/polkit` | unit, sysusers file, polkit action and rules | – |
| `packaging/arch` | PKGBUILD | `makepkg` |
| `docs/` | API and user documentation | – |

## Development without root

Never schedule a real shutdown while developing or testing. Run the daemon as your own user:

```sh
build/ha-pc-agentd --dry-run --state-dir /tmp/hapc --socket /tmp/hapc/agent.sock --port 18127
HA_PC_AGENT_SOCKET=/tmp/hapc/agent.sock build/gui/ha-pc-agent-tray
```

- `--dry-run` schedules logind's `dry-poweroff`, which counts down but doesn't power off.
- The daemon's own uid needs no polkit authorization, so everything works without an installed policy.

## Conventions

- Everything in the repository is in English. User-visible GUI strings go through `tr()`.
- Prefer the standard library. A new dependency needs a reason in the PR description.
- Feature branches and PRs into `main`, Conventional Commits, small and focused.
