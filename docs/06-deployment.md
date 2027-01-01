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
| `--trusted-proxy` | none | Network of the reverse proxy, such as `172.18.0.0/16`. Several are separated by commas. Also `TRUSTED_PROXY` in the environment. |
| `--client-header` | `X-Forwarded-For` | Where that proxy puts the visitor's address. Also `CLIENT_HEADER`. |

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

The gateway trusts the forwarded client address only when the request comes from the proxy, whose network is set with `--trusted-proxy`. The page tells visitors not to enter personal data.

## Hosting

**[Render's free plan](https://render.com/docs/free)**, which runs our published image and provides HTTPS and an address:

```
internet ──443──► Render (HTTPS) ──► gateway + DuraKV
```

Conditions, checked on 1 January 2027:

- **It can't cost anything without a payment card.** When the free hours or traffic of a month run out, Render suspends the service until the next month. With a card it may charge instead, so **don't add one.**
- **It sleeps after 15 minutes without visitors.** The next visitor waits about a minute.
- **There is no permanent disk.** The crash button still works, because only the DuraKV process ends. When Render itself restarts or wakes the service, all keys are gone. They would expire within 10 minutes anyway.
- It has 512 MB of memory and a tenth of a processor.

| Setting | Value | Why |
|---|---|---|
| `PORT` | `8080` | Tells Render where the gateway listens |
| `TRUSTED_PROXY` | `0.0.0.0/0,::/0` | Only Render's proxy can reach the gateway, over IPv4 or IPv6 |
| `CLIENT_HEADER` | `CF-Connecting-IP` | The visitor's address, for the rate limit. On Render, `X-Forwarded-For` can be faked. Render doesn't document this. Checked on the live site on 1 January 2027: requests that fake this header are refused, and faking `X-Forwarded-For` doesn't help. |

## First deployment

1. Create an account at [render.com](https://render.com), without a payment card.
2. Open [this link](https://render.com/deploy?repo=https://github.com/Harsh-up3131/durakv). Render reads the settings from [render.yaml](../render.yaml). Check that the plan is **Free** and confirm.
3. Run the checks below.

If Render asks for a card in step 2, choose **New > Web Service > Existing image** instead. Enter `ghcr.io/harsh-up3131/durakv:latest`, the plan **Free**, the three settings above and the health check path `/health`.

## Your own server

The demo also runs on any server with Docker, where [Caddy](https://caddyserver.com) provides HTTPS and the data survives a restart.

The image holds only the two programs, 14 MB in all, with no shell or packages. They don't run as root and can write only to the volume. The files are [Dockerfile](../Dockerfile), [compose.yaml](../deploy/compose.yaml) and [Caddyfile](../deploy/Caddyfile).

- **Only Caddy has public ports.** It gets and renews the HTTPS certificate by itself.
- **The Docker network has a fixed address range,** because the gateway must know whose `X-Forwarded` headers to believe.
- **Memory is limited** to 400 MB for the gateway with DuraKV, and 200 MB for Caddy. With a full store of 64 MiB, DuraKV's container used about 150 MB.

To try it on your own computer (the browser warns about the certificate, which is not a real one):

```
DOMAIN=localhost docker compose -f deploy/compose.yaml up --build
```

To stop it, use the same command with `down` instead of `up --build`; adding `-v` also deletes the data. `deploy/test.sh` starts a separate copy, checks it from outside and removes it again. CI runs it too.

For a real domain: copy the Compose file and Caddyfile into one folder on the server, with a `.env` file that sets `DOMAIN`. Open ports 80 and 443, then run `docker compose up -d`. To update, run `docker compose pull && docker compose up -d`.

## Releasing

After each merge, GitHub Actions:

1. runs all tests,
2. builds the image for Intel/AMD and ARM processors and publishes it as `ghcr.io/harsh-up3131/durakv`, tagged with the commit,
3. downloads it without an account, and checks it with `deploy/test.sh`,
4. marks it as `latest` if it passed.

**To update the demo,** choose **Manual Deploy** in Render's dashboard. Nothing goes online without a decision.

**Rollback:** in Render's settings, change the image's tag from `latest` to the commit that worked. On your own server, set `TAG=<commit>` in the `.env` file. If a release changes the log format, the older version may not read the new file. Demo data is temporary, so it can be deleted in that case.

To check any published image on your own computer: `TAG=<commit> deploy/test.sh`.

## Checks after each release

```
deploy/check.sh https://durakv.onrender.com
```

It checks the page, saving and reading, separate visitors, the cookie, and a crash with the data still there. By hand, after a change of host or proxy:

- [ ] The log says `first request through a proxy` with `trusted=true`
- [x] Invented addresses don't get around the rate limit
- [x] After a restart of the whole service, the demo comes back by itself

The last one was tested on 1 January 2027 by leaving the site alone until Render put it to sleep. The next request got an error page (502), and 17 seconds later the demo answered again. It had started from nothing: no keys, and a log with only its header. `deploy/check.sh` then passed.

## Operations

- **Monitoring:** GitHub Actions runs the same script every 6 hours and sends an email when it fails. It can also be started by hand on the **Actions** page. It doesn't run more often because each check wakes the demo up, and always being awake would use 744 of the 750 free hours in a long month.
- **GitHub stops scheduled checks after 60 days without activity in the repository.** It sends an email first, and they can be switched on again on the same page.
- **Restarts:** Render restarts the service when `/health` fails for a minute, and shows the logs. On your own server, `restart: unless-stopped` does this, and Docker log rotation prevents logs from filling the disk.
