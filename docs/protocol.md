# Home Assistant protocol v1

The contract between the service on the computer (the *agent*) and the Home Assistant integration. The local API for desktop programs and the terminal is in [api.md](api.md).

The agent opens one WebSocket to Home Assistant and keeps it open. Home Assistant never connects to the computer, so the computer needs no open port, firewall rule or certificate. Wake-on-LAN is the only thing outside this connection: Home Assistant sends the magic packet itself.

Only locking and unlocking the screen and notifications need a desktop with a logged-in user. Nothing needs a network card that can be woken.

## Addresses

The user enters the address of Home Assistant on the computer, e.g. `https://ha.example.com` or `http://homeassistant.local:8123`. It may have a port and a path. The agent removes trailing slashes and appends:

| Request | Purpose | Authentication |
|---|---|---|
| `POST <address>/api/ha_computer_link/pair` | pairing | one-time code in the body |
| `GET <address>/api/ha_computer_link/connect` | WebSocket | `Authorization: Bearer <key>` |

Both views have `requires_auth = False` and check the code or the key themselves. The key never goes into the address, because reverse proxies log addresses.

For both requests the agent:

- **never follows redirects.** A redirect is the error `redirected`. Following it could send the code or the key to another server or over plain HTTP.
- **always verifies the certificate** with the system's CA list. There is no option to ignore errors.
- gives up after 10 seconds.

Errors before the WebSocket is open have a JSON body. `code` is stable, `message` is English text for logs:

```json
{ "error": { "code": "invalid_key", "message": "Unknown key" } }
```

## Versions

A version is written `ha-computer-link.v1`. The agent lists every version it supports, the highest first, in `protocols` when pairing and in `Sec-WebSocket-Protocol` when connecting. Home Assistant uses the highest one it also supports and returns it in `Sec-WebSocket-Protocol`. If there is none, it answers `agent_outdated` when all versions of the agent are lower than its own, otherwise `integration_outdated`. The computer shows which side to update, and Home Assistant creates a repair issue once the key has been accepted.

Within a version changes are only additive:

