# Home Assistant protocol v1

The contract between the service on the computer (the *agent*) and the Home Assistant integration. The local API for desktop programs and the terminal is in [api.md](api.md).

The agent opens one WebSocket to Home Assistant and keeps it open. Home Assistant never connects to the computer, so the computer needs no open port, firewall rule or certificate. Wake-on-LAN is the only thing outside this connection: Home Assistant sends the magic packet itself.

Nothing here needs a desktop, a logged-in user or a network card that can be woken.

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
- An unknown error code is shown with its `message`. That text comes from the other side, so both sides cut it to 200 characters, remove line breaks and show it as plain text.

## Pairing

1. In Home Assistant the user adds the integration, which shows a code.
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

**Key.** 32 random bytes in base64url without padding. It isn't a Home Assistant token: it only allows reporting the state of one computer and receiving commands for it. Home Assistant stores the SHA-256 hash of its text in the config entry. The agent stores the key in its configuration file with mode 0600 and never logs it or returns it from the local API.

**`agent_id`** tells whether a computer is already known, also after its MAC address or host name has changed or the agent has been reinstalled. It is the lowercase hex HMAC-SHA256 with the 16 bytes of `/etc/machine-id` as the key and `ha-computer-link` as the message, because the machine ID itself shouldn't leave the computer. For Home Assistant it is an opaque string and the unique ID of the config entry. A clone of the disk has the same one, so it needs its own `/etc/machine-id` and a restart of the service before it is paired.

The agent stores the `agent_id` next to the key. If it is different when the service starts, the configuration comes from another computer: the agent deletes the address and the key without connecting and is not paired. Otherwise a clone would push the original out and, when paired, unpair it with its `bye`.

Home Assistant checks the request in this order. Only step 3 counts as a wrong code, and only success uses the code up.

1. `Content-Type: application/json`, a body of at most 4 KiB with the fields above, `agent_id` and `hostname` of 1–64 characters, otherwise `400 invalid_request`.
2. A common version, otherwise `400 agent_outdated` or `400 integration_outdated`.
3. The code, otherwise `403 invalid_code`.
4. The computer has no other entry, otherwise `409 already_paired` (see the table).

| Code from | `agent_id` | Result |
|---|---|---|
| **Add integration** | unknown | new entry titled with the host name |
| **Add integration** | of an entry | that entry gets the new key, no second entry is created |
| **Reconfigure** or reauthentication of an entry | of the same entry | the entry gets the new key |
| **Reconfigure** or reauthentication of an entry | unknown | the entry gets the new key and `agent_id`: the system was reinstalled or the computer replaced |
| **Reconfigure** or reauthentication of an entry | of another entry | `already_paired` |

**When the key becomes valid**

- *Existing entry.* Before answering `200` Home Assistant writes the new hash and the `agent_id` to the entry and closes the connection that used the old key with `1001`. An entry has one key, so the old one no longer works. The config flow only shows the result. Any other open reauthentication of that entry ends at once.
- *New entry.* It is created by the last step of the config flow, usually a moment after the `200`. Until then connecting with the key returns `not_ready`. If the browser doesn't run that step within 10 seconds, e.g. because the phone with the code has gone to sleep, the integration runs it itself. It must take effect only once, even if both run it at the same moment. If the flow is removed before, the key is dropped.

**Reconfigure** and reauthentication don't depend on the browser either: 10 seconds after their code was used, expired or became invalid, the integration runs the next step itself. **Add integration** whose code expired or became invalid stays open instead, so that a browser whose connection survived can still show the reason.

A browser that was offline meanwhile may not show the result once it is back, even after a successful pairing. If its connection to Home Assistant survived, the page shows "Invalid flow specified" when the integration has already finished the flow. If the page had to reconnect, it keeps showing the old code, also in **Add integration**. The integration can't change that.

While a pairing request is running, the agent keeps an open connection but doesn't open a new one, so that it doesn't use a key that has just been replaced.

