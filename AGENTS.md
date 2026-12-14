# Agent notes for tesymate-server

## Rule #1: server and app versions are independent

Owners update the server and the app separately. An older app must keep working with this
server, and a newer app must keep working with the previous server release. Every change and
every plan states how both directions keep working.

- `/v1` changes are additive only: new endpoints, new optional query parameters, new response
  fields. Never remove or rename an endpoint, field or parameter, or change its type, unit or
  meaning; never make an optional request field required.
- Request validation keeps accepting what older apps send.
- A new value in a response enum reaches an older app only if the app asked for it (for example
  a new query parameter) or the field is documented as open, like `features`.
- Announce every new capability in `GET /v1/server` → `features`.
- New auth requirements apply only to new endpoints; give existing keys new scopes in a migration.
- `tesymate` schema migrations are additive and forward-only, so the previous server image still
  starts against the newer schema. `internal/migrate/sql/0001_init.sql` is the baseline; never
  edit a migration that was released, add the next number instead. The next migration is
  `0003`: number `0002` was used by an earlier release and is folded into the baseline, so a
  database that recorded it must still get the next one.
- A change that cannot be additive goes to `/v2` next to `/v1`.
