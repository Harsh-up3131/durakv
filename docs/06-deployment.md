# 6. Demo and deployment

## What visitors get

- A terminal-style box for trying commands
- Live stats: operations per second, memory, key count and hit rate
- A **Crash server** button that kills DuraKV and shows the data return

## Gateway

The gateway is a small Go HTTP server that serves the page and passes safe commands to DuraKV.

| Endpoint | Purpose |
|---|---|
| `GET /` | The page |
| `GET /manual` | Every feature, with commands to try |
| `POST /api/command` | Run one allowed command |
| `GET /api/stats` | Current stats; polled every 2 seconds while the tab is visible |
| `POST /api/crash` | Kill and restart DuraKV |
| `GET /health` | 200 when DuraKV answers `PING`, otherwise 503 |

A command is sent as the visitor typed it, and the reply is JSON:

```
{"command": "SET name \"Hello world\""}
{"type": "status", "value": "OK"}
```

- `type` is `status`, `error`, `integer`, `value` or `null`. Spaces separate arguments; use quotes for text with spaces.
- A command that DuraKV or the demo refuses is a normal reply of type `error`. Other problems have their own status code and a message in `error`: 400 for a bad request, 403 for a request from another website, 413 for one that is too long, 429 for too many, and 503 when DuraKV does not answer.
- After a 503, a change may or may not be saved.
- Stats and health are asked from DuraKV at most once a second, however many visitors there are, so they can be a second old.
- Every command uses a new connection to DuraKV, so none is left over from before a crash.

### Page

Plain HTML, CSS and JavaScript, built into the gateway program together with two open-source fonts. It loads nothing from other websites, and follows the light or dark setting of the visitor's device.

- **The console** shows replies as `redis-cli` does. It sends one command at a time, so replies stay in order.
- **The log** shows the visitor's own changes since the page was opened. Its line breaks where the server was killed. It is a simplified picture, not the real file, and says so.
- **The manual** can put a command in the console, but only the visitor can run it. Tests run every console command in it, and check that no command or setting is missing. Its terminal commands are not tested automatically.
- **Around a crash** the page reads the visitor's last 4 keys before and after, and reports whether they are the same.

### Crash button

The gateway starts DuraKV as a child process. `POST /api/crash` sends it `SIGKILL`, starts it again and replies when the data is loaded:

```
{"recovery_ms": 14.263}
```

This is the time from the kill until the new process answers. Starting this way needs no access to Docker and works on any host that runs a container.

- **A second crash within a minute** gets a 429 that says how long to wait. The minute is shared by all visitors.
- **If DuraKV ends by itself,** it is restarted too, after a pause that grows from 0.1 to 5 seconds while it keeps failing. Until it is back, `/health` returns 503.
- **Who answers is checked** by comparing the process ID in `INFO` with the child's. Another server on the same port is never used by mistake.
- **On `SIGTERM` or `Ctrl+C`** the gateway first finishes its requests and then stops DuraKV cleanly.
- **If the gateway itself is killed with `SIGKILL`,** DuraKV keeps running and must be stopped by hand before the next start. In a container this can't happen, because all its processes end together.

### Flags

| Flag | Default | Meaning |
|---|---|---|
| `--addr` | `127.0.0.1:8080` | Where the website listens |
| `--db` | `127.0.0.1:6390` | Where DuraKV listens; keep it local |
| `--dir` | `./demo-data` | Folder for DuraKV's log |
| `--durakv` | next to the gateway | The `durakv` program |
| `--trusted-proxy` | none | Network of the reverse proxy, such as `172.18.0.0/16` |

## Protecting the public demo

| Risk | Protection |
|---|---|
| Direct access to the database | DuraKV listens on `127.0.0.1` inside the container; its port is not published |
| Dangerous commands | Only `SET`, `GET`, `DEL`, `EXISTS`, `TTL` and `EXPIRE` |
| Visitors seeing each other's data | A random session cookie; the gateway adds it as a key prefix |
| Other websites using a visitor's session | Requests from other websites are refused |
| Data piling up | Every `SET` gets an expiry of at most 10 minutes; `EXPIRE` has the same cap |
| Memory exhaustion | `--maxmemory` of 64 MiB, 256-byte keys, 4 KiB values, 10 keys per command |
| Flooding | 5 commands per second for each IP address (20 at once), and 50 for everyone together (100 at once). An IPv6 `/64` network counts as one address. |
| Crash button abuse | One crash per minute, shared by all visitors |
| Script injection | User values are displayed as text, never as HTML. A content security policy also makes the browser refuse other scripts and any HTML made from text. |