**Pairing a computer that is already paired** replaces the old address and key only when the new key has been saved. The agent then sends `bye` with `unpaired` on the old connection, which matters if it leads to another Home Assistant.

**Disconnecting on the computer** deletes the address and the key, also when Home Assistant can't be reached, and then sends `bye` with `unpaired` on the open connection.

## Connecting

Home Assistant checks in this order, then opens the WebSocket:

1. The key, otherwise `401 invalid_key`.
2. The entry is loaded, otherwise `503 not_ready`. This includes an entry disabled by the user and a new computer whose config flow hasn't finished yet.
3. A common version, otherwise `400 agent_outdated` or `400 integration_outdated`.
4. The request is a WebSocket handshake, otherwise `400 websocket_blocked`: a proxy removed the `Upgrade` header.

Right after that both sides speak without waiting for each other: Home Assistant sends `hello`, the agent sends `status`. The agent counts as connected after `hello`, for Home Assistant the computer is connected after the first `status`. A side that doesn't get this message within 10 seconds closes the connection with `protocol_error`.

**Second connection with the same key.** The new one wins and the old one is closed with `replaced`. An agent never has two connections, so one that sees `replaced` knows that something else uses its key, e.g. a clone of the disk.

**Retrying.** The first attempt after the start, pairing or waking up is immediate. After that the agent waits a random time between half of and the whole of 1, 2, 4, 8, 16, 30, 30… seconds, but at least 1. A connection that lasted 30 seconds starts the series again. After an error marked *slow* in the [list](#error-codes) and after any `401` it waits 4–6 minutes instead: only the user can fix it, and frequent `401` responses may get the computer blocked by a proxy.

**Liveness.** Both sides send a WebSocket ping every 15 seconds and drop the connection when the pong doesn't come within 7.5–10 seconds, so a dead connection is noticed after at most 25 seconds.

**Closing.** `1001` when Home Assistant stops, the entry gets a new key, or it is reloaded, disabled or removed: the agent retries and learns the reason from the answer. `4000` is `replaced`, `4001` is `protocol_error`. Any other code means a retry.

## Messages

Every message is one JSON object in a text frame, at most 32 KiB, with a string `type`. Timestamps are RFC 3339 in UTC. Invalid JSON, a binary frame, or a known type with a missing or wrong field closes the connection with `protocol_error`.

### `hello` (from Home Assistant)

```json
{
  "type": "hello",
  "version": "0.2.0",
  "device_path": "/config/devices/device/0123456789abcdef0123456789abcdef"
}
```

- `version`: of the integration.
- `device_path`: the page of the computer in Home Assistant, or `null`. A click on the tray icon opens it.

The agent appends `device_path` to the address entered by the user. It accepts only a path that matches `^(/[A-Za-z0-9_-]+)+$` and has at most 256 characters, and treats anything else as `null`. So `//host`, `\`, a scheme, `@`, `..`, `%`, a query and a fragment are all rejected, and the path can't lead to another server.

### `status` (from the agent)

```json
{
  "type": "status",
  "time": "2026-12-22T20:15:12.345Z",
  "version": "0.2.0",
  "hostname": "my-pc",
  "shutdown": { "at": "2026-12-22T20:15:30Z" },
  "locked": false,
  "mac": "aa:bb:cc:dd:ee:ff"
}
```

Always the complete state, sent right after connecting and whenever a field other than `time` changes. Changes of the host name and the network may take up to 15 seconds, and so may a logout that leaves a process running and isn't followed by a login screen, because logind doesn't announce it. When logind doesn't answer right after connecting, the agent has no state to send, so Home Assistant closes the connection after 10 seconds with `protocol_error` and the agent connects again.

- `time`: the computer's clock when the message was sent.
- `version`: of the agent.
- `shutdown`: `null` when nothing is scheduled. Covers every power-off scheduled in logind, also one scheduled outside the agent (`shutdown +5`). Scheduled reboots are not reported.
- `locked`: whether the screen is locked. It covers the graphical sessions of users on this computer, also those in the background after switching users, but no remote ones:
  - `true`: there is at least one and all of them are locked.
  - `false`: at least one isn't locked, so `lock` has something to do.
  - `null`: there is none, e.g. nobody is logged in, the login screen is shown, or only text terminals and remote sessions are open. A missing field, from an agent older than 0.4.0, means the same.
- `mac`: six lowercase bytes separated by colons, of the interface that the connection uses. An interface without such an address, e.g. a VPN tunnel, is replaced by the one with the default route. `null` when there is none.

Home Assistant stores the last `mac` that wasn't `null` in the entry and uses it for Wake-on-LAN. Without one, waking fails with `no_mac` and everything else works.

**Clocks.** Home Assistant only looks at whether `shutdown` is `null`, not at the time in it. So nothing depends on equal clocks, except the validity of the certificate.

### `command` (from Home Assistant)

```json
{ "type": "command", "id": 7, "action": "shutdown" }
```

`id` is a positive integer, unique within the connection. Home Assistant sends no command before the first `status`.

- `shutdown`: schedules a power-off after the delay set on the computer. An earlier or equally early pending power-off stays, so repeating the command never extends the countdown. A scheduled reboot is replaced.
- `cancel_shutdown`: cancels the pending power-off, also one scheduled outside the agent. Succeeds when nothing is pending. A scheduled reboot is left alone.
- `lock`: locks every session covered by `locked` that isn't locked yet. Succeeds when all of them already are. It is `ok` only after the desktop has confirmed the lock by setting `LockedHint` in logind, for which it has 5 seconds. There is no action that unlocks, and there won't be one.

The countdown belongs to logind: a lost connection, a restart of the agent or unpairing doesn't stop it.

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

The agent carries out commands one at a time in the order they came, keeps answering pings meanwhile, and answers each one within 8 seconds of receiving it. If logind doesn't respond in time, the answer is `internal`, and a command that has waited that long for the previous one is not carried out. When a command changed the state, **the new `status` is sent before the `result`**, so Home Assistant is up to date when its action finishes.

### `bye` (from the agent)

```json
{ "type": "bye", "reason": "shutdown" }
```

The last message before the agent closes the connection with `1000`. Home Assistant ignores anything after it, and also the `bye` itself when the entry has another key by now.

| `reason` | When | Home Assistant |
|---|---|---|
| `shutdown` | the computer is powering off or rebooting | disconnected at once |
| `sleep` | the computer is going to sleep | disconnected at once |
| `unpaired` | disconnected or paired elsewhere by the user | disconnected at once; the key is deleted and reauthentication starts |

When only the service stops, e.g. for an update, it closes the connection with `1001` and no `bye`.

## No late commands

- Home Assistant never queues a command. Without a connection it fails at once with `not_connected`.
- Home Assistant waits 10 seconds for a `result`, then fails with `no_response`. Losing the connection does the same immediately. The computer may have received the command, so the text must not claim that nothing happened. The next `status` shows the truth.
- After a lost connection nothing is repeated.
- **Sleep.** The agent holds a logind delay inhibitor for `sleep`. On `PrepareForSleep(true)` it sends `bye`, closes the connection and releases the inhibitor within 2 seconds. On `PrepareForSleep(false)` it opens a new connection.
- **Sleep or a freeze without that signal.** Before every command and every ping of its own the agent drops the connection and opens a new one, without carrying out the command, when either is true:
  - `CLOCK_BOOTTIME` − `CLOCK_MONOTONIC` has grown by more than a second since connecting: the computer has slept.
  - More than 25 seconds by `CLOCK_BOOTTIME` have passed since the last answered ping was sent, or since the connection opened if none has been answered yet: the service was frozen. The time of reading the pong doesn't count, because it may have waited in the buffer.
- The agent closes the old connection before it opens another and carries out nothing more from the old one.

A command can therefore be at most about 25 seconds late, after a short network failure or freeze. The only exception is a paused virtual machine whose clock stops too: it can't notice the pause.

## Home Assistant

One config entry is one computer. Removing it invalidates the key.

| State | From | To |
|---|---|---|
| unknown | the entry is set up | the first `status`, or 60 seconds |
| connected | the first `status` | see below |
| disconnected | no connection for 60 seconds after the setup; `bye`; a missing pong; 10 seconds after any other loss | the first `status` of a new connection |

The 10 seconds keep the last state through a short interruption, such as an update of the agent. The entities show that last state, but there is no connection, so actions behave as without one.

| Entity | State | Action |
|---|---|---|
| Sensor **State** | see below | – |
| Switch, named after the computer | on when connected with no pending shutdown, also when locked, or while starting. Otherwise off when disconnected or during a countdown, unknown before that | **On:** `cancel_shutdown`; a magic packet when there is no connection or no `result` comes. **Off:** `shutdown`, so an error when there is no connection |
| Button **Power button** | – | connected: `shutdown`, nothing during a countdown. No connection: a magic packet. A press during an unfinished one is ignored |
| Button **Cancel shutdown** | available only during a countdown | `cancel_shutdown` |
| Button **Lock** | available only when connected and `locked` is `false` | `lock` |

All but **Cancel shutdown** and **Lock** are always available. The magic packet goes to the broadcast address from the options of the entry, or to `255.255.255.255`.

**State** has one of these values, the first that applies. Until one does, after the entry has been set up, it is unknown.

| Value | When |
|---|---|
| `shutting_down` | connected, during a countdown |
| `locked` | connected, `locked` is `true` |
| `on` | connected |
| `starting` | no connection, while starting |
| `asleep` | disconnected by a `bye` with `sleep`, until the next `status` or `starting`. Not stored, so after a restart of Home Assistant it is `off` |
| `off` | disconnected |

More values may be added later.

**Starting.** After a magic packet has been sent, by the switch or the power button, the switch is on without a connection for the **Computer startup time** from the options of the entry: 0–600 seconds, 60 by default, 0 turns this off. The first `status` or a `bye` ends it at once, and another magic packet starts it again. Turning the switch off is still an error. Reloading the entry or restarting Home Assistant ends it too.

An entry without a key (after `unpaired`) is set up like that of a computer that is off, so waking still works, and asks for reauthentication. Reauthentication first shows a form and creates a code only after the user has opened and submitted it. When that code expires or becomes invalid, it returns to the form instead of aborting: the end of the flow would also remove the request from the user's sight.

The integration has to take care of these, all true for Home Assistant 2026.10:

- **Register both views from the config flow too.** Before the first entry exists Home Assistant doesn't run the integration's `async_setup`.
- **Set up the integration before showing the code.** Otherwise adding the first entry does it in the request of the browser, and Home Assistant doesn't repeat a setup that was cancelled together with that request.
- **Return `401` and `403` as a response.** Raising `HTTPUnauthorized` counts as a failed login: it notifies the user, and with `login_attempts_threshold` set Home Assistant blocks the address of the computer.
- **Show the code in a progress step.** Its last step runs only when the browser or the integration calls `async_configure` for the flow, so the agent may connect before the entry exists.
- **Don't reload the entry** when the key, the `agent_id` or the `mac` is written. A reload aborts its open reauthentication.
- **Start reauthentication again when a Reconfigure flow ends** and the entry still has no key. Home Assistant ignores the request while another such flow of the entry is open.
- **Clean up in `finally`.** Home Assistant cancels the handler of a WebSocket when the connection breaks.
- **Don't wait for the old connection** when replacing it: closing a dead one takes seconds.
- `WebSocketResponse(heartbeat=15)` is the whole liveness check. A missing pong leaves a `TimeoutError` in `exception()`.
- Close the connections when Home Assistant stops.

## The agent

- **WebSocket library:** `github.com/coder/websocket` v1.8.15. It is the last version that builds with Go 1.24 of Debian 13, v1.8.16 and later need Go 1.26.
- **Build with cgo.** Without it Go doesn't resolve `.local` names through Avahi, and `homeassistant.local` is the default address of Home Assistant.
- Go reads the system's CA list once per process, so a newly added CA works after a restart of the service.
- `PrepareForShutdown(true)` from logind, or a stop of the service while `PreparingForShutdown` is true, sends `bye` with `shutdown`. The unit needs `After=network.target`, so that the network is still up then. After `PrepareForShutdown(false)` the agent connects again.
- The state of the sessions comes from logind, whose signals about new, changed and removed sessions make the agent check it again at once. A session counts when it has a seat, isn't remote or closing, its type is `x11`, `wayland` or `mir`, and logind says that it can be locked (`CanLock`), which leaves out the login screen.
- Locking needs a desktop that locks on the `Lock` signal of logind and sets `LockedHint`, e.g. KDE Plasma or GNOME. With others `lock` ends with `lock_unconfirmed` or `locked` stays `false`.
- No failure of the connection stops the service or affects the local API.

## Security

- With `http://` anyone who can read the traffic can take over the code or the key, and anyone who can change it can shut down or lock the computer. The settings window warns about it before pairing and as long as such an address is used.
- Whoever has the key can pretend to be the computer, but can't log in to Home Assistant.
- Anyone who can reach Home Assistant can use up the five attempts while a code is shown. That only means asking for a new code.
- logind has one polkit action for locking and unlocking, `org.freedesktop.login1.lock-sessions`, so the service account is allowed to do both. The agent contains no code that unlocks.
- The address changes only by pairing again, so the key is never sent to a server that didn't issue it.

## Error codes

The only list, also for the local API. `home_assistant.error` there has the codes of the first table.

### Pairing and connection

HA is Home Assistant with the HTTP status or close code. The agent recognizes the other errors itself. A response with `error.code` in the body takes precedence over the rules in this table.

| `code` | From | Retry | Meaning |
|---|---|---|---|
| `invalid_url` | agent | – | the address isn't `http://` or `https://` with a host, or has a user name, a query or a fragment |
| `invalid_code` | agent, HA 403 | – | not 8 digits, or a wrong, used or expired code |
| `already_paired` | HA 409 | – | the code belongs to the entry of another computer, and this one has its own |
| `invalid_request` | HA 400 | – | malformed pairing request |
| `invalid_key` | HA 401 | slow | the computer was removed from Home Assistant or paired again: pair it once more |
| `not_ready` | HA 503 | normal | the integration is starting, pairing isn't finished in Home Assistant yet, or the computer is disabled there |
| `agent_outdated` | HA 400 | slow | update the program on the computer |
| `integration_outdated` | HA 400 | slow | update the integration in Home Assistant |
| `websocket_blocked` | HA 400 | normal | a proxy in front of Home Assistant doesn't pass WebSocket connections |
| `replaced` | HA 4000 | slow | another computer uses the same key, usually a clone of the disk: give one of them a new `/etc/machine-id`, restart its service and pair it |
| `protocol_error` | either side, 4001 | normal | an invalid message, or none within 10 seconds |
| `connection_lost` | agent | normal | an open connection ended for any other reason |
| `cannot_resolve` | agent | normal | the host name is unknown |
| `cannot_connect` | agent | normal | nothing answers, or a proxy answers 502, 503 or 504 |
| `certificate_untrusted` | agent | normal | self-signed or from an unknown CA. After adding the CA to the system, restart the service |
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
| `blocked` | another program is blocking shutdown, e.g. a running system update |
| `no_session` | `locked` is `null`: there is nothing to lock |
| `lock_unconfirmed` | the desktop didn't confirm the lock within 5 seconds. The screen may be locked or not, so the text must not claim either |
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
| 400 | `invalid_request` | malformed JSON, unknown field, wrong type, `null` |
| 403 | `forbidden` | the administrator authorization was refused or dismissed |
| 404 | `not_found` | unknown endpoint |
| 405 | `method_not_allowed` | |
| 422 | `invalid_delay` | the delay is outside 5–600 |
| 500 | `internal` | anything else, e.g. logind is unavailable |
