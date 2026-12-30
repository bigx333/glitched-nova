package store

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// PickThreads answers from given threads what ListThreads does from its own.
func TestPickThreadsAsListThreads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	tag, err := s.CreateTag(ctx, protocol.TagCreateParams{Name: "tag"})
	if err != nil {
		t.Fatal(err)
	}
	captain, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Captain", Kind: protocol.ThreadKindCaptain})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []protocol.ThreadCreateParams{
		{Title: "100% done"}, {Title: "tagged", Tags: []string{tag.ID}}, {Title: "crew", CaptainID: captain.ID},
		{Title: "sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: captain.ID}, {Title: "pinned"}, {Title: "archived"}, {Title: "talked"},
	} {
		th, err := s.CreateThread(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		switch p.Title {
		case "pinned":
			_, err = s.SetThreadPinned(ctx, th.ID, true)
		case "archived":
			_, err = s.SetThreadArchived(ctx, th.ID, true)
		case "100% done":
			_, err = s.CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: protocol.RoleUser, Text: "hi"})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	every := protocol.ThreadListParams{IncludeArchived: true, IncludeSubagent: true}
	all, err := s.ListThreads(ctx, every)
	if err != nil || len(all.Threads) != 8 {
		t.Fatalf("%d threads, %v", len(all.Threads), err)
	}
	same := func() {
		t.Helper()
		for _, p := range []protocol.ThreadListParams{
			every, {}, {HostID: "local"}, {Kind: protocol.ThreadKindCaptain}, {TagID: tag.ID}, {CaptainID: captain.ID}, {CaptainID: captain.ID, IncludeSubagent: true},
			{Query: "0%"}, {Query: "TAG"}, {Status: protocol.ThreadStatusIdle}, {Limit: 1}, {Limit: 2, Offset: 1}, {Offset: 3}, {ProjectID: "none"},
		} {
			want, err := s.ListThreads(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.PickThreads(ctx, all.Threads, p)
			if err != nil {
				t.Fatal(err)
			}
			ids := func(threads []protocol.Thread) (out string) {
				for _, th := range threads {
					out += th.Title + ", "
				}
				return out
			}
			if ids(got.Threads) != ids(want.Threads) || got.Total != want.Total {
				t.Errorf("%+v: %s(%d), want %s(%d)", p, ids(got.Threads), got.Total, ids(want.Threads), want.Total)
			}
		}
	}
	same()
	// Threads of the same time have an order too, whatever order they are given in.
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET created_at = 1, updated_at = 1`}}); err != nil {
		t.Fatal(err)
	}
	if all, err = s.ListThreads(ctx, every); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(all.Threads)
	same()
}
