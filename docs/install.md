# Installation

**Windows:** see [Installation on Windows](install-windows.md). This page is for Linux.

Supported: Linux 6.5+ with systemd 257+ and polkit 124+ and, for the GUI, Qt 6.8+ and KDE Frameworks 6. That means current Arch Linux, Debian 13, Ubuntu 26.04, Fedora 43, openSUSE Tumbleweed, and later versions.

There are two parts: the service `ha-computer-linkd` and the optional GUI `ha-computer-link-tray`. A computer without a desktop needs only the service.

The program follows the language of the system: Polish, or English everywhere else. This page uses the English names.

The easiest way is a package from the release, for Arch Linux, Debian 13, Ubuntu 26.04 and 26.10. On other distributions [build it from source](#building-from-source).

## Packages

From version 0.6.1 the newest [release](https://github.com/mmacierzanka/ha-computer-link/releases/latest) has packages for x86-64 computers. They appear a few minutes after the release itself. Download both files for your distribution into an empty directory, or for the service alone the one without `tray` in its name, and run the command there. If you installed the program with `sudo make install` before, [uninstall that](#uninstalling) first. The settings and the pairing stay.

Arch Linux and derivatives:

```sh
sudo pacman -Syu
sudo pacman -U ha-computer-link-*.pkg.tar.zst
```

The package is built with the libraries that Arch Linux has on the day of the release. If the program stops starting after a later update of the system, usually with `error while loading shared libraries` or `version … not found` in a terminal, [build it yourself](#arch-linux-and-derivatives): that uses the libraries you have. The same helps on a derivative whose libraries are older.

Debian 13, Ubuntu 26.04 and 26.10:

```sh
sudo apt install ./ha-computer-link*.deb
```

The service is installed, but disabled. Continue with the [first run](#first-run).

From version 0.6.3 you can check before the installation that GitHub Actions built the packages from this repository. It needs [GitHub CLI](https://cli.github.com) 2.49 or newer, newer than the one in Debian 13, logged in with `gh auth login`:

```sh
for file in ha-computer-link*; do gh attestation verify "$file" --repo mmacierzanka/ha-computer-link || break; done
```

## Building from source

The commands below build the newest [release](https://github.com/mmacierzanka/ha-computer-link/releases), not the development state in `main`.

### Arch Linux and derivatives

```sh
git clone https://github.com/mmacierzanka/ha-computer-link.git
cd ha-computer-link
git checkout "$(git tag -l 'v*' --sort=-v:refname | head -n 1)"
cd packaging/arch
makepkg -si
```

This installs both packages, `ha-computer-link` and `ha-computer-link-tray`. For the service alone:

```sh
makepkg -sf
sudo pacman -U $(makepkg --packagelist | grep -v -- -tray-)
```

### Debian and Ubuntu, Fedora, openSUSE

1. Install the build dependencies. For the service alone, `git`, `make`, Go and a C compiler (`gcc`) are enough.

   Debian and Ubuntu:

   ```sh
   sudo apt install git make golang g++ cmake qt6-base-dev qt6-svg-dev qt6-svg-plugins qt6-tools-dev libkf6notifications-dev libkf6statusnotifieritem-dev
   ```

   Fedora:

   ```sh
   sudo dnf install git make golang gcc-c++ cmake qt6-qtbase-devel qt6-qtsvg-devel qt6-qttools-devel kf6-knotifications-devel kf6-kstatusnotifieritem-devel
   ```

   openSUSE:

   ```sh
   sudo zypper install git make go gcc-c++ cmake qt6-base-devel qt6-svg-devel qt6-linguist-devel kf6-knotifications-devel kf6-kstatusnotifieritem-devel
   ```

2. Build and install under `/usr/local`:

   ```sh
   git clone https://github.com/mmacierzanka/ha-computer-link.git
   cd ha-computer-link
   git checkout "$(git tag -l 'v*' --sort=-v:refname | head -n 1)"
   make
   sudo make install
   ```

   For the service alone: `make build-daemon` and `sudo make install-daemon`.

   polkit older than 126 doesn't read `/usr/local`. There, add `PREFIX=/usr` to every `make` command in this guide.

3. Create the service account and let systemd and polkit see the new files. Without the restart of polkit the computer may refuse to shut down, to restart and to lock or unlock the screen:

   ```sh
   sudo systemd-sysusers
   sudo systemctl daemon-reload
   sudo systemctl restart polkit
   ```

Keep the directory: uninstalling uses it.

## First run

First [install the integration `ha-computer-link-integration`](https://github.com/mmacierzanka/ha-computer-link-integration#installation) in Home Assistant.

With the GUI: start **HA Computer Link** from the application menu and enable the service in its window. From then on the service starts with the computer and the tray icon appears after you log in. While the service is disabled, the icon doesn't appear by itself.

Once the computer is paired, the application menu starts only the tray icon. It opens the window if the program is already running, the computer isn't paired, the service doesn't answer or the desktop has no system tray.

In KDE Plasma the icon hides behind the arrow of the system tray while everything works. It comes out during a countdown, when the service isn't running, when the computer isn't paired and when Home Assistant has been out of reach for a minute. To see it all the time, select **Always shown** for it in the settings of the system tray.

**Quit** in the menu of the tray icon closes only the GUI. The service stays on, so Home Assistant can still shut down or restart the computer, but you see no countdown and no notifications from Home Assistant. To turn off both, select **Also disable the service** in the question that appears.

If KDE Plasma shows no tray icon after an installation from source, log out and in again: a running panel may not find newly installed icons.

Without the GUI, enable the service:

```sh
sudo systemctl enable --now ha-computer-linkd
```

The computer connects to Home Assistant, never the other way round, so there is no port to open in the firewall.

## Pairing

1. In Home Assistant open **Settings → Devices & services → Add integration** and select **HA Computer Link**. It shows a code of 8 digits, which works once and for 10 minutes. Leave that window open.
2. Enter the address of Home Assistant and the code on the computer, in the window of the GUI or in a terminal (`curl` is a package of the same name):

   ```sh
   sudo curl --unix-socket /run/ha-computer-link/agent.sock http://localhost/v1/pairing \
     -d '{"url": "https://ha.example.com", "code": "1234-5678"}'
   ```

   No output means success. Otherwise the answer contains a `code` from the [table below](#problems).

The address is the one you open in the browser, without the part that belongs to a page, e.g. `http://homeassistant.local:8123`. With `http://` anyone in the same network can read the traffic with your notifications, take over the connection and shut down the computer, so use `https://` if Home Assistant has it.

To see whether the computer is connected, and if not, why:

```sh
curl --unix-socket /run/ha-computer-link/agent.sock http://localhost/v1/status
```

To pair again, e.g. after the address has changed, open **Reconfigure** of the computer in Home Assistant and repeat step 2 with the new code. To disconnect the computer:

```sh
sudo curl --unix-socket /run/ha-computer-link/agent.sock -X DELETE http://localhost/v1/pairing
```

## Unlocking the screen

From version 0.5.0 Home Assistant can also unlock the screen, but only after you have allowed it on the computer. **Anyone who controls Home Assistant can then get into your session without the password**, so it is off by default.

To turn it on, select **Allow Home Assistant to unlock the screen** on the **Power & Lock** tab of the window of the GUI and save it with the password of an administrator, or use a terminal:

```sh
sudo curl --unix-socket /run/ha-computer-link/agent.sock -X PATCH http://localhost/v1/settings \
  -d '{"allow_unlock": true}'
```

`false` turns it off again.

- It works only while the computer is paired with an `https://` address.
- Pairing with a different Home Assistant address or disconnecting turns `allow_unlock` off, so it has to be turned on again after pairing.
- It unlocks only the session on the screen, not those of other users in the background. When it does, that user gets a notification if the GUI is running, and the service writes it to its log.
- It doesn't log anyone in. After a start of the computer you still enter the password yourself.
- The desktop must take part, as KDE Plasma and GNOME do.

## Restarting into another system

On a computer with several operating systems, Home Assistant can restart it from one into another. It needs version 0.6.0 of the program and of the integration, a computer that starts with UEFI, and both systems paired as [one device](https://github.com/mmacierzanka/ha-computer-link-integration#dual-boot).

1. Open the **Other systems** tab of the window of the GUI. For each other system choose the boot entry that starts it directly, as in the boot menu of the mainboard. One may be marked as suggested, but nothing is chosen until you do it.
2. Save it with the password of an administrator. The button **Restart into …** of the system then works in Home Assistant.
3. To get back the same way, do this in the other system too.

From version 0.6.4 the running system is on the tab too. Choose its entry to be able to restart back into it when another system is first in the boot order.

The choice stays on this computer: Home Assistant can only start a system for which you have chosen an entry. If an entry is changed or replaced, e.g. by a new installation, choose it again. Without the GUI use [`GET /v1/systems`](api.md#get-v1systems) and `boot_entries` in the [settings](api.md#patch-v1settings).

The usual order of the systems doesn't change, only the next start does. If the restart fails, the computer stays on, and `journalctl -u ha-computer-linkd -u 'ha-computer-link-boot-next@*'` shows why. The second unit is the helper of the service that writes to the firmware.

## Own certificate authority

If the certificate of Home Assistant comes from your own CA, add the certificate of that CA to the system. The service has no option to skip the check.

Arch Linux and derivatives, Fedora:

```sh
sudo trust anchor own-ca.crt
```

Debian and Ubuntu (the name must end with `.crt`):

```sh
sudo cp own-ca.crt /usr/local/share/ca-certificates/
sudo update-ca-certificates
```

openSUSE:

```sh
sudo cp own-ca.crt /etc/pki/trust/anchors/
sudo update-ca-certificates
```

Then restart the service, because it reads the list only once:

```sh
sudo systemctl restart ha-computer-linkd
```

## Problems

`journalctl -u ha-computer-linkd` shows what the service has been doing. The codes below are in the answer of the pairing request and in `home_assistant.error` of the status. The complete list is in [protocol.md](protocol.md#error-codes). Where Windows differs, see [its table](install-windows.md#problems).

| Code | What to do |
|---|---|
| `invalid_code` | The code is wrong, already used or older than 10 minutes. Get a new one in Home Assistant. |
| `invalid_key` | The computer was removed from Home Assistant or paired again. Pair it once more. |
| `cannot_resolve` | The computer doesn't know the name. For names in `.local` it needs Avahi with `nss-mdns` (Debian and Ubuntu: `libnss-mdns`), or enter the IP address. `getent hosts homeassistant.local` shows whether the name works. |
| `cannot_connect` | Nothing answers. Check the address and the port, which is 8123 unless you use a reverse proxy. |
| `integration_not_found` | The integration isn't installed in Home Assistant, or the address leads somewhere else. |
| `not_https` | The address starts with `https://`, but the server uses plain `http://`. |
| `redirected` | Enter the address that the browser ends up at, often the one with `https://`. |
| `certificate_untrusted` | See [Own certificate authority](#own-certificate-authority). |
| `certificate_expired` | Renew the certificate, or correct the clock of the computer. |
| `certificate_name` | Enter the name that the certificate was issued for. An IP address usually doesn't work with `https://`. |
| `websocket_blocked` | Let the reverse proxy pass WebSocket connections (the `Upgrade` header). |
| `address_blocked` | Home Assistant or a proxy blocks the computer. Look for its address in `ip_bans.yaml` in the configuration directory of Home Assistant. |
| `not_ready` | Finish adding the integration in Home Assistant, or enable the computer there. |
| `replaced` | With `system` in the answer, that other system of this computer is running at the same time, e.g. in a virtual machine: give one of them [an entry of its own](https://github.com/mmacierzanka/ha-computer-link-integration#dual-boot). Without it another computer has the same identity, usually a clone of the disk: on one of them run the commands below and pair it again. |
| `agent_outdated`, `integration_outdated` | Update this program or the integration. |

Notifications from Home Assistant appear only while `ha-computer-link-tray` is running for the user whose desktop is on the screen. Nothing is kept for later. The log of Home Assistant tells why one wasn't shown.

In KDE Plasma those with a normal or critical priority stay in the notification history, where their buttons still work. If one with a normal priority arrives during Do Not Disturb, its buttons disappear from there after about three minutes. To mute them or give them a sound, open the notification settings of Plasma and select **HA Computer Link**.

Notifications with the level `critical` in Home Assistant appear in Plasma also during Do Not Disturb and stay on the screen until you close them. Those with the level `passive` have a low priority, so by default they aren't kept in the history. The general notification settings of Plasma, which apply to all applications, can turn off the exception from Do Not Disturb and turn on the history for low priority.

A new identity for a cloned computer:

```sh
systemd-id128 new | sudo tee /etc/machine-id
sudo systemctl restart ha-computer-linkd
```

## Wake-on-LAN

Home Assistant can turn the computer on only if both the network card and the firmware allow it. Use a wired connection.

1. Find the interface name with `ip link`, then check the card (`ethtool` is a package of the same name):

   ```sh
   sudo ethtool eth0 | grep Wake-on
   ```

   `Supports Wake-on` must contain `g`. `Wake-on: g` means enabled, `Wake-on: d` disabled.

2. Enable it permanently with NetworkManager. The connection name is in the output of `nmcli connection show`:

   ```sh
   sudo nmcli connection modify "Wired connection 1" 802-3-ethernet.wake-on-lan magic
   sudo nmcli connection up "Wired connection 1"
   ```

3. In the firmware (BIOS/UEFI) settings turn on *Wake on LAN*, also called *Power On By PCI-E*, and turn off *ErP* or *Deep Sleep*, which cut the power to the network card.

## Upgrading

See the [releases](https://github.com/mmacierzanka/ha-computer-link/releases) for what is new.

With a [package](#packages), download the new files and install them with the same command. The service restarts only if it was running.

If you built it from source, switch to the newest release in the directory you cloned:

```sh
git fetch --tags
git checkout "$(git tag -l 'v*' --sort=-v:refname | head -n 1)"
```

Then build and install it.

Arch Linux and derivatives: `makepkg -sif` in `packaging/arch`, or for the service alone the same two commands as for installing it. The service restarts only if it was running.

Debian and Ubuntu, Fedora, openSUSE: a newer version may need more build dependencies, so first run the command from [step 1](#debian-and-ubuntu-fedora-opensuse) again. `make clean` removes the last build, which `make` can't always reuse.

```sh
make clean
make
sudo make install
sudo systemd-sysusers
sudo systemctl daemon-reload
sudo systemctl restart polkit
sudo systemctl try-restart ha-computer-linkd
```

The GUI runs the new version after you restart it or log in again. Its **About** tab shows the version, and also that of the service while the two differ. KDE Plasma may show new icons only after you log in again.

To go back to a version older than 0.5.0, install it and then remove the setting `allow_unlock`, which it doesn't know and which would keep the service from starting:

```sh
sudo sed -zi 's/,\s*"allow_unlock": [a-z]*//' /var/lib/ha-computer-link/config.json
sudo systemctl restart ha-computer-linkd
```

## Uninstalling

To remove the computer from Home Assistant too, delete its entry there.

Arch Linux and derivatives, also if you built it yourself:

```sh
sudo pacman -Rs ha-computer-link-tray ha-computer-link
```

For the service alone: `sudo pacman -Rs ha-computer-link`.

Debian and Ubuntu with the package, which removes both parts:

```sh
sudo apt remove ha-computer-link
```

Debian and Ubuntu, Fedora, openSUSE built from source, in the directory you installed from:

```sh
sudo systemctl disable --now ha-computer-linkd
sudo make uninstall
sudo systemctl daemon-reload
```

For the service alone use `sudo make uninstall-daemon`.

Disabling the service also stops the socket of its helper `ha-computer-link-boot-next`. This leaves the settings and the key for Home Assistant in `/var/lib/ha-computer-link` and the `ha-computer-link` account, so a later installation continues where you left off. `sudo apt purge` instead of `sudo apt remove` also deletes that directory: all settings, the chosen boot entries of other systems and the key are lost, and the computer has to be paired again. The account stays.

To remove both, with any kind of installation:

```sh
sudo rm -r /var/lib/ha-computer-link
sudo userdel ha-computer-link
```
