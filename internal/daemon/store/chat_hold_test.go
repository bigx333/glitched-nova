package store

import (
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"
	"glitched-nova/internal/protocol"
)

func TestChatRevisionTracksEveryWriteToItsOwnReply(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	thread := func() string {
		th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Chat", WorktreeMode: "scratch"})
		if err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	one, two := thread(), thread()
	m, err := s.CreateMessage(ctx, protocol.Message{ThreadID: one, Role: protocol.RoleAssistant, Text: "Once", Status: "streaming"})
	if err != nil {
		t.Fatal(err)
	}
	revisions := func() map[string]int64 {
		rev, err := s.ChatRevisions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rev
	}
	before := revisions()
	// No change to the ID or timestamps, and both writes commit together.
	edit := sqlite.Statement{SQL: "UPDATE messages SET text=text || '...' WHERE id=?", Args: []any{m.ID}}
	if _, err := s.WriteTx(ctx, []sqlite.Statement{edit, edit}); err != nil {
		t.Fatal(err)
	}
	after := revisions()
	if after[one] != before[one]+2 || after[two] != before[two] {
		t.Fatalf("revisions: %v -> %v", before, after)
	}
	if _, err := s.WriteTx(ctx, []sqlite.Statement{edit, {SQL: "INSERT INTO messages SELECT * FROM messages"}}); err == nil {
		t.Fatal("expected duplicate message to abort")
	}
	if revisions()[one] != after[one] {
		t.Fatal("a rolled back edit advanced the revision")
	}
}
