# Installation on Windows

Supported: Windows 11 and Windows 10 22H2, x64. You need administrator rights. For Linux see [Installation](install.md).

Setup and the program follow the language of Windows: Polish, or English everywhere else. This page uses the English names.

## Installing

1. Download `ha-computer-link-<version>-setup.exe` from the [releases](https://github.com/mmacierzanka/ha-computer-link/releases). Windows is supported from version 0.6.0.
2. Run it. It isn't signed, because the project has no code signing certificate, so Windows warns you: in the SmartScreen window select **More info**, then **Run anyway**, and the prompt of User Account Control (UAC) shows an unknown publisher. Take the file only from the address above. From version 0.6.3 you can also [check where it comes from](#checking-the-file). With Smart App Control on, which Windows 11 has, an unsigned program is blocked and there is no **Run anyway**.

Setup installs the service `ha-computer-linkd` and the tray program for all users into `Program Files\HA Computer Link`. The folder can't be changed. The service starts right away and with the computer, and connects to Home Assistant without a logged-in user.

For a silent installation, in PowerShell run as administrator, in the folder with the file:

```powershell
$setup = Start-Process '.\ha-computer-link-<version>-setup.exe' '/VERYSILENT /SUPPRESSMSGBOXES /NORESTART' -Wait -PassThru
$setup.ExitCode
```

The exit code is one of these, or another [one of Inno Setup](https://jrsoftware.org/ishelp/index.php?topic=setupexitcodes):

| Code | Meaning |
|---|---|
| `0` | Installed. |
| `5` | A file couldn't be replaced. |
| `7` | Setup refused to install, the service couldn't be set up, or it didn't stop. |
| `100` | Installed, but the service didn't start. |

### Checking the file

From version 0.6.3 you can check before the installation that GitHub Actions built the file from this repository. It needs [GitHub CLI](https://cli.github.com) 2.49 or newer, logged in with `gh auth login`:

```powershell
gh attestation verify ha-computer-link-<version>-setup.exe --repo mmacierzanka/ha-computer-link
```

## First run

First [install the integration `ha-computer-link-integration`](https://github.com/mmacierzanka/ha-computer-link-integration#installation) in Home Assistant.

At the end Setup offers to open **HA Computer Link**. Later open it from the Start menu. After a silent installation, or if you don't let Setup open it, the tray icon appears only at the next login or when you open the program. Until then a shutdown from Home Assistant shows no countdown.

While the service is enabled, the tray icon appears when a user logs in, for every user. The start at login can be turned off under **Settings > Apps > Startup**. If the service is disabled, enable it in the window with **Enable service**. Windows may keep the icon among the hidden icons of the taskbar.

**Quit** in the menu of the tray icon closes only the program in the tray. The service stays on, so Home Assistant can still shut down or restart the computer, but you see no countdown and no notifications from Home Assistant. To turn off both, select **Also disable the service** in the question that appears.

The computer connects to Home Assistant, never the other way round, so there is no port to open in the firewall.

## Pairing

1. In Home Assistant open **Settings → Devices & services → Add integration** and select **HA Computer Link**. It shows a code of 8 digits, which works once and for 10 minutes. Leave that window open.
2. In the window of HA Computer Link select **Pair…** and enter the address of Home Assistant and the code. Without the window an administrator can [use PowerShell](api.md#post-v1pairing).

The address is the one you open in the browser, without the part that belongs to a page, e.g. `http://homeassistant.local:8123`. With `http://` anyone in the same network can read the traffic with your notifications, take over the connection and shut down the computer, so use `https://` if Home Assistant has it.

To pair again, open **Reconfigure** of the computer in Home Assistant and select **Pair again…** in the window.

For a computer with Windows and another system, e.g. Linux, see [Dual boot](https://github.com/mmacierzanka/ha-computer-link-integration#dual-boot).

## Restarting into another system

Home Assistant can restart the computer from Windows into another system, e.g. Linux, and back. It needs version 0.6.0 of the program and of the integration, a computer that starts with UEFI, and both systems paired as [one device](https://github.com/mmacierzanka/ha-computer-link-integration#dual-boot).

On the **Other systems** tab of the window choose the boot entry that starts the other system directly, as in the boot menu of the mainboard, and select **Save**. The button **Restart into …** of that system then works in Home Assistant. For the way back choose the entry of Windows [in the other system](install.md#restarting-into-another-system).

From version 0.6.4 Windows is on the tab too. Choose its entry to be able to restart from Windows back into Windows when another system is first in the boot order.

The usual boot order doesn't change. If the restart fails, the computer stays on, and its next start is a usual one. The exception is a restart that Windows has begun but doesn't finish: for 2 minutes, or longer if the service is stopped during them, the next start still goes into the other system.

## UAC prompts

Changing something in the window, e.g. pairing or disabling the service, needs an administrator, so Windows asks with a UAC prompt. The prompt names only the program, **HA Computer Link**, with an unknown publisher. It doesn't say what the program will do, and any program you run can show the same one. So **approve it only right after your own action in the window**.

## Differences from Linux

- At the end of a countdown Windows closes programs by force. **Unsaved work is lost.**
- A shutdown from Home Assistant is always a full one, never fast startup.
- Sleep drops a countdown, and so do stopping the service and updating.
- Home Assistant can't unlock the screen.
- Remote desktop (RDP) sessions don't count for the lock and get no notifications.
- After a restart from the Start menu, by Windows Update or with `shutdown /r`, Home Assistant shows the computer as off instead of restarting until it is back.
- With fast startup, which is on by default, **Shut down** in the Start menu makes Home Assistant show the computer as asleep.
- Not tried yet: shutting down while nobody is logged in, and sleep on computers with Modern Standby, which Home Assistant may then show as off instead of asleep.
- `shutdown /a` doesn't cancel the countdown. Cancel it in Home Assistant, in the notification or in the menu of the tray icon.
- A shutdown scheduled with `shutdown /t` isn't shown, and cancelling in Home Assistant leaves it alone.

## Own certificate authority

If the certificate of Home Assistant comes from your own CA, add the certificate of that CA to the trusted root authorities of the **local computer**, not of the user. In PowerShell run as administrator:

```powershell
Import-Certificate -FilePath own-ca.crt -CertStoreLocation Cert:\LocalMachine\Root
Restart-Service ha-computer-linkd
```

## Wake-on-LAN

Home Assistant can turn the computer on only if both the network card and the firmware allow it. Use a wired connection. On Windows the window of HA Computer Link doesn't show whether Wake-on-LAN is enabled.

1. In the Device Manager open the properties of the network card. Allow it to wake the computer on the **Power Management** tab, and turn on *Wake on Magic Packet* on the **Advanced** tab. The names depend on the driver.
2. In the firmware (BIOS/UEFI) settings turn on *Wake on LAN*, also called *Power On By PCI-E*, and turn off *ErP* or *Deep Sleep*, which cut the power to the network card.
3. Windows supports waking from sleep and hibernation. After **Shut down** in the Start menu with fast startup it turns Wake-on-LAN off, so turn fast startup off if you shut down that way: in the Control Panel under **Power Options > Choose what the power buttons do**, select **Change settings that are currently unavailable** and clear **Turn on fast startup**. A shutdown from Home Assistant is a full one, after which it depends on the card and the firmware.

## Problems

The Event Viewer shows what the service has been doing: **Windows Logs > Application**, source `ha-computer-linkd`. The window of HA Computer Link shows why it isn't connected. The [table for Linux](install.md#problems) explains the error codes. These differ on Windows:

| Code | What to do |
|---|---|
| `cannot_resolve` | Check the address and the network. For a name in `.local`, you can enter the IP address instead. |
| `certificate_untrusted` | See [Own certificate authority](#own-certificate-authority). |
| `replaced` | The window says which case it is. If two systems of one computer run at the same time, e.g. one in a virtual machine, give one of them [an entry of its own](https://github.com/mmacierzanka/ha-computer-link-integration#dual-boot): remove it under **Reconfigure > Remove a system**, then pair it through **Add integration**. If a disk was cloned, see below. |

| Problem | What to do |
|---|---|
| Setup says that the folder already exists | `Program Files\HA Computer Link` is there without an installed program, and Setup doesn't trust what is in it. Check what it contains, delete it and run Setup again. |
| Setup or Uninstall says that the service didn't stop | Nothing was installed or removed. Restart Windows and try again. |
| The service doesn't start | Setup or the window says so. The reason is in the Event Viewer. |
| No notifications | Allow them for HA Computer Link under **Settings > System > Notifications**. They appear only while the tray program runs for the user whose desktop is on the screen. Long texts are shortened. |

A cloned Windows has the same identity as the original until it gets its own `MachineGuid`. Other programs may use this value too. On the clone, in PowerShell run as administrator:

```powershell
Set-ItemProperty HKLM:\SOFTWARE\Microsoft\Cryptography -Name MachineGuid -Value ([guid]::NewGuid().ToString())
Restart-Service ha-computer-linkd
```

Then pair it.

## Updating

Run the installer of the newer [release](https://github.com/mmacierzanka/ha-computer-link/releases). Windows doesn't restart.

- The pairing and the settings stay, and a disabled service stays disabled.
- A pending shutdown or restart is dropped.
- Setup closes the tray program of every logged-in user. For other users it comes back at their next login. After a silent update, or if you don't let Setup open it, this applies to you too: until then a shutdown from Home Assistant shows no countdown. You can also open it from the Start menu.

## Uninstalling

To remove the computer from Home Assistant too, delete its entry there. For one system of a dual boot use [**Remove a system**](https://github.com/mmacierzanka/ha-computer-link-integration#dual-boot).

Uninstall **HA Computer Link** under **Settings > Apps**. It asks whether to delete the pairing and the settings, with the chosen boot entries, too; by default they are kept, and a later installation continues where you left off.

A silent uninstallation always keeps them, in `%ProgramData%\ha-computer-link`. In PowerShell run as administrator:

```powershell
$uninstall = Start-Process "$env:ProgramFiles\HA Computer Link\unins000.exe" '/VERYSILENT /SUPPRESSMSGBOXES /NORESTART' -Wait -PassThru
$uninstall.ExitCode
```

The exit code is `1` when the service didn't stop, and then nothing was removed.

To delete the kept pairing and settings later, after uninstalling, run in PowerShell as administrator:

```powershell
Remove-Item -Recurse "$env:ProgramData\ha-computer-link"
```
