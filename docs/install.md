# Installing tesymate-server

tesymate-server is a single container that runs next to an existing TeslaMate installation.
It needs read access to TeslaMate's PostgreSQL database and (optionally) its Mosquitto broker.

- [Requirements](#requirements)
- [Docker Compose (any Linux host)](#docker-compose-any-linux-host)
- [Raspberry Pi](#raspberry-pi)
- [Synology (Container Manager)](#synology-container-manager)
- [Unraid](#unraid)
- [VPS / cloud server](#vps--cloud-server)
- [Connecting the app](#connecting-the-app)
- [Updating](#updating)
- [Troubleshooting](#troubleshooting)

## Requirements

| | |
|---|---|
| TeslaMate | 2.1.0 or newer; tested up to 4.5.0 (the server reports compatibility at `/v1/server`) |
| Architecture | `linux/amd64` or `linux/arm64` (64-bit Raspberry Pi OS) |
| Memory | ~20 MB |
| Image | `tesymate/tesymate` on Docker Hub, also `ghcr.io/tesymate/tesymate-server` |

## Docker Compose (any Linux host)

Add this service to the `docker-compose.yml` that already runs TeslaMate. It reuses
TeslaMate's variables, so your `.env` file works unchanged.

```yaml
services:
  tesymate:
    image: tesymate/tesymate:latest
    restart: unless-stopped
    depends_on: [database, mosquitto]
    environment:
      - DATABASE_USER=${TM_DB_USER:-teslamate}
      - DATABASE_PASS=${TM_DB_PASS}
      - DATABASE_NAME=${TM_DB_NAME:-teslamate}
      - DATABASE_HOST=database
      - MQTT_HOST=mosquitto
      - PUBLIC_URL=https://teslamate.example.com:8080   # how your phone reaches this server
    ports:
      - "8080:8080"
```

```bash
docker compose up -d tesymate
docker compose logs -f tesymate        # expect "listening" and "mqtt connected"
```

The service names `database` and `mosquitto` match the official TeslaMate compose file. If yours
differ, change `DATABASE_HOST` and `MQTT_HOST`.

## Raspberry Pi

Use 64-bit Raspberry Pi OS (the image is `arm64`). Follow the Docker Compose steps above in the
directory where TeslaMate's `docker-compose.yml` lives. For remote access from a phone, Tailscale
is the simplest option on a Pi (see [remote-access.md](remote-access.md)).

## Synology (Container Manager)

1. **Container Manager → Project** and open the project that runs TeslaMate.
2. **Edit** the YAML, paste the `tesymate` service from above, **Save**, then **Build**.
3. Allow port 8080 in **Control Panel → Security → Firewall** if the firewall is on.
4. For HTTPS, add a reverse proxy rule in **Control Panel → Login Portal → Advanced → Reverse
   Proxy**: source `https://teslamate.your-ds.synology.me:443`, destination `http://localhost:8080`.
   Under **Custom Header**, add *WebSocket* headers so live updates are not buffered.

Searching the registry in Container Manager for `tesymate` finds the Docker Hub image.

## Unraid

1. **Docker → Add Container**, Repository `tesymate/tesymate:latest`.
2. Network type: the same custom network as TeslaMate (so `database` and `mosquitto` resolve).
3. Add variables `DATABASE_HOST`, `DATABASE_USER`, `DATABASE_PASS`, `DATABASE_NAME`,
   `MQTT_HOST`, `PUBLIC_URL`, and map container port 8080.

## VPS / cloud server

Run the Compose setup above, then make the API reachable over HTTPS. No extra software is required:

- **Nothing on port 443 yet:** set `TLS_DOMAIN=tm-api.example.com`, map `443:8443` and mount a
  volume at `/data`. The server gets and renews its own Let's Encrypt certificate.
- **Already running nginx, Caddy, Traefik, Apache or Nginx Proxy Manager:** add a host or path for
  the API. Ready-made configurations are in [remote-access.md](remote-access.md#reverse-proxy).

Do not publish ports 5432 (Postgres) or 1883 (Mosquitto) to the internet.

## Connecting the app

Each device gets its own API key. There are two ways to give the phone one.

**Easy pairing** (no key to copy). In the app, enter the server address and choose
**Easy pairing**. The app shows a code that is valid for one minute and the command to run, for
example:

```bash
docker compose exec tesymate tesymate-server keys pair ABCD-2345
```

Tap the command in the app to copy it, run it on the server, and the app connects within a few
seconds. Run `keys pair` without a code and it asks for one. The key is named after the phone (`--name` sets another name, `--scopes` other scopes).
If the minute runs out, tap **New code**. How it works: [pairing.md](pairing.md).

**API key**. Create a key and paste it into the app with the server address:

```bash
docker compose exec tesymate tesymate-server keys create --name "My iPhone"
```

The key is printed once. (Before this release `keys create` also printed a QR code. Some phone
cameras sent the code, key included, to a web search, so it was removed; `--url` is still
accepted and ignored.)

```bash
docker compose exec tesymate tesymate-server keys list
docker compose exec tesymate tesymate-server keys revoke <id>
docker compose exec tesymate tesymate-server keys create --name "Wall tablet" --scopes read
```

Scopes: `read` (history, stats, current state), `live` (real-time stream), `write` (tags, notes
and tag rules). Keys get `read,live,write` by default. A lost phone is handled
by revoking its key; other devices keep working.

## Updating

```bash
docker compose pull tesymate && docker compose up -d tesymate
```

The server applies its own schema migrations (in the separate `tesymate` schema) on start.
It never modifies TeslaMate's tables.

The app shows the installed and latest versions in Settings → About and versions, and the car
screen shows "Update required" when the server or TeslaMate is too old. The server looks up the
latest Tesymate server and TeslaMate releases on GitHub (`api.github.com`) twice a day; set
`DISABLE_UPDATE_CHECK=true` on hosts without internet access or to turn it off.

## Troubleshooting

Start with the doctor. It checks the database connection, TeslaMate's tables and version, the
`tesymate` schema, the MQTT broker and TeslaMate's messages, and `PUBLIC_URL`, and prints a fix
for each problem. It only reads; it never migrates or writes.

```bash
docker compose exec tesymate tesymate-server doctor
```

Each line is `OK`, `WARN`, `FAIL` or `SKIP`; the command exits non-zero when a check fails.
`--json` prints machine-readable results, `--mqtt-wait 30s` waits longer for TeslaMate's MQTT
messages, and `--no-reach` skips the request to `PUBLIC_URL/v1/server`.

| Symptom | Fix |
|---|---|
| `database unreachable` in logs | Check `DATABASE_HOST` / credentials match TeslaMate's |
| `does the database user have CREATE privilege?` | Use TeslaMate's database user (it owns the database) or grant `CREATE` on the database |
| App shows no live updates, `/v1/health` reports `mqtt: down` | Check `MQTT_HOST`; set `MQTT_USERNAME`/`MQTT_PASSWORD` if Mosquitto requires auth; set `MQTT_NAMESPACE` if TeslaMate uses one |
| Live updates arrive in bursts | Your reverse proxy buffers responses; disable buffering (`flush_interval -1` in Caddy, `proxy_buffering off` in nginx) |
| App says the key was rejected | The key was revoked or mistyped; create a new one |
| `/v1/server` shows `untested_newer` | TeslaMate is newer than the last tested version; it usually works, report issues |
| `/v1/server` shows `unsupported_older` | Update TeslaMate |
| The app warns "No data from the car" | TeslaMate recorded nothing for 24 hours (`DATA_STALE_HOURS`) and the car sleeping does not explain it. The warning names the likely cause: sign in to Tesla again in TeslaMate, start TeslaMate, or wait for the car to get a connection. See [Data status](api.md#data-status) |
| The app says "Too many attempts" | The server answered `429`: too many invalid API keys or requests from this address. Wait for the time in the log line `blocked client after repeated invalid API keys`, or restart the server to clear all blocks. Behind a reverse proxy, set `TRUSTED_PROXIES` ([Real client address](remote-access.md#real-client-address-trusted_proxies)) |
| The app shows no latest versions | The server cannot reach `api.github.com` (offline, proxy, rate limit) or `DISABLE_UPDATE_CHECK` is set; installed versions still show |
