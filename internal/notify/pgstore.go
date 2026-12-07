package notify

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned for a missing channel or device.
var ErrNotFound = errors.New("not found")

// PGStore implements Store on the tesymate schema (migrations 0006, 0008, 0009, 0010, 0014; 0012 and 0013 for the unused unit columns).
type PGStore struct{ DB *pgxpool.Pool }

var _ Store = (*PGStore)(nil)

func (s *PGStore) Settings(ctx context.Context) (Settings, error) {
	var st Settings
	var params, cars []byte
	err := s.DB.QueryRow(ctx, `SELECT language, disabled_events, enabled_events, params, timezone, cars
		FROM tesymate.notify_settings`).
		Scan(&st.Language, &st.Disabled, &st.Switched, &params, &st.Timezone, &cars)
	if errors.Is(err, pgx.ErrNoRows) {
		return Settings{Language: "en"}, nil
	}
	if err != nil {
		return st, err
	}
	_ = json.Unmarshal(params, &st.Params)
	// JSON object keys are strings; encoding/json reads them into int32 map keys.
	_ = json.Unmarshal(cars, &st.Cars)
	return st, nil
}

func (s *PGStore) SaveSettings(ctx context.Context, st Settings) error {
	params, _ := json.Marshal(st.Params)
	if st.Cars == nil {
		st.Cars = map[int32]CarSettings{}
	}
	cars, _ := json.Marshal(st.Cars)
	if st.Disabled == nil {
		st.Disabled = []string{}
	}
	if st.Switched == nil {
		st.Switched = []string{}
	}
	_, err := s.DB.Exec(ctx, `
		INSERT INTO tesymate.notify_settings (id, language, disabled_events, enabled_events, params, timezone, cars, updated_at)
		VALUES (true, $1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (id) DO UPDATE SET language = $1, disabled_events = $2, enabled_events = $3, params = $4,
			timezone = $5, cars = $6, updated_at = now()`,
		st.Language, st.Disabled, st.Switched, params, st.Timezone, cars)
	return err
}

const channelCols = `id, kind, name, enabled, config, last_success_at, last_error, last_error_at`

func scanChannel(row pgx.CollectableRow) (Channel, error) {
	var c Channel
	var cfg []byte
	err := row.Scan(&c.ID, &c.Kind, &c.Name, &c.Enabled, &cfg, &c.LastSuccessAt, &c.LastError, &c.LastErrorAt)
	if err == nil {
		err = json.Unmarshal(cfg, &c.Config)
	}
	return c, err
}

func (s *PGStore) Channels(ctx context.Context) ([]Channel, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+channelCols+` FROM tesymate.notify_channels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanChannel)
}

func (s *PGStore) Channel(ctx context.Context, id int32) (Channel, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+channelCols+` FROM tesymate.notify_channels WHERE id = $1`, id)
	if err != nil {
		return Channel{}, err
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanChannel)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (s *PGStore) CreateChannel(ctx context.Context, c Channel) (Channel, error) {
	cfg, _ := json.Marshal(c.Config)
	rows, err := s.DB.Query(ctx, `
		INSERT INTO tesymate.notify_channels (kind, name, enabled, config)
		VALUES ($1, $2, $3, $4) RETURNING `+channelCols, c.Kind, c.Name, c.Enabled, cfg)
	if err != nil {
		return Channel{}, err
	}
	return pgx.CollectExactlyOneRow(rows, scanChannel)
}

func (s *PGStore) UpdateChannel(ctx context.Context, c Channel) (Channel, error) {
	cfg, _ := json.Marshal(c.Config)
	rows, err := s.DB.Query(ctx, `
		UPDATE tesymate.notify_channels SET name = $2, enabled = $3, config = $4
		WHERE id = $1 RETURNING `+channelCols, c.ID, c.Name, c.Enabled, cfg)
	if err != nil {
		return Channel{}, err
	}
	out, err := pgx.CollectExactlyOneRow(rows, scanChannel)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	return out, err
}

func (s *PGStore) DeleteChannel(ctx context.Context, id int32) error {
	tag, err := s.DB.Exec(ctx, `DELETE FROM tesymate.notify_channels WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *PGStore) ChannelResult(ctx context.Context, id int32, sendErr error) error {
	if sendErr == nil {
		_, err := s.DB.Exec(ctx, `UPDATE tesymate.notify_channels SET last_success_at = now(), last_error = NULL, last_error_at = NULL WHERE id = $1`, id)
		return err
	}
	msg := sendErr.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	_, err := s.DB.Exec(ctx, `UPDATE tesymate.notify_channels SET last_error = $2, last_error_at = now() WHERE id = $1`, id, msg)
	return err
}

