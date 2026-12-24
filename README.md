# tesymate-server

Self-hosted API that runs next to [TeslaMate](https://github.com/teslamate-org/teslamate)
and serves its data to the Tesymate apps (iOS, Android, Web).

> This project is an unofficial community tool and is not affiliated with, endorsed by, or supported by the official TeslaMate project.
>
> Tesymate is not affiliated with, endorsed by or sponsored by Tesla, Inc. Tesla is a trademark of Tesla, Inc.

<p align="center">
  <img src="https://raw.githubusercontent.com/tesymate/tesymate-server/main/docs/images/car.png" width="200" alt="Car status in the Tesymate app">
  <img src="https://raw.githubusercontent.com/tesymate/tesymate-server/main/docs/images/timeline.png" width="200" alt="Timeline of drives and charges">
  <img src="https://raw.githubusercontent.com/tesymate/tesymate-server/main/docs/images/charging.png" width="200" alt="Charge details">
  <img src="https://raw.githubusercontent.com/tesymate/tesymate-server/main/docs/images/stats.png" width="200" alt="Statistics">
</p>

- Reads TeslaMate's PostgreSQL database **read-only**; its own tables live in a separate `tesymate` schema.
- Bridges TeslaMate's MQTT topics to clients as **Server-Sent Events** — Mosquitto never needs to be exposed.
- Named, revocable, scoped **API keys** (`read`, `live`, `write`, `commands`), stored as SHA-256 hashes.
- Spec-first: [`api/openapi.yaml`](api/openapi.yaml) is the contract; Go types and routing are generated from it.
- Easy pairing: the app shows a one-minute code, `keys pair <code>` approves it, and the phone gets its own key
  without copying it; works over plain http too (the key is sealed to the phone). Pasting a key still works.
- Single static binary, ~22 MB distroless image, `linux/amd64` + `linux/arm64` (Raspberry Pi, Synology).

| Docs | |
|---|---|
| [Installation](docs/install.md) | Compose, Raspberry Pi, Synology, Unraid, VPS, troubleshooting |
| [Remote access](docs/remote-access.md) | Tailscale, Cloudflare Tunnel, reverse proxies |
| [API reference](docs/api.md) | Endpoints, conventions, live stream |
| [Notifications](docs/notifications.md) | Event types, direct channels, phone push |
| [Push encryption](docs/push-encryption.md) | The end-to-end encrypted payload format |
| [Easy pairing](docs/pairing.md) | Connecting a phone with a one-minute code |

## Install

Image: [`tesymate/tesymate`](https://hub.docker.com/r/tesymate/tesymate) (Docker Hub),
also published as `ghcr.io/tesymate/tesymate-server`.

Add the service from [`deploy/docker-compose.example.yml`](deploy/docker-compose.example.yml) to your
TeslaMate `docker-compose.yml`, then:

```bash
docker compose up -d tesymate
docker compose exec tesymate tesymate-server keys create --name "My iPhone"
```

The key is printed once; enter the server URL and the key in the app. Or skip the key: choose
**Easy pairing** in the app and run the command it shows, for example
`docker compose exec tesymate tesymate-server keys pair ABCD-2345`. Details:
[docs/install.md](docs/install.md), [docs/pairing.md](docs/pairing.md).

### Managing keys

```bash
docker compose exec tesymate tesymate-server keys list
docker compose exec tesymate tesymate-server keys revoke <id>
docker compose exec tesymate tesymate-server keys create --name "Wall tablet" --scopes read
```

### Remote access

Expose port 8080 only over HTTPS: Tailscale, Cloudflare Tunnel, or a reverse proxy
(Caddy, Traefik, Nginx Proxy Manager, Synology) with Let's Encrypt. See [docs/remote-access.md](docs/remote-access.md).

## Configuration

Variable names match TeslaMate's, so the same `.env` works.

| Variable | Default | |
|---|---|---|
| `DATABASE_URL` | – | Overrides all `DATABASE_*` below |
| `DATABASE_USER` / `DATABASE_PASS` / `DATABASE_NAME` | `teslamate` / – / `teslamate` | |
| `DATABASE_HOST` / `DATABASE_PORT` / `DATABASE_SSL` | `database` / `5432` / `disable` | |
| `MQTT_HOST` / `MQTT_PORT` | `mosquitto` / `1883` (`8883` with TLS) | |
| `MQTT_USERNAME` / `MQTT_PASSWORD` / `MQTT_TLS` | – / – / `false` | |
| `MQTT_NAMESPACE` | – | Same as TeslaMate's `MQTT_NAMESPACE` |
| `DISABLE_MQTT` | `false` | Disables `/live` and real-time state |
| `LISTEN_ADDR` | `:8080` (`:8443` with built-in HTTPS) | |
| `PUBLIC_URL` | – | Address phones use to reach the server; `doctor` checks it is reachable |
| `CORS_ORIGINS` | `*` | Browser origins allowed to use the API (web app). Comma-separated list to restrict, `none` to disable |
| `TLS_DOMAIN` | – | Built-in HTTPS with automatic Let's Encrypt certificates (comma-separated names) |
| `TLS_EMAIL` | – | Optional contact for Let's Encrypt |
| `TLS_CERT_FILE` / `TLS_KEY_FILE` | – | Built-in HTTPS with your own certificate (reloaded on change) |
| `DATA_DIR` | `/data` | Certificate cache; mount a volume here when using `TLS_DOMAIN` |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `DISABLE_UPDATE_CHECK` | `false` | Stops the twice-daily GitHub lookup of the latest Tesymate server and TeslaMate releases |
| `DATA_STALE_HOURS` | `24` | Hours TeslaMate may record nothing for a car before the app warns that data is missing. A sleeping car with a running TeslaMate never counts |
| `DISABLE_NOTIFICATIONS` | `false` | Turns off notifications (event engine, direct channels, phone push); see [Notifications](docs/notifications.md) |
| `RELAY_URL` | `https://relay.tesymate.com` | Tesymate relay for end-to-end encrypted phone push; contacted only after a phone pairs |
| `DISABLE_RELAY` | `false` | Turns off phone push through the relay; direct channels keep working |
| `TRUSTED_PROXIES` | – | Reverse proxies (comma-separated CIDRs or addresses) whose `X-Forwarded-For` / `X-Real-IP` name the real client. Set it behind a proxy; see [Real client address](docs/remote-access.md#real-client-address-trusted_proxies) |
| `AUTH_FAIL_LIMIT` / `AUTH_FAIL_WINDOW` | `10` / `10m` | Invalid API keys from one address within the window that block it |
| `AUTH_BLOCK_DURATION` / `AUTH_BLOCK_MAX` | `15m` / `24h` | First block; each repeat doubles it up to the maximum |
| `DISABLE_AUTH_BLOCK` | `false` | Turns off blocking after invalid keys |
| `RATE_LIMIT_IP_RPS` / `RATE_LIMIT_IP_BURST` | `10` / `200` | Requests per second (average) and at once per client address |
| `RATE_LIMIT_KEY_RPS` / `RATE_LIMIT_KEY_BURST` | `10` / `200` | The same per API key |
| `DISABLE_RATE_LIMIT` | `false` | Turns off both request rate limits |

The database user needs `CREATE` on the database for the `tesymate` schema
(TeslaMate's default user owns the database, so this works out of the box).

## Development

```bash
make generate   # regenerate internal/api/api.gen.go after editing api/openapi.yaml
make test
make build
```

TeslaMate compatibility: tested schema range is in `internal/store/store.go`
(`MinSchemaVersion` … `MaxTestedSchemaVers`); `/v1/server` reports where a database falls.
TeslaMate does not store its version, so `internal/versions/teslamate.go` maps release tags to
their newest migration; add new releases there when raising `MaxTestedSchemaVers`.

### Simulating live data

`scripts/simulate-charge.sh` publishes a DC fast charge (20% → 80%) and `scripts/simulate-drive.sh`
a drive with navigation to a local Mosquitto, so live screens can be built without a car. Run them
against a development broker only.

```bash
MQTT_PUB="docker compose exec -T mosquitto mosquitto_pub" scripts/simulate-charge.sh 1
```

## License

Copyright (C) 2026 the Tesymate authors.

Licensed under the [GNU Affero General Public License v3.0](LICENSE). You may run, study, change
and share this server. If you run a changed version for other people over a network, you must
offer them its source code under the same license.
