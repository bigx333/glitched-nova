package thread

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// refusingHub refuses what changes something and says what it still has.
type refusingHub struct {
	state.BaseBackend
	queue    []protocol.QueuedMessage
	searches []protocol.SearchFilesParams
}

var errRefused = errors.New("refused: token s3cret")

func (h *refusingHub) Call(_ context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodMessageQueueList:
		result.(*protocol.MessageQueueListResult).Items = h.queue
		return nil
	case protocol.MethodSearchFiles:
		h.searches = append(h.searches, params.(protocol.SearchFilesParams))
		result.(*protocol.SearchResult).Files = []string{"found.go"}
		return nil
	}
	return errRefused
}
func (h *refusingHub) ResolveRequest(context.Context, protocol.RequestResolveParams) error {
	return errRefused
}
func (h *refusingHub) UpdateThread(context.Context, protocol.ThreadUpdateParams) (protocol.Thread, error) {
	return protocol.Thread{}, errRefused
}

func toastText(st *state.AppState) string {
	var b strings.Builder
	for _, t := range st.Toasts {
		b.WriteString(t.Title + "\n" + t.Body + "\n")
	}
	return b.String()
}

// The card one reads stays as another request is settled elsewhere (161).
func TestTakeoverCardStaysWhileAnotherRequestGoes(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "th"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "T", Status: protocol.ThreadStatusWaiting})
	for _, tool := range []string{"First", "Second", "Third"} {
		st.ActiveRequests[tid] = append(st.ActiveRequests[tid], protocol.RuntimeRequest{ID: "req-" + tool, ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow " + tool, ToolName: tool, CreatedAt: now})
	}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		renderTakeoverStack(st, tid, func() bool { return false }, nil)
	}, 900, 600)
	// The card names the tool; the pills above it name the requests.
	shows := func(tool string) bool { return slices.Contains(tt.Texts(), tool) }
	if err := tt.Click(takeoverShortLabel(st.ActiveRequests[tid][1], 1)); err != nil {
		t.Fatal(err)
	}
	if !shows("Second") {
		t.Fatalf("the second card doesn't show: %q", tt.Texts())
	}
	st.ActiveRequests[tid][0].Status = protocol.RequestStatusResolved
	st.Touch(state.DomainData)
	tt.Frame()
	if !shows("Second") || shows("Third") {
		t.Fatalf("the card turned into another one: %q", tt.Texts())
	}
	st.ActiveRequests[tid][1].Status = protocol.RequestStatusResolved
	st.Touch(state.DomainData)
	tt.Frame()
	if !shows("Third") {
		t.Fatalf("the last card doesn't show: %q", tt.Texts())
	}
}

// An answer the hub didn't get brings the card back, without quoting an
// error that can hold what was typed (162).
func TestAnswerTheHubDidNotGetIsTakenBack(t *testing.T) {
	st := state.NewAppState(&refusingHub{})
	st.Threads = []protocol.Thread{{ID: "t", Status: protocol.ThreadStatusWaiting, NeedsAttention: true, AttentionReason: "Key"}}
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "r", ThreadID: "t", Kind: protocol.RequestKindEnvRequest, Status: protocol.RequestStatusPending}}
	st.ResolveRequest(st.ActiveRequests["t"][0], protocol.RuntimeRequestResolution{})
	if len(st.PendingRequestsFor("t")) != 1 {
		t.Fatal("the card is gone though the agent still waits")
	}
	if th := st.Threads[0]; !th.NeedsAttention || th.Status != protocol.ThreadStatusWaiting || th.AttentionReason != "Key" {
		t.Fatalf("the thread doesn't wait any more: %+v", th)
	}
	if text := toastText(st); text == "" || strings.Contains(text, "s3cret") {
		t.Fatalf("toast = %q", text)
	}
}