func (s *PGStore) Devices(ctx context.Context) ([]Device, error) {
	rows, err := s.DB.Query(ctx, `
		SELECT device_handle, public_key, platform, name, created_at, last_status, last_sent_at, capabilities
		FROM tesymate.notify_devices ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Device, error) {
		var d Device
		err := row.Scan(&d.Handle, &d.PublicKey, &d.Platform, &d.Name, &d.CreatedAt, &d.LastStatus, &d.LastSentAt, &d.Capabilities)
		return d, err
	})
}

// SaveDevice inserts or replaces a device (re-pairing rotates the key).
func (s *PGStore) SaveDevice(ctx context.Context, d Device) (Device, error) {
	err := s.DB.QueryRow(ctx, `
		INSERT INTO tesymate.notify_devices (device_handle, public_key, platform, name, capabilities)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (device_handle) DO UPDATE SET public_key = $2, platform = $3, name = $4, capabilities = $5, updated_at = now()
		RETURNING created_at`, d.Handle, d.PublicKey, d.Platform, d.Name, caps(d.Capabilities)).Scan(&d.CreatedAt)
	return d, err
}

func caps(c []string) []string {
	if c == nil {
		return []string{}
	}
	return c
}

func (s *PGStore) DeleteDevice(ctx context.Context, handle string) error {
	tag, err := s.DB.Exec(ctx, `DELETE FROM tesymate.notify_devices WHERE device_handle = $1`, handle)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *PGStore) DeviceResult(ctx context.Context, handle, status string) error {
	_, err := s.DB.Exec(ctx, `UPDATE tesymate.notify_devices SET last_status = $2, last_sent_at = now() WHERE device_handle = $1`, handle, status)
	return err
}

func (s *PGStore) MarkSent(ctx context.Context, key string) (bool, error) {
	tag, err := s.DB.Exec(ctx, `INSERT INTO tesymate.notify_sent (key) VALUES ($1) ON CONFLICT DO NOTHING`, key)
	return err == nil && tag.RowsAffected() == 1, err
}

func (s *PGStore) State(ctx context.Context, key string) (string, error) {
	var v string
	err := s.DB.QueryRow(ctx, `SELECT value FROM tesymate.notify_state WHERE key = $1`, key).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *PGStore) SetState(ctx context.Context, key, value string) error {
	_, err := s.DB.Exec(ctx, `
		INSERT INTO tesymate.notify_state (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()`, key, value)
	return err
}

// RelayIdentity loads the server's relay identity, creating it on first use.
func (s *PGStore) RelayIdentity(ctx context.Context) (string, ed25519.PrivateKey, error) {
	var id string
	var seed []byte
	err := s.DB.QueryRow(ctx, `SELECT server_id, private_key FROM tesymate.relay_identity`).Scan(&id, &seed)
	if errors.Is(err, pgx.ErrNoRows) {
		newID, key, err := NewIdentity()
		if err != nil {
			return "", nil, err
		}
		// Two servers starting at once: the second insert loses and reads the winner.
		if _, err := s.DB.Exec(ctx, `INSERT INTO tesymate.relay_identity (server_id, private_key) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			newID, key.Seed()); err != nil {
			return "", nil, err
		}
		err = s.DB.QueryRow(ctx, `SELECT server_id, private_key FROM tesymate.relay_identity`).Scan(&id, &seed)
		if err != nil {
			return "", nil, err
		}
	} else if err != nil {
		return "", nil, err
	}
	return id, ed25519.NewKeyFromSeed(seed), nil
}
