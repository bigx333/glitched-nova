package store

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

func TestThreadTitle(t *testing.T) {
	t.Parallel()
	full := strings.Repeat("é", MaxThreadTitle)
	for in, want := range map[string]string{
		"":                              "",
		"\r\n":                          "",
		" To\tthe  bug ":                " To\tthe  bug ", // It fits.
		"\nFix\r\n\nlogin  \x00\tbug\n": "Fix login   \tbug",
		"a\u2028b":                      "a b",
		full:                            full,
		full + "é":                      full,
		full[2:] + " bug":               full[2:], // No space at the end.
		full[2:] + "\nbug":              full[2:],
		full[4:] + "\nbug":              full[4:] + " b",
		full + "\n":                     full,
		strings.Repeat("a", 5<<20):      strings.Repeat("a", MaxThreadTitle),
	} {
		if got := ThreadTitle(in); got != want || ThreadTitle(got) != got {
			t.Errorf("%d bytes became %q, want %q", len(in), got, want)
		}
	}
}

// Whoever sends a title that is too long, it is cut before it is stored.
func TestTitlesAreCutWhereTheyAreStored(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	long := "One\ntwo " + strings.Repeat("ü", 1<<20)
	cut := "One two " + strings.Repeat("ü", MaxThreadTitle-8)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	stored := func(what, query string, args ...any) {
		t.Helper()
		rows, err := s.readQuery(ctx, query, args...)
		must(err)
		if len(rows.Values) != 1 || asString(rows.Values[0][0]) != cut {
			t.Errorf("%s: not stored as cut: %.300v", what, rows.Values)
		}
	}
	const title = `SELECT title FROM threads WHERE id = ?`

	th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: long})
	must(err)
	stored("create", title, th.ID)
	if th.Title != cut || !th.TitleCustom {
		t.Errorf("create returned %q, custom %v", th.Title, th.TitleCustom)
	}
	short := "short"
	rename := func(to string) {
		_, err := s.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, Title: &to})
		must(err)
	}
	rename(short)
	rename(long)
	stored("rename", title, th.ID)
	fork, err := s.ForkThread(ctx, protocol.ThreadForkParams{ThreadID: th.ID, Title: long})
	must(err)
	stored("fork", title, fork.ID)
	fork, err = s.ForkThread(ctx, protocol.ThreadForkParams{ThreadID: th.ID})
	must(err)
	if want := cut[:len(cut)-2*len(" (Fork)")] + " (Fork)"; fork.Title != want {
		t.Errorf("a fork is %q, want %q", fork.Title, want)
	}
	// Any other change cuts one from before the limit.
	_, err = s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET title = ? WHERE id = ?`, Args: []any{long, th.ID}}})
	must(err)
	branch := "b"
	_, err = s.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, Branch: &branch})
	must(err)
	stored("update without a title", title, th.ID)
	project, err := s.CreateProject(ctx, protocol.ProjectCreateParams{Name: "P", RootPath: t.TempDir()})
	must(err)
	captain, err := s.CreateCaptain(ctx, protocol.CaptainCreateParams{ProjectID: project.ID, Title: long})
	must(err)
	stored("Captain", title, captain.ID)
	_, err = s.UpdateCaptain(ctx, protocol.CaptainUpdateParams{ID: captain.ID, Title: &short})
	must(err)
	_, err = s.UpdateCaptain(ctx, protocol.CaptainUpdateParams{ID: captain.ID, Title: &long})
	must(err)
	stored("Captain renamed", title, captain.ID)
	draft, err := s.CreateSubagentDraft(ctx, protocol.ThreadCreateParams{ParentThreadID: th.ID, Title: long})
	must(err)
	stored("subagent", title, draft.ID)
	draft.Title = short
	draft, err = s.ReviseSubagentDraft(ctx, draft, "do it")
	must(err)
	draft.Title = long
	_, err = s.ReviseSubagentDraft(ctx, draft, "do it")
	must(err)
	stored("subagent revised", title, draft.ID)

	const link = `SELECT title FROM crew_links WHERE thread_id = ?`
	must(s.SaveCrewLink(ctx, CrewLink{ThreadID: "saved", HostID: "vm", CaptainID: captain.ID, Title: long}))
	stored("crew link", link, "saved")
	must(s.AddCrewLink(ctx, CrewLink{ThreadID: "added", HostID: "vm", CaptainID: captain.ID, Title: long}))
	stored("crew that a machine told of", link, "added")
	must(s.WantCrewLink(ctx, CrewLink{ThreadID: "wanted", HostID: "vm", CaptainID: captain.ID, Title: long}, true))
	stored("crew that is wanted", link, "wanted")
	must(s.WantCrewLink(ctx, CrewLink{ThreadID: "wanted", HostID: "vm", CaptainID: captain.ID, Title: short}, false))
	must(s.WantCrewLink(ctx, CrewLink{ThreadID: "wanted", HostID: "vm", CaptainID: captain.ID, Title: long}, false))
	stored("crew that is wanted again", link, "wanted")
	must(s.DescribeCrewLink(ctx, "added", short, false))
	must(s.DescribeCrewLink(ctx, "added", long, false))
	stored("crew that a machine described", link, "added")

	const theirs = `SELECT title FROM crew_captains WHERE thread_id = ?`
	must(s.JoinCrew(ctx, th.ID, CrewCaptain{CaptainID: "far", Title: long}))
	stored("Captain elsewhere", theirs, th.ID)
	must(s.UpdateCrewCaptain(ctx, CrewCaptain{CaptainID: "far", Title: short}))
	must(s.UpdateCrewCaptain(ctx, CrewCaptain{CaptainID: "far", Title: long}))
	stored("Captain elsewhere renamed", theirs, th.ID)

	const card = `SELECT json_extract(card_json, '$.thread.title') FROM remote_captains`
	far := CaptainCard{Thread: protocol.Thread{ID: "far", Title: long}}
	must(s.SaveRemoteCaptain(ctx, RemoteCaptain{HostID: "vm", CaptainCard: far}))
	stored("Captain on a machine", card)
	must(s.UpdateRemoteCaptain(ctx, "vm", CaptainCard{Thread: protocol.Thread{ID: "far", Title: short}}))
	must(s.UpdateRemoteCaptain(ctx, "vm", far))
	stored("Captain that a machine described", card)

	const replica = `SELECT json_extract(thread_json, '$.title') FROM remote_threads_replica WHERE thread_id = 'copy'`
	seen := protocol.Thread{ID: "copy", HostID: "vm", Title: long}
	addHosts(t, s, "vm")
	must(s.UpsertRemoteThreadReplicaMeta(ctx, "vm", seen))
	stored("copy", replica)
	must(s.UpdateKeptThread(ctx, protocol.Thread{ID: "copy", HostID: "vm", Title: short}))
	must(s.UpdateKeptThread(ctx, seen))
	stored("kept thread", replica)
}
