-- Easy pairing (feature "pairing"): the app asks for a one-minute code, the owner approves it in
-- the server's shell with `tesymate-server keys pair <code>`, and the app collects the new API
-- key, sealed to a public key it sent. The plaintext key is never stored here.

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
