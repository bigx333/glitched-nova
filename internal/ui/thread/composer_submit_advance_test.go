package thread

import (
	"context"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/state/launchtest"
	"glitched-nova/internal/ui/theme"
)

type advanceBackend struct {
	state.BaseBackend
	sent     []protocol.MessageSendParams
	created  []protocol.ThreadCreateParams
	resolved []protocol.RequestResolveParams
}

func (b *advanceBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.sent = append(b.sent, p)
	return protocol.MessageSendResult{}, nil
}

func (b *advanceBackend) Call(_ context.Context, method string, params, result any) error {
	if method != protocol.MethodLaunchStart {
		return state.ErrBackendUnavailable
	}
	p := params.(protocol.LaunchStartParams)
	b.created = append(b.created, *p.Thread)
	return launchtest.Finish(p, result, protocol.Thread{ID: "th-launched", Title: p.Title, Status: protocol.ThreadStatusWorking}, nil)
}

func (b *advanceBackend) ResolveRequest(_ context.Context, p protocol.RequestResolveParams) error {
	b.resolved = append(b.resolved, p)
	return nil
}

func advanceApp(t *testing.T, start string, threads ...protocol.Thread) (*state.AppState, *advanceBackend, *ui.Tester) {
	t.Helper()
	b := &advanceBackend{}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{
		ID: "vision", Name: "Vision", Available: true, Authenticated: true, DefaultModel: "m-vision",
		Capabilities: protocol.ProviderCapabilities{Images: true},
		Models:       []protocol.ModelInfo{{ID: "m-vision", ProviderID: "vision", Name: "M vision", Enabled: true, SupportsEffort: true}},
	}})
	for _, th := range threads {
		st.UpsertThread(th)
	}
	if start != "" {
		st.OpenOrFocusThread(start)
	}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		ui.DynamicOn(func() string {
			st.Track(state.DomainNav)
			if r := st.ActiveRoute(); r.Kind == state.RouteThread {
				return r.ID
			}
			return ""
		}, func(id string) {
			if id == "" {
				HomeView(st)
				return
			}
			ChatView(st, id)
		})
	}, 980, 900)
	t.Cleanup(tt.Close)
	return st, b, tt
}

func idleThread(id string, age time.Duration) protocol.Thread {
	at := time.Now().Add(-age)
	return protocol.Thread{ID: id, Title: "Thread " + id, Status: protocol.ThreadStatusIdle, CreatedAt: at, UpdatedAt: at}
}

func needsYouThread(id string, age time.Duration) protocol.Thread {
	th := idleThread(id, age)
	th.NeedsAttention = true
	return th
}

func activeThreadID(st *state.AppState) string {
	if r := st.ActiveRoute(); r.Kind == state.RouteThread {
		return r.ID
	}
	return ""
}

func sentUserTexts(st *state.AppState, threadID string) []string {
	var out []string
	for _, m := range st.ActiveMessages[threadID] {
		if m.Role == protocol.RoleUser {
			out = append(out, m.Text)
		}
	}
	return out
}

func assertSent(t *testing.T, st *state.AppState, threadID, want string) {
	t.Helper()
	got := sentUserTexts(st, threadID)
	if len(got) != 1 || !strings.Contains(got[0], want) {
		t.Fatalf("%s: sent %q, want one message with %q", threadID, got, want)
	}
}

func assertOn(t *testing.T, st *state.AppState, want string) {
	t.Helper()
	if got := activeThreadID(st); got != want {
		t.Fatalf("on thread %q, want %q", got, want)
	}
}

func TestEnterSendsAndStays(t *testing.T) {
	st, _, tt := advanceApp(t, "cur", idleThread("cur", time.Minute), idleThread("next", 2*time.Minute))
	typeDraft(t, tt, "hello")
	tt.Key(0, ui.KeyEnter)
	assertSent(t, st, "cur", "hello")
	assertOn(t, st, "cur")
}

func TestCmdEnterSendsAndMovesToNextDecision(t *testing.T) {
	st, _, tt := advanceApp(t, "cur",
		needsYouThread("cur", time.Minute), needsYouThread("wait", 5*time.Minute), idleThread("inbox", 2*time.Minute))
	typeDraft(t, tt, "answer")
	tt.Key(ui.Cmd, ui.KeyEnter)
	assertSent(t, st, "cur", "answer")
	assertOn(t, st, "wait")
	tt.Frame()
	if !tt.Focused(submitTestPlaceholder) {
		t.Fatal("the next thread's composer must have the focus")
	}
}

