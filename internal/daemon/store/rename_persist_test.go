package store

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
)

// TestCaptainRenamePersistsAcrossReopen covers the UI's rename call
// (thread.update with title + titleCustom) surviving a hub restart.
func TestCaptainRenamePersistsAcrossReopen(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	proj, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "Rename", RootPath: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	// An untitled Captain row starts with titleCustom=false (CreateCaptain
	// always titles it), so the rename itself must be what sets the flag.
	capTh, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, ProjectID: proj.ID, ProviderID: "claude", ModelID: "claude-opus-5-5"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if capTh.TitleCustom {
		t.Fatalf("untitled Captain must start with titleCustom=false, got %+v", capTh)
	}
	title, custom := "Release Captain", true
	if _, err := s.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: capTh.ID, Title: &title, TitleCustom: &custom}); err != nil {
		t.Fatalf("UpdateThread: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s, err = Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	got, err := s.GetThread(ctx, capTh.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if got.Title != title || !got.TitleCustom {
		t.Fatalf("after reopen: title=%q custom=%v, want %q true", got.Title, got.TitleCustom, title)
	}
	caps, err := s.ListCaptains(ctx)
	if err != nil || len(caps) != 1 || caps[0].Title != title || !caps[0].TitleCustom {
		t.Fatalf("ListCaptains after reopen: %+v err=%v", caps, err)
	}
	listed, err := s.ListThreads(ctx, protocol.ThreadListParams{Kind: protocol.ThreadKindCaptain})
	if err != nil || len(listed.Threads) != 1 || listed.Threads[0].Title != title || !listed.Threads[0].TitleCustom {
		t.Fatalf("ListThreads after reopen: %+v err=%v", listed, err)
	}
}
