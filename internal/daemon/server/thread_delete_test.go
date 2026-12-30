package server_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func TestDeletedThreadLeavesNothingBehind(t *testing.T) {
	ctx := t.Context()
	const prompt = "remember PROMPT_SENTINEL_69"
	srv := startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"ok"}}, provider.MockTurnScript{TextChunks: []string{"ok"}}))
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	repo := initTempGitRepo(t)
	project, err := user.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "shop", RootPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Dir(srv.Store().Journal().Dir())
	threads := map[string]*protocol.Thread{}
	for _, name := range []string{"gone", "stays"} {
		th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: name, ProjectID: project.ID, WorktreeMode: "checkout", ProviderID: provider.MockDriverID, InitialPrompt: prompt})
		if err != nil {
			t.Fatal(err)
		}
		threads[name] = th
		eventually(t, 10*time.Second, func() bool {
			_, err := os.Stat(filepath.Join(dataDir, "snapshots", th.ID))
			return err == nil
		}, "no snapshot was taken")
	}
	gone, stays := threads["gone"], threads["stays"]
	if _, err := user.ThreadDelete(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	// A late entry of an agent that is still ending.
	_, _, _ = srv.Store().Journal().Append(gone.ID, store.JournalEntry{Data: "late"})
	_ = srv.Store().Journal().FlushAll()
	// The hint of a snapshot that was still being saved.
	srv.Engine().EmitHint(ctx, protocol.TableCheckpoints, protocol.HintInsert, "late", protocol.HintScopes{ProjectID: project.ID, ThreadID: gone.ID})

	for _, dir := range []string{"journals", "snapshots"} {
		entries, err := os.ReadDir(filepath.Join(dataDir, dir))
		if err != nil {
			t.Fatal(err)
		}
		kept := false
		for _, entry := range entries {
			if strings.Contains(entry.Name(), gone.ID) {
				t.Errorf("%s/%s is left", dir, entry.Name())
			}
			kept = kept || strings.Contains(entry.Name(), stays.ID)
		}
		if !kept {
			t.Errorf("%s of the other thread are gone", dir)
		}
	}
	for _, table := range []string{"events", "effect_outbox"} {
		rows, err := srv.Store().ReadQuery(ctx, `SELECT COUNT(*) FROM `+table+` WHERE thread_id=? AND payload_json<>'{}' AND payload_json NOT LIKE '%"op":"delete"%'`, gone.ID)
		if err != nil {
			t.Fatal(err)
		}
		// Clients are told of the deletion itself.
		if n, _ := rows.Values[0][0].(int64); n != 0 {
			rows, _ := srv.Store().ReadQuery(ctx, `SELECT * FROM `+table+` WHERE thread_id=?`, gone.ID)
			t.Errorf("%s has rows of the deleted thread: %v", table, rows.Values)
		}
	}
}
