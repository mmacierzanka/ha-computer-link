# HA Computer Link

Connects this computer to Home Assistant so that it can be controlled from there. The Home Assistant side lives in a separate repository, `ha-computer-link-integration`.

## Architecture

- `ha-computer-linkd` (Go): system service running as the unprivileged `ha-computer-link` account, on Windows as LocalSystem with a reduced list of privileges. Connects to Home Assistant and serves the local API on a Unix socket, on Windows on a named pipe.
- `ha-computer-link-tray` (C++, Qt 6 Widgets, KNotifications, KStatusNotifierItem): tray icon, notification and settings window in the user session. Knows only the local API, so other GUIs can be added.
- **`docs/protocol.md` is the contract** with Home Assistant, **`docs/api.md`** the one between the service and local programs. Change them first, then the code. Both have a section about Windows.
- The service opens the connection to Home Assistant, which never connects to the computer. No open port.
- Everything the service can do goes through the local socket, so it must work without a desktop, a logged-in user or the GUI.
- Unlocking the screen is off until an administrator allows it on the computer (`allow_unlock`), and never works over `http://`. The daemon checks both right before unlocking and never relies on Home Assistant. Windows has no unlocking.
- On Linux systemd-logind owns the countdown (`ScheduleShutdown`, `CancelScheduledShutdown`), not the daemon. A daemon crash doesn't stop it and `shutdown -c` cancels it too. For a restart into another system logind only counts down (`dry-reboot`) and the daemon restarts the computer itself, so a crash leaves it on. On Windows the daemon holds it, so a crash or a stop ends it and the computer stays on.
- A restart into another system writes only the UEFI variable `BootNext`, right before the restart, and puts it back if the restart doesn't come. On Linux a root helper writes it, the daemon stays without privileges. An administrator chooses the boot entry on the computer, Home Assistant sends only the ID of the system. The running system can be the target too.
- Must work on any distribution with Linux 6.5, systemd 257 and polkit 124, and for the GUI Qt 6.8 and KDE Frameworks 6, or newer. On Windows: 11 and 10 22H2, x64.
- Code, docs, examples and tests stay generic: no details of a particular developer's machine or network (distribution, host and interface names, paths, addresses).

## Fixed names

| What | Value |
|---|---|
| Repositories | `ha-computer-link`, `ha-computer-link-integration` |
| Go module | `github.com/mmacierzanka/ha-computer-link` |
| Integration domain | `ha_computer_link` |
| Application ID (desktop file, icon) | `io.github.mmacierzanka.ha-computer-link` |
| polkit actions | `io.github.mmacierzanka.ha-computer-link.configure`, `io.github.mmacierzanka.ha-computer-link.pair`, `io.github.mmacierzanka.ha-computer-link.cancel-shutdown`, `io.github.mmacierzanka.ha-computer-link.restart-into`, `io.github.mmacierzanka.ha-computer-link.restart-into-multiple-sessions` |
| systemd unit | `ha-computer-linkd.service` |
| Service account | `ha-computer-link` |
| Socket | `/run/ha-computer-link/agent.sock` |
| Configuration | `/var/lib/ha-computer-link/config.json`, mode 0600, written by the daemon, holds the key |
| Boot entries of other systems | `systems.json` next to the configuration, also on Windows |
| Helper for `BootNext` | `ha-computer-linkd --boot-next`, started as root by `ha-computer-link-boot-next.socket` through `ha-computer-link-boot-next@.service` |
| Socket of the helper | `/run/ha-computer-link-boot-next.sock` |
| Packages | `ha-computer-link` (daemon), `ha-computer-link-tray` (GUI, depends on the daemon) |
| Windows service | `ha-computer-linkd` |
| Windows pipe | `\\.\pipe\ProtectedPrefix\Administrators\ha-computer-link` |
| Windows request pipe | `\\.\pipe\ha-computer-link-request-<id>`, created by the GUI for the elevated helper |
| Windows elevated helper | `ha-computer-linkd.exe --admin-request <id> <sid>` |
| Windows service control | `ha-computer-linkd.exe --control-service enable\|disable\|restart`, started elevated by the GUI |
| Windows notifications | `AppUserModelId\io.github.mmacierzanka.ha-computer-link` with the class `{3C18C890-24E6-41D3-825E-97F006AB2619}` as `CustomActivator`, registered by the installer |
| Windows locking | `ha-computer-linkd.exe --lock-session`, started by the service as the user of the screen |
| Windows event source | `ha-computer-linkd` in the Application log |
| Windows configuration | `%ProgramData%\ha-computer-link\config.json`, only for SYSTEM and Administrators |

## Layout and build