func TestCmdEnterMovesToNextInboxAndFocusesComposer(t *testing.T) {
	st, _, tt := advanceApp(t, "cur", needsYouThread("cur", time.Minute), idleThread("inbox", 2*time.Minute))
	typeDraft(t, tt, "done here")
	tt.Key(ui.Cmd, ui.KeyEnter)
	assertSent(t, st, "cur", "done here")
	assertOn(t, st, "inbox")
	tt.Frame()
	if !tt.Focused(submitTestPlaceholder) {
		t.Fatal("the next thread's composer must have the focus")
	}
	tt.Type("next up")
	tt.Key(0, ui.KeyEnter)
	assertSent(t, st, "inbox", "next up")
}

func TestCmdEnterIntoClarifyCardLeavesComposerUnfocused(t *testing.T) {
	now := time.Now()
	clarify := needsYouThread("clarify", 5*time.Minute)
	clarify.Status = protocol.ThreadStatusWaiting
	st, _, tt := advanceApp(t, "cur", needsYouThread("cur", time.Minute), clarify)
	st.ActiveRequests["clarify"] = []protocol.RuntimeRequest{{
		ID: "req-clarify", ThreadID: "clarify", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending,
		Title: "Choose stores", CreatedAt: now,
		Questions: []protocol.ClarifyQuestion{{
			ID: "q-store", Prompt: "Which stores?",
			Options: []protocol.ClarifyOption{{ID: "redis", Label: "Redis cluster"}, {ID: "memory", Label: "In-memory LRU"}},
		}},
	}}
	typeDraft(t, tt, "go on")
	tt.Key(ui.Cmd, ui.KeyEnter)
	assertSent(t, st, "cur", "go on")
	assertOn(t, st, "clarify")
	tt.Frame()
	if !tt.HasText("Choose stores") {
		t.Fatalf("the clarify card must show, texts=%q", tt.Texts())
	}
	if tt.Focused(submitTestPlaceholder) {
		t.Fatal("the composer took the focus from a waiting clarify card")
	}
}

func TestCmdEnterWithNothingElseStays(t *testing.T) {
	st, _, tt := advanceApp(t, "cur", idleThread("cur", time.Minute))
	typeDraft(t, tt, "only one")
	tt.Key(ui.Cmd, ui.KeyEnter)
	assertSent(t, st, "cur", "only one")
	assertOn(t, st, "cur")
}

func TestShiftEnterAddsNewlineAndStays(t *testing.T) {
	st, _, tt := advanceApp(t, "cur", idleThread("cur", time.Minute), idleThread("next", 2*time.Minute))
	typeDraft(t, tt, "line 1")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("line 2")
	tt.Frame()
	if got := sentUserTexts(st, "cur"); len(got) != 0 {
		t.Fatalf("Shift+Enter sent %q", got)
	}
	if got := draftValue(tt); got != "line 1\nline 2" {
		t.Fatalf("draft %q, want multiline text", got)
	}
	assertOn(t, st, "cur")
}

func TestCmdEnterAllowsPermissionWithoutSendingOrMoving(t *testing.T) {
	cur := idleThread("cur", time.Minute)
	cur.Status = protocol.ThreadStatusWaiting
	st, b, tt := advanceApp(t, "cur", cur, idleThread("next", 2*time.Minute))
	st.ActiveRequests["cur"] = []protocol.RuntimeRequest{{
		ID: "req-perm", ThreadID: "cur", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
		Title: "Allow Bash", ToolName: "Bash", Command: "go test ./...", CreatedAt: time.Now(),
	}}
	st.Touch(state.DomainData)
	tt.Frame()
	if !tt.HasText("Allow Bash") {
		t.Fatalf("the permission card must show, texts=%q", tt.Texts())
	}
	typeDraft(t, tt, "half a thought")
	tt.Advance(chat.CardGuardTime + 50*time.Millisecond)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(b.resolved) != 1 || b.resolved[0].Resolution.Decision != "allow" {
		t.Fatalf("Cmd+Enter must allow the permission card, resolved %+v", b.resolved)
	}
	if got := sentUserTexts(st, "cur"); len(got) != 0 {
		t.Fatalf("Cmd+Enter sent %q instead of allowing", got)
	}
	assertOn(t, st, "cur")
}