// A queued message that couldn't be cancelled is still in the queue (162).
func TestCancelTheHubRefusesKeepsTheMessage(t *testing.T) {
	queue := []protocol.QueuedMessage{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	hub := &refusingHub{queue: queue}
	st := state.NewAppState(hub)
	st.QueuedMessages["t"] = slices.Clone(queue)
	cancelQueuedMessage(st, "t", "b")
	if got := st.QueuedMessages["t"]; len(got) != 3 || got[1].ID != "b" {
		t.Fatalf("queue = %+v", got)
	}
	if toastText(st) == "" {
		t.Fatal("nothing says that it failed")
	}
	// One the hub has sent meanwhile doesn't come back.
	hub.queue = []protocol.QueuedMessage{{ID: "a"}, {ID: "c"}}
	cancelQueuedMessage(st, "t", "b")
	if got := st.QueuedMessages["t"]; len(got) != 2 {
		t.Fatalf("queue = %+v", got)
	}
}

// Access the hub didn't change shows as it is (162).
func TestAccessTheHubRefusesIsTakenBack(t *testing.T) {
	st := state.NewAppState(&refusingHub{})
	st.Threads = []protocol.Thread{{ID: "t", PermissionMode: protocol.PermissionFullAccess}}
	cs := newComposerStateFor(st, "t")
	runBuiltinSlashCommand("/plan", st, cs, composerOptions{ThreadID: "t"})
	if got := cs.PermissionMode.Peek(); got != protocol.PermissionFullAccess || st.Threads[0].PermissionMode != got {
		t.Fatalf("composer shows %s, thread %s", got, st.Threads[0].PermissionMode)
	}
}

// @ looks on the thread's machine, and nowhere without a project (163, 164).
func TestMentionsLookOnTheThreadsMachine(t *testing.T) {
	hub := &refusingHub{}
	st := state.NewAppState(hub)
	st.Projects = []protocol.Project{{ID: "p", Name: "First", RootPath: "/work/first"}}
	st.Hosts = []protocol.Host{{ID: "box", Name: "Box", Status: protocol.HostStatusOnline}}
	st.Threads = []protocol.Thread{
		{ID: "remote", HostID: "box", WorktreePath: "/work/there"},
		{ID: "local", WorktreePath: "/work/there"},
		{ID: "bare"},
	}
	mention := func(threadID string) {
		cs := newComposerStateFor(st, threadID)
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, s.Color{})
			renderComposer(st, cs, composerOptions{KeyPrefix: "m", ThreadID: threadID, IsHome: threadID == ""})
		}, 900, 500)
		cs.ProjectID.Set("")
		typeDraft(t, tt, "see @fou")
		tt.Frame()
	}
	mention("remote")
	if len(hub.searches) == 0 {
		t.Fatal("nothing was looked for")
	}
	for _, p := range hub.searches {
		if p.HostID != "box" || p.RootPath != "/work/there" {
			t.Fatalf("looked for files with %+v", p)
		}
	}
	hub.searches = nil
	mention("bare")
	if len(hub.searches) != 0 {
		t.Fatalf("a thread without a folder looked in %+v", hub.searches)
	}
}

// A skill without a text of its own is named once (166).
func TestSkillWithoutATextIsNamedOnce(t *testing.T) {
	st := state.NewAppState(nil)
	st.Skills = []protocol.Skill{{ID: "s", Name: "Deploy", Enabled: true}}
	cs := newComposerState()
	var sent string
	runSkillSlashCommand("/deploy", st, cs, composerOptions{OnSubmit: func(text string) { sent = text }})
	if sent == "" {
		sent = cs.Draft.Peek()
	}
	if strings.TrimSpace(sent) != "Apply skill Deploy" {
		t.Fatalf("prompt = %q", sent)
	}
}

// Plan mode on Home stays until it is ended (167).
func TestPlanModeOnHomeStays(t *testing.T) {
	st := state.NewAppState(nil)
	st.Preferences.DefaultPermissions = protocol.PermissionFullAccess
	cs := newComposerStateFor(st, "")
	runBuiltinSlashCommand("/plan", st, cs, composerOptions{IsHome: true})
	resolveComposerDefaults(cs, st, "")
	if got := cs.PermissionMode.Peek(); got != protocol.PermissionPlan {
		t.Fatalf("plan mode ended by itself: %s", got)
	}
}

// An open chat follows its thread's model, effort, speed and access as they
// change elsewhere, also after something was picked here (168).
func TestOpenChatFollowsItsThread(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "t", ProviderID: "claude", ModelID: "one", Effort: protocol.EffortLow, PermissionMode: protocol.PermissionSupervised}}
	cs := newComposerStateFor(st, "t")
	cs.UserPickedModel, cs.UserPickedPerm = true, true
	th := &st.Threads[0]
	th.ProviderID, th.ModelID, th.Effort, th.Speed, th.PermissionMode = "codex", "two", protocol.EffortHigh, protocol.ModelSpeedFast, protocol.PermissionPlan
	resolveComposerDefaults(cs, st, "t")
	if cs.ProviderID.Peek() != "codex" || cs.ModelID.Peek() != "two" || cs.Effort.Peek() != protocol.EffortHigh || cs.Speed.Peek() != protocol.ModelSpeedFast || cs.PermissionMode.Peek() != protocol.PermissionPlan {
		t.Fatalf("the chat still runs with %s/%s %s %s %s", cs.ProviderID.Peek(), cs.ModelID.Peek(), cs.Effort.Peek(), cs.Speed.Peek(), cs.PermissionMode.Peek())
	}
	// Another change of the thread leaves a pick alone that it doesn't touch.
	cs.Effort.Set(protocol.EffortLow)
	th.Title = "New"
	resolveComposerDefaults(cs, st, "t")
	if cs.Effort.Peek() != protocol.EffortLow {
		t.Fatal("a pick was undone by a change of the title")
	}
}

