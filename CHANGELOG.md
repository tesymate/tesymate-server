# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses semantic versioning.

## [Unreleased]

### Added

- Filter history by place. Drives by start and end place, in one or both directions
  (`start_place`, `end_place`, `both_directions`; feature `drive_place_filter`), and charges and
  parked periods by where they happened (`place`; feature `stop_place_filter`). `drive-places`,
  `charge-places` and `parked-places` list the places to choose from. No database change.
- The samples of a live drive carry the inside and outside temperature (`inside_temp_c`,
  `outside_temp_c`; feature `live_temps`), so an app can chart them during the drive.

### Changed

- Tested with TeslaMate 4.6.0 and PostgreSQL 19. `GET /v1/server` and `tesymate-server doctor`
  report TeslaMate 4.6.0 as supported.
- The product name is now written TesyMate in notifications, `doctor` output and the docs. Image, command,
  API and database names stay `tesymate`.

## [1.1.0] - 2026-12-20

### Added

- `GET /v1/health` names the server: `"service": "tesymate"`. Clients without an API key, such as
  the app's connect screen, can tell Tesymate from TeslaMate, Grafana or anything else at an address.

## [1.0.0] - 2026-12-14

First public release.

Installations that ran a pre-release server have to set up Tesymate's own schema again: stop the
server, run `DROP SCHEMA tesymate CASCADE;` in TeslaMate's database and start it again. TeslaMate's
data is not affected. API keys, tags, notes and notification settings are created again.

[Unreleased]: https://github.com/tesymate/tesymate-server/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/tesymate/tesymate-server/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/tesymate/tesymate-server/releases/tag/v1.0.0
