package store

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// The upgrade puts the Captains that the hub had listed on its sandboxes on
// record, once. Later ones have to come through the hub.
func TestCaptainsOnVMsAreTakenOverOnce(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	open := func() *Store {
		t.Helper()
		s, err := Open(ctx, Options{DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	list := func(s *Store, host, id string, kind protocol.ThreadKind) {
		t.Helper()
		if err := s.UpsertRemoteThreadReplicaMeta(ctx, host, protocol.Thread{ID: id, Kind: kind, Title: "Kirk", PermissionMode: protocol.PermissionSupervised}); err != nil {
			t.Fatal(err)
		}
	}
	s := open()
	for id, kind := range map[string]string{"vm": "sandbox", "laptop": "machine"} {
		if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `INSERT INTO hosts (id, name, kind, created_at, updated_at) VALUES (?, ?, ?, 1, 1)`, Args: []any{id, id, kind}}}); err != nil {
			t.Fatal(err)
		}
	}
	list(s, "vm", "thr_kirk", protocol.ThreadKindCaptain)
	list(s, "vm", "thr_plain", protocol.ThreadKindThread)
	list(s, "vm", "thr_crew", protocol.ThreadKindCaptain)
	list(s, "laptop", "thr_laptop", protocol.ThreadKindCaptain)
	addHosts(t, s, "gone")
	list(s, "gone", "thr_gone", protocol.ThreadKindCaptain)
	if err := s.DeleteHost(ctx, "gone"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountRemoteThreadReplicas(ctx, "gone"); err != nil || n != 1 {
		t.Fatalf("%d copies of the removed machine, %v, want 1", n, err)
	}
	if err := s.SaveCrewLink(ctx, CrewLink{ThreadID: "thr_crew", HostID: "vm", CaptainID: "thr_kirk"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TABLE access_choices`}, {SQL: `ALTER TABLE queued_messages DROP COLUMN edit_id`}, {SQL: `ALTER TABLE queued_messages DROP COLUMN edit_due`}, {SQL: `ALTER TABLE turn_items DROP COLUMN parent_item_id`}, {SQL: `ALTER TABLE turn_items DROP COLUMN thought_at`}, {SQL: `ALTER TABLE turn_items DROP COLUMN text_at`}, {SQL: `ALTER TABLE messages DROP COLUMN thoughts_json`}, {SQL: `ALTER TABLE turn_items DROP COLUMN input_json`}, {SQL: `DROP INDEX idx_runs_limit`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_login`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_resets_at`}, {SQL: `ALTER TABLE runs DROP COLUMN limit_choice`}, {SQL: `ALTER TABLE runs DROP COLUMN instructions_told`}, {SQL: `ALTER TABLE runs DROP COLUMN continues`}, {SQL: `ALTER TABLE runtime_requests DROP COLUMN files_json`}, {SQL: `DROP TABLE thread_reads`}, {SQL: `ALTER TABLE threads DROP COLUMN answered_at`}, {SQL: `ALTER TABLE runs DROP COLUMN started_by`}, {SQL: `ALTER TABLE runs DROP COLUMN answer`}, {SQL: `ALTER TABLE queued_messages DROP COLUMN started_by`}, {SQL: `ALTER TABLE push_outbox DROP COLUMN started_by`}, {SQL: `ALTER TABLE remote_threads_replica DROP COLUMN active_run_id`}, {SQL: `ALTER TABLE threads DROP COLUMN access_before_plan`}, {SQL: `ALTER TABLE crew_links DROP COLUMN replaces`}, {SQL: `ALTER TABLE runtime_requests DROP COLUMN reason`}, {SQL: `ALTER TABLE deleted_machines DROP COLUMN confirmed`}, {SQL: `ALTER TABLE runtime_requests DROP COLUMN raw_input`}, {SQL: `ALTER TABLE runtime_requests DROP COLUMN once_only`}, {SQL: `ALTER TABLE queued_messages DROP COLUMN settings_json`}, {SQL: `ALTER TABLE issues DROP COLUMN remote_captain_id`}, {SQL: `ALTER TABLE issues DROP COLUMN from_host_id`}, {SQL: `DROP TABLE issue_takeovers`}, {SQL: `DROP TABLE waiting_messages`}, {SQL: `DROP TABLE issue_outbox`}, {SQL: `DROP TABLE remote_captains`}, {SQL: `ALTER TABLE crew_links DROP COLUMN by_hub`}, {SQL: `DROP TABLE github_issue_sync`}, {SQL: `DROP TABLE github_issue_links`}, {SQL: `DROP TABLE github_comment_links`}, {SQL: `DELETE FROM schema_migrations WHERE version >= 22`}}); err != nil {
		t.Fatal(err)
	}
	check := func(s *Store) {
		t.Helper()
		kirk, err := s.RemoteCaptain(ctx, "thr_kirk")
		if err != nil || kirk.HostID != "vm" || kirk.PermissionMode != "" || kirk.Thread.ID != "thr_kirk" || kirk.Thread.Kind != protocol.ThreadKindCaptain || kirk.Thread.Title != "Kirk" {
			t.Errorf("the hub has %+v, %v", kirk, err)
		}
		for _, id := range []string{"thr_plain", "thr_crew", "thr_laptop", "thr_gone", "thr_later"} {
			if _, err := s.RemoteCaptain(ctx, id); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: %v", id, err)
			}
		}
	}
	for range 2 {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = open()
		check(s)
		list(s, "vm", "thr_later", protocol.ThreadKindCaptain)
	}
	_ = s.Close()
}

// What a machine says about a Captain never brings back one that was removed, nor
// changes one of another machine.
func TestUpdatesDontPutACaptainOnRecord(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	card := CaptainCard{Thread: protocol.Thread{ID: "thr_kirk", Title: "Kirk"}}
	if err := s.SaveRemoteCaptain(ctx, RemoteCaptain{HostID: "vm", PermissionMode: protocol.PermissionPlan, CaptainCard: card}); err != nil {
		t.Fatal(err)
	}
	again := RemoteCaptain{HostID: "other", PermissionMode: protocol.PermissionFullAccess, CaptainCard: card}
	if err := s.SaveRemoteCaptain(ctx, again); err != nil {
		t.Fatal(err)
	}
	card.Thread.Title = "Jim"
	if err := s.UpdateRemoteCaptain(ctx, "other", card); !errors.Is(err, ErrNotFound) {
		t.Errorf("another machine's update: %v", err)
	}
	if err := s.UpdateRemoteCaptain(ctx, "vm", card); err != nil {
		t.Error(err)
	}
	if c, err := s.RemoteCaptain(ctx, "thr_kirk"); err != nil || c.HostID != "vm" || c.PermissionMode != protocol.PermissionPlan || c.Thread.Title != "Jim" {
		t.Errorf("on record is %+v, %v", c, err)
	}
	if err := s.DeleteRemoteCaptain(ctx, "thr_kirk"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateRemoteCaptain(ctx, "vm", card); !errors.Is(err, ErrNotFound) {
		t.Errorf("an update after the removal: %v", err)
	}
	if _, err := s.RemoteCaptain(ctx, "thr_kirk"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the update brought it back: %v", err)
	}
}

// A thread that the hub made somewhere stays one, until another machine has it.
func TestCrewLinksRememberWhoMadeTheThread(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, step := range []struct {
		name string
		link CrewLink
		want bool
	}{
		{"made by the hub", CrewLink{HostID: "vm", CaptainID: "thr_kirk", ByHub: true}, true},
		{"moved to another Captain", CrewLink{HostID: "vm", CaptainID: "thr_spock"}, true},
		{"claimed by another machine", CrewLink{HostID: "other", CaptainID: "thr_spock"}, false},
		{"and back", CrewLink{HostID: "vm", CaptainID: "thr_spock"}, false},
	} {
		step.link.ThreadID = "thr_painter"
		if err := s.SaveCrewLink(ctx, step.link); err != nil {
			t.Fatal(err)
		}
		if l, err := s.CrewLink(ctx, "thr_painter"); err != nil || l.ByHub != step.want || l.HostID != step.link.HostID {
			t.Errorf("%s: %+v, %v", step.name, l, err)
		}
	}
}
