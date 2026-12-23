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
| `GET /v1/settings` | everyone |
| `PATCH /v1/settings` | administrator |
| `POST /v1/pairing` | administrator |
| `DELETE /v1/pairing` | administrator |

**administrator**: the service identifies the calling process by the peer credentials of the socket. Root and the service's own uid are allowed without asking and without polkit. The service still needs polkit on every computer, because logind asks it whether the service may power off and lock the screen.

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
  "version": "0.2.0",
  "hostname": "my-pc",
  "shutdown": { "at": "2026-12-22T20:15:30Z" },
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

- `shutdown`: `null` when nothing is scheduled. Covers every power-off scheduled in logind, also one scheduled outside the service (`shutdown +5`). Scheduled reboots are not reported.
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
data: {"version":"0.2.0","hostname":"my-pc","shutdown":null, ...}

```

A comment line (`: keepalive`) is sent every 15 seconds. Clients that receive nothing for 45 seconds reconnect.

### `DELETE /v1/shutdown`

Cancels the pending power-off. `204`, also when nothing was pending. A scheduled reboot is left alone.

There is no endpoint that schedules a power-off or locks the screen: only Home Assistant does that through the service.

### `GET /v1/settings`

`200`

```json
{ "shutdown_delay_seconds": 15 }
```

### `PATCH /v1/settings`

Takes any subset of the fields above and returns `200` with the complete settings. Omitted fields keep their value.

- `shutdown_delay_seconds`: integer, 5–600, otherwise `422 invalid_delay`. Applies to the next shutdown, not to a pending one.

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

Deletes the address and the key, then tells Home Assistant if it is connected. `204`, also when the computer wasn't paired. A pending shutdown stays.
