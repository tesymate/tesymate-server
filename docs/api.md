# API reference

The contract is [`api/openapi.yaml`](../api/openapi.yaml) (OpenAPI 3.0). This page summarizes it.

## Conventions

| | |
|---|---|
| Base path | `/v1` |
| Auth | `Authorization: Bearer tsm_…` on every endpoint except `/v1/health` and the two easy-pairing endpoints |
| Units | Metric/SI: km, km/h, kWh, kW, °C, bar. Convert on the client using `/v1/settings` |
| Time | UTC, RFC 3339 (`2026-11-16T19:51:34Z`) |
| Pagination | Keyset: pass the response's `next_cursor` as `?cursor=`; `limit` 1–200 (default 50) |
| Ranges | `from` inclusive, `to` exclusive, on the start time. RFC 3339 with an offset (`Z` or `+03:00`, sent as `%2B03:00`); bare dates, years outside 1970–2100 and `from` ≥ `to` are 400. Lists keep paginating inside the range |
| Errors | `application/problem+json` (RFC 9457): `type`, `title`, `status`, `detail` |
| Limits | `429 Too Many Requests` with `Retry-After` (seconds) on any endpoint; see [Rate limits and blocking](#rate-limits-and-blocking) |
| Nulls | Fields TeslaMate did not record are `null` or absent; never `0` as a placeholder |

## Endpoints

| Method & path | Scope | Description |
|---|---|---|
| `GET /v1/health` | none | Liveness: `status`, `database`, `mqtt` (503 if the database is down) |
| `GET /v1/server` | read | Server version and build, TeslaMate schema, release and compatibility, PostgreSQL version and database size, latest releases with `update_available`, feature flags |
| `GET /v1/me` | read | The calling key: name, scopes, created/last used |
| `POST /v1/pairings` | none | Easy pairing: send a fresh X25519 `public_key` (and `device_name`), get a one-minute `code` and a secret `id`. Feature `pairing`; see [pairing.md](pairing.md) |
| `POST /v1/pairings/claim` | none | Poll with `id`: `pending`, then `approved` once with the new API key sealed to the public key; 404 `pairing-not-found` when expired or used |
| `GET /v1/settings` | read | TeslaMate units and language |
| `GET /v1/cars` | read | All cars |
| `GET /v1/cars/{carId}` | read | One car |
| `GET /v1/cars/{carId}/state` | read | Latest state: MQTT values layered over the last database position |
| `GET /v1/cars/{carId}/live` | read + live | Server-Sent Events: one `snapshot`, then `patch` events with changed fields; `: ping` every 20 s |
| `GET /v1/cars/{carId}/drives` | read | Finished drives, newest first, paginated; `tags=<ids>`, `untagged=true`, `start_place`, `end_place` and `both_directions` filter |
| `GET /v1/cars/{carId}/drives/{driveId}` | read | Drive with a downsampled path (`max_points` 50–5000, default 1000) |
| `GET /v1/cars/{carId}/charges` | read | Finished charging sessions, newest first, paginated; same tag filters |
| `GET /v1/cars/{carId}/charges/{chargeId}` | read | Session with per-sample power, voltage, current, SoC |
| `GET /v1/cars/{carId}/stats/summary` | read | Totals for a range (default last 30 days) |
| `GET /v1/cars/{carId}/tags` | read | Tags with drive and charge counts |
| `POST /v1/cars/{carId}/tags` | write | Create a tag (`name`, optional `color` `#RRGGBB`, `sort`); 409 on a duplicate name |
| `PUT`, `DELETE /v1/cars/{carId}/tags/{tagId}` | write | Rename/recolor/reorder (fields left out keep their value), delete with its links and rules |
| `GET /v1/cars/{carId}/tags/{tagId}/summary` | read | Drives, km, minutes, estimated energy, charges, kWh added, cost, first and last date |
| `POST /v1/cars/{carId}/tags/{tagId}/apply` | write | Tag every finished drive and/or charge that started in `from`–`to` |
| `GET`, `POST /v1/cars/{carId}/tag-rules` | read / write | Place rules: drives by `start`/`end` place, charges by `location`; `apply_to_past` also tags older records |
| `PUT`, `DELETE /v1/cars/{carId}/tag-rules/{ruleId}` | write | Turn a rule on or off, delete it (tags it put stay) |
| `PUT /v1/cars/{carId}/items/{kind}/{itemId}/tags` | write | Replace the tags of a `drive` or `charge` (`tag_ids`) |
| `PUT /v1/cars/{carId}/items/{kind}/{itemId}/note` | write | Set or clear (empty/null) the note of a `drive` or `charge` |
| `GET /v1/cars/{carId}/stats/daily` | read | Per-day totals bucketed in `tz` (IANA, default UTC); max 366 days, or `bucket=month` for per-month totals over up to 3660 days |
| `GET /v1/cars/{carId}/drive-analytics` | read | Drive totals per `bucket` (`day`, `week` with `week_start` 0–6, `month`) in `tz`, consumption by average speed and outside temperature, and an estimated cost from the range's charge cost per kWh; same `from`/`to` and tag filters as the drive list; at most 1000 buckets. Feature `drive_analytics` |
| `GET /v1/cars/{carId}/drive-map` | read | Simplified routes (encoded polylines, about 50 m) with start and end points of the matching drives, newest first, up to `limit` (default 5000); gzip when accepted; `pending` counts routes still being prepared. Feature `drive_map` |
| `GET /v1/cars/{carId}/drive-places` | read | How many drives went from each start place to each end place in `from`–`to` (tag filters apply), most driven first. The labels are what `start_place` and `end_place` take (repeatable) on the timeline, `drives`, `drive-analytics` and `drive-map`; with them the timeline lists drives only. `both_directions=true` adds the drives of the opposite direction. Feature `drive_place_filter` |
| `GET /v1/cars/{carId}/charge-places`, `GET /v1/cars/{carId}/parked-places` | read | How many charges (`charger` and tag filters apply) or parked periods there were at each place in `from`–`to`, most used first. The labels are what `place` takes (repeatable) on the timeline, `charge-analytics`, `charge-map`, `parked-analytics` and `parked-map`; with it the timeline lists only charges and parked periods. Feature `stop_place_filter` |
| `GET /v1/cars/{carId}/charge-analytics` | read | Charge totals per `bucket` (`day`, `week` with `week_start` 0–6, `month`) in `tz`: charges and energy added (each with the DC share), energy used, range added, time, efficiency, cost and cost per kWh of the charges with a cost; `from`/`to`, `charger=ac\|dc` and tag filters like the timeline; at most 1000 buckets. Feature `charge_analytics` |
| `GET /v1/cars/{carId}/charge-map` | read | Position, place, AC/DC, energy, time and cost of each matching charge, newest first, up to `limit` (default 5000); `charger` and tag filters; gzip when accepted. Feature `charge_map` |
| `GET /v1/cars/{carId}/parked-analytics` | read | Parked totals per `bucket` in `tz`: parked periods, time, range and energy lost (periods without a charge in between, `measured_parks`) and estimated cost; `from`/`to`; no tag filter (parked periods carry no tags); at most 1000 buckets. Feature `parked_analytics` |
| `GET /v1/cars/{carId}/parked-map` | read | Position, place, duration and range lost of each parked period, newest first, up to `limit` (default 5000); gzip when accepted. Feature `parked_map` |
| `GET`, `PUT /v1/notifications` | read / write | Notification settings: language, event types on/off, thresholds, channel kinds, relay status. Features `notifications`, `notify_channels`, `notify_params_schema`, `encrypted_push`; see [notifications.md](notifications.md) |
| `GET`, `POST`, `PUT`, `DELETE /v1/notifications/channels[/{id}]`, `POST …/{id}/test`, `POST …/channels/test` | read / write | Direct channels (ntfy, Telegram, Pushover, webhook, Discord, Slack); secrets are write-only; `channels/test` tries unsaved settings (feature `notify_channel_draft_test`) |
| `GET`, `POST`, `DELETE /v1/notifications/devices[/{handle}]`, `POST …/{handle}/test` | read / write | Phones paired for end-to-end encrypted relay push |

## Examples

```bash
API=https://teslamate.example.com:8080
KEY=tsm_…

curl -H "Authorization: Bearer $KEY" $API/v1/cars
curl -H "Authorization: Bearer $KEY" "$API/v1/cars/1/drives?limit=20"
curl -H "Authorization: Bearer $KEY" "$API/v1/cars/1/stats/daily?tz=Europe/Istanbul"
curl -N -H "Authorization: Bearer $KEY" $API/v1/cars/1/live
```

Live stream:

```
event: snapshot
data: {"car_id":1,"source":"mqtt","battery_level":72,"state":"online",...}

event: patch
data: {"battery_level":73,"updated_at":"2026-11-16T19:51:34.799Z"}
```

Clients apply patches by shallow merge. `location` and `tpms_bar` are always sent as whole objects.

## Data status

`CarState.data_status` (feature `data_status`) tells the app when TeslaMate has stopped
recording data for a car, so an expired Tesla sign-in or a stopped container is noticed before
days of drives are lost. Long sleep is normal for a parked car, so the rule never flags a car
just because it sleeps.

How TeslaMate behaves while the car sleeps: it polls the Tesla API every 30 seconds
(`POLLING_ASLEEP_INTERVAL`) without waking the car, writes nothing to `positions`, and keeps one
open `states` row. TeslaMate 2.1 and newer still publish the MQTT topic `healthy` (unretained)
after every poll. Independently of the car, TeslaMate refreshes its Tesla token at 75% of its
lifetime (about every 6 hours) and saves it in `private.tokens`, whose `updated_at` the server
reads; signing out deletes that row. The token values themselves are never read.

| Signal | Source |
|---|---|
| `last_data_at` | newest `positions` row or `states` start/end for the car |
| heartbeat | newest live (not retained) MQTT message for the car, kept in memory |
| `healthy` | last value of `teslamate/cars/<id>/healthy` |
| token time | `private.tokens.updated_at` |

Data is stale when `last_data_at` is older than `DATA_STALE_HOURS` (default 24) and the first
matching line below is not "fresh":

| Condition | Result |
|---|---|
| no row in `private.tokens` | `teslamate_signed_out` |
| token not saved for `max(DATA_STALE_HOURS, 12 h)`, heartbeat recent | `tesla_auth_failed` |
| token not saved for that long, no recent heartbeat | `teslamate_not_running` |
| recent heartbeat with `healthy` false | `teslamate_unhealthy` |
| newest state `asleep` | fresh |
| newest state `offline` | `car_offline` |
| `private.tokens` unreadable, MQTT on and its heartbeat stopped | `teslamate_not_running` |
| otherwise | `unknown` |

A signal the server cannot read (MQTT off, TeslaMate older than 2.1, no access to
`private.tokens`) never marks data stale by itself: with none of them, a sleeping car counts as
fresh. That avoids false alarms, at the cost of missing some outages on such setups. `since` is
the newest sign of data or of a working TeslaMate, which the app uses for "No data for 26
hours". The heartbeat starts empty after a server restart and fills within a minute.

### Tesla sign-in

`GET /v1/server` → `teslamate.tesla_auth` (feature `tesla_auth`) is the same token check for
the whole server, without a car: `signed_out` when `private.tokens` has no row, `signed_in`
when it has one, and missing when the table cannot be read. A TeslaMate that was never signed in
has no cars, so `CarState.data_status` cannot explain the empty car list; this field can, and
the app then links to the sign-in guide at https://tesymate.com/connect-tesla/. A sign-in that
later stops working still shows per car as `tesla_auth_failed`.

### Server ID

`GET /v1/server` → `server_id` (feature `server_id`) is the server's own random identifier, a
UUID made on first start and kept in `tesymate.relay_identity`, whether or not the relay is on.
It does not change when the server's address, domain or IP changes, and says nothing about them.
The notification relay knows the server by the same ID. The app sends a SHA-256 hash of it (never
the ID itself, nor the server's address) to the TesyMate accounts service, which can then tell a
person who signs in with a second sign-in method that this server is already used with another
TesyMate account. A server set up again on an empty database gets a new ID.

## Derived values

| Field | How it is computed |
|---|---|
| `energy_used_kwh` (drive) | (start − end rated range) × the car's efficiency, as in TeslaMate's dashboards |
| `efficiency_wh_per_km` | energy used × 1000 / distance; omitted for drives under 100 m |
| `charging_efficiency` | energy added / energy used, over sessions where both are known |

## Rate limits and blocking

Any request can be answered `429 Too Many Requests` with a `Retry-After` header (whole seconds,
at least 1) and a problem body. Clients wait at least that long before retrying the same server
and keep their stored key: a `429` never means the key is wrong.

| `type` slug | Cause | Default |
|---|---|---|
| `too-many-auth-failures` | The client address sent too many invalid API keys. Every request from it is refused, with or without a valid key, before any key lookup. A valid key does not lift the block | 10 invalid keys in 10 min block for 15 min; each new block doubles, up to 24 h |
| `rate-limited` | Too many requests from the address or with the key (token bucket) | Bursts of 200, then 10 per second on average, for each |
| `rate-limited` on `POST /v1/pairings` | Too many pairing codes from the address | 5 at once, then one every 10 s |

A missing `Authorization` header and a key without a needed scope do not count as invalid keys.
The live stream counts as one request when it opens. IPv6 clients are grouped by their /64
prefix. Behind a reverse proxy the client address comes from `X-Forwarded-For` only when the
proxy is listed in `TRUSTED_PROXIES` ([Remote access](remote-access.md#real-client-address-trusted_proxies)).
Browsers can read `Retry-After` (`Access-Control-Expose-Headers`). Older servers never send `429`.

## Versioning

Additive changes (new fields, endpoints) keep `/v1`. Breaking changes get `/v2`, with `/v1`
served in parallel for at least one app release cycle. `/v1/server` returns `api_version`.
