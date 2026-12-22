# HA Computer Link

Connect your Linux PC to Home Assistant and control it from there. Today Home Assistant can shut it down with a countdown you can see and cancel, wake it with Wake-on-LAN and show its state.

> **Status:** early development. See [Installation](docs/install.md).

- **Delayed shutdown:** Home Assistant asks, the PC counts down (15 seconds by default) and powers off.
- **Desktop notification** with a Cancel button, a tray icon that shows the countdown, and a settings window.
- **Easy to pair:** Home Assistant shows a code, you type it on the PC. The PC connects to Home Assistant by itself, so it needs no open port, firewall rule, certificate or MQTT.
- **No cloud:** the PC talks only to your Home Assistant.
- **Works without a logged-in user**, because the agent is a system service.

## Parts

| Part | Description |
|---|---|
| `ha-computer-linkd` | the service that [connects to Home Assistant](docs/protocol.md), with a [local API](docs/api.md) |
| `ha-computer-link-tray` | tray icon and settings window |
| `ha-computer-link-integration` | the Home Assistant integration, in its own repository |

## Requirements

Linux 6.5 or newer with systemd 257 and polkit 124 or newer. The GUI needs Qt 6.8 or newer and KDE Frameworks 6; it is made for KDE Plasma and works on other desktops with a system tray.

## License

[MIT](LICENSE)
