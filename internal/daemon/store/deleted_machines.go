package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// KeepDeletedMachine records that a machine is gone, with the threads in seen, which
// ends the copying of its chats. The first record stays: added is false for the next ones.
// With news, which came from its provider and can be late, the host and the
// sandbox become deleted too, and it returns ErrNotFound if that host is gone.
func (s *Store) KeepDeletedMachine(ctx context.Context, m protocol.DeletedMachine, seen []protocol.Thread, news bool) (added bool, err error) {
	err = s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		stmts := []sqlite.Statement{{
			SQL: `INSERT INTO deleted_machines (host_id, name, provider_id, sandbox_id, deleted_at, confirmed)
				VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(host_id) DO NOTHING`,
			Args: []any{m.HostID, m.Name, string(m.ProviderID), m.SandboxID, timeToInt64(m.DeletedAt), boolToInt(m.Confirmed)},
		}}
		if news {
			args := []any{m.SandboxID, m.HostID, string(m.ProviderID)}
			if err := hasRow(ctx, `SELECT 1 FROM hosts WHERE `+hostOfSandbox, args...)(w); err != nil {
				return err
			}
			args = append(args, timeToInt64(nowUTC()))
			stmts = append(stmts, sqlite.Statement{
				SQL: `UPDATE hosts SET sandbox_json = json_set(sandbox_json, '$.sandboxState', 'deleted'), status = 'offline', updated_at = ?4,
					last_error = CASE last_error WHEN '' THEN 'sandbox deleted on provider' ELSE last_error END WHERE ` + hostOfSandbox,
				Args: args,
			}, sqlite.Statement{
				SQL: `UPDATE sandbox_instances SET state = 'deleted', last_error = '', updated_at = ?4
					WHERE id = ?1 AND host_id IN ('', ?2) AND provider_id = ?3`,
				Args: args,
			})
		}
		// The first record had the last word on its chats.
		had, err := w.Query(ctx, `SELECT 1 FROM deleted_machines WHERE host_id = ?`, m.HostID)
		if err != nil {
			return err
		}
		for _, th := range seen {
			if len(had.Values) > 0 || s.closedReplicas[[2]string{m.HostID, th.ID}] {
				continue
			}
			stmt, err := threadMetaStatement(m.HostID, th.ID, th)
			if err != nil {
				return err
			}
			// A copy that came meanwhile is newer. One of only messages has no title yet.
			stmt.SQL += ` WHERE remote_threads_replica.thread_json = '{}' AND remote_threads_replica.host_id = excluded.host_id`
			stmts = append(stmts, stmt)
		}
		results, err := w.Transaction(ctx, stmts)
		if err != nil {
			return err
		}
		added = results[0].Changes > 0
		return nil
	})
	return added, err
}

