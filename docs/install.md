# Installation

Supported: Linux 6.5+ with systemd 257+ and polkit 124+ and, for the GUI, Qt 6.8+ and KDE Frameworks 6. That means current Arch Linux, Debian 13, Ubuntu 26.04, Fedora 43, openSUSE Tumbleweed, and later versions.

There are two parts: the service `ha-computer-linkd` and the optional GUI `ha-computer-link-tray`. A computer without a desktop needs only the service.

## Arch Linux and derivatives

```sh
git clone https://github.com/mmacierzanka/ha-computer-link.git
cd ha-computer-link/packaging/arch
makepkg -si
```

This installs both packages, `ha-computer-link` and `ha-computer-link-tray`. For the service alone:

```sh
makepkg -sf
sudo pacman -U $(makepkg --packagelist | grep -v -- -tray-)
```

## Debian and Ubuntu, Fedora, openSUSE

1. Install the build dependencies. For the service alone, `git`, `make` and Go are enough.

   Debian and Ubuntu:

   ```sh
   sudo apt install git make golang g++ cmake qt6-base-dev qt6-svg-dev qt6-svg-plugins libkf6notifications-dev
   ```

   Fedora:

   ```sh
   sudo dnf install git make golang gcc-c++ cmake qt6-qtbase-devel qt6-qtsvg-devel kf6-knotifications-devel
   ```

   openSUSE:

   ```sh
   sudo zypper install git make go gcc-c++ cmake qt6-base-devel qt6-svg-devel kf6-knotifications-devel
   ```

2. Build and install under `/usr/local`:

   ```sh
   git clone https://github.com/mmacierzanka/ha-computer-link.git
   cd ha-computer-link
   make
   sudo make install
   ```

   For the service alone: `make build-daemon` and `sudo make install-daemon`.

   polkit older than 126 doesn't read `/usr/local`. There, add `PREFIX=/usr` to every `make` command in this guide.

3. Create the service account and let systemd and polkit see the new files. Without the restart of polkit the computer may refuse to shut down:

   ```sh
   sudo systemd-sysusers
   sudo systemctl daemon-reload
   sudo systemctl restart polkit
   ```

Keep the directory: uninstalling uses it.

## First run

With the GUI: start **HA Computer Link** from the application menu, enable the service in its window and create a token. The token is shown only once, so paste it into Home Assistant right away.

From then on the service starts with the computer and the tray icon appears after you log in. While the service is disabled, the icon doesn't appear by itself, but the application menu always opens the window.

**Quit** in the menu of the tray icon closes only the GUI. The service stays on, so Home Assistant can still shut down the computer, but without a notification. To turn off both, select **Also disable the service** in the question that appears.

If KDE Plasma shows no tray icon after an installation from source, log out and in again: a running panel may not find newly installed icons.

Without the GUI, enable the service:

```sh
sudo systemctl enable --now ha-computer-linkd
```

Then create a token (`curl` is a package of the same name):

```sh
sudo curl --unix-socket /run/ha-computer-link/agent.sock -X POST http://localhost/v1/token
```

Creating a token again replaces the previous one.

To check the connection, open `http://<computer's address>:8127/v1/ping` from another device that the firewall lets in. It answers `{"status":"ok"}`.

## Firewall

Allow only Home Assistant to reach port 8127. Replace `192.0.2.10` with its address and make sure that address doesn't change (a DHCP reservation in the router).

**ufw**, which blocks other incoming connections by default, but only when it is active:

```sh
sudo ufw allow from 192.0.2.10 to any port 8127 proto tcp
sudo ufw status
```

If the status is `inactive`, turn it on with `sudo ufw enable`. On a computer you reach over SSH, run `sudo ufw allow ssh` first, or you will lock yourself out.

**firewalld**. The second rule blocks everyone else. It is needed because some zones, such as the default one in Fedora Workstation, leave high ports open:

```sh
sudo firewall-cmd --permanent --add-rich-rule='rule priority="-2" family="ipv4" source address="192.0.2.10" port port="8127" protocol="tcp" accept'
sudo firewall-cmd --permanent --add-rich-rule='rule priority="-1" port port="8127" protocol="tcp" reject'
sudo firewall-cmd --reload
```

These go to the default zone. If your network connection uses another one (`firewall-cmd --get-active-zones`), add `--zone=<name>` to the first two commands.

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

## HTTPS

The service runs as the `ha-computer-link` account and must be able to read the certificate and the key. Put copies in `/etc/ha-computer-link/tls/`:

```sh
sudo install -d -m 750 -g ha-computer-link /etc/ha-computer-link /etc/ha-computer-link/tls
sudo install -m 640 -g ha-computer-link fullchain.pem privkey.pem /etc/ha-computer-link/tls/
```

Then turn on HTTPS in the GUI settings and type the full paths of both files, because *Browse…* can't open this protected directory. Without the GUI:

```sh
sudo curl --unix-socket /run/ha-computer-link/agent.sock -X PATCH http://localhost/v1/settings \
  -d '{"https": {"enabled": true, "cert_file": "/etc/ha-computer-link/tls/fullchain.pem", "key_file": "/etc/ha-computer-link/tls/privkey.pem"}}'
```

Finally turn HTTPS on for this computer in Home Assistant too.

After renewing the certificate, run the second `install` command again, for example from your ACME client's deploy hook. The service picks up the new files by itself. If the certificate is broken or expired, the port stays closed instead of falling back to HTTP.

## Changing the port

The port is set only in the configuration file, which appears once you have created a token. Edit it while the service is stopped, because the service overwrites it:

```sh
sudo systemctl stop ha-computer-linkd
sudoedit /var/lib/ha-computer-link/config.json
sudo systemctl start ha-computer-linkd
```

Change the number in `"port": 8127` and leave the rest as it is. Then use the new port in the firewall rules and in Home Assistant. If the file contains a mistake, the service doesn't start and `journalctl -u ha-computer-linkd` says why.

## Upgrading

Arch Linux and derivatives: `git pull`, then `makepkg -sif` in `packaging/arch`, or for the service alone the same two commands as for installing it. The service restarts only if it was running.

Debian and Ubuntu, Fedora, openSUSE:

```sh
git pull
make
sudo make install
sudo systemd-sysusers
sudo systemctl daemon-reload
sudo systemctl restart polkit
sudo systemctl try-restart ha-computer-linkd
```

The GUI runs the new version after you restart it or log in again. KDE Plasma may show new icons only after you log in again.

## Uninstalling

Arch Linux and derivatives:

```sh
sudo pacman -Rs ha-computer-link-tray ha-computer-link
```

For the service alone: `sudo pacman -Rs ha-computer-link`.

Debian and Ubuntu, Fedora, openSUSE, in the directory you installed from:

```sh
sudo systemctl disable --now ha-computer-linkd
sudo make uninstall
sudo systemctl daemon-reload
```

For the service alone use `sudo make uninstall-daemon`.

This leaves the settings and the token's hash in `/var/lib/ha-computer-link`, your certificates in `/etc/ha-computer-link` and the `ha-computer-link` account, so a later installation continues where you left off. To remove them too:

```sh
sudo rm -r /var/lib/ha-computer-link
sudo rm -rf /etc/ha-computer-link
sudo userdel ha-computer-link
```
