# Local API v1

The contract between the service `ha-computer-linkd` and programs on the same computer: desktop GUIs and the terminal. The connection to Home Assistant is described in [protocol.md](protocol.md).

Everything the service can do is available here, so a computer without a desktop is set up by root with `curl`, and one with Windows by an administrator with PowerShell.

## Transport

HTTP over the Unix socket `/run/ha-computer-link/agent.sock`, open to every local user, on Windows over a [named pipe](#windows). The service has no network port.

| Endpoint | Access |
|---|---|
| `GET /v1/ping` | everyone |
| `GET /v1/status` | everyone |
| `GET /v1/events` | everyone |
| `DELETE /v1/shutdown` | caller who can cancel a countdown |
| `POST /v1/restart-into` | caller who can restart this computer |
| `GET /v1/notifications` | everyone, but each user gets only their own |
| `POST /v1/notifications/action` | a user who got the notification |
| `GET /v1/systems` | everyone |
| `GET /v1/settings` | everyone |
| `PATCH /v1/settings` | administrator |
| `POST /v1/pairing` | administrator |
| `DELETE /v1/pairing` | administrator |

The service identifies the calling process and its user by the peer credentials of the socket.

**Limits**, also on Windows, so that no user can use up the service:

- A user can have 16 open streams of `/v1/events` and as many of `/v1/notifications`. Another one gets `500 internal`. A client treats that like any other failure and tries again later.
- The body of a request has at most 64 KiB and must arrive within 10 seconds, otherwise `400 invalid_request`. The time for typing a password and an open stream don't count.

**administrator**: root and the service's own uid are allowed without asking and without polkit. The service still needs polkit on every computer, because logind asks it whether the service may power off, restart, and lock and unlock the screen.

For other callers it asks polkit whether the process may perform `io.github.mmacierzanka.ha-computer-link.configure`, for `POST /v1/pairing` `io.github.mmacierzanka.ha-computer-link.pair`. Both have the same defaults, but the prompt of the second one says that it is about pairing, so that a program can't pass off pairing with a server of its own as another change. The request stays open while the user types the password, so clients must not time out before 5 minutes. A refused or dismissed prompt returns `403 forbidden`.

**caller who can cancel a countdown**: root and the service's own uid are allowed without polkit. For other callers the service checks `io.github.mmacierzanka.ha-computer-link.cancel-shutdown` with polkit, without ever showing a password prompt. `allow_active` is `yes`, `allow_inactive` and `allow_any` are `no`. So the user at the screen can cancel without a password, also while other users are logged in, and anyone else, e.g. a caller over SSH, in the background or in a system service, gets `403 forbidden`. The service cancels with its own permission in logind, also what root has scheduled, so logind itself wouldn't ask the caller.

**caller who can restart this computer**: root and the service's own uid are allowed without polkit. For other callers the service checks polkit non-interactively (never showing a password prompt), following logind's reboot policy:

- `io.github.mmacierzanka.ha-computer-link.restart-into` when no other user has a logged-in `user` session in logind (`allow_active` is `yes`, `allow_inactive` and `allow_any` are `no`).
- `io.github.mmacierzanka.ha-computer-link.restart-into-multiple-sessions` when another user has a `user` session in logind (`no` by default; an administrator can allow it with a polkit rule).

So a local active desktop user on a single-user computer succeeds without a password, while a remote (SSH), inactive, unprivileged or multi-user caller gets `403 forbidden` unless polkit rules allow it. The service uses its own polkit actions (owned by `ha-computer-link`) rather than `org.freedesktop.login1.reboot`, because polkit lets only root or the action's owner call `CheckAuthorization` for another user's process.

### Windows

The same HTTP over the named pipe `\\.\pipe\ProtectedPrefix\Administrators\ha-computer-link`, a byte stream like the socket.

**administrator**: LocalSystem, a caller whose token has the group Administrators enabled, i.e. a program that runs elevated, and the service's own user. Anyone else gets `403 forbidden` at once, without a prompt. A GUI then repeats the request through the [elevated helper](#elevated-helper-on-windows).

**caller who can cancel a countdown**: LocalSystem, the service's own user, an elevated administrator, or a caller in a session with a logged-in user that is `WTSActive`, at the console or over remote desktop. Anyone else, i.e. a caller in session 0 or in a disconnected session, gets `403 forbidden` at once. A GUI doesn't repeat `DELETE /v1/shutdown` through the elevated helper.

**caller who can restart this computer**: LocalSystem, the service's own user, an elevated administrator, or a non-elevated caller whose token holds `SeShutdownPrivilege` (enabled or disabled) in the active console session (`WTSGetActiveConsoleSessionId`) while no other session on the computer has a logged-in user. Anyone else — such as a remote desktop user, a background or Session 0 service, a restricted/AppContainer process, a user without the "Shut down the system" right, or a non-elevated user while another user is logged in — gets `403 forbidden` at once, without a UAC prompt. A GUI does not repeat `POST /v1/restart-into` through the elevated helper.

The service:

- identifies the caller by the token it gets by impersonating the client of the pipe, not by the process ID. A user is a SID here. Clients must allow at least `SECURITY_IDENTIFICATION`, more isn't needed.
- creates the pipe with `FILE_FLAG_FIRST_PIPE_INSTANCE` and doesn't start when it already exists, and with `PIPE_REJECT_REMOTE_CLIENTS`, so that no other computer can use it.
- makes LocalSystem the owner and allows every user to read and write, but not `FILE_CREATE_PIPE_INSTANCE`, so that no one else can add an instance and answer clients instead. Clients can still open the pipe with `GENERIC_READ | GENERIC_WRITE`.

**The real service.** Windows lets only administrators and services create a pipe under `ProtectedPrefix\Administrators`, so an ordinary program can't take the name while the service is stopped. Microsoft doesn't document that, so a client also checks the owner of the pipe on every connection before it sends anything on it. If it isn't LocalSystem (`S-1-5-18`), the client sends nothing and behaves as if the service weren't running.

**During development** the service runs as an ordinary user with another name in `--socket`, e.g. `\\.\pipe\ha-computer-link-dev`, because it can't create the usual one, and that user owns the pipe. A client that gets this name from `HA_COMPUTER_LINK_SOCKET` also accepts its own user as the owner.

### Elevated helper on Windows

A GUI never runs elevated itself: even after UAC it could load plugins from places that the environment of the user names, e.g. in `QT_PLUGIN_PATH`. Instead it starts `ha-computer-linkd.exe --admin-request <id> <sid>` with the verb `runas`, which shows the UAC prompt. This mode of the service's program sends one request and ends. When the user dismisses UAC, nothing is sent. The prompt [doesn't say what it approves](protocol.md#security).

The request goes through a pipe, because other programs can read a command line:

1. The GUI creates `\\.\pipe\ha-computer-link-request-<id>`, where `id` is 32 random hexadecimal digits, with `FILE_FLAG_FIRST_PIPE_INSTANCE`, `PIPE_REJECT_REMOTE_CLIENTS` and a single instance. It makes its own user the owner. Only this user and Administrators have access, because the user may enter another account in UAC. If the pipe can't be created, the GUI doesn't start the helper.
2. Only then it starts the helper. `sid` is the SID of its own user.
3. The helper connects, checks the owner of the pipe and sends the line `{ "ready": true }`.
4. The GUI [checks the client](#checking-the-client) and sends one line: `{ "method": "POST", "path": "/v1/pairing", "body": { … } }`, without a body `null`.
5. The helper sends the request to the service and returns one line: `{ "status": 204, "body": null }`. `status` is `null` when the service isn't running or isn't the real one.

The GUI keeps the pipe until it has the answer, the helper has closed the connection after step 4, or UAC was dismissed. It also gives up when no right client has come within 15 seconds after `ShellExecuteEx` succeeded.

#### Checking the client

Any program of the user can see the name of the pipe and connect before the helper, also while the UAC prompt is open. So the GUI sends nothing until it knows that the client is an administrator, by the same rule as the service: it reads the first line, impersonates the client and checks that the group Administrators is enabled in its token. The user's own programs don't have it enabled unless they run elevated.

- The line comes first because Windows [impersonates the sender of the last message read](https://learn.microsoft.com/en-us/windows/win32/api/namedpipeapi/nf-namedpipeapi-impersonatenamedpipeclient). A GUI without `SeImpersonatePrivilege` may do that too, because the helper allows only `SECURITY_IDENTIFICATION`.
- The GUI disconnects a client that isn't an administrator, can't be checked, or hasn't sent the line within 2 seconds, and waits for the next one on the same pipe.
- It accepts clients from before the start of the helper, which may connect before `ShellExecuteEx` returns.
- The process ID isn't used for this check, because it [can be faked](https://projectzero.google/2019/09/windows-exploitation-tricks-spoofing.html).

A program of the same user can still keep the pipe busy until the helper gives up. Then nothing is sent and the GUI shows an error.

#### Rules for the helper

The helper:

- accepts only an `id` and a `sid` of this form and only the endpoints for administrators from the table above.
- sends nothing and ends when the owner of the request pipe isn't `sid`. It doesn't compare the owner with its own user, which is another one when the user entered another account in UAC. The check keeps other users from taking over the name if the GUI ends during the prompt.
- opens both pipes with `SECURITY_IDENTIFICATION`, so that neither side can use its token, and checks the owner of the service's pipe.
- takes no paths or settings from the environment, not even `HA_COMPUTER_LINK_SOCKET`, and loads only libraries of Windows from the system directory.
- tries again while the request pipe is busy, and ends when it has no request 10 seconds after its start, when the pipe doesn't exist, or when the GUI closes the connection. It never logs the request.

The program is installed where only administrators can write, and the GUI starts it by its full path from its own directory.

### Controlling the service on Windows

To enable, disable or restart the service, a GUI starts the same program, also with `runas`, as `ha-computer-linkd.exe --control-service <operation>`:

| Operation | Steps |
|---|---|
| `enable` | Makes the start automatic, then starts the service. |
| `disable` | Turns the start off, then stops the service. |
| `restart` | Starts a service that has ended. |

- Any program of the user can start it, so it accepts nothing but one of these words: no name of a service, no path and no other option. The service is always `ha-computer-linkd`.
- It only talks to the service control manager, not to the service, and doesn't read or change the configuration. Like the helper it takes nothing from the environment and loads only libraries of Windows from the system directory.
- It does the second step even if the first one fails, and doesn't wait until the service has started or stopped. The state of the service decides whether it worked. When the GUI doesn't see the expected one, it shows the text for the exit code too.
- The exit code is the Windows error code of the first step that failed, otherwise `0`. A service that is already running or stopped is no failure. Wrong arguments give `1`.
- Stopping the service ends a countdown. A GUI cancels it itself before the UAC prompt and again after it, and doesn't disable the service when the first attempt fails while a shutdown is pending.

## Conventions

- Bodies are JSON in UTF-8. Timestamps are RFC 3339 in UTC, e.g. `2026-12-22T20:15:30Z`.
- Clients ignore response fields they don't know. New fields may appear in v1, existing ones don't change meaning.
- Errors use the HTTP status and one body shape. `code` is stable and meant for programs, `message` is English text for logs. All codes are in [one list](protocol.md#error-codes).

```json
{ "error": { "code": "forbidden", "message": "Authorization was refused" } }
```

## Endpoints

### `GET /v1/ping`

`200`. Tells that the service is running, nothing more.

```json
{ "status": "ok" }
```

### `GET /v1/status`

`200`

```json
{
  "version": "0.6.1",
  "hostname": "my-pc",
  "os": "Debian GNU/Linux",
  "shutdown": { "at": "2026-12-22T20:15:30Z", "type": "reboot", "system": "Windows" },
  "restart_into_error": null,
  "network": {
    "interface": "eth0",
    "mac": "aa:bb:cc:dd:ee:ff",
    "type": "ethernet",
    "wake_on_lan": "enabled"
  },
  "home_assistant": {
    "state": "connected",
    "since": "2026-12-22T18:00:00Z",
    "url": "https://ha.example.com",
    "page_url": "https://ha.example.com/config/devices/device/0123456789abcdef0123456789abcdef",
    "error": null
  }
}
```

- `os`: the name of this operating system, as in [`status`](protocol.md#status-from-the-agent) for Home Assistant (e.g. `Debian GNU/Linux` or `Windows`). Missing from a service older than 0.6.1.
- `shutdown`: `null` when nothing is scheduled. Covers every power-off and restart scheduled in logind, also one scheduled outside the service (`shutdown +5`, `shutdown -r +5`). A scheduled halt (`shutdown -H`) is not reported. On Windows it covers [only those scheduled through the service](protocol.md#windows).
  - `type`: `poweroff` or `reboot`. A missing or unknown type means `poweroff`.
  - `system`: the name of the system that the restart [goes into](protocol.md#restarting-into-another-system), so that a GUI can say e.g. "Restarting into Windows". Missing for any other shutdown or restart.
- `restart_into_error`: why the last countdown to a restart into another system ended without that restart, e.g. `{ "system": "Windows", "code": "boot_next_failed", "message": "…" }`, otherwise `null`. `code` is one of the [command results](protocol.md#command-results). It stays until another shutdown or restart is scheduled, or the service is restarted. A program that shows notifications shows one when this field changes from `null`, not for an error that it finds when it connects. A settings window shows it as long as it is there.
- `network`: the interface that the connection to Home Assistant uses, or without a connection the one with the default route. An interface without a 6-byte hardware address, such as a VPN tunnel, is replaced by the one with the default route. `null` when there is none.
  - `interface`: on Windows the name of the connection, e.g. `Ethernet`.
  - `type`: `ethernet`, `wifi` or `other`. A virtual interface is `other`.
  - `wake_on_lan`: `enabled`, `disabled` or `unknown`. Describes the network card only, not the firmware settings. On Windows `enabled` means that the card may wake the computer from sleep, which says little about [waking it after a shutdown](protocol.md#windows), and it may be `unknown` for any card.
- `home_assistant`:

| `state` | Meaning | `error` |
|---|---|---|
| `not_paired` | no address and key; `since`, `url` and `page_url` are `null` | `null` |
| `connecting` | paired, but not connected. The service keeps trying | why the last connection or attempt failed, `null` before the first one has finished and after the service closed the connection itself, e.g. for sleep |
| `connected` | `hello` has been received | `null` |

- `since`: when the current `state` began, or when the service started.
- `url`: the address entered by the user, without trailing slashes. An `http://` address is not encrypted, and a GUI must warn about it. A click on the tray icon opens it, and so does "Open Home Assistant" in its menu. When it is `null`, or the service doesn't answer, the click opens the settings.
- `page_url`: the page of the computer in Home Assistant, or `url` until it is known. It stays while the connection is down and is forgotten by a new pairing. The service has [checked](protocol.md#hello-from-home-assistant) that it leads to the server in `url`.
- `error`: `{ "code", "message" }` with a code of [pairing and connection](protocol.md#pairing-and-connection). `message` may come from the server, so a GUI shows it as plain text.
  - `system`: only with `replaced`, when [another system](protocol.md#connecting) of this computer has taken over: its name, empty when it isn't known. A GUI then says that this system is running at the same time. Without the field a clone of the disk uses the same key.

`system` is a name from Home Assistant everywhere, at most 100 characters without control characters. A GUI shows it as plain text.

### `GET /v1/events`

`200`, `text/event-stream`. Sends one event type, `status`, whose data is the same object as `GET /v1/status` on a single line. The first event comes right after connecting, the next ones whenever any field changes. Changes of the host name and the network may take up to 15 seconds to appear.

```
event: status
data: {"version":"0.6.0","hostname":"my-pc","shutdown":null, ...}

```

A comment line (`: keepalive`) is sent every 15 seconds. Clients that receive nothing for 45 seconds reconnect.

### `DELETE /v1/shutdown`

Cancels the pending power-off or restart. `204`, also when nothing was pending. A scheduled halt is left alone. The service logs the user who cancelled, as a uid or a SID. `403 forbidden` when the caller isn't allowed to cancel, also when nothing is pending. On Windows it is `500 internal` when the countdown has ended and the computer is already going down.

There is no endpoint that schedules a general power-off or restart, locks or unlocks the screen, or sends a notification: only Home Assistant does that through the service. Only restarting into another system that already has an administrator-chosen boot entry is available locally.

### `POST /v1/restart-into`

Schedules a restart into another system of this computer, or into the running one again, using the same countdown (`restart_into_delay_seconds`), `BootNext` handling and cancellation as Home Assistant's [`restart_into`](protocol.md#command-from-home-assistant).

```json
{ "agent_id": "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae" }
```

`204` when the countdown is scheduled (or an earlier countdown into the same system stays). Works also while Home Assistant is disconnected, as long as the service already knows the system from an earlier `hello` since its start and an existing boot entry is chosen for it. Replaces any other pending countdown, clears `restart_into_error`, updates `/v1/events`, and reports the new status to Home Assistant if connected. With `--dry-run`, counts down without touching UEFI variables or restarting the computer.

- `400 invalid_request`: malformed JSON, unknown field, or missing, empty or wrong-type `agent_id`.
- `403 forbidden`: the caller is not authorized to restart this computer.
- `409 blocked`: another program is blocking restart (Linux only).
- `422 no_boot_entry`: the system is unknown, has no chosen boot entry, the chosen entry no longer exists, or UEFI variables can't be read.
- `500 internal`: anything else, e.g. logind is unavailable or the computer is already shutting down.

### `GET /v1/notifications`

`200`, `text/event-stream`. Only for programs that show notifications: while a user has this stream open, Home Assistant is told that their notifications are shown.

```
event: notification
data: {"id":"5f0c6f1e9b7d4a52a1c3e8d07b46f295","title":"Front door","message":"Someone is at the door","link":"https://ha.example.com/lovelace/door","buttons":[{"action":"OPEN_DOOR","title":"Open","link":null}],"urgency":"normal"}

event: clear
data: {"id":"5f0c6f1e9b7d4a52a1c3e8d07b46f295"}

event: unlocked
data: {}

```

The stream starts at once with a comment line and has the same keepalive as `/v1/events`. A new stream doesn't repeat earlier notifications. An event of an unknown type is ignored.

`notification` comes only when the caller's user is [the one using the computer](protocol.md#notifications) at that moment. With several streams of that user each one gets it.

- `id`: opaque string from Home Assistant, never used again.
- `title`: string, or `null`: the program then shows `Home Assistant`.
- `message`: string, may be empty and have line breaks.
- `link`: complete `http://` or `https://` address or `null`. A click on the notification opens it in the browser. Without one, a click only closes the notification.
- `buttons`: at most three. `action` may repeat. A click on a button opens its `link`, if there is one, and is always reported with `POST /v1/notifications/action`.
- `urgency`: `low`, `normal` or `critical`. A `critical` one stays on the screen until it is closed. Without this field or with another value the program treats it as `normal`.

`title`, `message` and the titles of the buttons are plain text. The program escapes them where the notification server interprets markup, and opens no other links than `http://` and `https://`.

`clear` goes to every stream of every user who got the notification: it was removed or replaced by Home Assistant, has been answered, or the pairing was replaced or deleted. A lost connection to Home Assistant doesn't clear anything. The program removes it. An unknown `id` is ignored. A notification that replaces another one comes after its `clear`.

`unlocked` goes to every stream of the user whose session Home Assistant has just [unlocked](protocol.md#command-from-home-assistant), so that the desktop can tell about it, also when `allow_notifications` is `false`. There is no answer to it, and a stream opened later doesn't get it. It never comes on Windows.

A program keeps a notification until the user closes it or `clear` comes, also when the stream breaks, and removes its notifications when it quits, because nobody would handle their buttons any more. Closing one isn't reported.

### `POST /v1/notifications/action`

Reports a click on a button.

```json
{ "id": "5f0c6f1e9b7d4a52a1c3e8d07b46f295", "action": "OPEN_DOOR" }
```

`204` when it has been sent to Home Assistant. The notification can't be answered again after that. Home Assistant ignores the answer if it has been restarted since the notification. Otherwise the program tells the user that Home Assistant didn't get the answer:

- `404 unknown_notification`: this user got no such notification, it has no such button, or it can't be answered any more: it was already answered or removed, the service has been restarted since, or 100 newer ones have come.
- `503 not_connected`: there is no connection to Home Assistant. The click isn't kept for later, but the notification can still be answered.

### `GET /v1/systems`

The systems of this computer, and the [boot entries](protocol.md#boot-entries) that can be chosen for them. The choice itself is in the settings.

`200`

```json
{
  "systems": [
    {
      "agent_id": "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae",
      "name": "Windows",
      "current": false,
      "suggested_boot_entry": "fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9"
    },
    {
      "agent_id": "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9",
      "name": "Debian GNU/Linux",
      "current": true,
      "suggested_boot_entry": null
    }
  ],
  "boot_entries": [
    {
      "id": "fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9",
      "number": "0000",
      "name": "Windows Boot Manager"
    }
  ]
}
```

- `systems`: the other ones from Home Assistant, in its order, then the running one. Empty when the computer has no other system there. `null` when the service doesn't know them: it isn't paired, hasn't been connected since its start, or the integration is older than 0.6.0. Names may repeat, `agent_id` never does.
  - `current`: whether it is the running system. Its `name` is the `os` of [`GET /v1/status`](#get-v1status). A service older than 0.6.4 has neither the field nor that system in the list.
  - `suggested_boot_entry`: the `id` of an entry from the list below, or `null`. A GUI [marks it in the list](protocol.md#suggesting-an-entry), but doesn't select it by itself, because saving another setting would then save it too.
- `boot_entries`: in the order of the firmware. `null` when the service can't read them, e.g. because the computer doesn't start with UEFI. Nothing can be chosen then.
  - `number`: of `Boot####`, to tell entries with the same name apart, as `efibootmgr` shows it. It may change, so only `id` identifies the entry.
  - `name`: comes from the firmware and is at most 100 characters without control characters. A GUI shows it as plain text.

The entries are at most 5 seconds old. There is no event for a change, so a GUI asks when it shows them, and again when `home_assistant.state` changes to `connected`. The systems are already known then.

The settings window has a tab **Other systems** for this, with a list of entries for each system:

- A service older than 0.6.0 answers `404`, and then there is no tab.
- When one of the two lists is `null` or `systems` is empty, the tab tells why instead. The window then doesn't send `boot_entries`, which would delete the stored choices.
- "Not chosen" is in the list too, and a chosen entry that no longer exists is shown as such.

### `GET /v1/settings`

`200`

```json
{
  "shutdown_delay_seconds": 15,
  "restart_delay_seconds": 15,
  "restart_into_delay_seconds": 15,
  "allow_notifications": true,
  "allow_unlock": false,
  "boot_entries": {
    "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae": "fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9"
  }
}
```

`boot_entries` has the `id` of the boot entry chosen for each system, by its `agent_id`. A system without a choice is missing. An entry that isn't in `GET /v1/systems` no longer exists, and a system that isn't there was removed or belongs to another pairing: both have no effect. The field is missing from a service older than 0.6.0.

`restart_delay_seconds`, `restart_into_delay_seconds` and `allow_notifications` are missing from a service older than 0.6.1.

`allow_unlock` is missing when the service can't unlock the screen, as on Windows. A GUI then doesn't offer it.

### `PATCH /v1/settings`

Takes any subset of the fields above and returns `200` with the complete settings. Omitted fields keep their value.

- `shutdown_delay_seconds`: integer, 5–600, `15` by default, otherwise `422 invalid_delay`. Countdown for `shutdown`. Applies to the next shutdown, not to a pending one.
- `restart_delay_seconds`: integer, 5–600, `15` by default (inherits `shutdown_delay_seconds` on upgrade from 0.6.0), otherwise `422 invalid_delay`. Countdown for `restart`. Applies to the next restart, not to a pending one.
- `restart_into_delay_seconds`: integer, 5–600, `15` by default (inherits `shutdown_delay_seconds` on upgrade from 0.6.0), otherwise `422 invalid_delay`. Countdown for `restart_into`. Applies to the next restart into another system, not to a pending one.
- `allow_notifications`: boolean, `true` by default. Whether `notify` commands from Home Assistant are shown on this computer. When `false`, `notify` isn't sent to `/v1/notifications` streams and returns `notifications_disabled` to Home Assistant; `clear_notification`, `unlocked` and countdown warnings still work. Already-shown notifications stay until closed, answered or cleared.
- `allow_unlock`: boolean, `false` by default. Whether Home Assistant may unlock the screen, which lets whoever controls it into the session [without the password](protocol.md#security). While the computer is paired over `http://` it can be changed, but has no effect. It stays only when the computer is paired again with the same `url`. [Pairing](#post-v1pairing) with any other address, or after a time without a pairing, and [disconnecting](#delete-v1pairing) turn it off, because the administrator has allowed it for the previous Home Assistant. A GUI reads the settings again then. A service that doesn't return this field in `GET` treats it like any unknown field: `400 invalid_request`, and nothing is changed.
- `boot_entries`: object, `{}` by default. Which boot entry a restart from Home Assistant into another system [uses](protocol.md#boot-entries). It replaces the whole object, so a system that is left out loses its choice. A choice that is already stored is accepted as it is. A new one must have an `agent_id` and an `id` that `GET /v1/systems` returns now, otherwise `422 invalid_boot_entry`, and nothing is changed. For a restart that is already pending the new choice counts.

### `POST /v1/pairing`

Pairs the computer with Home Assistant, or pairs it again. The code comes from Home Assistant.

```json
{ "url": "https://ha.example.com", "code": "1234-5678" }
```

- `url`: `http://` or `https://`, a host, optionally a port and a path. No user name, query or fragment. White space around it and trailing slashes are removed.
- `code`: 8 digits, with spaces and hyphens anywhere.

`204` when Home Assistant has issued a key and it is saved. The connection opens right after that, and its result appears in `home_assistant`. Unless the computer was already paired with the same address, this also turns off `allow_unlock` in the [settings](#patch-v1settings). `boot_entries` stay. When the request fails, an existing pairing usually stays as it was. Only when the answer of Home Assistant got lost, the old key may already be invalid, and `home_assistant` then shows `invalid_key`.

A rejected value returns `422` with `invalid_url` or `invalid_code`, no matter who rejected it. Any other failure to pair returns `502` with its code of [pairing and connection](protocol.md#pairing-and-connection). After the authorization the answer comes within 15 seconds. Simultaneous requests are handled one after another, and the 15 seconds of each start with its turn. A request whose client disconnects before its turn is dropped.

From a terminal:

```sh
sudo curl --unix-socket /run/ha-computer-link/agent.sock http://localhost/v1/pairing \
  -d '{"url": "https://ha.example.com", "code": "1234-5678"}'
```

On Windows from Windows PowerShell 5.1, which is part of Windows, run as administrator. It sends nothing if the pipe isn't the service's:

```powershell
$body = '{"url": "https://ha.example.com", "code": "1234-5678"}'
$head = "POST /v1/pairing HTTP/1.1`r`nHost: localhost`r`nConnection: close`r`nContent-Length: $($body.Length)`r`n`r`n"
$request = [Text.Encoding]::ASCII.GetBytes($head + $body)
$pipe = [IO.Pipes.NamedPipeClientStream]::new('.', 'ProtectedPrefix\Administrators\ha-computer-link', 'InOut', 'None', 'Identification')
$pipe.Connect(5000)
$owner = $pipe.GetAccessControl().GetOwner([Security.Principal.SecurityIdentifier]).Value
if ($owner -ne 'S-1-5-18') { $pipe.Dispose(); throw "Not the service: the pipe belongs to $owner" }
$pipe.Write($request, 0, $request.Length)
[IO.StreamReader]::new($pipe).ReadToEnd()
```

### `DELETE /v1/pairing`

Deletes the address and the key and turns off `allow_unlock`, then tells Home Assistant if it is connected. `204`, also when the computer wasn't paired, but then nothing changes. A pending shutdown or restart stays.