func TestCmdEnterSendsFromCodeAndMoves(t *testing.T) {
	st, _, tt := advanceApp(t, "cur", idleThread("cur", time.Minute), idleThread("next", 2*time.Minute))
	typeCode(t, tt, "look:", "```go", "x := 1")
	tt.Key(ui.Cmd, ui.KeyEnter)
	assertSent(t, st, "cur", "```go\nx := 1\n```")
	assertOn(t, st, "next")
}

func TestCmdEnterFromHomeLaunchesAndMoves(t *testing.T) {
	st, b, tt := advanceApp(t, "", idleThread("inbox", time.Minute))
	typeDraft(t, tt, "start something")
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(b.created) != 1 {
		t.Fatalf("Cmd+Enter on Home must launch a thread, created %d", len(b.created))
	}
	assertOn(t, st, "inbox")
}

func advanceComposerFixture(t *testing.T) (*state.AppState, *composerState, *ui.Tester, *[]string) {
	t.Helper()
	st, cs, _, _ := composerSubmitFixture(t)
	st.UpsertThread(idleThread("cur", time.Minute))
	st.UpsertThread(idleThread("next", 2*time.Minute))
	st.OpenOrFocusThread("cur")
	var sent []string
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{
			KeyPrefix: "t",
			ThreadID:  "cur",
			OnSubmit:  func(text string) { sent = append(sent, text) },
		})
	}, 900, 500)
	t.Cleanup(tt.Close)
	return st, cs, tt, &sent
}

func TestCmdEnterBlockedSendKeepsDraftAndStays(t *testing.T) {
	t.Run("pending upload", func(t *testing.T) {
		st, cs, tt, sent := advanceComposerFixture(t)
		typeDraft(t, tt, "wait for it")
		cs.uploads.Peek().Pending.Set(1)
		tt.Key(ui.Cmd, ui.KeyEnter)
		if len(*sent) != 0 || draftValue(tt) != "wait for it" {
			t.Fatalf("blocked send: sent %q, draft %q", *sent, draftValue(tt))
		}
		assertOn(t, st, "cur")
	})
	t.Run("unsupported image", func(t *testing.T) {
		st, cs, tt, sent := advanceComposerFixture(t)
		cs.Attachments.Set([]composerAttachment{{ID: "a1", Filename: "shot.png", MimeType: "image/png"}})
		typeDraft(t, tt, "look")
		cs.ProviderID.Set("textonly")
		tt.Frame()
		tt.Key(ui.Cmd, ui.KeyEnter)
		if len(*sent) != 0 || draftValue(tt) != "look" {
			t.Fatalf("blocked send: sent %q, draft %q", *sent, draftValue(tt))
		}
		assertOn(t, st, "cur")
	})
}

func TestCmdEnterSlashCommands(t *testing.T) {
	t.Run("built-in runs and stays", func(t *testing.T) {
		st, _, tt, sent := advanceComposerFixture(t)
		typeDraft(t, tt, "/clear")
		tt.Key(ui.Cmd, ui.KeyEnter)
		if len(*sent) != 0 || draftValue(tt) != "" {
			t.Fatalf("/clear: sent %q, draft %q", *sent, draftValue(tt))
		}
		assertOn(t, st, "cur")
	})
	t.Run("a prompt sends with what is behind it", func(t *testing.T) {
		_, _, tt, sent := advanceComposerFixture(t)
		typeDraft(t, tt, "/review the tests")
		tt.Key(ui.Cmd, ui.KeyEnter)
		if want := "Please review the current git diff for bugs, edge cases, and regressions.\n\nthe tests"; len(*sent) != 1 || (*sent)[0] != want {
			t.Fatalf("/review: sent %q", *sent)
		}
	})
	t.Run("skill sends and moves", func(t *testing.T) {
		st, _, tt, sent := advanceComposerFixture(t)
		st.Skills = []protocol.Skill{{Name: "review-pr", Enabled: true, Content: "Review it."}}
		typeDraft(t, tt, "/review-pr now")
		tt.Key(ui.Cmd, ui.KeyEnter)
		if len(*sent) != 1 || !strings.Contains((*sent)[0], "Review it.") {
			t.Fatalf("skill: sent %q", *sent)
		}
		assertOn(t, st, "next")
	})
}

