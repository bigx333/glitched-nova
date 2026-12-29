package store

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// SaveDeletedMachine records that a sandbox is gone. The first record stays.
func (s *Store) SaveDeletedMachine(ctx context.Context, m protocol.DeletedMachine) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO deleted_machines (host_id, name, provider_id, sandbox_id, deleted_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT(host_id) DO NOTHING`,
		Args: []any{m.HostID, m.Name, string(m.ProviderID), m.SandboxID, timeToInt64(m.DeletedAt)},
	}})
	return err
}

// ListDeletedMachines returns the machines that are gone, newest first, with
// the number of chats kept from each. Subagents are not counted: they show
// under their parent.
func (s *Store) ListDeletedMachines(ctx context.Context) ([]protocol.DeletedMachine, error) {
	rows, err := s.readQuery(ctx, `SELECT m.host_id, m.name, m.provider_id, m.sandbox_id, m.deleted_at,
			(SELECT COUNT(*) FROM remote_threads_replica rt
				WHERE rt.host_id = m.host_id AND rt.thread_json <> '{}' AND rt.kind <> ?)
		FROM deleted_machines m ORDER BY m.deleted_at DESC, m.host_id`, string(protocol.ThreadKindSubagent))
	if err != nil {
		return nil, err
	}
	out := make([]protocol.DeletedMachine, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, protocol.DeletedMachine{
			HostID:     asString(r[0]),
			Name:       asString(r[1]),
			ProviderID: protocol.SandboxProviderID(asString(r[2])),
			SandboxID:  asString(r[3]),
			DeletedAt:  int64ToTime(asInt64(r[4])),
			Threads:    asInt(r[5]),
		})
	}
	return out, nil
}

// ForgetDeletedMachine removes the record of a deleted machine and every chat
// kept from it.
func (s *Store) ForgetDeletedMachine(ctx context.Context, hostID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM remote_messages_replica WHERE host_id = ?`, Args: []any{hostID}},
		{SQL: `DELETE FROM remote_turn_items_replica WHERE host_id = ?`, Args: []any{hostID}},
		{SQL: `DELETE FROM remote_threads_replica WHERE host_id = ?`, Args: []any{hostID}},
		{SQL: `DELETE FROM deleted_machines WHERE host_id = ?`, Args: []any{hostID}},
	})
	return err
}

// ListRemoteThreadReplicas returns the hub's copies of the threads of hostID,
// newest first.
func (s *Store) ListRemoteThreadReplicas(ctx context.Context, hostID string) ([]protocol.Thread, error) {
	rows, err := s.readQuery(ctx, `SELECT thread_json FROM remote_threads_replica
		WHERE host_id = ? AND thread_json <> '{}' ORDER BY updated_at DESC, thread_id`, strings.TrimSpace(hostID))
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Thread, 0, len(rows.Values))
	for _, r := range rows.Values {
		var th protocol.Thread
		if json.Unmarshal([]byte(asString(r[0])), &th) != nil || th.ID == "" {
			continue
		}
		th.HostID = hostID
		out = append(out, th)
	}
	return out, nil
}
