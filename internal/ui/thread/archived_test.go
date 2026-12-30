package thread_test

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

type archiveBackend struct {
	*pagedBackend
	archived bool
	deleted  string
}

func (b *archiveBackend) DeleteThread(_ context.Context, p protocol.ThreadDeleteParams) error {
	b.deleted = p.ID
	return nil
}

func (b *archiveBackend) GetThread(_ context.Context, id string) (protocol.Thread, error) {
	return protocol.Thread{ID: id, Title: "Long", Archived: b.archived}, nil
}

func (b *archiveBackend) ArchiveThread(_ context.Context, _ string, archived bool) error {
	b.archived = archived
	return nil
}

func TestChatSaysThatItsThreadIsArchived(t *testing.T) {
	b := &archiveBackend{pagedBackend: &pagedBackend{}, archived: true}
	st, open := newHistoryChat(t, b.pagedBackend)
	st.Backend = b
	tt := open()
	if tt.HasText(chat.ArchivedTitle) {
		t.Fatal("an open thread is called archived")
	}
	st.Threads = nil
	st.ThreadsSeq++
	st.Touch(state.DomainThreads)
	tt.Frame()
	tt.Frame()
	if !tt.HasText(chat.ArchivedTitle) {
		t.Fatalf("it doesn't say so: %q", tt.Texts())
	}
	if err := tt.Click(chat.Unarchive); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if b.archived || tt.HasText(chat.ArchivedTitle) || !st.ThreadListed("t") {
		t.Fatalf("archived on the hub: %v; %q", b.archived, tt.Texts())
	}
}

func TestDeletingAnArchivedThreadAsksFirst(t *testing.T) {
	b := &archiveBackend{pagedBackend: &pagedBackend{}, archived: true}
	st, open := newHistoryChat(t, b.pagedBackend)
	st.Backend = b
	tt := open()
	st.NoteArchived(protocol.Thread{ID: "t", Title: "Long", Archived: true})
	st.Threads = nil
	st.ThreadsSeq++
	st.Touch(state.DomainThreads)
	tt.Frame()
	tt.Frame()
	if err := tt.Click(chat.Delete); err != nil {
		t.Fatal(err)
	}
	if b.deleted != "" || st.Modal == nil || st.Modal.Title != `Delete "Long"?` {
		t.Fatalf("deleted %q; it asks %+v", b.deleted, st.Modal)
	}
	st.Modal.OnConfirm()
	tt.Frame()
	if _, ok := st.KnownThread("t"); b.deleted != "t" || ok {
		t.Errorf("deleted %q; still known: %v", b.deleted, ok)
	}
}