func rebindSubmitAndNext(st *state.AppState, keys string) {
	st.Preferences.Shortcuts = []protocol.ShortcutBinding{{Action: state.ActionComposerSubmitAndNext, Keys: keys}}
	st.Touch(state.DomainData)
}

func TestReboundSubmitAndNextReplacesCmdEnter(t *testing.T) {
	st, _, tt := advanceApp(t, "cur", idleThread("cur", time.Minute), idleThread("next", 2*time.Minute))
	rebindSubmitAndNext(st, "Cmd+Shift+Enter")
	tt.Frame()

	typeDraft(t, tt, "line 1")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("line 2")
	tt.Key(ui.Cmd, ui.KeyEnter)
	if got := sentUserTexts(st, "cur"); len(got) != 0 {
		t.Fatalf("old Cmd+Enter sent %q after the rebind", got)
	}
	assertOn(t, st, "cur")
	if got := draftValue(tt); got != "line 1\nline 2" {
		t.Fatalf("draft %q, want multiline text", got)
	}

	tt.Key(ui.Cmd|ui.Shift, ui.KeyEnter)
	assertSent(t, st, "cur", "line 1\nline 2")
	assertOn(t, st, "next")

	tt.Frame()
	tt.Type("stay here")
	tt.Key(0, ui.KeyEnter)
	assertSent(t, st, "next", "stay here")
	assertOn(t, st, "next")
}

func TestSubmitAndNextReboundToNonEnterKey(t *testing.T) {
	st, _, tt := advanceApp(t, "cur", idleThread("cur", time.Minute), idleThread("next", 2*time.Minute))
	rebindSubmitAndNext(st, "Cmd+Shift+S")
	tt.Frame()
	typeDraft(t, tt, "done")
	tt.Key(ui.Cmd|ui.Shift, ui.KeyS)
	assertSent(t, st, "cur", "done")
	assertOn(t, st, "next")
}

func TestReboundSubmitAndNextLeavesPermissionAllowOnCmdEnter(t *testing.T) {
	setup := func(t *testing.T) (*state.AppState, *advanceBackend, *ui.Tester) {
		cur := idleThread("cur", time.Minute)
		cur.Status = protocol.ThreadStatusWaiting
		st, b, tt := advanceApp(t, "cur", cur, idleThread("next", 2*time.Minute))
		st.ActiveRequests["cur"] = []protocol.RuntimeRequest{{
			ID: "req-perm", ThreadID: "cur", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
			Title: "Allow Bash", ToolName: "Bash", Command: "go test ./...", CreatedAt: time.Now(),
		}}
		rebindSubmitAndNext(st, "Cmd+Shift+Enter")
		tt.Frame()
		tt.Advance(chat.CardGuardTime + 50*time.Millisecond)
		if !tt.HasText("Allow Bash") {
			t.Fatalf("the permission card must show, texts=%q", tt.Texts())
		}
		typeDraft(t, tt, "and then")
		return st, b, tt
	}
	t.Run("Cmd+Enter allows", func(t *testing.T) {
		st, b, tt := setup(t)
		tt.Key(ui.Cmd, ui.KeyEnter)
		if len(b.resolved) != 1 || b.resolved[0].Resolution.Decision != "allow" {
			t.Fatalf("Cmd+Enter must allow the permission card, resolved %+v", b.resolved)
		}
		if got := sentUserTexts(st, "cur"); len(got) != 0 {
			t.Fatalf("Cmd+Enter sent %q instead of allowing", got)
		}
		assertOn(t, st, "cur")
	})
	t.Run("Allow on the key of the other delivery", func(t *testing.T) {
		st, b, tt := setup(t)
		reqs := st.ActiveRequests["cur"]
		st.ActiveRequests["cur"] = nil
		st.Touch(state.DomainData, state.DomainThreads)
		tt.Frame()
		st.Preferences.Shortcuts = []protocol.ShortcutBinding{{Action: state.ActionRequestAllow, Keys: "Cmd+Shift+Enter"}}
		st.ActiveRequests["cur"] = reqs // Its card takes the key as it shows.
		st.Touch(state.DomainData, state.DomainThreads)
		tt.Frame()
		tt.Advance(chat.CardGuardTime + 50*time.Millisecond)
		tt.Key(ui.Cmd|ui.Shift, ui.KeyEnter)
		if got := sentUserTexts(st, "cur"); len(b.resolved) != 1 || len(got) != 0 {
			t.Fatalf("resolved %+v, sent %q", b.resolved, got)
		}
	})
	t.Run("rebound key sends and moves", func(t *testing.T) {
		st, b, tt := setup(t)
		tt.Key(ui.Cmd|ui.Shift, ui.KeyEnter)
		if len(b.resolved) != 0 {
			t.Fatalf("Cmd+Shift+Enter resolved the permission card: %+v", b.resolved)
		}
		assertSent(t, st, "cur", "and then")
		assertOn(t, st, "next")
	})
}

