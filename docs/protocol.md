# Server protocol

How to write a server that the agent can report to. The agent connects out to the server, and the server asks for readings over that connection.

## Connecting

The agent opens a WebSocket to the URL given with `-url`. It must be `wss://`, without credentials, a query or a fragment. The installers use `wss://HOST/api/vm/v1`. Redirects are not followed.

```http
GET /api/vm/v1
Authorization: Bearer <64 hexadecimal characters>
```

With `-access-file` the handshake also carries `CF-Access-Client-Id` and `CF-Access-Client-Secret` for Cloudflare Access.

`vmwatcher keygen` creates the token and prints its digest: the SHA-256 of the 64-character text itself, not of the 32 bytes it encodes. Store only the digest, compare it with the digest of each token you receive, and use it to decide which VM is reporting. Do not trust the hostname in the readings for that. Refuse unknown tokens before accepting the upgrade, for example with `401`.

When a connection fails or closes, the agent retries after 1 to 1.5 seconds. The delay doubles each time up to 40 to 60 seconds, and starts over after a connection that lasted more than a minute.

## Requests

The server sends one text message at a time and waits for the reply, which is one JSON text message.

| Request | Reply | Largest reply |
|---|---|---|
| `latest` | The most recent sample | 64 KiB |
| `host`, `processes`, `services`, `events` | An inspection, collected when asked | 256 KiB |

- Any other message closes the connection.
- The agent also closes it after a minute without a request. It samples every 15 seconds, so ask for `latest` at that pace.
- The agent waits 250 milliseconds after each reply before reading the next request.
- Allow up to 20 seconds for an inspection.
- WebSocket pings are answered at any time, but at most ten per second.

## `latest`

```json
{
  "seq": 1284,
  "at": "2026-01-31T10:00:00Z",
  "data": {
    "hostname": "web01",
    "os": "linux",
    "arch": "amd64",
    "cpuPercent": 12.5,
    "ramKnown": true,
    "ramTotalBytes": 17179869184,
    "ramAvailableBytes": 8589934592,
    "swapKnown": true,
    "swapTotalBytes": 0,
    "swapUsedBytes": 0,
    "volumes": [{ "mount": "/", "totalBytes": 107374182400, "freeBytes": 53687091200 }],
    "warnings": []
  },
  "sentAt": "2026-01-31T10:00:04Z",
  "inspections": ["host", "processes", "services", "events"]
}
```

- `seq` increases with every sample. It starts over at 1 if the VM loses its history, and can repeat earlier numbers if the agent restarts while its history cannot be read. Identify a sample by `seq` and `at` together, and accept a lower `seq` with a newer `at`. The same `seq` and `at` mean there is no new sample yet.
- `at` is when the sample was taken and `sentAt` when it was sent, both by the VM's clock. Compare them with your own clock to find stale readings and clock errors.
- `cpuPercent` is null until the agent has two readings to compare.
- Ignore the RAM or swap numbers when `ramKnown` or `swapKnown` is false.
- `os` is `linux`, `windows` or `darwin`. Windows also sends `commitTotalBytes` and `commitLimitBytes` when available.
- `volumes` holds up to 32 of the fullest volumes. It and `warnings` can be null. A warning says so when the VM cannot save its history.
- `inspections` lists what this agent supports. Send only those.

## Inspections

Every inspection has `kind`, `at` and `total`, plus one field named after its kind. If it fails, `error` holds an explanation to show and that field is absent. An empty list of processes or services is also absent, with a `total` of 0. `total` counts what was found, before the lists were shortened to fit. For events it counts entries after similar ones are merged. It is always 0 for `host`.

```json
{ "kind": "services", "at": "2026-01-31T10:00:00Z", "total": 1, "services": [{ "name": "ssh.service", "state": "active" }] }
```

| Field | Contents |
|---|---|
| `host` | `osName`, `kernel`, `cpus`, `bootAt`, `load`, `rebootRequired`, `addresses`. `bootAt` and `load` are null when unknown, and `load` always is on Windows |
| `processes` | Up to 300, busiest first: `pid`, `name`, `rssBytes`, `rssUnavailable`, `cpuPercent` (share of the whole machine, or null) |
| `services` | Up to 1,000, failed first: `name`, `state`, `subState`, `unitFileState`, `displayName` |
| `events` | `incidents` (up to 100, last seven days), `logs` (up to 200, last 24 hours) and `notes` about anything that could not be read |

Each event has `at`, `count`, `kind`, `severity`, `source` and `message`. Similar entries are merged: `count` says how many, and `firstAt` is the oldest. `severity` is `critical`, `error`, `warning` or `info`. `kind` is `oom`, `crash`, `service`, `disk`, `hardware`, `power`, `boot` or `log`.

Everything in a reply comes from the VM. Validate it, and escape it before showing it on a page.
