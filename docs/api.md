# API v1

The contract between `ha-pc-agentd` and its clients: Home Assistant (network) and desktop GUIs (local socket).

## Transports

| | Network | Local |
|---|---|---|
| Address | TCP port `8127` | Unix socket `/run/ha-pc-agent/agent.sock` |
| Protocol | HTTP, or HTTPS when enabled in the settings (same port, never both) | HTTP |
| Authentication | `Authorization: Bearer <token>` | peer credentials of the socket + polkit |

Endpoints that are not available on a transport return `404` there.

| Endpoint | Network | Local |
|---|---|---|
| `GET /v1/ping` | no token | yes |
| `GET /v1/status` | token | yes |
| `POST /v1/shutdown` | token | – |
| `DELETE /v1/shutdown` | token | yes |
| `GET /v1/events` | – | yes |
| `GET /v1/settings` | – | yes |
| `PATCH /v1/settings` | – | administrator |
| `POST /v1/token` | – | administrator |

**token**: a missing or wrong token, or no token created yet, returns `401 unauthorized` with `WWW-Authenticate: Bearer`.

**administrator**: the daemon asks polkit whether the calling process may perform `io.github.mmacierzanka.ha-pc-agent.configure`. The request stays open while the user types the password, so clients must not time out before 5 minutes. A refused or dismissed prompt returns `403 forbidden`. Root and the daemon's own uid are allowed without asking.

## Conventions

- Bodies are JSON in UTF-8. Timestamps are RFC 3339 in UTC, e.g. `2026-12-22T20:15:30Z`.
- Clients ignore response fields they don't know. New fields may appear in v1, existing ones don't change meaning.
- Errors use the HTTP status and one body shape. `code` is stable and meant for programs, `message` is English text for logs:

```json
{ "error": { "code": "unauthorized", "message": "Missing or invalid token" } }
```

| Status | `code` | When |
|---|---|---|
| 400 | `invalid_request` | malformed JSON, unknown field, wrong type, `null` |
| 401 | `unauthorized` | see **token** |
| 403 | `forbidden` | see **administrator** |
| 404 | `not_found` | unknown endpoint, or not available on this transport |
| 405 | `method_not_allowed` | |
| 409 | `blocked` | another program is blocking shutdown |
| 422 | see `PATCH /v1/settings` | a value was rejected |
| 500 | `internal` | anything else, e.g. logind is unavailable |

## Endpoints

### `GET /v1/ping`

`200`. Tells that the agent is running, nothing more.

```json
{ "status": "ok" }
```

### `GET /v1/status`

`200`

```json
{
  "version": "0.1.0",
  "hostname": "my-pc",
  "shutdown": { "at": "2026-12-22T20:15:30Z" },
  "network": {
    "interface": "eth0",
    "mac": "aa:bb:cc:dd:ee:ff",
    "type": "ethernet",
    "wake_on_lan": "enabled"
  },
  "listener": { "port": 8127, "https": false, "error": null },
  "token": { "configured": true, "created_at": "2026-12-22T18:00:00Z" },
  "last_contact": "2026-12-22T20:15:12Z"
}
```

- `shutdown`: `null` when nothing is scheduled. Covers every power-off scheduled in logind, also one scheduled outside the agent (`shutdown +5`). Scheduled reboots are not reported.
- `network`: the interface that Home Assistant reaches. For a network request it is the one that owns the connection's local address. For a local request it is the one used by the last authenticated network request, or the one with the default route. Interfaces without a hardware address, such as VPN tunnels, are replaced by the one with the default route. `null` when there is none.
  - `type`: `ethernet`, `wifi` or `other`.
  - `wake_on_lan`: `enabled`, `disabled` or `unknown`. Describes the network card only, not the firmware settings.
- `listener.error`: `null`, or `{ "code", "message" }` when the network port is closed. Codes: the certificate codes from `PATCH /v1/settings` and `listen_failed`.
- `token.created_at`: `null` when no token is configured.
- `last_contact`: the last authenticated network request, `null` if there was none since the daemon started.

### `POST /v1/shutdown`

Schedules a power-off after `shutdown_delay_seconds`. No body.

- `202` when scheduled, `200` when an earlier or equally early power-off was already pending. The earlier time always wins, so repeating the request never extends the countdown. A scheduled reboot is replaced.
- `409 blocked` when a program holds a block inhibitor for shutdown, e.g. a running system update.

```json
{ "at": "2026-12-22T20:15:30Z" }
```

### `DELETE /v1/shutdown`

Cancels the pending power-off. `204`, also when nothing was pending. A scheduled reboot is left alone.

### `GET /v1/events`

`200`, `text/event-stream`. Sends one event type, `status`, whose data is the same object as `GET /v1/status` on a single line. The first event comes right after connecting, the next ones whenever any field changes. Changes of the host name and the network may take up to 15 seconds to appear.

```
event: status
data: {"version":"0.1.0","hostname":"my-pc","shutdown":null, ...}

```

A comment line (`: keepalive`) is sent every 15 seconds. Clients that receive nothing for 45 seconds reconnect.

### `GET /v1/settings`

`200`

```json
{
  "shutdown_delay_seconds": 15,
  "https": { "enabled": false, "cert_file": "", "key_file": "" }
}
```

### `PATCH /v1/settings`

Takes any subset of the fields above and returns `200` with the complete settings. Omitted fields keep their value. Either all changes are saved or none. The certificate is checked only when the request contains `https`, so a broken one doesn't block changing the delay.

- `shutdown_delay_seconds`: integer, 5–600. Applies to the next shutdown, not to a pending one.
- `https.cert_file`, `https.key_file`: absolute paths to PEM files readable by the `ha-pc-agent` account. The certificate file may contain the chain.

A change of `https` takes effect right after the response, without a restart. A certificate renewed under the same path is picked up automatically. The daemon never falls back to plain HTTP: with a broken certificate the network port stays closed and `listener.error` says why.

`422` codes:

| `code` | When |
|---|---|
| `invalid_delay` | delay outside 5–600 |
| `certificate_missing` | HTTPS enabled without both paths, or a path is not absolute |
| `certificate_unreadable` | the certificate file can't be read |
| `key_unreadable` | the key file can't be read |
| `certificate_invalid` | not a valid PEM certificate or key |
| `key_mismatch` | the key doesn't belong to the certificate |
| `certificate_expired` | the certificate is expired or not valid yet |

### `POST /v1/token`

Creates a new token and invalidates the previous one immediately. No body. `201`:

```json
{ "token": "pX3v...43 characters...", "created_at": "2026-12-22T18:00:00Z" }
```

This is the only time the token is shown; the daemon stores its SHA-256 hash.
