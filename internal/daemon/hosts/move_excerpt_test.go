package hosts_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func say(t *testing.T, st *store.Store, threadID, text string, files ...string) {
	t.Helper()
	m := protocol.Message{ThreadID: threadID, Role: protocol.RoleUser, Status: "complete", Text: text}
	for _, f := range files {
		m.Attachments = append(m.Attachments, protocol.Attachment{ID: "att_" + f, Filename: f, MimeType: "image/png", CreatedAt: time.Now()})
	}
	if _, err := st.CreateMessage(t.Context(), m); err != nil {
		t.Fatal(err)
	}
}

// The first message of the new thread has the newest of the conversation, and
// it and the notice say what is only in the old thread.
func TestMoveTakesTheNewestMessagesAlong(t *testing.T) {
	huge := "the start " + strings.Repeat("é€", 40_000) + " the end"
	long := func(t *testing.T, st *store.Store, id string) {
		for i := range 300 {
			say(t, st, id, fmt.Sprintf("message %d %s", i, strings.Repeat("x", 300)))
		}
	}
	for name, c := range map[string]struct {
		write       func(*testing.T, *store.Store, string)
		has, hasNot []string
		left        string
	}{
		"a short chat": {
			write: func(t *testing.T, st *store.Store, id string) {
				for i := range 60 {
					say(t, st, id, fmt.Sprintf("message %d.", i))
				}
			},
			has: []string{"message 0.", "message 59."}, hasNot: []string{"Only in the old thread"},
		},
		"a long chat": {write: long, has: []string{"message 299 ", "message 298 ", "message 250 "}, hasNot: []string{"message 0 "}, left: "earlier messages"},
		"a huge first message": {
			write: func(t *testing.T, st *store.Store, id string) { say(t, st, id, huge); say(t, st, id, "and now?") },
			has:   []string{"the start ", " the end", "and now?", "The middle of this message is left out here"}, left: "part of a long message",
		},
		"a huge last message": {
			write: func(t *testing.T, st *store.Store, id string) { long(t, st, id); say(t, st, id, huge) },
			has:   []string{"message 299 ", "the start ", " the end"}, hasNot: []string{"message 0 "}, left: "earlier messages, part of a long message",
		},
		"a huge message with code": {
			write: func(t *testing.T, st *store.Store, id string) {
				say(t, st, id, "~~~~go\n```\n"+strings.Repeat("code\n", 9000)+"~~~~\nIt has ```three``` ticks.\n"+strings.Repeat("prose\n", 500))
				say(t, st, id, "Is it done?")
			},
			has: []string{
				"**user:**\n\n~~~~go\n```\ncode\n", "\n~~~~\n\n_(The middle of", "in the old thread.)_\n\n~~~~\n",
				"code\n~~~~\nIt has ```three``` ticks.\nprose\n", "prose\n\n**user:**\n\nIs it done?",
			},
			left: "part of a long message",
		},
		"code without an end": {
			write: func(t *testing.T, st *store.Store, id string) {
				say(t, st, id, "```\ncode")
				say(t, st, id, "Is it done?")
			},
			has: []string{"```\ncode\n```\n\n**user:**\n\nIs it done?"},
		},
		"a fence that is code itself": {
			write: func(t *testing.T, st *store.Store, id string) {
				say(t, st, id, "Write:\n\n    ```\n")
				say(t, st, id, "Is it done?")
			},
			has: []string{"    ```\n\n**user:**\n\nIs it done?"},
		},
		"a huge message with a long fence": {
			write: func(t *testing.T, st *store.Store, id string) {
				fence := strings.Repeat("~", 17)
				say(t, st, id, fence+"\n"+strings.Repeat("code\n", 4000)+fence+"\n"+strings.Repeat("prose\n", 1700))
				say(t, st, id, "Is it done?")
			},
			has:    []string{"**user:**\n\n_(This message is left out here. All of it is in the old thread.)_\n\n**user:**\n\nIs it done?"},
			hasNot: []string{"~~~", "prose"}, left: "part of a long message",
		},
		"only a picture": {
			write: func(t *testing.T, st *store.Store, id string) { say(t, st, id, "", "plan.png") },
			has:   []string{"only in the old thread: plan.png"}, left: "attachments",
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMoveEnv(t)
			c.write(t, e.hub.Store(), e.thread.ID)
			res, err := e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: e.thread.ID, TargetHostID: e.peer.HostID(), TargetProjectID: e.target.ID, ArchiveSource: true})
			if err != nil || res.OnlyInOldThread != c.left || len(res.Warnings) != 0 {
				t.Fatalf("the notice says %q, %v", res.OnlyInOldThread, err)
			}
			there, err := e.peer.Store().ListMessages(t.Context(), protocol.MessageListParams{ThreadID: res.TargetThread.ID})
			if err != nil || len(there.Messages) == 0 {
				t.Fatalf("messages there: %d, %v", len(there.Messages), err)
			}
			text := there.Messages[0].Text
			if len(text) > 34*1024 || !utf8.ValidString(text) {
				t.Errorf("%d bytes arrived, valid: %v", len(text), utf8.ValidString(text))
			}
			for _, want := range append(c.has, c.left) {
				if !strings.Contains(text, want) {
					t.Errorf("%q is missing", want)
				}
			}
			for _, no := range c.hasNot {
				if strings.Contains(text, no) {
					t.Errorf("%q is there", no)
				}
			}
			if first, last := strings.Index(text, "message 298 "), strings.Index(text, "message 299 "); first > last {
				t.Error("the messages are in the wrong order")
			}
		})
	}
}

// A move to the hub copies the messages themselves, up to a number of them.
func TestMoveHereSaysWhatStays(t *testing.T) {
	e := newMoveEnv(t)
	ctx := t.Context()
	if _, err := e.cli.HostConnect(ctx, e.peer.HostID()); err != nil {
		t.Fatal(err)
	}
	away, err := e.peer.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Away", ProviderID: "mock", ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 501 {
		say(t, e.peer.Store(), away.ID, fmt.Sprintf("message %d.", i))
	}
	say(t, e.peer.Store(), away.ID, "    code", "plan.png")
	res, err := e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: away.ID, TargetHostID: "local", WorktreeMode: "scratch", ArchiveSource: true})
	const left = "earlier messages, attachments"
	if err != nil || res.OnlyInOldThread != left {
		t.Fatalf("the notice says %q, %v", res.OnlyInOldThread, err)
	}
	here, err := e.hub.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: res.TargetThread.ID, Limit: 1000})
	if err != nil || len(here.Messages) != 501 {
		t.Fatalf("messages here: %d, %v", len(here.Messages), err)
	}
	first, second, last := here.Messages[0].Text, here.Messages[1].Text, here.Messages[500].Text
	if !strings.Contains(first, "**Only in the old thread:** "+left) || second != "message 2." || last != "    code\n\n_(Attached, only in the old thread: plan.png)_" {
		t.Errorf("the new thread starts with %q, %q and ends with %q", first, second, last)
	}
}
