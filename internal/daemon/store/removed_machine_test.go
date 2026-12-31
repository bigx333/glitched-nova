package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// A message of the same text doesn't show that a queued one was sent: its files can differ.
func TestLastCopyKeepsQueuedMessages(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	addHosts(t, s, "host")
	at := time.Now().UTC()
	queued := func(id string) protocol.QueuedMessage {
		return protocol.QueuedMessage{ID: id, ThreadID: "thr", Text: "text of " + id, CreatedAt: at}
	}
	p := protocol.MessageListParams{ThreadID: "thr"}
	if err := s.UpsertRemoteThreadHistoryCache(ctx, "host", p, protocol.MessageListResult{HighSeq: 1, Queue: []protocol.QueuedMessage{queued("lost"), queued("listed")}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToRemoteThreadHistoryCache(ctx, "host", p, protocol.MessageListResult{
		HighSeq:  2,
		Messages: []protocol.Message{{ID: "msg", ThreadID: "thr", Role: protocol.RoleUser, Text: "text of lost", CreatedAt: at.Add(time.Second)}},
		Queue:    []protocol.QueuedMessage{queued("listed")},
	}); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.GetRemoteThreadHistoryCache(ctx, p)
	if err != nil || len(got.Queue) != 2 || got.Queue[0].ID != "listed" || got.Queue[1].ID != "lost" {
		t.Fatalf("queue = %+v, %v", got.Queue, err)
	}
}

func TestOpenReplicasLetsVisualsIn(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	hosts := map[string]string{"back": "host", "deleted": "other"}
	save := func(thread string) error {
		return s.SaveRemoteVisual(ctx, RemoteVisualRecord{HostID: hosts[thread], VisualRecord: VisualRecord{
			ID: "vis_" + thread, ThreadID: thread, Kind: protocol.VisualKindHTML, Version: 1, StoragePath: "/x", CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}})
	}
	for thread, host := range hosts {
		if err := s.UpsertRemoteThreadReplicaMeta(ctx, host, protocol.Thread{ID: thread}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteRemoteThreadHistoryCache(ctx, host, thread); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteRemoteThreadHistoryCache(ctx, host, thread); err != nil { // As a subagent, say.
			t.Fatal(err)
		}
		if err := save(thread); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a visual of a deleted thread: %v", err)
		}
	}
	sb := protocol.SandboxInstance{ID: "sbx", ProviderID: protocol.SandboxProviderBoat, HostID: "host"}
	machine := protocol.Host{ID: "host", Sandbox: &protocol.HostSandboxMeta{ProviderID: sb.ProviderID, SandboxID: sb.ID}}
	open := func(since uint64, want error) {
		t.Helper()
		if err := s.OpenReplicas(ctx, sb, since); !errors.Is(err, want) {
			t.Fatalf("open the copies: %v, want %v", err, want)
		}
	}
	before := s.SandboxRemovals()
	_ = s.DeleteSandbox(ctx, machine) // It has no record, but is remembered.
	open(before, ErrNotFound)
	if err := save("back"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a list from before the removal opened the copies: %v", err)
	}
	kept := protocol.DeletedMachine{HostID: "host", DeletedAt: time.Now()}
	if _, err := s.KeepDeletedMachine(ctx, kept, nil, false); err != nil {
		t.Fatal(err)
	}
	open(s.SandboxRemovals(), ErrNotFound)
	if err := save("back"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the copies of a deleted machine were opened: %v", err)
	}
	if err := s.ForgetDeletedMachine(ctx, kept); err != nil {
		t.Fatal(err)
	}
	open(s.SandboxRemovals(), nil)
	if err := save("back"); err != nil {
		t.Error(err)
	}
	if err := save("deleted"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a visual of a thread deleted elsewhere: %v", err)
	}
}

// A list can be older than the news that its sandbox is gone, which removes
// nothing. And a machine is only forgotten with the record it was asked for.
func TestDeletedMachineKeepsItsState(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	sb := protocol.SandboxInstance{ID: "sb", ProviderID: protocol.SandboxProviderBoat, HostID: "h", State: "running"}
	host := protocol.Host{ID: "h", Name: "box", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: sb.ProviderID, SandboxID: "sb", SandboxState: "running"}}
	if _, err := s.AddSandbox(ctx, sb, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSandboxHost(ctx, host, "sb"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m := protocol.DeletedMachine{HostID: "h", ProviderID: sb.ProviderID, SandboxID: "sb", DeletedAt: now}
	if added, err := s.KeepDeletedMachine(ctx, m, []protocol.Thread{{ID: "th", Title: "Chat"}}, true); err != nil || !added {
		t.Fatalf("added %t, %v", added, err)
	}
	for name, save := range map[string]func() error{
		"AddSandbox":      func() error { _, err := s.AddSandbox(ctx, sb, s.SandboxRemovals()); return err },
		"UpdateSandbox":   func() error { _, err := s.UpdateSandbox(ctx, sb); return err },
		"SaveSandboxHost": func() error { _, err := s.SaveSandboxHost(ctx, host, "sb"); return err },
	} {
		if err := save(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of a deleted sandbox: %v", name, err)
		}
	}
	gotSb, _ := s.GetSandbox(ctx, "sb")
	gotHost, _ := s.GetHost(ctx, "h")
	if gotSb.State != "deleted" || gotHost.Sandbox == nil || gotHost.Sandbox.SandboxState != "deleted" {
		t.Errorf("states: %q, %+v", gotSb.State, gotHost.Sandbox)
	}

	earlier := m
	earlier.DeletedAt = now.Add(-time.Minute)
	if err := s.DeleteKeptChats(ctx, earlier); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete the chats of an earlier record: %v", err)
	}
	if err := s.ForgetDeletedMachine(ctx, earlier); !errors.Is(err, ErrNotFound) {
		t.Errorf("forget an earlier record: %v", err)
	}
	if left, err := s.ListRemoteThreadReplicas(ctx, "h"); err != nil || len(left) != 1 {
		t.Errorf("chats = %+v, %v", left, err)
	}
	if err := errors.Join(s.DeleteKeptChats(ctx, m), s.ForgetDeletedMachine(ctx, m)); err != nil {
		t.Fatal(err)
	}
	_, sbErr := s.GetSandbox(ctx, "sb")
	_, hostErr := s.GetHost(ctx, "h")
	if left, err := s.ListRemoteThreadReplicas(ctx, "h"); err != nil || len(left) != 0 || !errors.Is(sbErr, ErrNotFound) || !errors.Is(hostErr, ErrNotFound) {
		t.Errorf("left: %+v, %v, sandbox %v, host %v", left, err, sbErr, hostErr)
	}
}

// What another machine wrote, or a newer read, isn't the kept machine's to change.
func TestKeptChatsLeaveOtherCopiesAlone(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	addHosts(t, s, "h", "fork")
	copyOf := func(host, id, title string) {
		t.Helper()
		if err := s.UpsertRemoteThreadReplicaMeta(ctx, host, protocol.Thread{ID: id, Title: title}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(host string, want map[string]string) {
		t.Helper()
		list, err := s.ListRemoteThreadReplicas(ctx, host)
		got := make(map[string]string)
		for _, th := range list {
			got[th.ID] = th.Title
		}
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("chats of %s = %v, %v, want %v", host, got, err, want)
		}
	}
	copyOf("h", "read", "New title")
	copyOf("fork", "forked", "On the fork")
	// The messages of a chat can come before the chat itself.
	if err := s.UpsertRemoteThreadHistoryCache(ctx, "h", protocol.MessageListParams{ThreadID: "untitled"}, protocol.MessageListResult{
		Messages: []protocol.Message{{ID: "msg", ThreadID: "untitled", Role: protocol.RoleUser, Text: "hi", CreatedAt: time.Now()}},
	}); err != nil {
		t.Fatal(err)
	}
	m := protocol.DeletedMachine{HostID: "h", ProviderID: protocol.SandboxProviderBoat, SandboxID: "sb", DeletedAt: time.Now()}
	seen := []protocol.Thread{{ID: "read", Title: "Old title"}, {ID: "forked", Title: "Old title"}, {ID: "untitled", Title: "Seen"}, {ID: "moves", Title: "Seen"}}
	if _, err := s.KeepDeletedMachine(ctx, m, seen, false); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteHost(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	check("h", map[string]string{"read": "New title", "untitled": "Seen", "moves": "Seen"})
	check("fork", map[string]string{"forked": "On the fork"})

	// The automatic cleanup takes no chats.
	if err := s.ForgetEmptyMachine(ctx, m); !errors.Is(err, ErrNotFound) {
		t.Errorf("forget a machine with chats: %v", err)
	}
	if err := s.moveRecord(ctx, "moves", "fork"); err != nil {
		t.Fatal(err)
	}
	copyOf("fork", "moves", "On the fork")
	page := protocol.MessageListParams{ThreadID: "moves"}
	if err := s.UpsertRemoteThreadHistoryCache(ctx, "fork", page, protocol.MessageListResult{
		Messages: []protocol.Message{{ID: "msg2", ThreadID: "moves", Role: protocol.RoleUser, Text: "hi", CreatedAt: time.Now()}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRemoteThreadHistoryCache(ctx, "h", "moves"); err != nil {
		t.Error(err)
	}
	check("fork", map[string]string{"forked": "On the fork", "moves": "On the fork"})
	if err := s.DeleteKeptChats(ctx, m); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.GetRemoteThreadHistoryCache(ctx, page); err != nil || len(got.Messages) != 1 {
		t.Errorf("messages of the fork = %+v, %v", got.Messages, err)
	}
	check("h", map[string]string{})
	check("fork", map[string]string{"forked": "On the fork", "moves": "On the fork"})
	earlier := m
	earlier.DeletedAt = m.DeletedAt.Add(-time.Minute)
	if err := s.ForgetEmptyMachine(ctx, earlier); !errors.Is(err, ErrNotFound) {
		t.Errorf("forget an earlier record: %v", err)
	}
	if err := s.DeleteKeptChats(ctx, earlier); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete no chats of an earlier record: %v", err)
	}
	if err := s.ForgetEmptyMachine(ctx, m); err != nil {
		t.Error(err)
	}
}

// moveRecord has the fork of a machine take over a thread, whether or not the
// machine's own is still there. A mere claim doesn't.
func (s *Store) moveRecord(ctx context.Context, threadID, hostID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `INSERT INTO remote_threads_replica (thread_id, host_id, updated_at) VALUES (?, ?, 0)
		ON CONFLICT(thread_id) DO UPDATE SET host_id = excluded.host_id`, Args: []any{threadID, hostID}}})
	return err
}

// A copy can move to a fork after the chats to delete were listed.
func TestDeleteKeptChatsWhileOneMoves(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for i := range 40 {
		m := protocol.DeletedMachine{HostID: fmt.Sprint("h", i), DeletedAt: time.Now()}
		var seen []protocol.Thread
		for j := range 10 {
			seen = append(seen, protocol.Thread{ID: fmt.Sprintf("th%d-%d", i, j)})
		}
		if _, err := s.KeepDeletedMachine(ctx, m, seen, false); err != nil {
			t.Fatal(err)
		}
		fork := m.HostID + "-fork"
		addHosts(t, s, fork)
		var moved error
		var wg sync.WaitGroup
		wg.Go(func() {
			if moved = s.moveRecord(ctx, seen[9].ID, fork); moved == nil {
				moved = s.UpsertRemoteThreadReplicaMeta(ctx, fork, seen[9])
			}
		})
		err := s.DeleteKeptChats(ctx, m)
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.ListRemoteThreadReplicas(ctx, fork)
		if err != nil || moved == nil && len(list) != 1 {
			t.Fatalf("round %d: the fork's copy = %+v, %v", i, list, err)
		}
	}
}

// The visuals of a fork can be copied before its chats, so the chat is still on
// the machine that was deleted.
func TestForgetLeavesTheVisualsOfAFork(t *testing.T) {
	ctx := context.Background()
	for name, forget := range map[string]func(*Store, protocol.DeletedMachine) error{
		"one chat": func(s *Store, m protocol.DeletedMachine) error {
			return s.DeleteRemoteThreadHistoryCache(ctx, m.HostID, "th")
		},
		"the machine": func(s *Store, m protocol.DeletedMachine) error { return s.DeleteKeptChats(ctx, m) },
	} {
		for _, moved := range []bool{false, true} {
			dir := t.TempDir()
			s, err := Open(ctx, Options{DataDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			addHosts(t, s, "fork")
			save := func(host, id string) error {
				path := filepath.Join(dir, id)
				if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				return s.SaveRemoteVisual(ctx, RemoteVisualRecord{HostID: host, VisualRecord: VisualRecord{
					ID: id, ThreadID: "th", Kind: protocol.VisualKindHTML, Version: 1, StoragePath: path, CreatedAt: time.Now(), UpdatedAt: time.Now(),
				}})
			}
			m := protocol.DeletedMachine{HostID: "h", DeletedAt: time.Now()}
			_, err = s.KeepDeletedMachine(ctx, m, []protocol.Thread{{ID: "th"}}, false)
			if err := errors.Join(err, save("h", "old"), save("fork", "live")); err != nil {
				t.Fatal(err)
			}
			if moved {
				if err := s.UpsertRemoteThreadReplicaMeta(ctx, "fork", protocol.Thread{ID: "th"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.ForgetEmptyMachine(ctx, m); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s, moved %t: forget a machine with visuals: %v", name, moved, err)
			}
			if err := forget(s, m); err != nil {
				t.Fatal(err)
			}
			if err := save("fork", "later"); err != nil {
				t.Errorf("%s, moved %t: save a visual of the fork: %v", name, moved, err)
			}
			if err := save("h", "late"); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s, moved %t: save a visual of the deleted machine: %v", name, moved, err)
			}
			left, err := s.ListRemoteVisuals(ctx, "th")
			if err != nil || len(left) != 2 || left[0].ID != "live" || left[1].ID != "later" {
				t.Errorf("%s, moved %t: visuals = %+v, %v", name, moved, left, err)
			}
			_, live := os.Stat(filepath.Join(dir, "live"))
			_, old := os.Stat(filepath.Join(dir, "old"))
			if live != nil || !errors.Is(old, os.ErrNotExist) {
				t.Errorf("%s, moved %t: the fork's file: %v, the machine's: %v", name, moved, live, old)
			}
		}
	}
}

// An older page from a fork takes over the chat, but the rows that only the
// original had stay the original's. Forgetting one leaves those of the other.
func TestForgetLeavesTheMessagesOfTheOther(t *testing.T) {
	ctx := context.Background()
	for _, first := range []string{"h", "fork"} {
		s, err := Open(ctx, Options{DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		addHosts(t, s, "h", "fork")
		at := time.Now()
		page := func(id string, at time.Time) protocol.MessageListResult {
			return protocol.MessageListResult{
				Messages:  []protocol.Message{{ID: id, ThreadID: "th", Role: protocol.RoleUser, Text: id, CreatedAt: at}},
				TurnItems: []protocol.TurnItem{{ID: "item-" + id, ThreadID: "th", CreatedAt: at}},
			}
		}
		if err := errors.Join(
			s.UpsertRemoteThreadHistoryCache(ctx, "h", protocol.MessageListParams{ThreadID: "th"}, page("h", at)),
			s.moveRecord(ctx, "th", "fork"),
			s.UpsertRemoteThreadHistoryCache(ctx, "fork", protocol.MessageListParams{ThreadID: "th", BeforeID: "h"}, page("fork", at.Add(-time.Minute))),
			// Only the latest page has turn items.
			s.AddToRemoteThreadHistoryCache(ctx, "fork", protocol.MessageListParams{ThreadID: "th"}, page("fork", at.Add(-time.Minute))),
		); err != nil {
			t.Fatal(err)
		}
		left := func(want ...string) {
			t.Helper()
			for _, table := range []string{"remote_messages_replica", "remote_turn_items_replica"} {
				rows, err := s.readQuery(ctx, `SELECT host_id FROM `+table+` ORDER BY host_id`)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, r := range rows.Values {
					got = append(got, asString(r[0]))
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s first: %s has rows of %v, want %v", first, table, got, want)
				}
			}
		}
		left("fork", "h")
		second := map[string]string{"h": "fork", "fork": "h"}[first]
		m := protocol.DeletedMachine{HostID: first, DeletedAt: at}
		if _, err := s.KeepDeletedMachine(ctx, m, nil, false); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteHost(ctx, first); err != nil {
			t.Fatal(err)
		}
		if err := s.ForgetEmptyMachine(ctx, m); !errors.Is(err, ErrNotFound) {
			t.Errorf("forget %s as empty: %v", first, err)
		}
		if err := s.DeleteKeptChats(ctx, m); err != nil {
			t.Error(err)
		}
		left(second)
		if err := s.DeleteRemoteThreadHistoryCache(ctx, second, "th"); err != nil {
			t.Error(err)
		}
		left()
	}
}

// Messages without their chat still belong to the machine.
func TestMachineWithOnlyMessagesIsNotEmpty(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	addHosts(t, s, "h")
	if err := s.UpsertRemoteThreadHistoryCache(ctx, "h", protocol.MessageListParams{ThreadID: "th"}, protocol.MessageListResult{
		Messages: []protocol.Message{{ID: "msg", ThreadID: "th", Role: protocol.RoleUser, Text: "hi", CreatedAt: time.Now()}},
	}); err != nil {
		t.Fatal(err)
	}
	m := protocol.DeletedMachine{HostID: "h", DeletedAt: time.Now()}
	if _, err := s.KeepDeletedMachine(ctx, m, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteHost(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetEmptyMachine(ctx, m); !errors.Is(err, ErrNotFound) {
		t.Errorf("forget it: %v", err)
	}
}

// Records from old versions can be without their host.
func TestOldSandboxRecordStaysDeleted(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	sb := protocol.SandboxInstance{ID: "sb", ProviderID: protocol.SandboxProviderDocker, State: "running"}
	if _, err := s.UpsertSandbox(ctx, sb); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertHost(ctx, protocol.Host{ID: "added", Name: "box", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: sb.ProviderID, SandboxID: "sb"}}); err != nil {
		t.Fatal(err)
	}
	m := protocol.DeletedMachine{HostID: "added", ProviderID: sb.ProviderID, SandboxID: "sb", DeletedAt: time.Now()}
	if added, err := s.KeepDeletedMachine(ctx, m, nil, true); err != nil || !added {
		t.Fatalf("added %t, %v", added, err)
	}
	for _, host := range []string{"", "derived"} {
		sb.HostID = host
		if _, err := s.UpdateSandbox(ctx, sb); !errors.Is(err, ErrNotFound) {
			t.Errorf("a late update for host %q: %v", host, err)
		}
		if _, err := s.AddSandbox(ctx, sb, s.SandboxRemovals()); !errors.Is(err, ErrNotFound) {
			t.Errorf("a late list for host %q: %v", host, err)
		}
	}
	if got, err := s.GetSandbox(ctx, "sb"); err != nil || got.State != "deleted" {
		t.Errorf("state = %q, %v", got.State, err)
	}
}

func TestLateSavesDontBringASandboxBack(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	sb := protocol.SandboxInstance{ID: "sb", ProviderID: protocol.SandboxProviderBoat, HostID: "h", Name: "blue-box", State: "running"}
	host := protocol.Host{ID: "h", Name: "blue-box", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "sb"}}
	before := s.SandboxRemovals()
	add := func(since uint64) error {
		_, err := s.AddSandbox(ctx, sb, since)
		return err
	}
	saves := map[string]func() error{
		"UpdateSandbox":   func() error { _, err := s.UpdateSandbox(ctx, sb); return err },
		"SaveSandboxHost": func() error { _, err := s.SaveSandboxHost(ctx, host, "sb"); return err },
		"UpdateHost":      func() error { _, err := s.UpdateHost(ctx, host); return err },
	}
	if err := add(before); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SaveSandboxHost", "UpdateHost", "UpdateSandbox"} {
		if err := saves[name](); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := s.DeleteSandbox(ctx, host); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetHost(ctx, "h"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the host didn't go with its sandbox: %v", err)
	}
	for name, save := range saves {
		if err := save(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s after the delete: %v", name, err)
		}
	}
	if err := add(before); !errors.Is(err, ErrNotFound) {
		t.Errorf("AddSandbox by older work: %v", err)
	}
	if err := add(s.SandboxRemovals()); err != nil {
		t.Errorf("AddSandbox by newer work: %v", err)
	}

	// host.add makes the host of a sandbox without a record of the sandbox.
	host.ID, host.Sandbox.SandboxID, sb = "h2", "sb2", protocol.SandboxInstance{ID: "sb2", ProviderID: sb.ProviderID, HostID: "h2", Name: "red-box"}
	if _, err := s.UpsertHost(ctx, host); err != nil {
		t.Fatal(err)
	}
	if err := saves["UpdateSandbox"](); err != nil {
		t.Errorf("a sandbox that only has a host: %v", err)
	}
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM sandbox_instances WHERE id = 'sb2'`}}); err != nil {
		t.Fatal(err)
	}
	// Another machine has a host of the same sandbox. It has nothing to do with this one.
	twin := host
	twin.ID = "h3"
	if _, err := s.UpsertHost(ctx, twin); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSandbox(ctx, host); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting one that only has a host: %v", err)
	}
	if err := saves["UpdateSandbox"](); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateSandbox after that: %v", err)
	}
	if _, err := s.GetHost(ctx, "h2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("its host stays: %v", err)
	}
	if _, err := s.GetHost(ctx, "h3"); err != nil {
		t.Errorf("the other host of that sandbox: %v", err)
	}
	other := sb
	other.HostID, other.ProviderID = "h3", protocol.SandboxProviderDocker
	if _, err := s.UpdateSandbox(ctx, other); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateSandbox for a sandbox of another provider: %v", err)
	}
	// With a record, the host on it stays too when another one is removed.
	other = sb
	other.HostID = "h3"
	if _, err := s.UpsertSandbox(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSandbox(ctx, host); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := s.GetHost(ctx, "h3"); err != nil {
		t.Errorf("the host on the record: %v", err)
	}
	if _, err := s.GetSandbox(ctx, "sb2"); err != nil {
		t.Errorf("the record: %v", err)
	}
}

// Two providers can use the same sandbox ID.
func TestDeleteSandboxLeavesTheOneOfAnotherProvider(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	machine := func(id string, provider protocol.SandboxProviderID) protocol.Host {
		h, err := s.UpsertHost(ctx, protocol.Host{ID: id, Name: id, Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: provider, SandboxID: "same"}})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	boat, docker := machine("boat", protocol.SandboxProviderBoat), machine("docker", protocol.SandboxProviderDocker)
	sb := protocol.SandboxInstance{ID: "same", ProviderID: protocol.SandboxProviderBoat, HostID: "boat", Name: "blue-box"}
	if _, err := s.UpsertSandbox(ctx, sb); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSandboxLogin(ctx, "same", "id-ann", "ann"); err != nil {
		t.Fatal(err)
	}
	before := s.SandboxRemovals()
	if err := s.DeleteSandbox(ctx, docker); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := s.GetHost(ctx, "docker"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the Docker host stays: %v", err)
	}
	if _, err := s.GetHost(ctx, "boat"); err != nil {
		t.Errorf("the Boat host: %v", err)
	}
	if account, _, err := s.SandboxLogin(ctx, "same"); account != "id-ann" || err != nil {
		t.Errorf("the login of the Boat sandbox = %q, %v", account, err)
	}
	if _, err := s.AddSandbox(ctx, sb, before); err != nil {
		t.Errorf("the Boat sandbox counts as removed: %v", err)
	}
	// The same host ID isn't enough either.
	if err := s.DeleteSandbox(ctx, protocol.Host{ID: "boat", Sandbox: docker.Sandbox}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a delete for another provider took the record: %v", err)
	}
	// The record or the host alone still needs the login.
	for _, part := range []string{`DELETE FROM hosts WHERE id = 'boat'`, `DELETE FROM sandbox_instances`} {
		machine("boat", protocol.SandboxProviderBoat)
		if _, err := s.UpsertSandbox(ctx, sb); err != nil {
			t.Fatal(err)
		}
		if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: part}}); err != nil {
			t.Fatal(err)
		}
		_ = s.DeleteSandbox(ctx, docker)
		if account, _, err := s.SandboxLogin(ctx, "same"); account != "id-ann" || err != nil {
			t.Errorf("the login after %s = %q, %v", part, account, err)
		}
	}
	if _, err := s.UpsertSandbox(ctx, sb); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSandbox(ctx, boat); err != nil {
		t.Error(err)
	}
	if account, _, err := s.SandboxLogin(ctx, "same"); account != "" || err != nil {
		t.Errorf("the login stays after the last machine: %q, %v", account, err)
	}
}

// The record of a sandbox goes with its host, but not with another host of the
// same sandbox, and work that began before doesn't bring it back.
func TestDeleteHostTakesItsSandboxRecord(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	sb := protocol.SandboxInstance{ID: "sb", ProviderID: protocol.SandboxProviderBoat, HostID: "h"}
	if _, err := s.AddSandbox(ctx, sb, 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"h", "twin"} {
		if _, err := s.UpsertHost(ctx, protocol.Host{ID: id, Name: id, Sandbox: &protocol.HostSandboxMeta{ProviderID: sb.ProviderID, SandboxID: "sb"}}); err != nil {
			t.Fatal(err)
		}
	}
	since := s.SandboxRemovals()
	if err := s.DeleteHost(ctx, "twin"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSandbox(ctx, "sb"); err != nil {
		t.Errorf("the record went with another host: %v", err)
	}
	late := sb
	late.HostID = "twin"
	if _, err := s.AddSandbox(ctx, late, since); !errors.Is(err, ErrNotFound) {
		t.Errorf("a late stop of the removed host took the record: %v", err)
	}
	if _, err := s.AddSandbox(ctx, sb, since); err != nil {
		t.Errorf("work on the sandbox of the other host: %v", err)
	}
	if err := s.DeleteHost(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetSandbox(ctx, "sb"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the record stayed: %+v, %v", got, err)
	}
	if _, err := s.AddSandbox(ctx, sb, since); !errors.Is(err, ErrNotFound) {
		t.Errorf("older work brought it back: %v", err)
	}
	if err := s.DeleteHost(ctx, "h"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted twice: %v", err)
	}
	if _, err := s.AddSandbox(ctx, sb, s.SandboxRemovals()); err != nil {
		t.Errorf("found again: %v", err)
	}
}

// host.add makes a host without the record of its sandbox. A list that began
// before the host was removed must not bring it back.
func TestDeleteHostWithoutARecordStaysGone(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	sb := protocol.SandboxInstance{ID: "sb", ProviderID: protocol.SandboxProviderDocker, HostID: "h"}
	host := protocol.Host{ID: "h", Name: "h", Sandbox: &protocol.HostSandboxMeta{ProviderID: sb.ProviderID, SandboxID: " sb "}}
	if _, err := s.UpsertHost(ctx, host); err != nil {
		t.Fatal(err)
	}
	since := s.SandboxRemovals()
	if err := s.DeleteHost(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSandbox(ctx, sb, since); !errors.Is(err, ErrNotFound) {
		t.Errorf("an older list made the record: %v", err)
	}
	if _, err := s.SaveSandboxHost(ctx, host, "sb"); !errors.Is(err, ErrNotFound) {
		t.Errorf("and the host: %v", err)
	}
	if _, err := s.AddSandbox(ctx, sb, s.SandboxRemovals()); err != nil {
		t.Errorf("a newer list: %v", err)
	}
}

// addHosts puts machines on record. The hub copies the chats of no others.
func addHosts(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := s.UpsertHost(t.Context(), protocol.Host{ID: id, Name: id, Kind: protocol.HostKindMachine}); err != nil {
			t.Fatal(err)
		}
	}
}

// Nothing writes a copy for a machine that was removed or is on record as deleted,
// also after a restart. One that is there again is copied as before.
func TestOnlyMachinesOnRecordAreCopied(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	var s *Store
	open := func() {
		t.Helper()
		var err error
		if s, err = Open(ctx, Options{DataDir: dir}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
	}
	open()
	n := 0
	writes := func(host string, want bool) {
		t.Helper()
		for name, write := range map[string]func(id string) error{
			"a list": func(id string) error { return s.UpsertRemoteThreadReplicaMeta(ctx, host, protocol.Thread{ID: id}) },
			"a claim": func(id string) error {
				owner, err := s.RecordThreadHost(ctx, id, host)
				if (owner == host) != want {
					t.Errorf("a claim of %s returned %q", host, owner)
				}
				return err
			},
			"messages": func(id string) error {
				return s.UpsertRemoteThreadHistoryCache(ctx, host, protocol.MessageListParams{ThreadID: id}, protocol.MessageListResult{HighSeq: 1})
			},
			"the last messages": func(id string) error {
				return s.AddToRemoteThreadHistoryCache(ctx, host, protocol.MessageListParams{ThreadID: id}, protocol.MessageListResult{HighSeq: 1})
			},
		} {
			n++
			before, _ := s.CountRemoteThreadReplicas(ctx, host)
			err := write(fmt.Sprint("th", n))
			after, _ := s.CountRemoteThreadReplicas(ctx, host)
			if err != nil || after-before == 1 != want {
				t.Errorf("%s: %v, and there are %d copies after %d; want a new one: %t", name, err, after, before, want)
			}
		}
	}
	addHosts(t, s, "removed", "deleted")
	writes("removed", true)
	writes("deleted", true)
	page := protocol.MessageListParams{ThreadID: "th_kept"}
	if err := s.UpsertRemoteThreadHistoryCache(ctx, "deleted", page, protocol.MessageListResult{HighSeq: 1, Messages: []protocol.Message{{ID: "msg", ThreadID: page.ThreadID, Role: protocol.RoleUser, Text: "Hi", CreatedAt: time.Now(), UpdatedAt: time.Now()}}}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.DeleteHost(ctx, "removed"), s.DeleteRemoteThreadHistoryCacheForHost(ctx, "removed")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.KeepDeletedMachine(ctx, protocol.DeletedMachine{HostID: "deleted", DeletedAt: time.Now()}, nil, false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		writes("removed", false)
		writes("deleted", false)
		// A compaction or rollback that is answered late.
		if err := s.ClearRemoteThreadHistoryMessages(ctx, "deleted", page.ThreadID); err != nil {
			t.Fatal(err)
		}
		if n := s.GetRemoteThreadHistorySyncState(ctx, page.ThreadID).MessageCount; n != 1 {
			t.Errorf("%d messages of the deleted machine's chat are left, want 1", n)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		open()
	}
	addHosts(t, s, "removed")
	writes("removed", true)
}
