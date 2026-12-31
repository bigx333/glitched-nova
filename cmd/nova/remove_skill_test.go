package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// After a removal the app shows what a real hub has, by the hint that the hub
// sends: the skill is gone, and one of the same name that it hid shows
// (CAP-186).
func TestRemovedSkillLeavesTheList(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data := t.TempDir()
	home, err := filepath.EvalSymlinks(t.TempDir()) // as the hub names a skill's file
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	mine := filepath.Join(home, ".agents", "skills", "tidy", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(mine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mine, []byte("---\nname: tidy\n---\nMy own\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Config{
		DataDir: data, ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true,
		Registry: provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	cli, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{
		HTTPURL: srv.URL(), WSURL: srv.WSURL(), Token: srv.Tokens().Full, Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	saved, err := cli.SkillSave(ctx, protocol.SkillSaveParams{Name: "tidy", Scope: "global", Content: "Saved"})
	if err != nil {
		t.Fatal(err)
	}

	var queue uiQueue
	backend := newClientBackend(cli)
	backend.SetDispatcher(queue.Post)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatal(err)
	}
	queue.Drain()
	if sk, ok := st.SkillByID(saved.ID); !ok || !sk.Removable || sk.Folder != filepath.Join(data, "skills", "tidy") || len(st.Skills) != 1 {
		t.Fatalf("skills %+v", st.Skills)
	}
	streamCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = backend.RunEventStream(streamCtx, st, st.Sound)
	}()
	t.Cleanup(func() { stop(); <-done })
	time.Sleep(80 * time.Millisecond) // as the other tests of the stream

	st.ConfirmRemoveSkill(saved.ID, nil)
	if st.Modal == nil {
		t.Fatal("no question")
	}
	st.Modal.OnConfirm()
	for len(st.Skills) != 1 || st.Skills[0].SourcePath != mine {
		if ctx.Err() != nil {
			t.Fatalf("skills %+v, toasts %+v", st.Skills, st.Toasts)
		}
		queue.Drain()
		time.Sleep(10 * time.Millisecond)
	}
	if moved, _ := filepath.Glob(filepath.Join(data, "removed-skills", "*", "tidy", "SKILL.md")); len(moved) != 1 {
		t.Errorf("moved to %v", moved)
	}
	if st.Skills[0].Removable {
		t.Error("the user's own skill counts as removable")
	}
}