| Path | Contents | Build |
|---|---|---|
| `cmd/ha-computer-linkd`, `internal/` | daemon | `go build -ldflags "-X main.version=$VERSION" -o build/ha-computer-linkd ./cmd/ha-computer-linkd` with `CGO_ENABLED=1`, because without cgo `.local` names don't resolve on Linux. For Windows `CGO_ENABLED=0`, the output `build/ha-computer-linkd.exe` and Go 1.25 or newer, whose `os.File` does the overlapped I/O of the pipe. It links `resource_windows_amd64.syso`, made from `resource.rc`, by itself |
| `ui/qt/` | GUI with its desktop, autostart, icon and notification files. Another interface gets its own directory next to `ui/qt`, a command-line program goes in `cmd/` | `cmake -S ui/qt -B build/gui -DAPP_VERSION=$VERSION && cmake --build build/gui`, installed by `cmake --install` |
| `ui/qt/src/linux`, `ui/qt/src/windows` | what the GUI implements per platform: connection to the service, tray icon, notifications, service control, single instance, some texts. The rest of `ui/qt/src` includes no header of D-Bus, KDE or Windows | – |
| `ui/qt/translations` | Polish texts of the GUI, compiled into the program | – |
| `ui/qt/tests` | `test_shared` runs on both systems, `test_gui` on Linux, `test_windows` on Windows | `ctest --test-dir build/gui` |
| `packaging/systemd`, `packaging/polkit` | units, sysusers file, polkit action and rules | – |
| `packaging/arch` | PKGBUILD | `makepkg` |
| `packaging/debian` | the `debian` directory of the packages for Debian 13, Ubuntu 26.04 and 26.10, without a changelog, which `make deb` writes with the version from the Makefile. Its `copyright` also has the licenses of the Go modules and is part of the Arch package | `make clean deb`, into `build/deb`, from the last commit |
| `packaging/test-packages.sh` | installs, updates and removes the Linux packages. It runs only in CI, in a container with systemd | – |
| `packaging/windows` | Inno Setup script of the installer and its test, which runs only in CI | `ISCC /DAppVersion=$VERSION packaging\windows\ha-computer-link.iss`. It packs `build/ha-computer-link`, which the Windows job in `gui.yml` makes from both programs, Qt and the licenses |
| `docs/` | API and user documentation | – |

## Development without root

Never schedule a real shutdown while developing or testing. Run the daemon as your own user:

```sh
build/ha-computer-linkd --dry-run --state-dir /tmp/hacl --socket /tmp/hacl/agent.sock
HA_COMPUTER_LINK_SOCKET=/tmp/hacl/agent.sock build/gui/ha-computer-link-tray
```

- `--dry-run` schedules logind's `dry-poweroff` and `dry-reboot`, which count down but don't power off or restart. It only logs a request to lock or unlock the screen.
- Tests of the countdown on Linux use `fakeLogind` and a fake firmware instead of the system bus and efivarfs.
- `--dry-run` never reads or writes a UEFI variable and never connects to the helper for `BootNext`, on both systems, and never calls logind's `Reboot`. No test does either: they replace the functions that do it.
- The daemon's own uid needs no polkit authorization, so everything works without an installed policy.
- On Windows the socket is a pipe with another name, e.g. `\\.\pipe\ha-computer-link-dev`, and the daemon's own user needs no elevation. `--state-dir` and its `config.json` may belong to that user, the usual ones may not. `--dry-run` counts down, but never calls the real shutdown and only logs a request to lock the screen. Without it the program only starts as a Windows service.
- Only `serviceMain` lets the daemon reach `InitiateShutdown`, `LockWorkStation` and the UEFI variables. No test calls `initiateShutdown`, `startLocking`, `getVariable`, `setVariable` or `LockSession`, they replace `windowsCalls`, nor `ControlService`, they replace `serviceCalls`. Only CI registers the service.

## Conventions

- The program and the integration always have the same version number, raised in both repositories together.
- The maintainer publishes a release by hand, with the tag `v<VERSION in the Makefile>`. `gui.yml` then builds and tests the Windows installer from that tag and attaches it a few minutes later. `packaging.yml` does the same with the packages for Arch Linux and Debian. So check that all five files are there. If the run failed for a temporary reason, re-run all its jobs, not only the failed ones, because the built files are kept for only 5 days.
- `release-check.yml` scans the source of the latest release every week with the Go its files were built with. If it is red, `main` may still be fine: only a new release fixes the published files. The version of govulncheck stands only in `daemon.yml`, Dependabot doesn't raise it.
- Everything in the repository except the translations is in English. User-visible GUI strings go through `tr()`.
- The program is also in Polish, chosen by the language of the system. A new or changed text needs its Polish one in the same commit, otherwise the test `translations` fails, which runs on Linux and covers the sources of both systems:
  - GUI: `ui/qt/translations/ha-computer-link_pl.ts`. `cmake --build build/gui --target update_translations` adds the new texts from the sources of both systems and marks them as `unfinished`. Fill them in and remove the mark.
  - Not covered by the test: `[pl]` in `ui/qt/data`, `xml:lang="pl"` in `packaging/polkit` and `pl.` in the installer script.
  - Use the terms of `translations/pl.json` in the integration, and the labels of Home Assistant itself where a text names them.
  - “Home Assistant” is never inflected in Polish, e.g. “Połączony z Home Assistant”.
- Prefer the standard library. A new dependency needs a reason in the PR description, and a Go module also its license in `packaging/debian/copyright`.
- Feature branches and PRs into `main`, Conventional Commits, small and focused.
