# HA Computer Link

Turn your Linux PC off from Home Assistant, with a countdown you can see and cancel.

> **Status:** early development. See [Installation](docs/install.md).

- **Delayed shutdown:** Home Assistant asks, the PC counts down (15 seconds by default) and powers off.
- **Desktop notification** with a Cancel button, a tray icon that shows the countdown, and a settings window.
- **Local only:** Home Assistant talks to the PC over HTTP or HTTPS with a token. The PC never connects to Home Assistant, and no MQTT is needed.
- **Works without a logged-in user**, because the agent is a system service.

## Parts

| Part | Description |
|---|---|
| `ha-computer-linkd` | the service with the [HTTP API](docs/api.md) |
| `ha-computer-link-tray` | tray icon and settings window |
| `ha-computer-link-integration` | the Home Assistant integration, in its own repository |

## Requirements

Linux 6.5 or newer with systemd 257 and polkit 124 or newer. The GUI needs Qt 6.8 or newer and KDE Frameworks 6; it is made for KDE Plasma and works on other desktops with a system tray.

## License

[MIT](LICENSE)