func TestResolveComposerSubmitKey(t *testing.T) {
	for _, tc := range []struct {
		name                                         string
		key                                          ui.Key
		mods                                         ui.Modifiers
		nextKey                                      ui.Key
		nextMods                                     ui.Modifiers
		hasNext, composing, content, conflictsPermit bool
		want                                         composerEnterAction
	}{
		{"Enter sends", ui.KeyEnter, 0, ui.KeyEnter, ui.Cmd, true, false, true, false, composerEnterSubmit},
		{"Shift+Enter breaks the line", ui.KeyEnter, ui.Shift, ui.KeyEnter, ui.Cmd, true, false, true, false, composerEnterUnhandled},
		{"Cmd+Enter sends and moves", ui.KeyEnter, ui.Cmd, ui.KeyEnter, ui.Cmd, true, false, true, false, composerEnterSubmitAndAdvance},
		{"Cmd+Enter while composing", ui.KeyEnter, ui.Cmd, ui.KeyEnter, ui.Cmd, true, true, true, false, composerEnterConsume},
		{"Cmd+Enter on an empty draft", ui.KeyEnter, ui.Cmd, ui.KeyEnter, ui.Cmd, true, false, false, false, composerEnterUnhandled},
		{"Cmd+Enter over a permission card", ui.KeyEnter, ui.Cmd, ui.KeyEnter, ui.Cmd, true, false, true, true, composerEnterUnhandled},
		{"Cmd+Enter after a rebind", ui.KeyEnter, ui.Cmd, ui.KeyEnter, ui.Cmd | ui.Shift, true, false, true, false, composerEnterUnhandled},
		{"rebound non-Enter key sends and moves", ui.KeyS, ui.Cmd | ui.Shift, ui.KeyS, ui.Cmd | ui.Shift, true, false, true, false, composerEnterSubmitAndAdvance},
		{"no binding", ui.KeyEnter, ui.Cmd, ui.KeyUnknown, 0, false, false, true, false, composerEnterUnhandled},
	} {
		if got := resolveComposerSubmitKey(tc.key, tc.mods, tc.nextKey, tc.nextMods, tc.hasNext, tc.composing, tc.content, tc.conflictsPermit); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestHomeKeepsTheDraftUntilTheLaunchIsSaved(t *testing.T) {
	st, b, tt := advanceApp(t, "", idleThread("inbox", time.Minute))
	st.LoadUnsent(nil, func(map[string][]state.UnsentMessage) error { return context.Canceled }, nil)
	typeDraft(t, tt, "start something")
	tt.Key(ui.Cmd, ui.KeyEnter)
	tt.Frame()
	if len(b.created) != 0 || len(st.PendingLaunches) != 0 || activeThreadID(st) != "" || draftValue(tt) != "start something" {
		t.Fatalf("created %v, route %+v, texts %q", b.created, st.ActiveRoute(), tt.Texts())
	}
	st.SetConnection(state.ConnDisconnected)
	st.LoadUnsent(nil, nil, nil)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(b.created) != 0 || !tt.HasText(state.WaitingForHub) || len(st.UnsentMessages) != 1 {
		t.Fatalf("created %v, texts %q", b.created, tt.Texts())
	}
}
