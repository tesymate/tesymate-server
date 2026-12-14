-- Tesymate's own schema. TeslaMate's tables live in the "public" schema and are only read;
-- everything Tesymate writes lives here. Later migrations are additive and forward-only, so the
-- previous server image keeps starting against a newer schema.

-- ---------------------------------------------------------------------------------------------
-- API keys
-- ---------------------------------------------------------------------------------------------

CREATE TABLE tesymate.api_keys (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text        NOT NULL,
    -- First characters of the key, shown in UIs to tell keys apart. Not secret.
    prefix       text        NOT NULL,
    -- SHA-256 of the full key. The key itself is never stored.
    hash         bytea       NOT NULL UNIQUE,
    scopes       text[]      NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at   timestamptz,
    CONSTRAINT api_keys_scopes_valid CHECK (scopes <@ ARRAY['read', 'live', 'write', 'commands']::text[])
);

-- ---------------------------------------------------------------------------------------------
-- Live state
-- ---------------------------------------------------------------------------------------------

-- Last known slow-changing MQTT fields (locks, doors, tires, software version) per car.
-- TeslaMate's default Mosquitto setup keeps retained topics in memory only, so after a broker
-- restart those fields stay unknown until they change again. Restored on startup; retained
-- topics, when present, still win.
CREATE TABLE tesymate.live_state (
    car_id     integer     PRIMARY KEY,
    fields     jsonb       NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- ---------------------------------------------------------------------------------------------
-- Drive analytics caches (derived from TeslaMate's positions, rebuilt when missing)
-- ---------------------------------------------------------------------------------------------

-- Seconds spent in each 10 km/h speed band per finished drive. Scanning positions for a year
-- takes seconds, so each drive is analyzed once and kept here.
-- Band i covers [i*10, i*10+10) km/h; the last band is open-ended.
CREATE TABLE tesymate.drive_speed (
    drive_id   integer     PRIMARY KEY,
    car_id     smallint    NOT NULL,
    start_date timestamptz NOT NULL,
    seconds    integer[]   NOT NULL
);
CREATE INDEX drive_speed_car_start ON tesymate.drive_speed (car_id, start_date);

-- Simplified route of each finished drive, for drawing many drives on one map. Each drive is
-- simplified once (about 50 m tolerance) and kept as a Google encoded polyline.
CREATE TABLE tesymate.drive_route (
    drive_id   integer     PRIMARY KEY,
    car_id     smallint    NOT NULL,
    start_date timestamptz NOT NULL,
    points     integer     NOT NULL,
    polyline   text        NOT NULL
);
CREATE INDEX drive_route_car_start ON tesymate.drive_route (car_id, start_date);

-- ---------------------------------------------------------------------------------------------
-- Tags and notes
-- ---------------------------------------------------------------------------------------------

-- User-defined tags and notes on drives and charges, and place rules that tag new records.
-- Records live in TeslaMate's public schema (drives, charging_processes), so they are addressed
-- by (kind, item_id) without foreign keys; reads join the public tables and skip orphans.

-- Record kinds that can carry tags and notes. Adding a kind is one INSERT here.
CREATE TABLE tesymate.item_kinds (
    kind text PRIMARY KEY
);
INSERT INTO tesymate.item_kinds (kind) VALUES ('drive'), ('charge');

-- Which place a rule can match for each kind: drives by start or end, charges by location.
CREATE TABLE tesymate.rule_matches (
    kind  text NOT NULL REFERENCES tesymate.item_kinds (kind),
    match text NOT NULL,
    PRIMARY KEY (kind, match)
);
INSERT INTO tesymate.rule_matches (kind, match) VALUES
    ('drive', 'start'), ('drive', 'end'), ('charge', 'location');

-- A tag is defined once per car.
CREATE TABLE tesymate.tags (
    id         serial      PRIMARY KEY,
    car_id     smallint    NOT NULL,
    name       text        NOT NULL CHECK (length(name) BETWEEN 1 AND 40),
    color      text        NOT NULL DEFAULT '#8E8E93' CHECK (color ~ '^#[0-9A-Fa-f]{6}$'),
    sort       integer     NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (car_id, name)
);

-- The single pivot: which tag is on which record.
CREATE TABLE tesymate.item_tags (
    tag_id     integer     NOT NULL REFERENCES tesymate.tags (id) ON DELETE CASCADE,
    kind       text        NOT NULL REFERENCES tesymate.item_kinds (kind),
    item_id    integer     NOT NULL,
    source     text        NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'rule')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (kind, item_id, tag_id)
);
CREATE INDEX item_tags_tag ON tesymate.item_tags (tag_id, kind);

-- One free-text note per record.
CREATE TABLE tesymate.item_notes (
    kind       text        NOT NULL REFERENCES tesymate.item_kinds (kind),
    item_id    integer     NOT NULL,
    note       text        NOT NULL CHECK (length(note) BETWEEN 1 AND 1000),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (kind, item_id)
);

-- "Drives starting at Work -> Work", "charges at Home -> Home". A place is a TeslaMate geofence
-- or an address, never both.
CREATE TABLE tesymate.tag_rules (
    id          serial      PRIMARY KEY,
    tag_id      integer     NOT NULL REFERENCES tesymate.tags (id) ON DELETE CASCADE,
    kind        text        NOT NULL,
    match       text        NOT NULL,
    geofence_id integer,
    address_id  integer,
    enabled     boolean     NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (kind, match) REFERENCES tesymate.rule_matches (kind, match),
    CHECK ((geofence_id IS NULL) <> (address_id IS NULL))
);
CREATE INDEX tag_rules_tag ON tesymate.tag_rules (tag_id);

-- Rules run once per record: the highest finished record id already processed, per car and kind.
-- A tag removed by hand is therefore never put back by a rule.
CREATE TABLE tesymate.tag_rule_state (
    car_id       smallint NOT NULL,
    kind         text     NOT NULL REFERENCES tesymate.item_kinds (kind),
    last_item_id integer  NOT NULL,
    PRIMARY KEY (car_id, kind)
);

-- ---------------------------------------------------------------------------------------------
-- Notifications
-- ---------------------------------------------------------------------------------------------

-- One row of owner settings.
CREATE TABLE tesymate.notify_settings (
    id              boolean     PRIMARY KEY DEFAULT true CHECK (id),
    language        text        NOT NULL DEFAULT 'en',
    -- Types that start switched on and the owner switched off. Listing the switched-off ones
    -- means types added by a newer server start enabled.
    disabled_events text[]      NOT NULL DEFAULT '{}',
    -- Types that start switched off and the owner switched on.
    enabled_events  text[]      NOT NULL DEFAULT '{}',
    params          jsonb       NOT NULL DEFAULT '{}',
    -- The owner's time zone (IANA name, saved by the app) for reminders at a time of day.
    -- Empty means the server's own time zone.
    timezone        text        NOT NULL DEFAULT '',
    -- Per-car settings keyed by TeslaMate car ID:
    -- {"1": {"disabled": [...], "switched": [...], "params": {...}}}. A car not listed follows
    -- the general settings above.
    cars            jsonb       NOT NULL DEFAULT '{}',
    updated_at      timestamptz NOT NULL DEFAULT now()
);
INSERT INTO tesymate.notify_settings DEFAULT VALUES;

-- Direct channels the owner configures (ntfy, Telegram, Pushover, webhook). A channel gets every
-- type switched on in the settings. config holds the kind's settings including secrets (bot
-- tokens); the API never returns secret values.
CREATE TABLE tesymate.notify_channels (
    id              serial      PRIMARY KEY,
    kind            text        NOT NULL,
    name            text        NOT NULL,
    enabled         boolean     NOT NULL DEFAULT true,
    config          jsonb       NOT NULL DEFAULT '{}',
    created_at      timestamptz NOT NULL DEFAULT now(),
    last_success_at timestamptz,
    last_error      text,
    last_error_at   timestamptz
);