// A queued message sent now shows with its files (169).
func TestQueuedMessageSentNowKeepsItsFiles(t *testing.T) {
	st := state.NewAppState(acceptingBackend{})
	steerSeen := []protocol.Attachment(nil)
	qm := protocol.QueuedMessage{ID: "q", Text: "look", Attachments: []protocol.Attachment{{ID: "att"}}}
	hub := &seeingHub{see: func() {
		for _, m := range st.ActiveMessages["t"] {
			steerSeen = m.Attachments
		}
	}}
	st.Backend = hub
	steerQueuedMessage(st, "t", qm)
	if len(steerSeen) != 1 || steerSeen[0].ID != "att" {
		t.Fatalf("the message stands without its files: %+v", steerSeen)
	}
}

type seeingHub struct {
	state.BaseBackend
	see func()
}

func (h *seeingHub) Call(context.Context, string, any, any) error { h.see(); return nil }

// After the paper clip's panel one types on, whether files were chosen or
// not (78).
func TestPaperClipGivesTheKeyboardBack(t *testing.T) {
	_, _, tt, _ := composerSubmitFixture(t)
	prev := OnPickAttachmentFiles
	defer func() { OnPickAttachmentFiles = prev }()
	OnPickAttachmentFiles = func(cb func([]string)) { cb(nil) }
	typeDraft(t, tt, "one")
	if err := tt.Click("Attach files"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.Focused(submitTestPlaceholder) {
		t.Fatal("the draft doesn't have the keyboard after the panel")
	}
}

// No resume is promised for a limit further off than the hub waits (221).
func TestNoResumeIsPromisedForAFarLimit(t *testing.T) {
	st := state.NewAppState(nil)
	st.ThreadErrors = map[string]string{"t": "You hit your usage limit"}
	on := true
	st.Preferences.AutoResumeAfterLimit = &on
	th := protocol.Thread{ID: "t", Status: protocol.ThreadStatusError}
	now := time.Now()
	for after, want := range map[time.Duration]bool{7 * 24 * time.Hour: true, 9 * 24 * time.Hour: false} {
		reset := now.Add(after)
		if got := willAutoResume(st, th, protocol.RateLimitWindow{ResetsAt: &reset}, now); got != want {
			t.Errorf("a reset in %s: promised %v", after, got)
		}
	}
}

// Plan mode gives back what a chat had, not a default that allows more.
func TestPlanModeGivesBackTheAccessBefore(t *testing.T) {
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for name, c := range map[string]struct {
		id             string
		had, byDefault protocol.PermissionMode
		thread, shown  protocol.PermissionMode // after plan mode
	}{
		"a thread of its own":          {id: "t", had: ask, byDefault: full, thread: ask, shown: ask},
		"a thread with the default":    {id: "t", byDefault: full, shown: full},
		"a new chat with its own":      {had: ask, byDefault: full, shown: ask},
		"a new chat with the default":  {byDefault: full, shown: full},
		"a new chat in plan already":   {byDefault: plan, shown: ask},
		"an older thread in plan mode": {id: "t", had: plan, byDefault: full, thread: ask, shown: ask},
	} {
		st := state.NewAppState(&pickyHub{refuse: func(int) bool { return false }})
		st.Preferences.DefaultPermissions = c.byDefault
		st.Threads = []protocol.Thread{{ID: "t", PermissionMode: c.had}}
		cs := newComposerStateFor(st, c.id)
		if c.id == "" && c.had != "" {
			cs.UserPickedPerm = true
			cs.changeSettings(st, "", protocol.ThreadUpdateParams{PermissionMode: &c.had})
		}
		opts := composerOptions{ThreadID: c.id, IsHome: c.id == ""}
		if cs.PermissionMode.Peek() != plan {
			runBuiltinSlashCommand("/plan", st, cs, opts)
			if got := cs.PermissionMode.Peek(); got != plan {
				t.Fatalf("%s: /plan gives %q", name, got)
			}
		}
		runBuiltinSlashCommand("/plan", st, cs, opts)
		if got := cs.PermissionMode.Peek(); got != c.shown || c.id != "" && st.Threads[0].PermissionMode != c.thread {
			t.Errorf("%s: after plan mode the composer has %q, the thread %q", name, got, st.Threads[0].PermissionMode)
		}
	}
}

// A Captain without an access of its own is in plan mode if the default is, and
// /plan ends that.
func TestPlanModeOfACaptainByDefault(t *testing.T) {
	st := state.NewAppState(&pickyHub{refuse: func(int) bool { return false }})
	st.Preferences.DefaultPermissions = protocol.PermissionPlan
	st.Captains = []protocol.Thread{{ID: "c", Kind: protocol.ThreadKindCaptain}}
	runBuiltinSlashCommand("/plan", st, newComposerStateFor(st, "c"), composerOptions{ThreadID: "c"})
	if got := st.Captains[0].PermissionMode; got != protocol.PermissionSupervised {
		t.Errorf("it has %q", got)
	}
}
