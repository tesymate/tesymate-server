package store

import (
	"context"
	"encoding/json"
)

// LiveStates returns the last saved live fields per car (tesymate.live_state).
func (s *Store) LiveStates(ctx context.Context) (map[int32]map[string]any, error) {
	rows, err := s.db.Query(ctx, `SELECT car_id, fields FROM tesymate.live_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int32]map[string]any{}
	for rows.Next() {
		var id int32
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		m := map[string]any{}
		if err := json.Unmarshal(raw, &m); err != nil {
			continue // a corrupt row only costs the restore
		}
		out[id] = m
	}
	return out, rows.Err()
}

func (s *Store) SaveLiveState(ctx context.Context, carID int32, fields map[string]any) error {
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `
		INSERT INTO tesymate.live_state (car_id, fields, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (car_id) DO UPDATE SET fields = EXCLUDED.fields, updated_at = now()`, carID, raw)
	return err
}
