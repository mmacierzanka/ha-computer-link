# Local API v1

The contract between the service `ha-computer-linkd` and programs on the same computer: desktop GUIs and the terminal. The connection to Home Assistant is described in [protocol.md](protocol.md).

Everything the service can do is available here, so a computer without a desktop is set up by root with `curl`.

## Transport

HTTP over the Unix socket `/run/ha-computer-link/agent.sock`, open to every local user. The service has no network port.

| Endpoint | Access |
|---|---|
| `GET /v1/ping` | everyone |
| `GET /v1/status` | everyone |
| `GET /v1/events` | everyone |
| `DELETE /v1/shutdown` | everyone |
| `GET /v1/notifications` | everyone, but each user gets only their own |
| `POST /v1/notifications/action` | a user who got the notification |
| `GET /v1/settings` | everyone |
| `PATCH /v1/settings` | administrator |
| `POST /v1/pairing` | administrator |
| `DELETE /v1/pairing` | administrator |

The service identifies the calling process and its user by the peer credentials of the socket.

**administrator**: root and the service's own uid are allowed without asking and without polkit. The service still needs polkit on every computer, because logind asks it whether the service may power off, restart, and lock and unlock the screen.

For other callers it asks polkit whether the process may perform `io.github.mmacierzanka.ha-computer-link.configure`. The request stays open while the user types the password, so clients must not time out before 5 minutes. A refused or dismissed prompt returns `403 forbidden`.

## Conventions

- Bodies are JSON in UTF-8. Timestamps are RFC 3339 in UTC, e.g. `2026-12-22T20:15:30Z`.
- Clients ignore response fields they don't know. New fields may appear in v1, existing ones don't change meaning.
- Errors use the HTTP status and one body shape. `code` is stable and meant for programs, `message` is English text for logs. All codes are in [one list](protocol.md#error-codes).

```json
{ "error": { "code": "forbidden", "message": "Administrator authorization was refused" } }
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
  "version": "0.5.0",
  "hostname": "my-pc",
  "shutdown": { "at": "2026-12-22T20:15:30Z", "type": "poweroff" },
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

- `shutdown`: `null` when nothing is scheduled. Covers every power-off and restart scheduled in logind, also one scheduled outside the service (`shutdown +5`, `shutdown -r +5`). A scheduled halt (`shutdown -H`) is not reported.
  - `type`: `poweroff` or `reboot`. A missing or unknown type means `poweroff`.
- `network`: the interface that the connection to Home Assistant uses, or without a connection the one with the default route. An interface without a 6-byte hardware address, such as a VPN tunnel, is replaced by the one with the default route. `null` when there is none.
  - `type`: `ethernet`, `wifi` or `other`.
  - `wake_on_lan`: `enabled`, `disabled` or `unknown`. Describes the network card only, not the firmware settings.
- `home_assistant`:

| `state` | Meaning | `error` |
|---|---|---|
| `not_paired` | no address and key; `since`, `url` and `page_url` are `null` | `null` |
| `connecting` | paired, but not connected. The service keeps trying | why the last connection or attempt failed, `null` before the first one has finished and after the service closed the connection itself, e.g. for sleep |
| `connected` | `hello` has been received | `null` |

- `since`: when the current `state` began, or when the service started.
- `url`: the address entered by the user, without trailing slashes. An `http://` address is not encrypted, and a GUI must warn about it.
- `page_url`: what a click on the tray icon opens. The page of the computer in Home Assistant, or `url` until it is known. It stays while the connection is down and is forgotten by a new pairing. The service has [checked](protocol.md#hello-from-home-assistant) that it leads to the server in `url`. When it is `null`, the click opens the settings.
- `error`: `{ "code", "message" }` with a code of [pairing and connection](protocol.md#pairing-and-connection). `message` may come from the server, so a GUI shows it as plain text.

### `GET /v1/events`

`200`, `text/event-stream`. Sends one event type, `status`, whose data is the same object as `GET /v1/status` on a single line. The first event comes right after connecting, the next ones whenever any field changes. Changes of the host name and the network may take up to 15 seconds to appear.

```
event: status
data: {"version":"0.5.0","hostname":"my-pc","shutdown":null, ...}

```

A comment line (`: keepalive`) is sent every 15 seconds. Clients that receive nothing for 45 seconds reconnect.

### `DELETE /v1/shutdown`

Cancels the pending power-off or restart. `204`, also when nothing was pending. A scheduled halt is left alone.

There is no endpoint that schedules a power-off or a restart, locks or unlocks the screen, or sends a notification: only Home Assistant does that through the service.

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

`unlocked` goes to every stream of the user whose session Home Assistant has just [unlocked](protocol.md#command-from-home-assistant), so that the desktop can tell about it. There is no answer to it, and a stream opened later doesn't get it.

A program keeps a notification until the user closes it or `clear` comes, also when the stream breaks, and removes its notifications when it quits, because nobody would handle their buttons any more. Closing one isn't reported.

### `POST /v1/notifications/action`

Reports a click on a button.

```json
{ "id": "5f0c6f1e9b7d4a52a1c3e8d07b46f295", "action": "OPEN_DOOR" }
```

`204` when it has been sent to Home Assistant. The notification can't be answered again after that. Home Assistant ignores the answer if it has been restarted since the notification. Otherwise the program tells the user that Home Assistant didn't get the answer:

- `404 unknown_notification`: this user got no such notification, it has no such button, or it can't be answered any more: it was already answered or removed, the service has been restarted since, or 100 newer ones have come.
- `503 not_connected`: there is no connection to Home Assistant. The click isn't kept for later, but the notification can still be answered.

### `GET /v1/settings`

`200`

```json
{ "shutdown_delay_seconds": 15, "allow_unlock": false }
```

### `PATCH /v1/settings`

Takes any subset of the fields above and returns `200` with the complete settings. Omitted fields keep their value.

- `shutdown_delay_seconds`: integer, 5–600, otherwise `422 invalid_delay`. Applies to the next shutdown or restart, not to a pending one.
- `allow_unlock`: boolean, `false` by default. Whether Home Assistant may unlock the screen, which lets whoever controls it into the session [without the password](protocol.md#security). While the computer is paired over `http://` it can be changed, but has no effect. It stays when the computer is paired again.

### `POST /v1/pairing`

Pairs the computer with Home Assistant, or pairs it again. The code comes from Home Assistant.

```json
{ "url": "https://ha.example.com", "code": "1234-5678" }
```

- `url`: `http://` or `https://`, a host, optionally a port and a path. No user name, query or fragment. White space around it and trailing slashes are removed.
- `code`: 8 digits, with spaces and hyphens anywhere.

`204` when Home Assistant has issued a key and it is saved. The connection opens right after that, and its result appears in `home_assistant`. When the request fails, an existing pairing usually stays as it was. Only when the answer of Home Assistant got lost, the old key may already be invalid, and `home_assistant` then shows `invalid_key`.

A rejected value returns `422` with `invalid_url` or `invalid_code`, no matter who rejected it. Any other failure to pair returns `502` with its code of [pairing and connection](protocol.md#pairing-and-connection). After the authorization the answer comes within 15 seconds. Simultaneous requests are handled one after another, and the 15 seconds of each start with its turn. A request whose client disconnects before its turn is dropped.

From a terminal:

```sh
sudo curl --unix-socket /run/ha-computer-link/agent.sock http://localhost/v1/pairing \
  -d '{"url": "https://ha.example.com", "code": "1234-5678"}'
```

### `DELETE /v1/pairing`

Deletes the address and the key, then tells Home Assistant if it is connected. `204`, also when the computer wasn't paired. A pending shutdown or restart stays.