The gateway trusts the forwarded client address only when the request comes from Caddy, whose network is set with `--trusted-proxy`. The page tells visitors not to enter personal data.

## Hosting

**Google Cloud e2-micro**, one VM running Docker Compose with two containers:

```
internet ──443──► Caddy (HTTPS) ──► gateway + DuraKV ──► volume on persistent disk
```

The image holds only the two programs, 14 MB in all, with no shell or packages. They don't run as root and can write only to the volume. The files are [Dockerfile](../Dockerfile), [compose.yaml](../deploy/compose.yaml) and [Caddyfile](../deploy/Caddyfile).

- **Only Caddy has public ports.** It gets and renews the HTTPS certificate by itself.
- **The Docker network has a fixed address range,** because the gateway must know whose `X-Forwarded` headers to believe.
- **Memory is limited** to 400 MB for the gateway with DuraKV, and 200 MB for Caddy. With a full store of 64 MiB, DuraKV's container used about 150 MB.

To try it on your own computer (the browser warns about the certificate, which is not a real one):

```
DOMAIN=localhost docker compose -f deploy/compose.yaml up --build
```

To stop it, use the same command with `down` instead of `up --build`; adding `-v` also deletes the data. `deploy/test.sh` starts a separate copy, checks it from outside and removes it again. CI runs it too.

Free tier conditions, checked on 1 January 2027. **Check again before creating anything:** [Google Cloud free tier](https://docs.cloud.google.com/free).

- Machine type `e2-micro`, in `us-west1`, `us-central1` or `us-east1`
- Standard persistent disk, 30 GB or less
- 1 GB of outbound traffic a month
- Billing alert at $1. It warns but does not stop charges.

**Fallback:** [Render's free service](https://render.com/docs/free) sleeps after 15 idle minutes and has no persistent disk. The crash button would still work, since it restarts only the DuraKV process, but data would be lost whenever Render restarts the service.

## First deployment

1. Recheck the free tier, create the VM and set the billing alert.
2. Allow ports 80 and 443 from anywhere, and SSH only from trusted addresses with keys.
3. Install Docker and enable automatic security updates.
4. Point a free subdomain (such as DuckDNS) at the VM.
5. Copy the Compose file and Caddyfile into one folder, with a `.env` file that sets `DOMAIN`. Then run `docker compose up -d`.
6. Run the checks below.

## Releasing

After each merge, GitHub Actions:

1. runs all tests,
2. builds the image for Intel/AMD and ARM processors and publishes it as `ghcr.io/harsh-up3131/durakv`, tagged with the commit,
3. downloads it without an account, and checks it with `deploy/test.sh`,
4. marks it as `latest` if it passed.

The VM only downloads the image, because 1 GB of memory is tight for building Go code. This is done by hand, so nothing goes online without a decision:

```
docker compose pull && docker compose up -d
```

**Rollback:** set `TAG=<commit>` in the `.env` file and run the same command. Remove the line to return to `latest`. If a release changes the log format, the older version may not read the new file. Demo data is temporary, so the volume can be cleared in that case.

To check any published image on your own computer: `TAG=<commit> deploy/test.sh`.

## Checks after each release

- [ ] The page loads over HTTPS and `/health` returns 200
- [ ] `SET` and `GET` work, and a second browser can't see the key
- [ ] The crash button works and the data returns
- [ ] Port 6379 is closed from outside
- [ ] After a VM reboot, the demo comes back by itself

## Operations

- `restart: unless-stopped` restarts containers after crashes and reboots.
- A free uptime monitor checks `/health` and sends an email on failure.
- Docker log rotation prevents logs from filling the disk.
