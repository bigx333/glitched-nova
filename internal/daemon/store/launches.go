package store

import (
	"context"
	"encoding/json"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// LaunchRecord is a launch with the request it was started with.
type LaunchRecord struct {
	Launch protocol.Launch
	Params protocol.LaunchStartParams
}

// SaveLaunch inserts or replaces a launch.
func (s *Store) SaveLaunch(ctx context.Context, rec LaunchRecord) error {
	launch, err := json.Marshal(rec.Launch)
	if err != nil {
		return err
	}
	params, err := json.Marshal(rec.Params)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO launches (id, launch_json, params_json) VALUES (?, ?, ?)
		      ON CONFLICT(id) DO UPDATE SET launch_json = excluded.launch_json, params_json = excluded.params_json`,
		Args: []any{rec.Launch.ID, string(launch), string(params)},
	}})
	return err
}

// ListLaunches returns every stored launch.
func (s *Store) ListLaunches(ctx context.Context) ([]LaunchRecord, error) {
	rows, err := s.readQuery(ctx, `SELECT launch_json, params_json FROM launches ORDER BY id`)
	if err != nil {
		return nil, err
	}
	out := make([]LaunchRecord, 0, len(rows.Values))
	for _, r := range rows.Values {
		var rec LaunchRecord
		if json.Unmarshal([]byte(asString(r[0])), &rec.Launch) != nil || json.Unmarshal([]byte(asString(r[1])), &rec.Params) != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

// DeleteLaunch removes a launch.
func (s *Store) DeleteLaunch(ctx context.Context, id string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM launches WHERE id = ?`, Args: []any{id}}})
	return err
}
