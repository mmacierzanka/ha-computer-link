# HA Computer Link

Connects your computer to Home Assistant.

> **Status:** early development. There are packages for Arch Linux, Debian 13, Ubuntu 26.04 and 26.10, and an installer for Windows. See the installation on [Linux](docs/install.md) or [Windows](docs/install-windows.md).

- **Turn on** with Wake-on-LAN.
- **Shut down or restart** after a countdown (15 seconds by default) that you can see and cancel. A shutdown, a restart and a restart into another system each have their own.
- **Lock the screen** and see whether it is locked. On Linux this needs KDE Plasma, GNOME or another desktop that tells systemd about it.
- **Unlock the screen** (Linux only), only if you [allow it on the computer](docs/install.md#unlocking-the-screen). Off by default.
- **Restart into another system** of a dual boot from Home Assistant or the menu of the tray icon, set up on [Linux](docs/install.md#restarting-into-another-system) or [Windows](docs/install-windows.md#restarting-into-another-system).
- **Notifications from Home Assistant** on the desktop, with a priority, with links and with buttons that automations can react to. You can turn them off on the computer.
- **State in Home Assistant:** what the computer is doing, also whether it is asleep, and the name of its operating system.
- **Countdown on the desktop:** a notification with a Cancel button, a tray icon that shows the countdown, and a settings window.
- **Easy to pair:** Home Assistant shows a code, you type it on the PC. The PC connects to Home Assistant by itself, so it needs no open port, firewall rule, certificate or MQTT.
- **No cloud:** the PC talks only to your Home Assistant.
- **Works without a logged-in user**, because the agent is a system service. On Windows, shutting down then is still to be tried.
- **More coming soon.**

## Parts

| Part | Description |
|---|---|
| `ha-computer-linkd` | the service that [connects to Home Assistant](docs/protocol.md), with a [local API](docs/api.md) |
| `ha-computer-link-tray` | tray icon, notifications and settings window |
| `ha-computer-link-integration` | the [Home Assistant integration](https://github.com/mmacierzanka/ha-computer-link-integration), in its own repository |

## Requirements

- **Linux** 6.5 or newer with systemd 257 and polkit 124 or newer. The GUI needs Qt 6.8 or newer and KDE Frameworks 6; it is made for KDE Plasma and works on other desktops with a system tray.
- **Windows** 11 or Windows 10 22H2, x64. See the [differences from Linux](docs/install-windows.md#differences-from-linux).

## License

[MIT](LICENSE). The GitHub logo in `ui/qt/data` isn't covered by it: it is a trademark of GitHub, Inc. and only marks the links to GitHub.