- Unknown fields and unknown message types are ignored.
- An unknown `action` gets a `result` with `unknown_action`, an unknown `bye` reason counts as `shutdown`.
- With an agent older than 0.5.0 the integration can't restart the computer or unlock its screen, doesn't know its operating system and doesn't learn of a scheduled restart. Notifications end with `unknown_action`.
- An integration older than 0.5.0 shows a restart as a shutdown and can cancel its countdown.
- An entry can have several [systems](#several-systems-of-one-computer) with any agent. An integration up to 0.5.0 has one system in each entry.
- An agent older than 0.6.0 sends no `restart_targets`, so in Home Assistant its [other systems](#restarting-into-another-system) can't be started from it. An integration older than 0.6.0 doesn't name the other systems, so the agent has nothing to choose a boot entry for. It keeps the choices already made.
- An integration older than 0.6.3 gives a system that still has a key in an entry a new one also with a code from **Add integration**, instead of answering `already_paired`.
- An unknown error code is shown with its `message`. That text comes from the other side, so both sides cut it to 200 characters, remove line breaks and show it as plain text.

## Pairing

1. In Home Assistant the user adds the integration, or selects **Reconfigure** of a computer that is already there, which shows a code.
2. On the computer an administrator enters the address and the code.
3. The agent sends:

   ```json
   {
     "code": "12345678",
     "agent_id": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
     "hostname": "my-pc",
     "protocols": ["ha-computer-link.v1"]
   }
   ```

4. Home Assistant answers `200`, and the agent saves the address and the key and connects at once:

   ```json
   { "key": "pX3v...43 characters..." }
   ```

**Code.** 8 random digits, shown as `1234-5678`. The agent accepts spaces and hyphens anywhere and sends only the digits. A code works once, for 10 minutes, and only while its config flow is open. It is kept only in memory. A wrong code counts against every active code, and a code becomes invalid at its fifth, so that nobody can go on guessing. Wrong, used and expired codes all get the same `invalid_code`.

**Key.** 32 random bytes in base64url without padding. It isn't a Home Assistant token: it only allows reporting the state of one computer and receiving commands for it. Home Assistant stores the SHA-256 hash of its text in the config entry. The agent stores the key in its configuration file, which only the service and administrators can read, and never logs it or returns it from the local API.

**`agent_id`** tells whether a system, i.e. an installed Linux or Windows, is already known, also after its MAC address or host name has changed or the agent has been reinstalled. It is the lowercase hex HMAC-SHA256 with the machine ID as the key and `ha-computer-link` as the message, because the machine ID itself shouldn't leave the computer. The machine ID is 16 bytes, written as 32 hexadecimal digits:

- Linux: `/etc/machine-id`.
- Windows: `MachineGuid` in `HKLM\SOFTWARE\Microsoft\Cryptography`, its digits in the order they are written, without the hyphens.

For Home Assistant the `agent_id` is an opaque string, and that of the first system is the unique ID of the config entry. A clone of the disk has the same one, so it needs its own machine ID and a restart of the service before it is paired.

The agent stores the `agent_id` next to the key. If it is different when the service starts, the configuration comes from another computer: the agent deletes the address and the key, turns off `allow_unlock`, doesn't connect and is not paired. Otherwise a clone would push the original out and, when paired, unpair it with its `bye`.

Home Assistant checks the request in this order. Only step 3 counts as a wrong code, and only success uses the code up.

1. `Content-Type: application/json`, a body of at most 4 KiB with the fields above, `agent_id` and `hostname` of 1–64 characters, otherwise `400 invalid_request`. The body must arrive within 10 seconds, otherwise the answer is the same. Home Assistant removes control characters (U+0000–U+001F, U+007F–U+009F) from `hostname` before it checks the length.
2. A common version, otherwise `400 agent_outdated` or `400 integration_outdated`.
3. The code, otherwise `403 invalid_code`.
4. The table below allows it, otherwise `409 already_paired`: nothing changes, and the code stays valid.

An entry can have [several systems](#several-systems-of-one-computer). *Unknown* is an `agent_id` that no entry has, neither as its first system nor as a further one. Disabled entries count too.

| Code from | `agent_id` | Result |
|---|---|---|
| **Add integration** | unknown | new entry titled with the host name |
| **Add integration** | of any system of an entry that still has a key there | `already_paired`: the user pairs it with **Reconfigure**, pair again or replace, of that entry |
| **Add integration** | of a system of an entry that has no key there any more | that system gets the new key, no second entry is created |
| **Reconfigure**, pair again or replace | of the chosen system | the system gets the new key |
| **Reconfigure**, pair again or replace | unknown | the chosen system gets the new key and `agent_id` and keeps its place: it was reinstalled or the computer replaced |
| **Reconfigure**, pair again or replace | of another system of this entry | that other system gets the new key, the chosen one stays as it is |
| **Reconfigure**, add another system | unknown | the system is added to the entry |
| **Reconfigure**, add another system | of any system of this entry | that system gets the new key, nothing is added |
| Reauthentication | the unique ID of the entry | the entry gets the new key |
| Reauthentication | unknown | the entry gets the new key and `agent_id` |
| **Reconfigure** or reauthentication | of any system of another entry | `already_paired` |

So a code meant for a new computer can't take over an existing entry. A system has no key any more when it was disconnected on the computer and was the only one of its entry. If Home Assistant couldn't be reached then, it still has the key, and the answer is `already_paired`, as after a reinstallation of the agent.

What the entry has at the moment of the request decides, not what it had when the code was shown. If the chosen system has been removed meanwhile, the code adds another system. If the entry has no system with a key any more, the code works like one from reauthentication.

**When the key becomes valid**

- *Existing entry.* Before answering `200` Home Assistant writes the new hash and the `agent_id` to the entry and closes the connection that used the old key of this system with `1001`. A system has one key, so the old one no longer works. A connection of another system of the entry stays. The config flow only shows the result. Any other open reauthentication of that entry ends at once, and so does a flow that would still create an entry for the same `agent_id`.
- *New entry.* It is created by the last step of the config flow, usually a moment after the `200`. Until then connecting with the key returns `not_ready`. If the browser doesn't run that step within 10 seconds, e.g. because the phone with the code has gone to sleep, the integration runs it itself. It must take effect only once, even if both run it at the same moment. If the flow is removed before, the key is dropped.

**Reconfigure** and reauthentication don't depend on the browser either: 10 seconds after their code was used, expired or became invalid, the integration runs the next step itself. **Add integration** whose code expired or became invalid stays open instead, so that a browser whose connection survived can still show the reason.

A browser that was offline meanwhile may not show the result once it is back, even after a successful pairing. If its connection to Home Assistant survived, the page shows "Invalid flow specified" when the integration has already finished the flow. If the page had to reconnect, it keeps showing the old code, also in **Add integration**. The integration can't change that.

While a pairing request is running, the agent keeps an open connection but doesn't open a new one, so that it doesn't use a key that has just been replaced.

**Pairing a computer that is already paired** replaces the old address and key only when the new key has been saved. The agent then sends `bye` with `unpaired` on the old connection, which matters if it leads to another Home Assistant. If the address is another one than before, it turns off [`allow_unlock`](api.md#patch-v1settings) in the same write of its configuration. For the same Home Assistant the code comes from **Reconfigure**, see the table.

**Disconnecting on the computer** deletes the address and the key and turns off `allow_unlock`, also when Home Assistant can't be reached, and then sends `bye` with `unpaired` on the open connection.

## Connecting

Home Assistant checks in this order, then opens the WebSocket:

1. The key, otherwise `401 invalid_key`.
2. The entry is loaded, otherwise `503 not_ready`. This includes an entry disabled by the user and a new computer whose config flow hasn't finished yet.
3. A common version, otherwise `400 agent_outdated` or `400 integration_outdated`.
4. The request is a WebSocket handshake, otherwise `400 websocket_blocked`: a proxy removed the `Upgrade` header.

Right after that both sides speak without waiting for each other: Home Assistant sends `hello`, the agent sends `status`. The agent counts as connected after `hello`, for Home Assistant the computer is connected after the first `status`. A side that doesn't get this message within 10 seconds closes the connection with `protocol_error`.

**Second connection.** An entry has one connection. The newest one wins and the old one is closed with `replaced`, no matter which systems of the entry they belong to. An agent never has two connections, so one that sees `replaced` knows that something else has connected. The reason of the close frame tells what:

- `replaced`: a clone of the disk with the same key.
- `replaced`, a space and an `agent_id`: that [other system](#several-systems-of-one-computer) of the same entry. Home Assistant leaves out an `agent_id` that isn't 64 lowercase hexadecimal digits, because a reason has at most 123 bytes. The agent takes the name from the [`systems`](#hello-from-home-assistant) it knows, and shows it as [`system`](api.md#get-v1status) in the local API.

An integration older than 0.6.0 always sends the first one, which is right, because its entries have one system.

**Retrying.** The first attempt after the start, pairing or waking up is immediate. After that the agent waits a random time between half of and the whole of 1, 2, 4, 8, 16, 30, 30… seconds, but at least 1. A connection that lasted 30 seconds starts the series again. After an error marked *slow* in the [list](#error-codes) and after any `401` it waits 4–6 minutes instead: only the user can fix it, and frequent `401` responses may get the computer blocked by a proxy.

**Liveness.** Both sides send a WebSocket ping every 15 seconds and drop the connection when the pong doesn't come within 7.5–10 seconds, so a dead connection is noticed after at most 25 seconds.

**Closing.** `1001` when Home Assistant stops, the system gets a new key or is removed from the entry, or the entry is reloaded, disabled or removed: the agent retries and learns the reason from the answer. `4000` is `replaced`, `4001` is `protocol_error`. Any other code means a retry.

## Messages

Every message is one JSON object in a text frame, at most 32 KiB, with a string `type`. Timestamps are RFC 3339 in UTC. Invalid JSON, a binary frame, or a known type with a missing or wrong field closes the connection with `protocol_error`.

### `hello` (from Home Assistant)

```json
{
  "type": "hello",
  "version": "0.6.0",
  "device_path": "/config/devices/device/0123456789abcdef0123456789abcdef",
  "systems": [
    {
      "agent_id": "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae",
      "name": "Windows",
      "boot_entry": "fcde2b2edba56bf408601fb721fe9b5c338d10ee429ea04fae5511b68fbf8fb9"
    }
  ]
}
```

- `version`: of the integration.
- `device_path`: the page of the computer in Home Assistant, or `null`.

The agent appends `device_path` to the address entered by the user. It accepts only a path that matches `^(/[A-Za-z0-9_-]+)+$` and has at most 256 characters, and treats anything else as `null`. So `//host`, `\`, a scheme, `@`, `..`, `%`, a query and a fragment are all rejected, and the path can't lead to another server.

- `systems`: the other systems of the entry, without the one that gets the message, at most 32. Empty when there is no other. Missing from an integration older than 0.6.0: the agent then knows of no list, which the local API [tells apart](api.md#get-v1systems) from an empty one.
  - `agent_id`: of that system. The agent ignores a system whose `agent_id` isn't 64 lowercase hexadecimal digits, is its own or repeats an earlier one.
  - `name`: [what the user sees](#restart-buttons). The agent removes control characters and cuts it to 100 characters.
  - `boot_entry`: the last one that this system sent in its [`status`](#status-from-the-agent), or `null`. The agent treats anything but 64 lowercase hexadecimal digits as `null` and uses it only for a [suggestion](#suggesting-an-entry).

Home Assistant sends `hello` again on the same connection whenever its content has changed, e.g. when a system was removed. Every `hello` replaces the previous one completely. Agents older than 0.6.0 accept that too. The agent keeps the list in memory, also without a connection, until the next `hello`, a new pairing or the end of the pairing.

### `status` (from the agent)

```json
{
  "type": "status",
  "time": "2026-12-22T20:15:12.345Z",
  "version": "0.6.0",
  "hostname": "my-pc",
  "os": "Debian GNU/Linux",
  "shutdown": { "at": "2026-12-22T20:15:30Z", "type": "poweroff" },
  "locked": false,
  "can_unlock": false,
  "mac": "aa:bb:cc:dd:ee:ff",
  "boot_entry": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
  "restart_targets": ["2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"],
  "restart_into_error": null
}
```

Always the complete state, sent right after connecting and whenever a field other than `time` changes. Changes of the host name and the network may take up to 15 seconds, and so may a logout that leaves a process running and isn't followed by a login screen, because logind doesn't announce it. When logind doesn't answer right after connecting, the agent has no state to send, so Home Assistant closes the connection after 10 seconds with `protocol_error` and the agent connects again. What is different on Windows is [below](#windows).

- `time`: the computer's clock when the message was sent.
- `version`: of the agent.
- `hostname`: Home Assistant removes control characters and cuts it to 64 characters.
- `os`: `NAME` from `/etc/os-release`, or from `/usr/lib/os-release` when the first file doesn't exist, 1–100 characters. It has no version, so it stays the same after an upgrade. The agent reads it when it starts, removes control characters and cuts a longer name. Without a name it is `Linux`. On Windows it is always `Windows`. Home Assistant removes control characters too, before it checks the length. If nothing is left, it is a `protocol_error`. A missing field means an agent older than 0.5.0.
- `shutdown`: `null` when nothing is scheduled. Covers every power-off and restart scheduled in logind, also one scheduled outside the agent (`shutdown +5`, `shutdown -r +5`). A scheduled halt (`shutdown -H`) is not reported.
  - `type`: `poweroff` or `reboot`. `reboot` also covers logind's `kexec` and `soft-reboot`. A missing or unknown type means `poweroff`.
- `locked`: whether the screen is locked. It covers the graphical sessions of users on this computer, also those in the background after switching users, but no remote ones:
  - `true`: there is at least one and all of them are locked.
  - `false`: at least one isn't locked, so `lock` has something to do.
  - `null`: there is none, e.g. nobody is logged in, the login screen is shown, or only text terminals and remote sessions are open. A missing field, from an agent older than 0.4.0, means the same.
- `can_unlock`: whether `unlock` is allowed. `true` only when an administrator has turned on [`allow_unlock`](api.md#patch-v1settings) on the computer and the address of the pairing is `https://`, so never on Windows. A change of the setting sends a new status at once. A missing field, from an agent older than 0.5.0, means `false`.
- `mac`: six lowercase bytes separated by colons, of the interface that the connection uses. An interface without such an address, e.g. a VPN tunnel, is replaced by the one with the default route. `null` when there is none.
- `boot_entry`: the [ID of the boot entry](#boot-entries) that this system was started from, or `null` when it isn't known. The agent finds it out once, when it starts. A missing field, from an agent older than 0.6.0, means `null`.
- `restart_targets`: the `agent_id` of every system for which an administrator has chosen a boot entry on this computer that still exists. Its own `agent_id` can be there too, an agent older than 0.6.4 leaves it out. The agent doesn't compare them with `systems`, so Home Assistant ignores an `agent_id` that isn't in the entry. At most 64, each 64 lowercase hexadecimal digits, otherwise it is a `protocol_error`. A missing field, from an agent older than 0.6.0, means an empty list.
- `restart_into_error`: why the last countdown to a restart into another system ended without that restart, otherwise `null`:

  ```json
  {
    "agent_id": "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae",
    "code": "boot_next_failed",
    "message": "The firmware refused BootNext"
  }
  ```

  `code` is one of the [command results](#command-results). It is `null` again as soon as Home Assistant schedules another power-off or restart, and after a start of the agent. A cancelled or replaced countdown is no error, one that ended while the computer was asleep is `internal`. A missing field means `null`.

Home Assistant stores the last `mac` that wasn't `null` in the entry, whichever system sent it, and uses it for Wake-on-LAN. Without one, waking fails with `no_mac` and everything else works.

**Clocks.** Home Assistant only looks at whether `shutdown` is `null` and at its `type`, not at the time in it. So nothing depends on equal clocks, except the validity of the certificate.

### `command` (from Home Assistant)

```json
{ "type": "command", "id": 7, "action": "shutdown" }
```

`id` is a positive integer, unique within the connection. Home Assistant sends no command before the first `status`.

- `shutdown`: schedules a power-off after the shutdown countdown (`shutdown_delay_seconds`) set on the computer. An earlier or equally early pending power-off stays, so repeating the command never extends the countdown. A pending restart is replaced, and the countdown starts again.
- `restart`: the same for a restart, using `restart_delay_seconds`. It replaces a pending power-off and a pending restart into another system. On Linux an earlier restart that this process of the agent hasn't scheduled is scheduled again for the same time, because it may be [left by a crash](#restarting-into-another-system-on-linux) and do nothing.
- `restart_into`: a restart into another system of the computer, or into [the running one](#restarting-into-another-system) again, whose `agent_id` is in the command next to `action`, a string, using `restart_into_delay_seconds`. Everything is as for `restart`, but only a pending restart into the same system stays, any other countdown is replaced. When this system isn't in `systems` and isn't the running one of a computer with several, or no existing boot entry is chosen for it, the answer is `no_boot_entry` and a pending countdown stays as it was. The rest is in [Restarting into another system](#restarting-into-another-system).
- `cancel_shutdown`: cancels the pending power-off or restart, also one scheduled outside the agent. Succeeds when nothing is pending. A scheduled halt is left alone.
- `lock`: locks every session covered by `locked` that isn't locked yet. Succeeds when all of them already are. It is `ok` only after the desktop has confirmed the lock by setting `LockedHint` in logind, for which it has 5 seconds.
- `unlock`: unlocks the sessions covered by `locked` that a seat shows now and that are locked. Unlike `lock` it leaves those in the background alone, so it may have something to do also when `locked` is `false`. Succeeds when the ones shown are already unlocked. It is `ok` only after the desktop has confirmed it by clearing `LockedHint` in logind, for which it has 5 seconds. The agent checks right before unlocking that `can_unlock` is still `true`, whatever Home Assistant has been told, and otherwise answers `unlock_not_allowed`.
- `notify` and `clear_notification`: see [Notifications](#notifications).

The countdown belongs to logind: a lost connection, a restart of the agent or unpairing doesn't stop it. On Windows it belongs to [the agent](#windows), so only a lost connection or unpairing doesn't stop it. A restart into another system needs the agent at its end [on Linux too](#restarting-into-another-system-on-linux).

### `result` (from the agent)

```json
{ "type": "result", "id": 7, "ok": true }
```

```json
{
  "type": "result",
  "id": 7,
  "ok": false,
  "error": { "code": "blocked", "message": "Another program is blocking shutdown" }
}
```

The agent carries out commands one at a time in the order they came, but `notify` and `clear_notification` in an order of their own: they never wait for the other commands, nor the others for them. It keeps answering pings meanwhile, and answers each command within 8 seconds of receiving it. If logind doesn't respond in time, the answer is `internal`, and a command that has waited that long for the previous one is not carried out. When a command changed the state, **the new `status` is sent before the `result`**, so Home Assistant is up to date when its action finishes.

### `bye` (from the agent)

```json
{ "type": "bye", "reason": "shutdown" }
```

The last message before the agent closes the connection with `1000`. Home Assistant ignores anything after it, and also the `bye` itself when the system has another key by now.

| `reason` | When | Home Assistant |
|---|---|---|
| `shutdown` | the computer is powering off or halting | disconnected at once |
| `restart` | the computer is restarting, also when no countdown came before | disconnected at once, [restarting](#home-assistant) |
| `sleep` | the computer is going to sleep | disconnected at once |
| `unpaired` | disconnected or paired elsewhere by the user | disconnected at once; [the system is removed](#several-systems-of-one-computer) from the entry. If it was the only one, only its key is deleted and reauthentication starts |

When only the service stops, e.g. for an update, it closes the connection with `1001` and no `bye`.

### Notifications

A notification is a command:

```json
{
  "type": "command",
  "id": 8,
  "action": "notify",
  "notification": {
    "id": "5f0c6f1e9b7d4a52a1c3e8d07b46f295",
    "title": "Front door",
    "message": "Someone is at the door",
    "tag": "door",
    "link": "/lovelace/door",
    "buttons": [
      { "action": "OPEN_DOOR", "title": "Open", "link": null },
      { "action": "URI", "title": "Camera", "link": "https://camera.example.com/" }
    ],
    "urgency": "normal"
  }
}
```

- `id`: 32 random lowercase hexadecimal digits, never used again, also over another connection.
- `title`: string or `null`. `message`: string, may be empty when there is a title. Both are plain text, `message` may have line breaks. The program that shows them escapes whatever the notification server would take for markup.
- `tag`: string or `null`. A notification with a `tag` first removes the one with the same `tag`, no matter who got it.
- `link`: string or `null`, opened by a click on the notification or on the button.
- `buttons`: at most three. `action` identifies the button for Home Assistant and may repeat.
- `urgency`: `low`, `normal` or `critical`, optional. When it is missing, unknown or of a wrong type, the agent uses `normal` and shows the notification anyway.

The agent gives the notification to the programs that show notifications to **the user of the active session**, through the [local API](api.md#get-v1notifications). A session counts as for `locked`, and must be the active one of its seat, so there are several such users only on a computer with several seats. It may be locked: the desktop decides what it shows then. When notifications from Home Assistant are disabled on the computer ([`allow_notifications`](api.md#patch-v1settings) is `false`), the notification isn't sent to any program and the result is `notifications_disabled`; an earlier notification with the same `tag` is still removed, and already-shown notifications stay until closed, answered or cleared. Otherwise the result is `ok` as soon as one program has got the notification, or `not_shown`. Nothing is kept for later.

```json
{ "type": "command", "id": 9, "action": "clear_notification", "tag": "door" }
```

`clear_notification` removes the notification with this `tag`, no matter who got it, also when `allow_notifications` is `false`. Succeeds when there is none.

**Links.** A link has at most 1000 characters, only letters and digits of ASCII and ``-._~:/?#[]@!$&'()*+,;=%``, and is one of:

- an `http://` or `https://` address with a host and without a user name.
- a path inside Home Assistant, e.g. `/lovelace/door?kiosk`. It starts with one `/`, not two, and before any `?` or `#` it has no segment `.` or `..`, also when written with `%2e` or `%2E`. The agent appends it to the address entered by the user, so it can't lead to another server.

The agent checks this too and treats any other link as `null`.

### `notification_action` (from the agent)

```json
{
  "type": "notification_action",
  "id": "5f0c6f1e9b7d4a52a1c3e8d07b46f295",
  "action": "OPEN_DOOR"
}
```

Sent when the user clicks a button, also one with a link. `id` is the one of the notification. There is no answer to it, so a click just before the agent notices a broken connection may get lost. Home Assistant accepts it only for [a notification it remembers](#notifications-in-home-assistant).

Each notification can be answered once, by any user who got it, also after another one has become active. The agent keeps the last 100 in memory. A restart of the service, a new pairing and deleting the pairing make it forget all of them, so an answer never reaches a Home Assistant that didn't ask.

## No late commands

- Home Assistant never queues a command. Without a connection it fails at once with `not_connected`.
- Home Assistant waits 10 seconds for a `result`, then fails with `no_response`. Losing the connection does the same immediately. The computer may have received the command, so the text must not claim that nothing happened. The next `status` shows the truth.
- After a lost connection nothing is repeated.
- **Sleep.** The agent holds a logind delay inhibitor for `sleep`. On `PrepareForSleep(true)` it sends `bye`, closes the connection and releases the inhibitor within 2 seconds. On `PrepareForSleep(false)` it opens a new connection.
- **Sleep or a freeze without that signal.** Before every command, every click on a notification and every ping of its own the agent drops the connection and opens a new one, without carrying out the command or sending the click, when either is true:
  - `CLOCK_BOOTTIME` − `CLOCK_MONOTONIC` has grown by more than a second since connecting: the computer has slept.
  - More than 25 seconds by `CLOCK_BOOTTIME` have passed since the last answered ping was sent, or since the connection opened if none has been answered yet: the service was frozen. The time of reading the pong doesn't count, because it may have waited in the buffer.
- The agent closes the old connection before it opens another and carries out nothing more from the old one.

A command can therefore be at most about 25 seconds late, after a short network failure or freeze. The only exception is a paused virtual machine whose clock stops too: it can't notice the pause.

## Home Assistant

One config entry is one computer, with one or [several systems](#several-systems-of-one-computer). Removing it invalidates all its keys.

| State | From | To |
|---|---|---|
| unknown | the entry is set up | the first `status`, or 60 seconds |
| connected | the first `status` | see below |
| disconnected | no connection for 60 seconds after the setup; `bye`; a missing pong; 10 seconds after any other loss | the first `status` of a new connection |

The 10 seconds keep the last state through a short interruption, such as an update of the agent. The entities show that last state, but there is no connection, so actions behave as without one.

| Entity | State | Action |
|---|---|---|
| Sensor **State** | see below | – |
| Switch, named after the computer | on when connected with no pending power-off, also when locked or during the countdown to a restart, or while restarting or starting. Otherwise off when disconnected or during the countdown to a power-off, unknown before that | **On:** nothing when connected during the countdown to a restart, otherwise `cancel_shutdown`; a magic packet when there is no connection or no `result` comes. **Off:** `shutdown`, also instead of a pending restart, so an error when there is no connection |
| Button **Power button** | – | connected: `shutdown`, nothing during a countdown of either type. No connection: a magic packet. A press during an unfinished one is ignored |
| Button **Restart** | available only when connected with an agent that sends `os` | `restart` |
| Button **Restart into …**, one for [each system](#restart-buttons) | available only when connected and `restart_targets` contains the `agent_id` of its system | `restart_into` |
| Button **Cancel countdown** | available only during a countdown of either type | `cancel_shutdown` |
| Lock **Screen lock** | `locked`. Available only when connected and `locked` isn't `null`, whatever `can_unlock` is | **Lock:** `lock`. **Unlock:** `unlock`. When connected and `can_unlock` is `false`, the error `unlock_not_allowed` without sending the command |
| Sensor **Operating system** | `os`; unknown when disconnected or not sent | – |
| Notify entity | – | `notify` with a title and a message, see [below](#notifications-in-home-assistant) |

All but the restart buttons, **Cancel countdown** and **Screen lock** are always available. The magic packet goes to the broadcast address from the options of the entry, or to `255.255.255.255`.

**State** has one of these values, the first that applies. Until one does, after the entry has been set up, it is unknown.

| Value | When |
|---|---|
| `shutting_down` | connected, during the countdown to a power-off |
| `restarting` | connected, during the countdown to a restart; no connection, while restarting |
| `locked` | connected, `locked` is `true` |
| `on` | connected |
| `starting` | no connection, while starting |
| `asleep` | disconnected by a `bye` with `sleep`, until the next `status` or `starting`. Not stored, so after a restart of Home Assistant it is `off` |
| `off` | disconnected |

More values may be added later.

**Restarting.** After a `bye` with `restart`, or after a connection lost without a `bye` during the countdown to a restart, the computer is restarting for the **Computer startup time** and 90 seconds more, counted from that moment. 90 seconds is how long systemd lets a service stop by default. With a startup time of 0 the computer isn't restarting at all without a connection, only disconnected. The first `status`, from any system of the entry, or a `bye` with another reason ends it at once, a magic packet doesn't. Reloading the entry or restarting Home Assistant ends it too.

**Starting.** After a magic packet has been sent, by the switch or the power button, the switch is on without a connection for the **Computer startup time** from the options of the entry: 0–600 seconds, 60 by default, 0 turns this off. The first `status` or a `bye` ends it at once, and another magic packet starts it again. Turning the switch off is still an error. Reloading the entry or restarting Home Assistant ends it too.

An entry without a key (after `unpaired` from its only system) is set up like that of a computer that is off, so waking still works, and asks for reauthentication. Reauthentication first shows a form and creates a code only after the user has opened and submitted it. When that code expires or becomes invalid, it returns to the form instead of aborting: the end of the flow would also remove the request from the user's sight.

The integration has to take care of these, all true for Home Assistant 2026.10:

- **Register both views from the config flow too.** Before the first entry exists Home Assistant doesn't run the integration's `async_setup`.
- **Set up the integration before showing the code.** Otherwise adding the first entry does it in the request of the browser, and Home Assistant doesn't repeat a setup that was cancelled together with that request.
- **Return `401` and `403` as a response.** Raising `HTTPUnauthorized` counts as a failed login: it notifies the user, and with `login_attempts_threshold` set Home Assistant blocks the address of the computer.
- **Show the code in a progress step.** Its last step runs only when the browser or the integration calls `async_configure` for the flow, so the agent may connect before the entry exists.
- **Don't reload the entry** when anything about its systems or the `mac` is written. A reload aborts its open reauthentication.
- **Look for an `agent_id` in `more_systems` of all entries too.** Home Assistant itself finds an entry only by its unique ID.
- **Start reauthentication again when a Reconfigure flow ends** and the entry still has no key. Home Assistant ignores the request while another such flow of the entry is open.
- **Clean up in `finally`.** Home Assistant cancels the handler of a WebSocket when the connection breaks.
- **Don't wait for the old connection** when replacing it: closing a dead one takes seconds.
- `WebSocketResponse(heartbeat=15)` is the whole liveness check. A missing pong leaves a `TimeoutError` in `exception()`.
- Close the connections when Home Assistant stops.

### Several systems of one computer

A computer may have several operating systems of which one runs at a time (dual boot), each with its own agent, key and `agent_id`. An agent knows the others only from [`systems`](#hello-from-home-assistant). The device, the entities and their unique IDs, the notify action, the options and the MAC address belong to the entry, so automations work with whichever system runs. The sensor **Operating system** tells which one it is. A magic packet only turns the computer on, the boot loader chooses the system. From one system into another leads a [restart button](#restart-buttons).

**In the entry.** An `agent_id` is at most once in all entries.

| Where | What |
|---|---|
| unique ID, `key_hash` | `agent_id` and hash of the key of the first system, as in 0.5.0 |
| `hostname`, `os` | names of the first system |
| `boot_entry` | the last one from the `status` of the first system, missing when it was `null` |
| `button_id` | 32 random lowercase hexadecimal digits for the [button](#restart-buttons) of the first system |
| `more_systems` | list of the further ones in the order they were added, each with `agent_id` and all the fields above |

`hostname` comes from the pairing request, and each `status` updates both names and the `boot_entry` of its system. When a system gets another `agent_id`, its `boot_entry` is removed and its `button_id` stays. A system without a `button_id` gets one when it is added or when the entry is set up. `os` is missing before the first `status` or when it isn't sent, and an entry from 0.5.0 has none of the names until its next `status`. There is no migration. After a downgrade to 0.5.0 the first system still works and the others get `invalid_key`. When it sets up an entry, the integration puts in order what 0.5.0 may have left behind: it first drops the systems in `more_systems` whose `agent_id` is the unique ID of an entry, then, if there is no `key_hash`, lets the next system take over as below.

**Reconfigure** has a menu:

- **Pair again or replace a system.** Asks which one if there are several, then shows a code.
- **Add another system.** Shows a code.
- **Remove a system.** Only when there are several. Asks which one and removes it without a code, also when it isn't running. The last one can't be removed: the user removes the entry instead.

A system is shown as `my-pc (Windows)`. Without a known host name the title of the entry stands for it, and a missing `os` is left out. The second of two with the same text gets ` 2` at the end, and so on. An entry without a key has no menu and shows the code at once. If the list has changed while a form was open, a system that is already gone counts as removed, and a removal that would leave none isn't carried out and shows the form again.

**Removing a system**, from the menu or by its `bye` with `unpaired`:

- Its key becomes invalid at once, so its agent gets `invalid_key`. Its connection is closed with `1001`, unless the `bye` did it. The connection of another system stays.
- If the first system goes and others remain, the oldest of `more_systems` takes over: its `agent_id` becomes the unique ID, its other fields move to the entry, and it leaves the list, all in one change. Nothing else in the entry changes and its key stays valid.
- Reauthentication starts only when none is left, so there is always only one system to pair again. The unique ID then stays, and with it **Add integration** still recognizes the computer and gives it a new key.
- A removed system is forgotten while others remain. It comes back with **Add another system**. The code of **Add integration** would create a new entry for it.

**A system with an entry of its own** can't join another entry: `already_paired`. The user first removes that entry, or removes the system from it if it has others.

**Changing the system.**

- After a `bye` the next system connects like the same one after a restart. The first `status` of any system ends `restarting`, `starting` and the 10 and 60 seconds in the table above.
- After a power cut or a crash the connection of the previous system may still be there. The new one replaces it like any other [second connection](#connecting). `4000` doesn't reach anyone then.
- Two systems of one entry that really run at the same time, e.g. one of them in a virtual machine, are not supported. The one that is pushed out gets `4000`, retries *slowly* and pushes out the other one, so they take turns every 4–6 minutes, and a command reaches the one connected at that moment. A virtual machine with an installation of its own gets an entry of its own. The [close reason](#connecting) names the other system. An agent of 0.5.0 blames a clone. Home Assistant doesn't use `1001` here, because they would then push each other out every few seconds.

### Restart buttons

When an entry has several systems, each of them whose `os` is known has a button **Restart into …**. The button of the system that runs is there too, and available when `restart_targets` of that system contains it. An entry with one system has none.

- **Only with a known `os`.** The button of a system is created once its `os` is known, normally with its first `status` right after pairing, so that its entity ID contains the name of the system. A button that already exists stays when `os` is missing for a while. A system whose agent never sends `os` (older than 0.5.0) has none.
- **Name.** `Restart into {system}`, where `system` is the `os`, e.g. `Restart into Windows`. If another system of the entry has the same `os`, or it is missing for a while, it is the text from the menu of **Reconfigure**, e.g. `my-pc (Windows)`. `name` in `systems` of `hello` is the same text, also for a system without a button.
- **Unique ID.** `<entry_id>_restart_into_<button_id>`. So the entity ID stays when a system is renamed, reinstalled or becomes the first one, or when another one is added or removed. It never depends on the name or the place in the list.
- **Adding and removing** needs no reload of the entry. A button is added as soon as its system has a known `os` and the entry several systems. A removal takes effect at once: the button of a removed system is removed from the entity registry, and so is the last one when only one system is left. When the entry is set up, the integration also removes those that no longer belong to a system.
- During the 10 seconds after a lost connection the buttons keep their state like **Restart**, and a press fails with `not_connected`.
- While `restart_into_error` isn't `null`, Home Assistant shows a repair issue with the names of the computer and the system and the reason. It disappears with the next `status` without the error, and when the entry is unloaded or removed. The countdown itself just ends: **State** goes from `restarting` back to `on` or `locked`.

### Notifications in Home Assistant

Each loaded entry has an action `notify.ha_computer_link_<computer>` that takes the same data as `notify.mobile_app_<device>` of the companion app, and a notify entity for a title and a message only.

**Neither ever fails because of the computer** or of what is in `data`, so a script goes on to the next device. They return without waiting for the computer. Sending, in the order of the calls, and the `result` are left to the background. When there is no connection, no `result` or a failed one, Home Assistant logs a warning with the reason, without the text of the notification — except for `notifications_disabled`, which is intentional and logs no warning.

**Name.** `slugify("ha_computer_link_" + title of the entry)`, so it follows the name of the entry, not that of the device. If several entries have the same one, the oldest keeps it and the next ones get `_2`, `_3`…, the first that is free. Disabled entries count too. All names are worked out again whenever an entry is added, renamed or removed. The action is there also when the computer is off, and disappears when the entry is disabled, unloaded or removed.

**What is sent.** Numbers in `title`, `tag`, `action` and `uri` become text, any other wrong type counts as missing. Lone surrogates, which can't be sent, are removed from `title` and `message`, and any other text with one counts as missing. Everything not listed here is ignored.

| Data of the action | Sent |
|---|---|
| `title`, `message` | without control characters. Tabs become spaces. Line breaks stay in `message` and become spaces in `title`. Cut to 200 and 2000 characters, the last one is then `…`. An empty `title` is `null`. When both are empty, nothing is sent |
| `data.tag` | `tag`. Longer than 200 characters or empty: `null` |
| `data.clickAction`, `data.url` | `link`: the first one that is a valid link. Otherwise `null`, e.g. for `noAction` or `app://…` |
| `data.actions` | `buttons`: the first three that can be shown, with `action`, `title` cleaned like that of the notification but cut to 100 characters, and `uri` as `link` |
| `data.push.interruption-level` | `urgency`: `passive` is `low`, `critical` is `critical`. Anything else is `normal`, such as `time-sensitive`, also when `push` isn't a dictionary |
| `message: clear_notification` | the command `clear_notification` with `data.tag`. Nothing is sent without a valid `tag` |
| `message` with another command of the companion app: `command_…`, `kiosk_…`, `TTS`, `request_location_update`, `request_location_updates`, `remove_channel`, `delete_alert`, `clear_badge`, `update_complications`, `update_widgets`, `show_camera`, `hide_camera` | nothing |

A button can't be shown and is left out when:

- its `action` or `title` is missing or empty, or its `action` is longer than 200 characters.
- its `action` is `URI` and `uri` isn't a valid link, e.g. `app://…` or `entityId:…`. With another `action` such a button is shown without a link.
- it asks for text: `action` is `REPLY` or `behavior` is `textInput`, in any case of letters.

**Answers.** Before sending a notification Home Assistant remembers its `id`, the `action`s of the buttons sent and the data of the event below. It keeps the last 100 of each entry in memory, also when the entry is reloaded, and forgets one when its `result` is an error, but not when no `result` comes. A notification that wasn't sent, because there was no connection, isn't remembered. After a restart of Home Assistant the buttons of earlier notifications no longer work.

A `notification_action` counts only when its `id` is remembered for the entry of this connection and that notification had a button with this `action`. It is then forgotten, so only the first answer counts. Any other is ignored and logged as a warning, without its content.

**Event.** An answer that counts fires `mobile_app_notification_action` with the origin `remote` and no user. Its data is `action` and what the companion app for Android or iOS would send:

- `title` and `message`, if sent.
- every field of `data` but `actions`, also those ignored above, e.g. `tag` and `action_data`. Numbers become text, the rest is unchanged.
- `action_1_key`, `action_1_title`, `action_1_uri`, `action_2_key`… of the buttons shown. `uri` is the one from the action, also when the computer can't open it, and is left out if there was none.

**Register the action directly** with `hass.services.async_register`, `NOTIFY_SERVICE_SCHEMA` and `async_set_service_schema`, not through a legacy notify platform as `mobile_app` does. If no other platform has done it yet, such a platform also registers `notify.notify`, which would then send to the computer instead of the phones. `SIGNAL_CONFIG_ENTRY_CHANGED` tells about every added, loaded, renamed, unloaded and removed entry. This is true for Home Assistant 2026.10 and 2026.12.

## The agent

- **WebSocket library:** `github.com/coder/websocket` v1.8.15. It is the last version that builds with Go 1.24 of Debian 13, v1.8.16 and later need Go 1.26.
- The agent never logs the text, the links or the buttons of a notification.
- No failure of the connection stops the service or affects the local API.

**Additional settings.** `restart_delay_seconds`, `restart_into_delay_seconds` and `allow_notifications` are stored in `settings.json` next to `config.json`, with the same permissions, because an agent older than 0.6.1 doesn't start with unknown fields in `config.json`. When reading `settings.json`, unknown fields are ignored so that a later downgrade keeps working. If the file doesn't exist, both restart countdowns inherit `shutdown_delay_seconds` from `config.json` and `allow_notifications` is `true`. If it can't be read, is malformed or on Windows [belongs to anyone else](#windows) than `config.json` may, the agent logs an error and starts with those defaults.

### Boot entries

The firmware of a computer with UEFI has a list of boot entries: variables `Boot####` with four uppercase hexadecimal digits, whose usual order is in `BootOrder`. The number in `BootNext` is used for the next start only, then the firmware [deletes it](https://uefi.org/specs/UEFI/2.10/03_Boot_Manager.html). `BootCurrent` is the number of the entry that the computer was started from. All of them have the GUID `8be4df61-93ca-11d2-aa0d-00e098032b8c`.

The agent knows an entry only if all of this is true:

- It is among the first 64 in `BootOrder`. Windows has no documented way to list the others.
- Its attributes have `LOAD_OPTION_ACTIVE` (`0x1`) and none of the bits `0x1f00`, which mark tools of the firmware instead of systems.
- It is well-formed and has at most 16 KiB.

**ID of an entry.** The lowercase hex SHA-256 of the content of `Boot####` without its first field, the 4 bytes `Attributes` of the entry itself. On Linux a file in efivarfs has 4 more bytes before the content, the attributes of the variable, so there it begins after 8 bytes. So the ID stays the same when the entry gets another number, and both systems of a computer work out the same one. An entry whose name, partition, file or arguments have changed is a new one, and an administrator has to choose it again. Entries with the same ID count as one, the first in `BootOrder`.

**Name of an entry.** Its description, without control characters and cut to 100 characters. Invalid UTF-16 becomes U+FFFD. If nothing is left, it is `Boot####`.

**Choice.** An administrator chooses an entry for each other system in the [settings](api.md#patch-v1settings) of the running one, and for the running one itself if a restart should be able to come back to it. The agent stores the ID of the entry with the `agent_id` of the system in `systems.json` next to `config.json`, with the same permissions:

```json
{ "boot_entries": { "<agent_id>": "<ID of the entry>" } }
```

It is a file of its own because an agent older than 0.6.0 doesn't start with a field in `config.json` that it doesn't know. If the file can't be read, is malformed or on Windows [belongs to anyone else](#windows) than `config.json` may, the agent logs an error and starts without choices. Pairing again doesn't change them. A reinstalled system has a new `agent_id`, so its entry has to be chosen again.

**Reading.** The agent reads the variables when it starts, at every `hello`, for `GET /v1/systems`, when `boot_entries` is changed, before scheduling and at the end of the countdown. It doesn't check them periodically, because reading them calls the firmware, and Linux allows any user but root only 100 reads per second. So an entry deleted by another program is noticed at the next of these moments. For `GET /v1/systems`, which every user may call, a result up to 5 seconds old is enough, and requests at the same time share one reading.

Without UEFI variables there are no entries, and only this feature doesn't work: a computer started in the BIOS mode, a container, a virtual machine without UEFI, or variables that the agent isn't allowed to read. `boot_entry` is then `null` and `restart_targets` empty. Variables that can only be read are noticed only when writing fails.

With `--dry-run` the agent neither reads nor writes any UEFI variable. Two made-up entries stand for those of the computer, so that everything else can be tried, and its own `boot_entry` is `null`. It never restarts the computer either: when the countdown to a restart into another system ends, it only logs it, and `shutdown` becomes `null` without an error. On Linux it calls neither the helper nor `Reboot`.

#### Suggesting an entry

Each system tells which entry it was started from, and Home Assistant passes it on to the others. The agent suggests this entry for a system when it knows it as an entry of the computer and no other system of the computer, including the running one, was started from the same. For the running system it suggests its own `boot_entry` in the same way. An entry shared by two systems belongs to a boot loader that has started both, e.g. GRUB.

Windows started from the menu of another boot loader isn't started by the entry of its own, which can make the TPM refuse the PIN of Windows Hello. So on Windows `boot_entry` is `null` unless the data of the entry contains `\EFI\Microsoft\Boot\bootmgfw.efi` in UTF-16LE, in any case of letters.

A suggestion is only marked in the settings window and never used until an administrator chooses and saves it:

- One case can't be recognized: a Linux last started by the boot loader of another system, when that system has told a different entry or none.
- The suggestion comes through Home Assistant, which must not decide what the computer starts.

### Restarting into another system

The countdown, the notification and cancelling are those of a restart, with its own length (`restart_into_delay_seconds`), and `shutdown` in the `status` has the type `reboot`. The local API adds [the name of the system](api.md#get-v1status), so that the user sees where the restart goes.

**The running system** can be the target too, with a boot entry chosen for it like for the others. The computer then comes back to it, also when another system is first in the usual order, which a plain `restart` follows. The agent adds itself to the list from `hello` when that has at least one other system.

**At the end of the countdown** the agent:

1. Reads the choice and the entries. The present choice counts. If the entry doesn't exist any more, the error is `no_boot_entry`.
2. Remembers `BootNext`, writes the number of the entry into it and reads it back. If that fails or another value comes back, the error is `boot_next_failed`.
3. Restarts the computer. If that is refused, the error is `blocked` or `internal`.

After an error the agent puts the remembered `BootNext` back, or deletes it if there was none. The computer stays on, `shutdown` becomes `null`, and the reason is in `restart_into_error` and in the log. It never restarts without the right `BootNext` instead. `BootNext` isn't touched before the last seconds, and it is put back too when the countdown is cancelled or replaced during them, or when the agent crashes on Linux. So nothing is left behind.

- **A value already in `BootNext`**, e.g. from `efibootmgr --bootnext` or from a firmware update prepared by fwupd, is overwritten: the last request counts, as with countdowns. It is lost after the restart, so such an update doesn't run then. A power-off and a restart without a target never touch `BootNext`, so they still do what the other program has prepared.
- `BootOrder` and the entries are never changed.
- **What the agent can't know:** whether the firmware can really start the entry. If it can't, it goes on with the usual order, and another system starts. Home Assistant then shows that one as usual.

**TPM.** The firmware starts the entry directly, as when it is chosen in the boot menu of the firmware, so no other boot loader is measured before Windows. [A change of the boot order](https://learn.microsoft.com/en-us/windows/security/operating-system-security/data-protection/bitlocker/faq) can make BitLocker ask for the recovery key, but it isn't changed. The reference implementation of UEFI [measures](https://github.com/tianocore/edk2/blob/master/SecurityPkg/Tcg/Tcg2Dxe/Tcg2Dxe.c) `BootOrder` and its entries, not `BootNext`. Other firmware may differ, and Microsoft says nothing about `BootNext`.

**Still to be tried** on real computers, because no documentation answers it:

- whether the firmware of common manufacturers follows `BootNext`, deletes it and then returns to the usual order.
- whether Windows started from Linux in this way accepts the PIN of Windows Hello and doesn't ask for the BitLocker recovery key, and whether the TPM of Linux still unlocks its disk after the other direction.
- whether both systems work out the same ID for an entry, also after another start: some firmware rewrites its entries.
- whether `BootCurrent` is right, also after a start with `BootNext`.
- on Linux, whether 3 seconds are enough for steps 1 and 2, and that `BootNext` is put back after `shutdown -c` in the seconds in which logind waits for other programs.
- on Windows, writing `BootNext` from the service with its reduced privileges, and whether a restart that installs updates tells the service to stop within the 2 minutes after which `BootNext` is [put back](#windows).

### Linux

- **Build with cgo.** Without it Go doesn't resolve `.local` names through Avahi, and `homeassistant.local` is the default address of Home Assistant.
- Go reads the system's CA list once per process, so a newly added CA works after a restart of the service.
- logind schedules `poweroff` and `reboot`. With `--dry-run` the agent uses `dry-poweroff` and `dry-reboot` instead: logind reports them in `ScheduledShutdown` like real ones, but when the countdown ends it only drops them, without `PrepareForShutdown`. So the computer never powers off or restarts because of the agent.
- The service account needs the polkit actions `power-off`, `power-off-multiple-sessions`, `reboot` and `reboot-multiple-sessions` of `org.freedesktop.login1`. Cancelling asks for the one of the pending type.
- `PrepareForShutdown(true)` from logind, or a stop of the service while `PreparingForShutdown` is true, sends `bye` with `restart` when `type` in `PreparingForShutdownWithMetadata` is `reboot`, `kexec` or `soft-reboot`, otherwise with `shutdown`. The unit needs `After=network.target`, so that the network is still up then. After `PrepareForShutdown(false)` the agent connects again. logind doesn't send it when a shutdown is cancelled while it waits for programs with a delay inhibitor, so the agent also reads `PreparingForShutdown` after each change of `ScheduledShutdown`.
- The state of the sessions comes from logind, whose signals about new, changed and removed sessions make the agent check it again at once. A session counts when it has a seat, isn't remote or closing, its type is `x11`, `wayland` or `mir`, and logind says that it can be locked (`CanLock`), which leaves out the login screen.
- Locking and unlocking need a desktop that follows the `Lock` and `Unlock` signals of logind and sets `LockedHint`, e.g. KDE Plasma or GNOME. With others `lock` ends with `lock_unconfirmed`, `unlock` with `unlock_unconfirmed`, or `locked` stays `false`.
- Every unlocking is logged in the journal. Once the desktop has confirmed it within the 5 seconds, the user is told with [`unlocked`](api.md#get-v1notifications), also when the connection is lost meanwhile.

#### Restarting into another system on Linux

**The countdown.** The agent schedules `dry-reboot` instead of `reboot`. logind announces it, reports it in `ScheduledShutdown` and lets `shutdown -c` cancel it like a real one, but at its end does nothing. The agent does the restart itself. So if it isn't running then, the computer stays on instead of restarting into the wrong system.

- The agent keeps the `agent_id` and the time that it has scheduled in memory. When `ScheduledShutdown` has another type or time before the end and before step 3, the countdown was cancelled or replaced, and the agent forgets the target. While the computer is going to sleep, logind shows the sleep there instead. The agent then waits and does no step. When a program has asked logind for the sleep, e.g. `systemctl suspend` or the menu of the desktop, logind has dropped the countdown, so it is over after waking up. After others, e.g. a closed lid, it goes on.
- The agent does steps 1 and 2 [above](#restarting-into-another-system) 3 seconds before the end, and step 3 one second before it, or later if step 2 took longer. It follows the clock of the computer, `CLOCK_REALTIME`, as logind does.
- **Step 3** is `Reboot(false)` of logind. The agent reads `ScheduledShutdown` right before it and calls it only if that is still its own countdown. No command or cancelling of its own can come between the two. logind refuses when another program is blocking shutdown, as when scheduling. The agent waits for the answer without a time limit, because until then the computer may still restart. From there on everything is as in any restart, with `PrepareForShutdown` and `bye`.
- Until step 3 the countdown can be cancelled or replaced as usual. The agent notices it in `ScheduledShutdown`, and `BootNext` is put back.
- If the end passes without step 3, e.g. because the computer was asleep, its clock was changed or the firmware was slow, logind drops the countdown and the agent doesn't restart the computer: `BootNext` is put back and the error is `internal`.
- When the service is stopped, e.g. for an update, it cancels this countdown and sends the `status` without it, unless step 3 was successful. If `Reboot` has been called, it waits for the answer first, because the restart itself may be what stops it. After a crash logind still shows the countdown until its end. The new agent can't tell it from a restart, so it reports one without a target, and the computer stays on.
- A restarted logind reads its countdown from a file and forgets that it was a dry run. So when `org.freedesktop.login1` gets a new owner and still has the countdown, the agent schedules it again, and cancels it with the error of step 3 if logind refuses. With `--dry-run` it does that with every countdown of its own. Only if the agent isn't running then, or the end comes before that, does the computer restart into its default system.

**The helper.** The service can read the UEFI variables in `/sys/firmware/efi/efivars`, but only root can write them, and the service stays without privileges. So for step 2 the agent connects to the socket `/run/ha-computer-link-boot-next.sock`. For each connection systemd starts `ha-computer-link-boot-next@.service`, which runs `ha-computer-linkd --boot-next` as root with the connection as its standard input and output.

1. The agent sends one line with the ID of the entry.
2. The helper accepts only 64 lowercase hexadecimal digits, finds the entry itself by the [same rules](#boot-entries), and carries out step 2 with its number. It answers with one line, `{ "ok": true }` or, after putting `BootNext` back, `{ "ok": false, "error": { "code": "boot_next_failed", "message": "…" } }`. The other code is `no_boot_entry`. After an error it ends.
3. After `ok` it waits:
   - The line `undo` from the agent: it puts the remembered value back and ends.
   - The end of the connection without that line: it reads `PreparingForShutdownWithMetadata` of logind. With the type `reboot` the restart has begun, and it leaves `BootNext` alone. Otherwise it puts the remembered value back. Then it ends.

   It puts nothing back if someone else has changed `BootNext` since. It ignores `SIGTERM`, because at that moment it can't know whose restart has begun. The agent is stopped at the same time, which ends the connection.

The agent sends `undo` when the countdown was cancelled, replaced or missed, when step 3 is refused, when it is stopped before a successful step 3, e.g. by somebody else's restart, and when `PreparingForShutdown` is `false` again after step 3, e.g. after `shutdown -c` in the last seconds. Otherwise it keeps the connection open while the restart goes on. When the agent crashes, the connection ends by itself. The agent waits 5 seconds for the answer, the helper as long for the line with the ID, and any other failure is `internal`.

- Only the service account and root may connect: `SocketUser=ha-computer-link`, `SocketMode=0600`, `Accept=yes`, `MaxConnections=1`. So it needs no polkit rule that lets the service start units.
- `ha-computer-linkd.service` has `Wants=` and `After=` for `ha-computer-link-boot-next.socket`, so nothing has to be enabled separately. The socket has `PartOf=` it, so it is stopped with it.
- The helper has no capabilities and no network, talks only to logind, and can write only to `/sys/firmware/efi/efivars`. Its unit has `After=dbus.service systemd-logind.service`, so that logind still answers at shutdown, and `CollectMode=inactive-or-failed`.
- A file in efivarfs has the name `BootNext-8be4df61-93ca-11d2-aa0d-00e098032b8c` and [begins with 4 bytes of attributes](https://docs.kernel.org/filesystems/efivarfs.html), which don't count as the content of the variable. `BootNext` has the attributes `0x7` and its number in 2 bytes, both little-endian, written with one `write`. Removing the file deletes the variable.
- The kernel makes only unknown variables immutable, so `BootNext` needs no `chattr -i`. If an administrator has locked it with `chattr +i`, the helper doesn't unlock it: the error is `boot_next_failed`.

### Windows

Windows 11 and Windows 10 22H2, x64. Everything above holds except for what is said here instead of logind. Names of functions and codes are those of the Windows API.

**Service.** It runs as LocalSystem, starts with the computer and needs no logged-in user. Its required privileges are only `SeTcbPrivilege`, `SeAssignPrimaryTokenPrivilege` and `SeIncreaseQuotaPrivilege` (to start a process in the session of the user), `SeShutdownPrivilege`, `SeImpersonatePrivilege` (to identify the callers of the local API), and `SeSystemEnvironmentPrivilege` (for the UEFI variables). After a crash Windows starts it again. It logs to the Application event log. Started any other way it needs `--dry-run`.

**Registration** is up to the installer. The program can't register itself. The service needs:

- the name `ha-computer-linkd`, the account LocalSystem, automatic start and the full path of the program in quotes.
- the required privileges above. Without them set the service would have all privileges of LocalSystem.
- as recovery, a restart after 5 seconds, from the third failure within a day after 60. It also has to apply when the service stops with an error (`SERVICE_CONFIG_FAILURE_ACTIONS_FLAG`). The default timeout for `SERVICE_CONTROL_PRESHUTDOWN` is enough.
- the event source `ha-computer-linkd` of the Application log with the messages of `%SystemRoot%\System32\EventCreate.exe`. Every event has the ID 1.
- a directory of the program where only administrators can write and that every user can read and run, because locking starts the program as the user.

**Configuration.** `%ProgramData%\ha-computer-link\config.json`. The directory belongs to SYSTEM or Administrators, only these two have access, and it inherits no permissions. Every user may create directories in `%ProgramData%`, so if the directory or the file belongs to anyone else, the service doesn't read it, logs an error and doesn't start. Only a directory given with `--state-dir`, as during development, and the `config.json` in it may also belong to the user that runs the service, and the service leaves the permissions of the directory as they are. When the user lets the uninstaller delete the settings, it also deletes `settings.json` and `systems.json`.

**Countdown.** Windows has no documented way to read a pending shutdown, so the agent holds the countdown itself, in memory:

- `shutdown` in the status is only the agent's own power-off or restart. One scheduled elsewhere, e.g. with `shutdown /t`, isn't reported, and `cancel_shutdown` leaves it alone and succeeds.
- Only Home Assistant and the [local API](api.md#delete-v1shutdown) cancel it. `shutdown /a` doesn't.
- When the service crashes, the countdown is gone and the computer stays on. After a crash during the countdown to a restart Home Assistant shows `restarting` until the agent is back.
- When the service is stopped, e.g. for an update, it drops the countdown, sends the `status` without it and then closes with `1001`. It doesn't come back after the start.
- When the computer goes to sleep, or has slept without a signal (see **Clocks**), the countdown is dropped too. Otherwise the computer would turn off right after waking up, or after the next start with fast startup.
- Changing the time of the computer doesn't change the length of the countdown.

**At the end of the countdown** the agent calls [`InitiateShutdown`](https://learn.microsoft.com/en-us/windows/win32/api/winreg/nf-winreg-initiateshutdownw) with a grace period of 0, `SHUTDOWN_FORCE_OTHERS`, `SHUTDOWN_FORCE_SELF`, `SHUTDOWN_GRACE_OVERRIDE`, a planned reason, and `SHUTDOWN_POWEROFF` or `SHUTDOWN_RESTART`:

- Programs are closed by force and **unsaved work is lost**. `blocked` therefore never comes from Windows.
- Without `SHUTDOWN_HYBRID` it is always a full shutdown, never fast startup.
- `SHUTDOWN_GRACE_OVERRIDE` makes it replace a shutdown that someone has scheduled for later. Without it the call would fail with `ERROR_SHUTDOWN_IS_SCHEDULED`.
- After a success, or `ERROR_SHUTDOWN_IN_PROGRESS`, the computer is going down: `shutdown` stays in the status with the time that has passed. The command for the same type and the same system succeeds, any other that schedules and cancelling end with `internal`. Windows may still give up without telling, so if the service hasn't been told to stop within 2 minutes, `shutdown` becomes `null` and the agent forgets the call, also for the reason of a later `bye`.
- `ERROR_NOT_READY` can be temporary, e.g. [while a user is logging in](https://learn.microsoft.com/en-us/windows/win32/api/winreg/nf-winreg-initiatesystemshutdownexw#remarks). The agent repeats the call every 2 seconds for at most 30 seconds. Until then `shutdown` stays in the status and can still be cancelled.
- After that, or after any other error, `shutdown` becomes `null`, the computer stays on, and the error is logged. The command was already answered with `ok`, so Home Assistant learns it only from the status.

With `--dry-run` the countdown is the same, but at its end `shutdown` only becomes `null`. The agent never calls `InitiateShutdown` then, and only logs a lock.

**Restarting into another system.** The agent does all the steps [above](#restarting-into-another-system) itself, with [`GetFirmwareEnvironmentVariableEx`](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-getfirmwareenvironmentvariableexw) and [`SetFirmwareEnvironmentVariableEx`](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-setfirmwareenvironmentvariableexw):

- They need `SeSystemEnvironmentPrivilege`, which is off in the token of LocalSystem until the service turns it on. The GUID is written in braces. `BootNext` has the attributes `0x7` and 2 bytes, little-endian. Writing 0 bytes deletes it.
- `ERROR_INVALID_FUNCTION` means a computer started in the BIOS mode, `ERROR_ENVVAR_NOT_FOUND` a variable that doesn't exist.
- `BootNext` is written right before every call of `InitiateShutdown` and put back right after every call that fails, also between the repeated ones after `ERROR_NOT_READY`, and after `ERROR_SHUTDOWN_IN_PROGRESS`, because that shutdown is another one: the target is forgotten without an error. When the agent gives up after any other code, the error is `internal`.
- If the service hasn't been told to stop within 2 minutes after a success, it puts `BootNext` back too, and the error is `internal`. The same error tells about a countdown dropped because of sleep.
- A cancel can't come between writing and the call. Only a crash of the service at that very moment, or its end for any reason in the 2 minutes after a success, leaves `BootNext` written for the next start. The service can't know whether it is this restart that stops it, so it doesn't put `BootNext` back then.

**Sessions.** The service reads them with the WTS functions and checks them again at once after every `SERVICE_CONTROL_SESSIONCHANGE`. The *console session* is the one from `WTSGetActiveConsoleSessionId`. Only sessions with a logged-in user count for `locked`:

| Session | Counts as |
|---|---|
| console, `WTSActive` | locked with `WTS_SESSIONSTATE_LOCK` in `WTSINFOEX`, otherwise not locked |
| `WTSDisconnected`: in the background after switching users, or left by a closed remote desktop connection | locked, because returning to it needs signing in |
| any other `WTSActive`: remote desktop (RDP) | not counted |

So `locked` is `null` when only the login screen is shown and nobody is logged in, and also while the only user works through RDP. After they disconnect it is `true`.

- `lock` is about the console session, because the disconnected ones count as locked already. The service starts its own program in it as its user with `--lock-session`, which calls `LockWorkStation`. That function only starts the locking, so the result is `ok` only when the state of the session confirms it within the 5 seconds, otherwise `lock_unconfirmed`, e.g. when a policy has turned locking off.
- `unlock` always ends with `unlock_not_allowed`.
- Notifications go to the user of the console session when it is `WTSActive`, also when it is locked. While the login screen is shown or the user works through RDP the result is `not_shown`.

**Sleep.** On `SERVICE_CONTROL_POWEREVENT` with `PBT_APMSUSPEND` the agent sends `bye` with `sleep` and closes the connection within the 2 seconds that Windows allows, and with `PBT_APMRESUMEAUTOMATIC` it opens a new one. In between it schedules nothing. If the second signal doesn't come, it opens a new connection as soon as the clocks show that the computer has slept, or after a minute without sleep. Without both signals only the clocks help, and once the connection is lost the computer is shown as `off` instead of `asleep`.

**Clocks.** `QueryInterruptTime` stands for `CLOCK_BOOTTIME`, `QueryUnbiasedInterruptTime`, which stops during sleep, for `CLOCK_MONOTONIC`. When their difference has grown by more than a second since the countdown began, the countdown is dropped.

**`bye` at shutdown.** The service accepts `SERVICE_CONTROL_PRESHUTDOWN`, which comes before other services are told about the shutdown, sends `bye`, closes the connection and stops. Windows has no reliable documented way to tell a service whether the computer powers off or restarts:

- `restart` or `shutdown` according to the countdown, if the agent's own `InitiateShutdown` has succeeded in the last 2 minutes. An ordinary stop of the service sends it then too.
- otherwise `shutdown`, also after `ERROR_SHUTDOWN_IN_PROGRESS`, because the type of that shutdown isn't known. So after a restart from the Start menu, by Windows Update or with `shutdown /r`, Home Assistant shows `off` instead of `restarting` until the computer is back.
- **Fast startup**, on by default, turns **Shut down** in the Start menu into a hibernation without the users. A service [gets the signal for sleep](https://learn.microsoft.com/en-us/windows-hardware/test/assessments/suspend-services-duration) then, so the agent sends `sleep` and Home Assistant shows `asleep`.

**Wake-on-LAN.** Microsoft [supports it](https://learn.microsoft.com/en-us/troubleshoot/windows-client/setup-upgrade-and-drivers/wake-on-lan-feature) from sleep (S3) and hibernation (S4). After a shutdown with fast startup Windows turns it off. After a full shutdown (S5), like that of the agent, it depends on the network card and the firmware.

**Certificates.** The agent uses the certificate store of Windows. Because it is a service, a CA must be among the trusted root authorities of the *local computer*, not of the user.

**Still to be tried** on a real computer, because Microsoft's documentation leaves it open:

- whether `InitiateShutdown` works while nobody is logged in. The documentation mentions `ERROR_NOT_READY` for that case too, and then the retries wouldn't help.
- whether the signals for sleep also come with Modern Standby.

## Security

- With `http://` anyone who can read the traffic can take over the code or the key and read the notifications, and anyone who can change it can shut down, restart or lock the computer, show notifications on it and, if an administrator has chosen a boot entry for another system of the computer, start that system. They can't unlock it, because `unlock` doesn't work over `http://`. The settings window warns about it before pairing and as long as such an address is used.
- Whoever has the key can pretend to be the computer, but can't log in to Home Assistant. They can read the notifications sent to it and press their buttons instead of the user, each notification once. They can't fire `mobile_app_notification_action` with an `action` or data that Home Assistant hasn't sent to this computer.
- Other local users can neither read the notifications nor answer them. Programs of the same user can.
- Anyone who can reach Home Assistant can use up the five attempts while a code is shown. An attack that goes on does that with every new code, so it can block pairing as long as it lasts. It doesn't affect computers that are already paired. The integration logs the address of the sender, so that it can be blocked.
- logind has one polkit action for locking and unlocking, `org.freedesktop.login1.lock-sessions`, so the service account is allowed to do both, also while `allow_unlock` is off. Then only the agent itself refuses to unlock.
- With `allow_unlock` on, whoever controls Home Assistant gets into the session on the screen without the password. So it is off by default, only an administrator can turn it on, only on the computer itself, and it doesn't work over `http://`. It is allowed only for the address that the computer is paired with, so pairing with another one and disconnecting turn it off. It can't log anyone in: after a start of the computer the login screen still asks for the password.
- Whoever controls Home Assistant can start another system of the computer, but only one for which an administrator has chosen an entry on the computer itself, so none by default. That system may be less protected, e.g. log a user in by itself. Home Assistant sends only its `agent_id`, never an entry, a path or a command. The names and suggestions it sends are shown as plain text and start nothing by themselves.
- Locally, `POST /v1/restart-into` also starts only a system with an administrator-chosen boot entry and does not expose general shutdown or restart. It succeeds without a password or UAC prompt only for a caller who can already restart the computer locally: on Linux, root, the service user, or a process authorized non-interactively by polkit (`io.github.mmacierzanka.ha-computer-link.restart-into` on a single-user machine, or `restart-into-multiple-sessions` when another user has a `user` session in logind); on Windows, LocalSystem, the service user, an elevated administrator, or a caller in the active console session whose token holds `SeShutdownPrivilege` while no other session has a logged-in user. Remote, inactive, unprivileged and multi-user callers receive `403 forbidden`.
- Locally, only the user at the screen, on Windows the user of any active session, and administrators can cancel a countdown, whoever has scheduled it: [`DELETE /v1/shutdown`](api.md#delete-v1shutdown). Another account, e.g. that of a web server, can't keep the computer from shutting down. The service logs who cancelled.
- An `agent_id` isn't a secret. The other systems of the entry and the local users can see it, but without a code or a key it is of no use. With a code from **Add integration** it is of no use either while the system has a key, because such a code never replaces one. A code from **Reconfigure** or reauthentication can replace a key, but only in its own entry.
- On Linux the only part that runs as root is the [helper](#restarting-into-another-system-on-linux) that writes `BootNext`. It takes one ID from the service and checks it against the entries of the firmware, but it can't check the choice of the administrator, because the service itself keeps it. So whoever takes over the service can start any active entry of `BootOrder` once, e.g. a USB stick, but can't add an entry or change the order.
- The address changes only by pairing again, so the key is never sent to a server that didn't issue it.
- On Linux the service is an unprivileged user. On Windows it is LocalSystem, because only that account can start a process in the session of a user. The reduced privileges don't contain a flaw in it: it keeps `SeTcbPrivilege` and the access of LocalSystem to files and the registry, so whoever takes over the service has the whole computer. `SeSystemEnvironmentPrivilege` even allows changing every variable of the firmware. They only leave out what it never needs, such as loading drivers. What protects it is how little it accepts: no network port, and the [rules for the pipe](api.md#windows).
- On Linux the password prompt for pairing says that it is about pairing, and has a [polkit action](api.md#transport) of its own. It doesn't name the address.
- On Windows the UAC prompt names only the program, not the request. Any program of the user can start the [elevated helper](api.md#elevated-helper-on-windows) with a request of its own, e.g. to pair the computer with another Home Assistant, and the prompt looks the same. So approve it only right after your own action in the settings window.

## Error codes

The only list, also for the local API. `home_assistant.error` there has the codes of the first table.

### Pairing and connection

HA is Home Assistant with the HTTP status or close code. The agent recognizes the other errors itself. A response with `error.code` in the body takes precedence over the rules in this table.

| `code` | From | Retry | Meaning |
|---|---|---|---|
| `invalid_url` | agent | – | the address isn't `http://` or `https://` with a host, or has a user name, a query or a fragment |
| `invalid_code` | agent, HA 403 | – | not 8 digits, or a wrong, used or expired code |
| `already_paired` | HA 409 | – | this system is already in an entry, and the code is from **Add integration** while it still has a key there, or belongs to another entry. Get a code with **Reconfigure** of its own entry, or remove it there first. The code stays valid |
| `invalid_request` | HA 400 | – | malformed pairing request, or its body didn't arrive within 10 seconds |
| `invalid_key` | HA 401 | slow | the computer or this system of it was removed from Home Assistant or paired again: pair it once more |
| `not_ready` | HA 503 | normal | the integration is starting, pairing isn't finished in Home Assistant yet, or the computer is disabled there |
| `agent_outdated` | HA 400 | slow | update the program on the computer |
| `integration_outdated` | HA 400 | slow | update the integration in Home Assistant |
| `websocket_blocked` | HA 400 | normal | a proxy in front of Home Assistant doesn't pass WebSocket connections |
| `replaced` | HA 4000 | slow | another connection has taken over. With `system` in the [local API](api.md#get-v1status) it is [another system](#several-systems-of-one-computer) of the same entry that is running at the same time: give it an entry of its own. Without it a clone of the disk uses the same key: give one of them a new machine ID (`/etc/machine-id`, on Windows `MachineGuid`), restart its service and pair it |
| `protocol_error` | either side, 4001 | normal | an invalid message, or none within 10 seconds |
| `connection_lost` | agent | normal | an open connection ended for any other reason |
| `cannot_resolve` | agent | normal | the host name is unknown |
| `cannot_connect` | agent | normal | nothing answers, or a proxy answers 502, 503 or 504 |
| `certificate_untrusted` | agent | normal | self-signed or from an unknown CA. After adding the CA to the system, on Windows to the store of the local computer, restart the service |
| `certificate_expired` | agent | normal | expired or not valid yet, or the computer's clock is wrong |
| `certificate_name` | agent | normal | issued for a different name than the one in the address |
| `not_https` | agent | normal | `https://` was entered, but the server doesn't speak TLS or the handshake failed |
| `redirected` | agent | normal | the address answers with a redirect (3xx): enter the final one, often with `https://` |
| `integration_not_found` | agent | normal | 404: the integration isn't installed, all its computers are disabled or removed, Home Assistant is starting, or the address is wrong |
| `address_blocked` | agent | normal | 403: Home Assistant (`ip_bans.yaml`) or a proxy blocks this computer |
| `unexpected_response` | agent | normal, slow after `401` | anything else that isn't Home Assistant with the integration |

### Command results

| `code` | Meaning |
|---|---|
| `blocked` | another program is blocking shutdown and restart, e.g. a running system update. Never on Windows |
| `no_session` | for `lock`, `locked` is `null`: there is nothing to lock. For `unlock`, no seat shows a graphical session of a user, e.g. because the login screen is shown |
| `lock_unconfirmed` | the desktop didn't confirm the lock within 5 seconds. The screen may be locked or not, so the text must not claim either |
| `unlock_not_allowed` | `can_unlock` is `false`: unlocking isn't turned on on the computer, it is paired over `http://`, or it runs Windows |
| `unlock_unconfirmed` | the desktop didn't confirm the unlocking within 5 seconds. The screen may be locked or not, so the text must not claim either |
| `no_boot_entry` | for `restart_into`: no boot entry is chosen on the computer for this system, the chosen one no longer exists, or the UEFI variables can't be read |
| `boot_next_failed` | only in `restart_into_error`: `BootNext` couldn't be written, so the computer didn't restart |
| `not_shown` | nobody is using a desktop on the computer, or no program that shows notifications is running there. `message` tells which |
| `notifications_disabled` | notifications from Home Assistant are disabled on this computer (`allow_notifications` is `false`) |
| `unknown_action` | the agent doesn't know the `action`: update it |
| `internal` | anything else, e.g. logind is unavailable |

### Only in Home Assistant

| Translation key | Meaning |
|---|---|
| `not_connected` | the computer isn't connected |
| `no_response` | the computer didn't confirm the command in time |
| `no_mac` | the MAC address isn't known |
| `wake_failed` | the magic packet couldn't be sent |

`code_expired` and `too_many_attempts` end the flow of **Add integration** and **Reconfigure**. Reauthentication shows them in its form.

### Only in the local API

| Status | `code` | When |
|---|---|---|
| 400 | `invalid_request` | malformed JSON, unknown field, wrong type, `null`, empty `agent_id`, or a body that is too long or didn't arrive within 10 seconds. On Windows also `allow_unlock` |
| 403 | `forbidden` | authorization was refused or dismissed, or the caller isn't allowed to configure the service, cancel a countdown or restart the computer |
| 404 | `not_found` | unknown endpoint |
| 404 | `unknown_notification` | there is no such button in a notification that this user got and that can still be answered |
| 405 | `method_not_allowed` | |
| 409 | `blocked` | another program is blocking restart (`POST /v1/restart-into`, Linux only) |
| 422 | `invalid_delay` | the delay is outside 5–600 |
| 422 | `invalid_boot_entry` | `boot_entries` has a new choice for an unknown system or of an unknown boot entry |
| 422 | `no_boot_entry` | the system is unknown, has no chosen boot entry, the chosen entry no longer exists, or UEFI variables can't be read (`POST /v1/restart-into`) |
| 500 | `internal` | anything else, e.g. logind is unavailable or the user has too many open streams |
| 503 | `not_connected` | a button was clicked without a connection to Home Assistant |