-- Phones paired for relay notifications. device_handle is issued by the relay; public_key is
-- the phone's X25519 key for end-to-end encrypted payloads, sent over this server's API only.
CREATE TABLE tesymate.notify_devices (
    device_handle text        PRIMARY KEY,
    public_key    bytea       NOT NULL CHECK (length(public_key) = 32),
    platform      text        NOT NULL,
    name          text        NOT NULL DEFAULT '',
    -- What the app on the phone can handle, for example "live_session" for the ongoing charge
    -- and drive notification. Phones that list nothing never get those updates.
    capabilities  text[]      NOT NULL DEFAULT '{}',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    last_status   text,
    last_sent_at  timestamptz
);

-- Events that fire once for good (a car update version, a server release).
CREATE TABLE tesymate.notify_sent (
    key     text        PRIMARY KEY,
    sent_at timestamptz NOT NULL DEFAULT now()
);

-- Small state that must survive restarts (per-car stale data flag).
CREATE TABLE tesymate.notify_state (
    key        text        PRIMARY KEY,
    value      text        NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- This server's identity at the relay: a random ID and an Ed25519 private key (seed). Kept in
-- the database rather than the optional /data volume so it survives container re-creation.
CREATE TABLE tesymate.relay_identity (
    id          boolean     PRIMARY KEY DEFAULT true CHECK (id),
    server_id   text        NOT NULL,
    private_key bytea       NOT NULL CHECK (length(private_key) = 32),
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- ---------------------------------------------------------------------------------------------
-- Acceleration runs
-- ---------------------------------------------------------------------------------------------

-- Timed acceleration runs (0-100 km/h and similar). The server measures them from TeslaMate's
-- MQTT speed ("mqtt"); older apps measured them with the phone's sensors and saved them through
-- the API ("imu_gps", "gps", "imu"). method is an open list: a newer client may send one this
-- server does not know. The car's own timing from public.positions is worked out on read, not
-- stored, because TeslaMate may write the positions of a run a few seconds later.
CREATE TABLE tesymate.accel_runs (
    id           serial      PRIMARY KEY,
    car_id       smallint    NOT NULL,
    -- The moment the car started to move.
    started_at   timestamptz NOT NULL,
    target_kmh   real        NOT NULL CHECK (target_kmh > 0 AND target_kmh <= 400),
    elapsed_ms   integer     NOT NULL CHECK (elapsed_ms BETWEEN 500 AND 60000),
    distance_m   real        CHECK (distance_m >= 0),
    peak_accel_g real        CHECK (peak_accel_g >= 0),
    method       text        NOT NULL CHECK (length(method) BETWEEN 1 AND 20),
    splits       jsonb,
    curve        jsonb,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX accel_runs_car ON tesymate.accel_runs (car_id, started_at DESC);

-- ---------------------------------------------------------------------------------------------
-- Easy pairing (feature "pairing"): the app asks for a one-minute code, the owner approves it in
-- the server's shell with `tesymate-server keys pair <code>`, and the app collects the new API
-- key, sealed to a public key it sent. The plaintext key is never stored here.
-- ---------------------------------------------------------------------------------------------

CREATE TABLE tesymate.pairings (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- SHA-256 of the secret handle the app polls with. The handle itself is never stored.
    claim_hash  bytea       NOT NULL UNIQUE,
    -- The code without its dash, e.g. ABCD2345. Unique while the row exists; rows are deleted
    -- once they expire or the key is collected.
    code        text        NOT NULL UNIQUE,
    -- The app's X25519 public key for this pairing only.
    public_key  bytea       NOT NULL,
    device_name text        NOT NULL DEFAULT '',
    -- The address (or IPv6 /64) the request came from, shown in the shell when approving.
    client      text        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    -- Approve before this time; after approval, collect the key before this time.
    expires_at  timestamptz NOT NULL,
    approved_at timestamptz,
    key_id      uuid REFERENCES tesymate.api_keys (id) ON DELETE SET NULL,
    -- The new API key sealed to public_key (tpe1, info "tesymate pair v1").
    sealed_key  text
);

CREATE INDEX pairings_expires_at ON tesymate.pairings (expires_at);
