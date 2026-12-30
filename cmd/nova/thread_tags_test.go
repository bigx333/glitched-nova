//go:build !android && !ios

package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/threads"
)

// realHub is a client of a hub that runs in the test.
func realHub(t *testing.T) *client.Client {
	t.Helper()
	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Version: "0.1.0-test", Registry: provider.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	cli, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{
		HTTPURL: srv.URL(), WSURL: srv.WSURL(), Token: srv.Tokens().Full, Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

// A thread of the hub has the IDs of its tags. The Threads pages filter,
// search and name them by that.
func TestThreadsPageKnowsTheHubsTags(t *testing.T) {
	cli := realHub(t)
	call := func(method string, params, out any) {
		t.Helper()
		if err := cli.Call(t.Context(), method, params, out); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	var tag, other protocol.Tag
	call(protocol.MethodTagCreate, protocol.TagCreateParams{Name: "Release"}, &tag)
	call(protocol.MethodTagCreate, protocol.TagCreateParams{Name: "Later"}, &other)
	th, err := cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "Ship it"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "No tag"}); err != nil {
		t.Fatal(err)
	}
	call(protocol.MethodTagAssign, protocol.TagThreadParams{TagID: tag.ID, ThreadID: th.ID}, nil)

	b := newClientBackend(nil)
	b.SetDispatcher(func(fn func()) { fn() })
	b.SetClient(cli)
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	if err := b.Hydrate(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	only := func(m *threads.State) bool {
		got := m.Shown(st)
		return len(got) == 1 && got[0].ID == th.ID && slices.Equal(threads.TagNames(threads.TagsOf(st, got[0])), []string{"Release"})
	}
	byTag, bySearch := threads.New(), threads.New()
	byTag.TagFilter.Set(tag.ID)
	bySearch.Search.Set("release")
	if !only(byTag) || !only(bySearch) {
		t.Errorf("by tag %+v, by search %+v", byTag.Shown(st), bySearch.Shown(st))
	}

	// What the app shows at once is what the hub says afterwards.
	threads.AddTag(st, []string{th.ID}, other)
	now, _ := st.FindThread(th.ID)
	shown := slices.Clone(now.Tags)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got, err := cli.ThreadGet(t.Context(), th.ID)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Equal(got.Tags, shown) && len(shown) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the app shows %q, the hub has %q", shown, got.Tags)
		}
	}
}

// A thread that another app files, tags or takes a tag from says so here
// without anything else changing.
func TestThreadFollowsItsFolderAndTags(t *testing.T) {
	cli := realHub(t)
	call := func(method string, params, out any) {
		t.Helper()
		if err := cli.Call(t.Context(), method, params, out); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	var tag, other protocol.Tag
	var folder protocol.Folder
	call(protocol.MethodTagCreate, protocol.TagCreateParams{Name: "Release"}, &tag)
	call(protocol.MethodTagCreate, protocol.TagCreateParams{Name: "Later"}, &other)
	call(protocol.MethodFolderCreate, protocol.FolderCreateParams{Name: "Phone"}, &folder)
	th, err := cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "Ship it"})
	if err != nil {
		t.Fatal(err)
	}

	ui := &lockedUI{}
	b := newClientBackend(cli)
	b.SetDispatcher(ui.run)
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	startSession(t, b, st)
	shows := func(what, folderID string, tags ...string) {
		t.Helper()
		ui.eventually(t, what, func() bool {
			got, ok := st.FindThread(th.ID)
			return ok && got.FolderID == folderID && slices.Equal(got.Tags, tags)
		})
	}
	shows("the thread", "")
	onTag := func(tg protocol.Tag) protocol.TagThreadParams {
		return protocol.TagThreadParams{TagID: tg.ID, ThreadID: th.ID}
	}
	inFolder := protocol.FolderThreadParams{FolderID: folder.ID, ThreadID: th.ID}
	call(protocol.MethodTagAssign, onTag(tag), nil)
	shows("a tag", "", tag.ID)
	call(protocol.MethodFolderAssign, inFolder, nil)
	shows("the folder", folder.ID, tag.ID)
	call(protocol.MethodTagAssign, onTag(other), nil)
	shows("a second tag", folder.ID, tag.ID, other.ID)
	call(protocol.MethodTagUnassign, onTag(tag), nil)
	shows("one tag less", folder.ID, other.ID)
	call(protocol.MethodFolderUnassign, inFolder, nil)
	shows("no folder", "", other.ID)
	call(protocol.MethodFolderAssign, inFolder, nil)
	shows("the folder again", folder.ID, other.ID)
	call(protocol.MethodFolderDelete, protocol.IDParams{ID: folder.ID}, nil)
	shows("the folder deleted", "", other.ID)
	call(protocol.MethodTagDelete, protocol.IDParams{ID: other.ID}, nil)
	shows("the tag deleted", "")
}
