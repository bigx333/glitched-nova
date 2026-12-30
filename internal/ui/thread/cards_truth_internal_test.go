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
	t.Cleanup(tt.Close)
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
		t.Cleanup(tt.Close)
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

// planHub is a hub with one thread, which gets back once it leaves plan mode.
type planHub struct {
	state.BaseBackend
	back   protocol.PermissionMode
	refuse bool
	asked  []protocol.ThreadUpdateParams
}

func (h *planHub) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	h.asked = append(h.asked, p)
	if h.refuse {
		return protocol.Thread{}, errRefused
	}
	th := protocol.Thread{ID: p.ID, PermissionMode: *p.PermissionMode}
	if p.LeavePlan != nil {
		th.PermissionMode = h.back
	}
	return th, nil
}

// The app only asks to leave plan mode, and shows what the thread's machine
// says. What it tried before without success plays no part.
func TestLeavingPlanShowsWhatTheMachineSays(t *testing.T) {
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for name, c := range map[string]struct{ back, thread, shown protocol.PermissionMode }{
		"its own":     {protocol.PermissionAutoEdit, protocol.PermissionAutoEdit, protocol.PermissionAutoEdit},
		"approval":    {ask, ask, ask},
		"the default": {"", "", full},
	} {
		hub := &planHub{back: c.back, refuse: true}
		st := state.NewAppState(hub)
		st.Preferences.DefaultPermissions = full
		st.Threads = []protocol.Thread{{ID: "t", PermissionMode: plan, PlanEntry: "entry"}}
		cs := newComposerStateFor(st, "t")
		more := full
		cs.changeSettings(st, "t", protocol.ThreadUpdateParams{PermissionMode: &more})
		if got := cs.PermissionMode.Peek(); got != plan || st.Threads[0].PermissionMode != plan {
			t.Errorf("%s: after a refusal it has %q, shown %q", name, st.Threads[0].PermissionMode, got)
		}
		hub.refuse, hub.asked = false, nil
		runBuiltinSlashCommand("/plan", st, cs, composerOptions{ThreadID: "t"})
		if len(hub.asked) != 1 || hub.asked[0].LeavePlan == nil || *hub.asked[0].LeavePlan != "entry" || *hub.asked[0].PermissionMode != ask {
			t.Errorf("%s: the hub was asked %+v", name, hub.asked)
		}
		if got := cs.PermissionMode.Peek(); got != c.shown || st.Threads[0].PermissionMode != c.thread {
			t.Errorf("%s: it has %q, shown %q", name, st.Threads[0].PermissionMode, got)
		}
	}
}

// A new chat has no machine yet: it gets back what was picked for it, not a
// default that allows more.
func TestPlanModeOfANewChatGivesBackThePick(t *testing.T) {
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for name, c := range map[string]struct {
		picks                 []protocol.PermissionMode
		byDefault, afterwards protocol.PermissionMode
	}{
		"its own":                 {picks: []protocol.PermissionMode{ask}, byDefault: full, afterwards: ask},
		"the default":             {byDefault: full, afterwards: full},
		"in plan already":         {byDefault: plan, afterwards: ask},
		"picked after plan began": {picks: []protocol.PermissionMode{full, plan, ask}, byDefault: full, afterwards: ask},
	} {
		st := state.NewAppState(nil)
		st.Preferences.DefaultPermissions = c.byDefault
		cs := newComposerStateFor(st, "")
		plans := func() { runBuiltinSlashCommand("/plan", st, cs, composerOptions{IsHome: true}) }
		for _, mode := range c.picks {
			if cs.UserPickedPerm = true; mode == plan {
				plans()
			} else {
				cs.changeSettings(st, "", protocol.ThreadUpdateParams{PermissionMode: &mode})
			}
		}
		if cs.PermissionMode.Peek() != plan {
			plans()
			if got := cs.PermissionMode.Peek(); got != plan {
				t.Fatalf("%s: /plan gives %q", name, got)
			}
		}
		plans()
		if got := cs.PermissionMode.Peek(); got != c.afterwards {
			t.Errorf("%s: after plan mode it has %q", name, got)
		}
	}
}

// /plan stays in the draft while the thread isn't known.
func TestPlanWaitsForTheThread(t *testing.T) {
	st := state.NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "t"}}
	for text, want := range map[string]bool{"/plan": true, " /PLAN now": true, "/planner": false, "plan": false, "": false} {
		if PlanWaits(st, "later", text) != want || PlanWaits(st, "t", text) || PlanWaits(st, "", text) {
			t.Errorf("%q", text)
		}
	}
	if !hasToast(st, "This chat is still loading") {
		t.Errorf("toasts %+v", st.Toasts)
	}
}

// Enter and the menu of commands both leave the draft then.
func TestPlanStaysInTheDraftWhileLoading(t *testing.T) {
	for name, run := range map[string]func(*ui.Tester){
		"enter": func(tt *ui.Tester) { tt.Key(0, ui.KeyEnter) },
		"menu":  func(tt *ui.Tester) { tt.Click("/plan") },
	} {
		st, cs, tt, sent := composerOptsFixture(t, func(o *composerOptions) { o.IsHome, o.ThreadID = false, "later" })
		had, draft := cs.PermissionMode.Peek(), "/plan "
		if name == "menu" {
			draft = "/pla"
		}
		typeDraft(t, tt, draft)
		tt.Frame()
		run(tt)
		tt.Frame()
		if got := draftValue(tt); got != draft || cs.PermissionMode.Peek() != had || len(*sent) != 0 || !hasToast(st, "This chat is still loading") {
			t.Errorf("%s: draft %q, access %q, sent %q, toasts %+v", name, got, cs.PermissionMode.Peek(), *sent, st.Toasts)
		}
	}
}

// A Captain without an access of its own is in plan mode if the default is, and
// /plan ends that.
func TestPlanModeOfACaptainByDefault(t *testing.T) {
	st := state.NewAppState(&planHub{back: protocol.PermissionSupervised})
	st.Preferences.DefaultPermissions = protocol.PermissionPlan
	st.Captains = []protocol.Thread{{ID: "c", Kind: protocol.ThreadKindCaptain}}
	runBuiltinSlashCommand("/plan", st, newComposerStateFor(st, "c"), composerOptions{ThreadID: "c"})
	if got := st.Captains[0].PermissionMode; got != protocol.PermissionSupervised {
		t.Errorf("it has %q", got)
	}
}

// A thread without an access of its own shows the default of its machine, not
// the hub's, and /plan goes by that.
func TestAThreadShowsTheDefaultOfItsMachine(t *testing.T) {
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	for _, c := range []struct{ hub, machine protocol.PermissionMode }{{plan, full}, {full, plan}} {
		hub := &planHub{}
		st := state.NewAppState(hub)
		st.Preferences.DefaultPermissions = c.hub
		st.Threads = []protocol.Thread{{ID: "t", HostID: "vm", DefaultAccess: c.machine}}
		cs := newComposerStateFor(st, "t")
		if got := cs.PermissionMode.Peek(); got != c.machine {
			t.Errorf("the hub has %q: it shows %q, want %q", c.hub, got, c.machine)
		}
		runBuiltinSlashCommand("/plan", st, cs, composerOptions{ThreadID: "t"})
		if len(hub.asked) != 1 || (hub.asked[0].LeavePlan != nil) != (c.machine == plan) {
			t.Errorf("the hub has %q: it was asked %+v", c.hub, hub.asked)
		}
	}
}
