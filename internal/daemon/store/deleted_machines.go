package store

import (
	"context"
	"encoding/json"
	"maps"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// SaveDeletedMachine records that a sandbox is gone or was removed. The first
// record stays, except that a removed sandbox can be deleted later.
func (s *Store) SaveDeletedMachine(ctx context.Context, m protocol.DeletedMachine) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO deleted_machines (host_id, name, provider_id, sandbox_id, deleted_at, removed)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(host_id) DO UPDATE SET deleted_at = excluded.deleted_at, removed = 0
			WHERE deleted_machines.removed = 1 AND excluded.removed = 0`,
		Args: []any{m.HostID, m.Name, string(m.ProviderID), m.SandboxID, timeToInt64(m.DeletedAt), boolToInt(m.Removed)},
	}})
	return err
}

// ListDeletedMachines returns the machines that are gone, newest first, with
// the number of chats kept from each. Subagents are not counted: they show
// under their parent. Crew are, though they are of the same kind.
func (s *Store) ListDeletedMachines(ctx context.Context) ([]protocol.DeletedMachine, error) {
	rows, err := s.readQuery(ctx, `SELECT m.host_id, m.name, m.provider_id, m.sandbox_id, m.deleted_at, m.removed,
			(SELECT COUNT(*) FROM remote_threads_replica rt
				WHERE rt.host_id = m.host_id AND rt.thread_json <> '{}' AND (rt.kind <> ? OR COALESCE(json_extract(rt.thread_json, '$.captainId'), '') <> ''))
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
			Removed:    asInt(r[5]) != 0,
			Threads:    asInt(r[6]),
		})
	}
	return out, nil
}

// ForgetDeletedMachine removes the record of a deleted machine and every chat
// kept from it.
func (s *Store) ForgetDeletedMachine(ctx context.Context, hostID string) error {
	rows, err := s.readQuery(ctx, `SELECT thread_id FROM remote_threads_replica WHERE host_id = ?`, hostID)
	if err != nil {
		return err
	}
	for _, r := range rows.Values {
		if err := s.DeleteRemoteThreadHistoryCache(ctx, asString(r[0])); err != nil {
			return err
		}
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM deleted_machines WHERE host_id = ?`, Args: []any{hostID}}})
	return err
}

// CloseReplicas ends the copying of a thread, or of a whole host when threadID
// is empty. A read that was under way must not bring back what was deleted, or
// put an older state over the last one.
func (s *Store) CloseReplicas(hostID, threadID string) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closedReplicas == nil {
		s.closedReplicas = make(map[[2]string]bool)
	}
	s.closedReplicas[[2]string{hostID, threadID}] = true
}

// OpenReplicas undoes CloseReplicas for a host and all its threads, because the
// machine can be reached again.
func (s *Store) OpenReplicas(hostID string) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	maps.DeleteFunc(s.closedReplicas, func(key [2]string, _ bool) bool { return key[0] == hostID })
}

// ReturnRemovedMachine drops the record of a removed machine that is back. The
// copies of its chats stay and are brought up to date like those of any machine.
func (s *Store) ReturnRemovedMachine(ctx context.Context, hostID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM deleted_machines WHERE host_id = ? AND removed = 1`, Args: []any{hostID}}})
	return err
}

// replicaClosed reports whether CloseReplicas covers a thread. The caller holds writeMu.
func (s *Store) replicaClosed(hostID, threadID string) bool {
	return s.closedReplicas[[2]string{hostID, ""}] || s.closedReplicas[[2]string{hostID, threadID}]
}

// UpdateKeptThread changes a thread kept from a deleted machine.
func (s *Store) UpdateKeptThread(ctx context.Context, th protocol.Thread) error {
	raw, err := json.Marshal(th)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE remote_threads_replica SET thread_json = ? WHERE thread_id = ? AND host_id = ?`,
		Args: []any{string(raw), th.ID, th.HostID},
	}})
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
