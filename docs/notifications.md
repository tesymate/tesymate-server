# Notifications

The server watches TeslaMate's live data and its own checks, turns them into events, and sends
them to the owner. Two delivery paths, which can be used together:

| Path | Who | What passes through Tesymate infrastructure |
|---|---|---|
| Direct channels: ntfy / UnifiedPush, Telegram bot, Pushover, webhook, Discord, Slack | Anyone, including guests of the app | Nothing |
| Phone push through the Tesymate relay | Signed-in members of the app | Event type and ciphertext only |

Features in `GET /v1/server`: `notifications` (settings and the event engine), `notify_channels`
(direct channels), `notify_params_schema` (threshold definitions, below), `notify_channel_draft_test` (testing
unsaved channel settings), `encrypted_push` (phone pairing; missing when the relay is turned off). Older
apps ignore them; newer apps hide the settings, or hint "update your server", when they are
missing.

## Events

Types start on unless the list says otherwise (`default_enabled`; noisy types start off); the
owner switches them in the app (`PUT /v1/notifications`).

The relay plan follows one rule: a type is Free when the
official Tesla app sends it too; everything Tesymate adds on top, server and data alerts
included, is Pro. The relay holds the authoritative list; the `tier` here only labels the app.

| Type | Fires when | Relay plan |
|---|---|---|
| `charge_started` | Charging begins (not reported for a charge already running when the server starts). Starts off | Free |
| `charge_almost_done` | While charging, the car estimates `charge_almost_done_minutes` (default 15) or less to the limit; once per session | Pro |
| `charge_finished` | Charging stops (`Stopped`, `Disconnected`) | Free |
| `charge_limit_reached` | Charging completes at the charge limit (`Complete`) | Free |
| `charge_interrupted` | The charger loses power (`NoPower`) | Free |
| `not_plugged_in` | Evening reminder: from `not_plugged_in_time` (default 21:00) in the owner's time zone, for 3 hours, a parked car below `not_plugged_in_percent` (default 50) that is not plugged in; once per car and day, anywhere | Pro |
| `scheduled_charge_missed` | Plugged in, `scheduled_charge_minutes` (default 15) after the scheduled start the car is not charging (and not complete); once per scheduled start, ignored when the start is more than 6 hours old | Pro |
| `charge_port_open` | Parked with the charge port open and no cable for `charge_port_open_minutes` (default 10) | Pro |
| `supercharger_idle` | A DC session (above 25 kW at some point) ended (`Complete`, `Stopped`) and the car is still plugged in after `supercharger_idle_minutes` (default 5): idle fees | Free |
| `car_unlocked` | Parked, unlocked and nobody in the car for `unlocked_minutes` (default 10) | Free |
| `window_open` | Parked with a window open and nobody in the car for `window_open_minutes` (default 10) | Free |
| `door_open` | Parked with a door, the trunk or the frunk open and nobody in the car for `door_open_minutes` (default 10) | Free |
| `sentry_changed` | Sentry Mode turned on or off (`on` in data). Starts off | Free |
| `geofence_entered`, `geofence_left` | The car arrived at or left a TeslaMate geofence (`geofence` in data). Start off | Pro |
| `tire_pressure_low` | The car's TPMS warning comes on for a wheel, or a wheel drops below `tire_pressure_min_bar` (off by default; 0.1 bar hysteresis) | Free |
| `unusual_drain` | Parked and not charging, the battery loses `drain_percent` points (default 5) within one day | Pro |
| `battery_low` | Parked and unplugged, the battery drops below `battery_low_percent` (default 20) or the rated range below `battery_low_range_km` (off by default); once per discharge, again after plugging in or recovering 2 points / 10 km. A battery already low when the server starts is not reported | Pro |
| `climate_left_on` | Parked with climate on and nobody in the car for `climate_on_minutes` (default 30); Dog and Camp Mode count too | Pro |
| `cabin_hot` | Parked and the cabin reaches `cabin_hot_celsius` (default 45); again after it cools 3 °C below. Reported even right after a server start. The text states the temperature only: the car cannot tell who is inside | Free |
| `car_update_available` | Tesla reports a software update; once per version | Free |
| `odometer_milestone` | The odometer passes a multiple of `odometer_every_km` (default 10,000); once per milestone. Changing the step re-bases without a report | Pro |
| `drive_summary` | A drive ends (TeslaMate leaves `driving`) after at least 1 km: distance, minutes, average speed, energy used (rated range × the car's efficiency, like TeslaMate), battery used. Starts off | Pro |
| `daily_summary` | At `daily_summary_time` (default 08:00, owner's time zone, 3-hour window, waits for live data): place and lock, battery, range and charging (end time or scheduled start), outside and inside temperature (with the reading's time when older than 2 hours), how long parked, doors and windows closed, Sentry Mode on/off, climate on/off, battery lost while parked; then one line each only for what needs attention (open door/window/trunk/frunk/charge port, low tire, pending car update). Every item starts with the same icon in every language (📍 🔒/🔓 🔋/🪫 🔌/⚡ 🌡️ 🅿️ 🚪 🛡️ ❄️ 📉 ⬆️). Once per car, day and chosen time (moving the time later the same day sends one at the new time), one message per car. Starts off | Pro |
| `weekly_summary` | On `weekly_summary_day` at `weekly_summary_time` (default Monday 09:00, owner's time zone, 3-hour window): the last seven days as icon lines (below); once per car, week and chosen day and time. Starts off | Pro |
| `car_updated` | The car's software version changed (from, to); once per version. The last version survives restarts, so an update installed while the server was down is reported | Pro |
| `data_stale` | The [data status](api.md#data-status) turns stale (no data for `DATA_STALE_HOURS`, 24 by default); checked every 10 minutes | Pro |
| `data_recovered` | Once, when data flows again after `data_stale` | Pro |
| `mqtt_lost` | No connection to the MQTT broker for `mqtt_lost_minutes` (default 15), including one that never came up since the server started; checked every 10 seconds | Pro |
| `mqtt_recovered` | Once, when the broker is connected again after `mqtt_lost`; remembered across restarts | Pro |
| `teslamate_unhealthy` | TeslaMate publishes `healthy=false` for the car for 10 minutes; once per episode | Pro |
| `db_unreachable` | The database does not answer for 5 minutes (checked every 10 seconds). Settings, channels and phones come from the last read, so the alert still goes out | Pro |
| `db_recovered` | Once, when the database answers again after `db_unreachable` | Pro |
| `channel_failing` | A direct channel fails three deliveries in a row; sent through every other channel and phone, once per streak | Pro |
| `api_key_created` | A new API key appears (keys are created with the CLI; checked every 10 minutes) | Pro |
| `phone_paired` | A new phone pairs for relay notifications (not a re-registration) | Pro |
| `server_updated` | The server starts with a different version than last time; once per version | Pro |
| `server_update_available` | A newer Tesymate server release; once per version | Pro |
| `teslamate_update_available` | A newer TeslaMate release; once per version | Pro |
| `teslamate_update_required` | The installed TeslaMate is older than this server supports | Pro |

### Weekly summary lines

`weekly_summary` is written as icon lines, like `daily_summary`, with the same icons in every
language:

```
🚗 12 drives · 1,432 km · ⏱ 18:40
⚡ 230.4 kWh used · 161 Wh/km
🔌 3 charges · +70.2 kWh · 📊 efficiency 92%
```

Drive time is hours:minutes; consumption is Wh/km or Wh/mi in the owner's length unit; charging
efficiency is energy added over energy drawn, over the sessions where TeslaMate knows both. The
drive lines are left out in a week without drives; the charge line is always there, also as
`🔌 0 charges · +0 kWh`. A week without drives or charges says so in one sentence. The event
`data` (webhook) carries `drives`, `distance_km`, `duration_minutes`, `energy_used_kwh`,
`wh_per_km`, `charges`, `energy_added_kwh` and `charging_efficiency_percent`; any of the
optional ones may be missing.

### Charge-end details

`charge_finished`, `charge_limit_reached` and `charge_interrupted` carry the TeslaMate charging
process when the server finds it (feature `notify_charge_details`). The live state reports the
end before TeslaMate closes the process, so the server reads it up to 8 times, 15 seconds apart,
and sends once the process has an end (or with what it has after the last read). The message
keeps its sentence and adds icon lines, the same icons in every language:

```
Reached the charge limit: 80%.
🔋 45% → 80% · +24.3 kWh
⏱ 01:25 · 🕒 14:05 – 15:30
📊 efficiency 92%
```

The event data gets `charge_id` (the `GET /v1/cars/{carId}/charges/{chargeId}` id; the app opens
that charge when the notification is tapped), `started_at` and `ended_at` (Unix seconds),
`started_clock` and `ended_clock` (HH:MM in the owner's time zone), `duration_minutes`,
`start_battery_level`, `charge_energy_added_kwh`, `charge_energy_used_kwh` and
`efficiency_percent` (added over used, at most 100, as on the app's charge screen). Each one is
left out when unknown; without the process the message is the sentence alone, as before.

Live events need MQTT (`DISABLE_MQTT` turns them off); release events need the update check
(`DISABLE_UPDATE_CHECK` turns them off). After a restart, the first snapshot of each car is a
baseline: a charge that ended while the server was down is not reported. The same type for the
same car is not sent twice within three minutes (a flapping charger). "Once per version" events
are remembered in the database (`tesymate.notify_sent`).

### Live sessions (Android)

`live_session` (Pro, a group of its own: `live`) keeps one ongoing notification on paired
Android phones while a car charges or drives: while charging, the battery in the title and one
line each for power, target, finish time and energy added, each behind the same icon in every
language (⚡ 🎯 🕒 🔋). The power has one decimal (9.1 kW) from voltage × current ×
phases when that agrees with TeslaMate's whole-kW `charger_power` within 1 kW, otherwise the
whole number; while driving, the distance, average speed (stops included) and time so far, with
navigation the destination, arrival time, distance left, battery at arrival and traffic delay,
then battery and range. The server refreshes it every 2 minutes while charging and every 30 seconds while
driving, and sends an `ended` update when the session stops so the phone removes it. Updates
are ordinary end-to-end encrypted relay events with a per-car collapse key (`live-<car id>`)
and a 5-minute TTL (an hour for the end), so an offline phone only gets the newest.

They go only to phones whose app declared the `live_session` capability when pairing
(`capabilities` in `POST /v1/notifications/devices`): older apps would post every update as a
new notification. Direct channels never get them.

### Live Activity (iOS)

iPhones get the same session as a Live Activity on the lock screen and in the Dynamic Island
(feature `live_activity`, iOS 17.2 or later). iOS draws a Live Activity straight from the push,
with no app code to decrypt it, so **these pushes are not end-to-end encrypted**: the Tesymate
relay and Apple see the values. That is why it is opt-in twice: the owner turns it on in the app
after a notice that says so, and only then does the app declare the `live_activity` capability
when pairing (it pairs again without it when the owner turns it off). The `live_session` switch
in the notification settings turns both off.

What a push carries (relay event type `live_activity`, one message per phone with a
`live_activity` object instead of a ciphertext):

| Field | Content |
|---|---|
| `event` | `start` (the session's first update), `update`, `end` |
| `key` | The TeslaMate car ID; a charge and the drive after it share one activity |
| `content_state` | Numbers and Unix times only, never text: `kind` (`charge`, `drive`), `started_at`, `battery_level`; while charging `charge_limit_soc`, `charger_power_kw`, `charge_energy_added_kwh`, `finish_at`; while driving `distance_km`, `avg_speed_kmh`, `rated_range_km` and, with navigation, `arrive_at`, `distance_to_arrival_km`, `energy_at_arrival_percent`, `traffic_delay_min`; `ended` on the end; `length_unit: "mi"` when TeslaMate uses miles (distances stay in km) |
| `attributes` | `car_id`, on a start only |
| `alert` | On a start only: "Tesymate" and the session line without the car name ("Charging · 62%") |
| `stale_date`, `dismissal_date` | When iOS greys out old values (10 minutes for a charge, 3 for a drive) and removes the card after the end (10 minutes) |

Never sent: the car name, the destination, the position, anything else from the car. The relay
starts a new activity (with the phone's push-to-start token) only on a `start`, so a card the
owner swiped away is not brought back by the next refresh. Only `unregistered` and `not_linked`
results are acted on: any other result, such as a phone without a running activity or an older
relay that does not know the type, leaves the phone's delivery status alone.

### Thresholds

`GET /v1/notifications` returns `params` (every known key with its effective value) and
`param_defs`, one entry per threshold: `key`, the event `type` it belongs to, `unit` (open list:
`min`, `percent`, `bar`, …), `integer`, `min`, `max`, `step`, `default`, `off` (the value that
turns it off, if any) and `label` in the settings language. Apps draw thresholds from these, so a
newer server adds thresholds without an app update.

| Key | Type | Range | Default |
|---|---|---|---|
| `charge_almost_done_minutes` | `charge_almost_done` | 5–120 min, step 5 | 15 |
| `unlocked_minutes` | `car_unlocked` | 1–240 min | 10 |
| `window_open_minutes` | `window_open` | 1–240 min | 10 |
| `door_open_minutes` | `door_open` | 1–240 min | 10 |
| `tire_pressure_min_bar` | `tire_pressure_low` | 0–5 bar, step 0.1; 0 is off | 0 |
| `drain_percent` | `unusual_drain` | 1–50 % | 5 |
| `battery_low_percent` | `battery_low` | 5–50 % (a higher value saved by an older server reads as 50) | 20 |
| `battery_low_range_km` | `battery_low` | 0–190 km, step 5; 0 is off (a higher value saved by an older server reads as 190) | 0 |
| `not_plugged_in_percent` | `not_plugged_in` | 10–50 %, step 5 (a saved higher value reads as the default) | 50 |
| `not_plugged_in_time` | `not_plugged_in` | 0–1435 (minutes after midnight, unit `clock`), step 5 (was 0–1425, step 15) | 1260 (21:00) |
| `scheduled_charge_minutes` | `scheduled_charge_missed` | 5–120 min, step 5 | 15 |
| `charge_port_open_minutes` | `charge_port_open` | 1–240 min | 10 |
| `climate_on_minutes` | `climate_left_on` | 10–480 min, step 5 | 30 |
| `cabin_hot_celsius` | `cabin_hot` | 30–70 °C | 45 |
| `supercharger_idle_minutes` | `supercharger_idle` | 1–60 min | 5 |
| `odometer_every_km` | `odometer_milestone` | 100–1,000,000 km, any whole km (stepper moves 100) | 10,000 |
| `daily_summary_time` | `daily_summary` | 0–1435, unit `clock`, step 5 | 480 (08:00) |
| `weekly_summary_day` | `weekly_summary` | 1 (Monday) – 7 (Sunday), unit `weekday` | 1 |
| `weekly_summary_time` | `weekly_summary` | 0–1435, unit `clock`, step 5 | 540 (09:00) |
| `mqtt_lost_minutes` | `mqtt_lost` | 5–240 min, step 5 | 15 |

`PUT` takes any subset of keys: unknown keys are ignored, a value out of range (or a fraction for
a whole-number key) is a 400. Values stored by older servers that fall outside the range (0 for
"never set") read as the default.

### Per-car settings

With several cars, each car can have notification settings of its own (feature
`notify_per_car`): which types are on and its thresholds, for example the live session on for one
car and off for the other, or the weekly summary on Monday for one car and off for the other.
A car without settings of its own follows the general settings (`GET`/`PUT /v1/notifications`).
The first change for a car copies the general settings into the car's own and applies the
change; from then on general changes no longer reach that car, until its settings are reset
(`DELETE`). Server-wide types (`per_car: false`: releases, database, MQTT, API keys, phone
pairing, failing channels) and their thresholds (`mqtt_lost_minutes`) always follow the general
settings, as do the language and the time zone. A threshold a car does not have yet (added by a
newer server) reads from the general settings. They are stored in `notify_settings.cars`,
keyed by TeslaMate car ID.

The app saves its time zone (`timezone`, an IANA name) next to the language; reminders at a
time of day use it, and the server's own zone when it is empty or unknown.

Messages are written on the server in the language the app saved (`en`, `tr`), so channels show
them as they are. Direct channels receive every type on any plan; the relay plan column is the
relay's rule for phone push (the relay decides, see tesymate-relay `docs/relay.md`).

## Direct channels

Configured in the app (or with the API). Secrets (`token`, `bot_token`, `app_token`,
`user_key`, `secret`, `webhook_url`) are stored in `tesymate.notify_channels` and never returned: the API lists
them in `secrets_set`.

| Kind | Settings | Delivery |
|---|---|---|
| `ntfy` | `url` (topic URL, e.g. `https://ntfy.sh/my-car`; any ntfy-served UnifiedPush endpoint), `token` (optional access token), `priority` (1–5) | `POST` with the body as message and `Title`, `Tags`, `Priority` headers |
| `telegram` | `bot_token`, `chat_id` | Bot API `sendMessage` (HTML, title in bold) |
| `pushover` | `app_token`, `user_key`, `device` (optional) | `messages.json` |
| `webhook` | `url`, `secret` (optional) | `POST` JSON (below); with a secret, `X-Tesymate-Signature: sha256=<hex HMAC-SHA256 of the body>` |
| `discord` | `webhook_url` (secret: the channel's incoming webhook) | `POST` JSON: one embed with the title and text, mentions turned off |
| `slack` | `webhook_url` (secret: an incoming webhook) | `POST` JSON `{"text": "*title*\ntext"}`; Mattermost and Rocket.Chat incoming webhooks accept it too |

New kinds appear in `channel_kinds`; apps hide kinds they do not know, so older apps simply do
not offer them.

Webhook body:

```json
{
  "type": "charge_limit_reached",
  "car_id": 1,
  "car": "Red",
  "time": "2026-11-25T18:04:11Z",
  "title": "Red: Charging complete",
  "body": "Reached the charge limit: 80%. Added 41.2 kWh.",
  "data": { "battery_level": 80, "charge_energy_added_kwh": 41.2, "charge_limit_soc": 80 }
}
```

`car` names the car of a car-specific event: its name in TeslaMate, and with several cars the
VIN of a car without one. Server-wide events and a single car without a name leave it
out. The title of a car-specific message starts with the same name (`Red: …`), on every channel
and on phones. `data` holds the values the message
mentions; new keys may be added. Every enabled channel gets every type switched on in the
settings; there is no per-channel type list (feature `notify_channels_all_events`), so
types added by a newer server reach channels as their default says. The channel `events` field
is always empty in responses and ignored in requests, for older apps. The last delivery result is kept (`last_success_at`, `last_error`), and
`POST /v1/notifications/channels/{id}/test` sends a test message right away.
`POST /v1/notifications/channels/test` (feature `notify_channel_draft_test`) tries settings that
are not saved yet, so the app saves a channel only after its test went through; it stores
nothing, and with `channel_id` keeps that channel's secrets the form left empty.

## Phone push through the relay

1. A signed-in member turns on notifications in the app. The app registers the phone at the relay
   (account session + App Attest / Play Integrity) and gets an opaque `device_handle`.
2. The app generates an X25519 key pair, keeps the private key, and sends the handle and the public
   key to this server (`POST /v1/notifications/devices`). The key never passes through the relay.
3. The server registers itself at the relay the first time (Ed25519 key, `POST /v1/servers` at the
   relay) and answers with a `link_token` signed with that key; the app hands it to the relay, which
   links the phone to this server.
4. For each event the server encrypts the message for every paired phone (format `tpe1`,
   [push-encryption.md](push-encryption.md)) and sends the ciphertexts, signed, to the relay.
   Phones the relay reports as `unregistered` or `not_linked` are removed here.

The server's relay identity (a random `server_id` and the Ed25519 private key) is created on
first start in `tesymate.relay_identity`. Nothing is sent to the relay until a phone pairs.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `DISABLE_NOTIFICATIONS` | `false` | Turns off the event engine and the `/v1/notifications` endpoints (the features disappear) |
| `RELAY_URL` | `https://relay.tesymate.com` | The relay for phone push |
| `DISABLE_RELAY` | `false` | Turns phone push off (`encrypted_push` disappears); direct channels keep working |

## API

All under `/v1/notifications`; reading needs the `read` scope, changes the `write` scope. Full
schemas in `api/openapi.yaml`.

| Method & path | Purpose |
|---|---|
| `GET /v1/notifications` | Language, time zone, event types (`type`, `group`, `tier`, `enabled`, `default_enabled`, `label`, `per_car`), cars with settings of their own (`custom_cars`), thresholds (`params`, `param_defs`), channel kinds with their fields, relay status |
| `PUT /v1/notifications` | Change `language`, `timezone`, `events` (only the listed types), `params`; unknown types are ignored |
| `GET /v1/notifications/cars/{carId}` | What applies to one car: `custom`, every per-car type with `enabled`, every per-car threshold (feature `notify_per_car`) |
| `PUT /v1/notifications/cars/{carId}` | Change the car's own `events` and `params`; the first change starts them from the general settings; server-wide and unknown types are ignored |
| `DELETE /v1/notifications/cars/{carId}` | Drop the car's own settings; it follows the general settings again |
| `GET`, `POST /v1/notifications/channels` | List, add a channel |
| `PUT`, `DELETE /v1/notifications/channels/{id}` | Change (a secret left empty keeps its value; `clear_secrets` removes optional ones), delete |
| `POST /v1/notifications/channels/{id}/test` | Send a test; `{ok, error}` |
| `POST /v1/notifications/channels/test` | Test unsaved settings (`kind`, `config`, optional `name`, `channel_id`); stores nothing; `{ok, error}` |
| `GET`, `POST /v1/notifications/devices` | Paired phones; pair a phone (`device_handle`, `public_key`, `platform`, `name`, `capabilities`) → `{device, server_id, link_token}`; 409 `relay-disabled` |
| `DELETE /v1/notifications/devices/{handle}` | Unpair a phone |
| `POST /v1/notifications/devices/{handle}/test` | Encrypted test push; `{ok, status}` with the relay's result |

## Compatibility (rule #1)

- Additive only: new endpoints, new `features` values, new tables and columns in the `tesymate`
  schema. The previous server image starts against the newer schema and never reads them.
- Channel type lists: a channel gets every type switched on in the settings. Older apps still
  send `events`; it is accepted and ignored, and responses carry `[]`, which older apps read as
  "every enabled type".
- Thresholds: the four original keys keep their names and ranges, so older apps keep editing
  them; they never see the newer keys. Newer apps draw from `param_defs` and fall back to the four
  known keys on servers without `notify_params_schema`.
- Per-car settings: older apps keep editing the general
  settings, which still apply to every car without settings of its own; a car the owner set up
  in a newer app keeps its own settings and an older app does not show them. Newer apps show the
  car choice only with feature `notify_per_car` and more than one car (single-car
  owners see no change); on older servers they keep the single general list.
- Event `type`, `group`, `tier` and channel `kind` are open lists; apps show unknown values by name
  or skip them. Settings store the types that differ from their default (`disabled_events` for types that
  start on, `enabled_events` for types that start off), so types added later start as their
  default says.