// ListDeletedMachines returns the machines that are gone, newest first, with
// the number of chats kept from each. Subagents are not counted: they show
// under their parent. Crew are, though they are of the same kind.
func (s *Store) ListDeletedMachines(ctx context.Context) ([]protocol.DeletedMachine, error) {
	rows, err := s.readQuery(ctx, `SELECT m.host_id, m.name, m.provider_id, m.sandbox_id, m.deleted_at,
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
			Threads:    asInt(r[5]),
		})
	}
	return out, nil
}

// stillKept checks that m has its record. Forgetting it may come after someone
// else did, when another machine or the same one has its host ID.
func stillKept(ctx context.Context, m protocol.DeletedMachine) func(*sqlite.DB) error {
	return hasRow(ctx, `SELECT 1 FROM deleted_machines WHERE host_id = ? AND sandbox_id = ? AND deleted_at = ?`,
		m.HostID, m.SandboxID, timeToInt64(m.DeletedAt))
}

// keptThreads selects the threads that the hub has anything of from the host ?1.
const keptThreads = `SELECT thread_id FROM remote_threads_replica WHERE host_id = ?1
	UNION SELECT thread_id FROM remote_messages_replica WHERE host_id = ?1
	UNION SELECT thread_id FROM remote_turn_items_replica WHERE host_id = ?1
	UNION SELECT thread_id FROM remote_visuals_replica WHERE host_id = ?1`

// DeleteKeptChats removes every chat kept from a deleted machine, but not what is
// of another host by now. This and the next two return ErrNotFound if m was
// forgotten meanwhile.
func (s *Store) DeleteKeptChats(ctx context.Context, m protocol.DeletedMachine) error {
	rows, err := s.readQuery(ctx, keptThreads, m.HostID)
	if err != nil {
		return err
	}
	for _, r := range rows.Values {
		if err := s.deleteThreadCopy(ctx, m.HostID, asString(r[0]), stillKept(ctx, m)); err != nil {
			return err
		}
	}
	return s.lockedIf(ctx, stillKept(ctx, m), func(*sqlite.DB) error { return nil }) // There may be no chats.
}

// ForgetEmptyMachine removes the record of m if nothing else is left of it: no
// host, chats or subagents. It never deletes any of those.
func (s *Store) ForgetEmptyMachine(ctx context.Context, m protocol.DeletedMachine) error {
	return s.writeIf(ctx, hasRow(ctx, `SELECT 1 FROM deleted_machines m WHERE host_id = ?1 AND sandbox_id = ?2 AND deleted_at = ?3
		AND NOT EXISTS (SELECT 1 FROM hosts WHERE id = ?1)
		AND NOT EXISTS (`+keptThreads+`)
		AND NOT EXISTS (`+peerSubagentsOnHost+`)`, m.HostID, m.SandboxID, timeToInt64(m.DeletedAt)),
		sqlite.Statement{SQL: `DELETE FROM deleted_machines WHERE host_id = ?`, Args: []any{m.HostID}})
}

// ForgetDeletedMachine removes the record of a deleted machine, and the host and
// sandbox that one deleted by its provider still has.
func (s *Store) ForgetDeletedMachine(ctx context.Context, m protocol.DeletedMachine) error {
	h := protocol.Host{ID: m.HostID, Sandbox: &protocol.HostSandboxMeta{ProviderID: m.ProviderID, SandboxID: m.SandboxID}}
	_, err := s.deleteSandbox(ctx, h, stillKept(ctx, m), sqlite.Statement{SQL: `DELETE FROM deleted_machines WHERE host_id = ?`, Args: []any{m.HostID}})
	return err
}

// CloseReplica ends the copying of a thread that was deleted. A read that was
// under way must not bring it back.
func (s *Store) CloseReplica(hostID, threadID string) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closedReplicas == nil {
		s.closedReplicas = make(map[[2]string]bool)
	}
	s.closedReplicas[[2]string{hostID, threadID}] = true
}

// OpenReplicas lets the threads of a sandbox that is back, and their visuals, be
// copied again. Like AddSandbox, it returns ErrNotFound if the sandbox is gone.
func (s *Store) OpenReplicas(ctx context.Context, sb protocol.SandboxInstance, since uint64) error {
	return s.lockedIf(ctx, s.notGone(ctx, sb, since), func(*sqlite.DB) error {
		maps.DeleteFunc(s.closedReplicas, func(k [2]string, _ bool) bool { return k[0] == sb.HostID })
		maps.DeleteFunc(s.deletedRemote, func(k [2]string, _ bool) bool { return k[0] == sb.HostID })
		return nil
	})
}

// copiesHost reports whether the hub copies the chats of a machine: one that it has,
// and that isn't on record as deleted. A read that was under way as the machine was
// removed or deleted must not bring back what went with it, or put an older state
// over the last one. The caller holds writeMu.
func (s *Store) copiesHost(ctx context.Context, hostID string) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM hosts WHERE id = ?1 AND NOT EXISTS (SELECT 1 FROM deleted_machines WHERE host_id = ?1)`, hostID)
	return err == nil && len(rows.Values) > 0, err
}

// replicaClosed reports whether a thread of a machine is not copied, or no longer.
// Everything that writes a copy asks it. The caller holds writeMu.
func (s *Store) replicaClosed(ctx context.Context, hostID, threadID string) (bool, error) {
	if s.closedReplicas[[2]string{hostID, threadID}] {
		return true, nil
	}
	copied, err := s.copiesHost(ctx, hostID)
	return !copied, err
}

// WithoutClosed drops the threads of a machine that aren't copied any longer.
func (s *Store) WithoutClosed(ctx context.Context, hostID string, threads []protocol.Thread) []protocol.Thread {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if copied, err := s.copiesHost(ctx, hostID); err == nil && !copied {
		return nil
	}
	return slices.DeleteFunc(threads, func(th protocol.Thread) bool { return s.closedReplicas[[2]string{hostID, th.ID}] })
}

// UpdateKeptThread changes a thread kept from a deleted machine.
func (s *Store) UpdateKeptThread(ctx context.Context, th protocol.Thread) error {
	th.Title = ThreadTitle(th.Title)
	raw, err := json.Marshal(th.ToStore())
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE remote_threads_replica SET thread_json = ? WHERE thread_id = ? AND host_id = ?`,
		Args: []any{string(raw), th.ID, th.HostID},
	}})
	return err
}

// CountRemoteThreadReplicas counts the threads of hostID of which the hub has a
// copy, also those of which it only has the messages so far.
func (s *Store) CountRemoteThreadReplicas(ctx context.Context, hostID string) (int, error) {
	rows, err := s.readQuery(ctx, `SELECT COUNT(*) FROM remote_threads_replica WHERE host_id = ?`, hostID)
	if err != nil || len(rows.Values) == 0 {
		return 0, err
	}
	return asInt(rows.Values[0][0]), nil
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
