# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses semantic versioning.

## [Unreleased]

### Added

- iOS Live Activity: an iPhone whose owner turned it on in the app gets a running charge or drive
  on the lock screen and in the Dynamic Island. iOS draws it from the push itself, so these pushes
  carry their numbers **unencrypted** through the relay and Apple: battery, target, power, energy,
  finish and arrival time, distance, speed, range. Never the car name, the destination or a
  position. Sent only to phones that declare the new `live_activity` capability; feature
  `live_activity` in `GET /v1/server`. See
  [docs/notifications.md](docs/notifications.md#live-activity-ios).

### Changed

- Problem `type` URIs now use the project's domain: `https://tesymate.com/problems/<slug>` instead
  of `https://tesymate.app/problems/<slug>`. The slug is unchanged, and clients match on the slug.

- The drive-finished notification (`drive_summary`) also gives the average speed and the energy
  used, for example "35.5 km in 41 minutes; avg 52 km/h; 5.2 kWh used; battery down 6%". The
  energy is the rated range used × the car's efficiency, the way TeslaMate estimates it, and is
  left out when TeslaMate has no efficiency for the car yet. The event data gains the optional
  keys `avg_speed_kmh` and `energy_used_kwh`.

## [1.1.0] - 2026-12-08

Upgrading needs no manual step: the server adds its new table on start. The previous image still
starts against the newer schema.

### Added

- Easy pairing: the app shows a one-minute code and `keys pair <code>` approves it in the server's
  shell. The phone gets its own API key without copying it, sealed to a key pair the phone made, so
  it is not exposed over plain http either. New endpoints `POST /v1/pairings` and
  `POST /v1/pairings/claim` (feature `pairing`), new table `tesymate.pairings` (migration 0002).
  See [docs/pairing.md](docs/pairing.md).

### Removed

- The QR code printed by `keys create`. Some phone cameras that did not know the `tesymate://`
  link sent its text, API key included, to a web search. `--url` is still accepted and ignored. If
  you scanned such a code and the camera searched for it, revoke that key (`keys revoke <id>`).

## [1.0.0] - 2026-12-07

First public release.

Installations that ran a pre-release server have to set up Tesymate's own schema again: stop the
server, run `DROP SCHEMA tesymate CASCADE;` in TeslaMate's database and start it again. TeslaMate's
data is not affected. API keys, tags, notes and notification settings are created again.

[Unreleased]: https://github.com/tesymate/tesymate-server/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/tesymate/tesymate-server/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/tesymate/tesymate-server/releases/tag/v1.0.0
