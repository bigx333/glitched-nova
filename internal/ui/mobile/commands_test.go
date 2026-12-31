package mobile

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func commandsPhone(t *testing.T, threadID string) (*mockMobileBackend, *state.AppState, *Shell, func(string), func(string) bool, func(string)) {
	t.Helper()
	be := &mockMobileBackend{files: []string{"cmd/main.go", "README.md"}}
	st := seededAppState(be, &mockMobileHubs{})
	st.Threads = append(st.Threads,
		protocol.Thread{ID: "th-2", Title: "The other work", Status: protocol.ThreadStatusIdle},
		protocol.Thread{ID: "th-3", Title: "Work elsewhere", HostID: "host-boat-1", Status: protocol.ThreadStatusIdle})
	st.Skills = []protocol.Skill{
		{ID: "s1", Name: "Release notes", Description: "Write the notes", Content: "Write release notes.", Enabled: true},
		{ID: "s2", Name: "Off", Content: "No.", Enabled: false},
	}
	sh := NewShell()
	messagesLoaded(st, sh, "th-1", "th-2")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	if threadID == "" {
		sh.DraftProjectID = "proj-1"
		sh.startNewThread(st)
	} else {
		sh.openThread(st, threadID)
	}
	tt.Frame()
	tt.Frame()
	write := func(text string) {
		sh.setDraftText("")
		tt.Frame()
		typeDraft(tt, sh, text)
		tt.Frame()
	}
	offers := func(label string) bool { _, ok := tt.AccessNamed(label); return ok }
	return be, st, sh, write, offers, func(label string) { t.Helper(); tapByLabel(t, tt, label); tt.Frame() }
}

func (m *mockMobileBackend) asked(method string) (params []any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.rpcCalls {
		if c.Method == method {
			params = append(params, c.Params)
		}
	}
	return params
}

func TestMobileSlashCommands(t *testing.T) {
	be, st, sh, write, offers, tap := commandsPhone(t, "th-1")
	write("/")
	for label, want := range map[string]bool{
		"/compact Compact context": true, "/clear Clear draft": true, "/review Code review": true, "/fork Fork thread": true, "/rollback Rollback turn": true, "/release-notes Release notes": true,
		"/diff Open diffs": true, "/files Open files": true, "/shell Open terminal": false, "/plan Plan mode": true, "/off Off": false,
	} {
		if offers(label) != want {
			t.Errorf("%s is offered: %v", label, !want)
		}
	}
	write("/re")
	if offers("/clear Clear draft") || !offers("/review Code review") {
		t.Error("the list doesn't follow what is typed")
	}
	tap("/release-notes Release notes")
	if sh.DraftText != "Write release notes." || !sh.ComposerEl.Focused() {
		t.Errorf("the skill gives %q, focus %v", sh.DraftText, sh.ComposerEl.Focused())
	}

	write("/co")
	tap("/compact Compact context")
	if sh.DraftText != "" || len(be.asked(protocol.MethodThreadCompact)) != 1 {
		t.Errorf("after a tap on /compact the draft is %q, asked %d times", sh.DraftText, len(be.asked(protocol.MethodThreadCompact)))
	}
	for cmd, page := range map[string]PageRef{"/diff": {diffsPage, "th-1"}, "/files": {filesPage, fileAt{thread: "th-1"}.id()}} {
		write(cmd)
		tap("Send message")
		if sh.Page != page || sh.ActiveThreadID != "" {
			t.Errorf("%s led to %+v in the chat %q", cmd, sh.Page, sh.ActiveThreadID)
		}
		tap("Back")
		if sh.ActiveThreadID != "th-1" || sh.DraftText != "" {
			t.Errorf("back from %s the chat %q has the draft %q", cmd, sh.ActiveThreadID, sh.DraftText)
		}
	}
	write("/clear")
	tap("Send message")
	if sh.DraftText != "" || len(be.sent) != 0 {
		t.Fatalf("a command was sent: %+v", be.sent)
	}
	write("/release-notes for May")
	tap("Send message")
	if len(be.sent) != 1 || be.sent[0].Text != "Write release notes.\n\nfor May" {
		t.Errorf("the skill sends %+v", be.sent)
	}
	const review = "Please review the current git diff for bugs, edge cases, and regressions."
	for text, want := range map[string]string{"/review": review, "/review  the tests first": review + "\n\nthe tests first"} {
		write(text)
		tap("Send message")
		if got := be.sent[len(be.sent)-1].Text; got != want {
			t.Errorf("%q sends %q", text, got)
		}
	}
	write("/rollback cp-7")
	tap("Send message")
	if len(be.asked(protocol.MethodThreadRollback)) != 0 || st.Modal == nil || !strings.Contains(st.Modal.Body, "checkpoint cp-7") {
		t.Fatalf("/rollback doesn't ask first: %+v", st.Modal)
	}
	st.Modal.OnConfirm()
	if p := be.asked(protocol.MethodThreadRollback); sh.DraftText != "" || len(p) != 1 || p[0].(protocol.ThreadRollbackParams).CheckpointID != "cp-7" {
		t.Errorf("/rollback cp-7 asks for %+v", p)
	}
	undo := func() bool {
		th, _ := chatThread(st, "th-1")
		return slices.ContainsFunc(threadMenuRows(st, sh, *th), func(r threadMenuRow) bool { return r.title == "Undo rollback" })
	}
	if !undo() {
		t.Error("the thread's menu doesn't offer the undo")
	}
	sh.followThreadMenu(st, "th-1", "undo-rollback")
	if p := be.asked(protocol.MethodThreadRollbackUndo); len(p) != 1 || p[0].(protocol.ThreadRollbackUndoParams).UndoID != "undo-1" || undo() {
		t.Errorf("the undo asks for %+v", p)
	}
}

func TestMobileRollbackFromTheListAsksFirst(t *testing.T) {
	be, st, _, write, _, tap := commandsPhone(t, "th-1")
	write("/ro")
	tap("/rollback Rollback turn")
	if len(be.asked(protocol.MethodThreadRollback)) != 0 || st.Modal == nil || !strings.Contains(st.Modal.Body, "the latest checkpoint") {
		t.Fatalf("a tap on /rollback doesn't ask first: %+v", st.Modal)
	}
}

// COMP-21. Picking a file gives it a visible background and makes it
// one piece to Backspace. Typing the same path leaves it as plain text.
func TestPhoneFileMentionIsAChip(t *testing.T) {
	be := &mockMobileBackend{files: []string{"cmd/main.go", "README.md"}}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.SetReduceMotion(true)
	sh.openThread(st, "th-1")
	tt.Frame()

	// Use the caret to measure the file in the current font.
	typeDraft(tt, sh, "Look at ")
	start := tt.TextInputState().Caret
	tt.Type("@cmd/main.go ")
	wantPhoneMessage(t, tt, "Look at @cmd/main.go ")
	end := tt.TextInputState().Caret
	file := ui.Rect{X: float32(start.X), Y: float32(start.Y), W: float32(end.X - start.X), H: float32(start.H)}
	plain := colorsIn(tt.Image(), file)

	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Look at @ma")
	tt.Frame()
	if p := be.asked(protocol.MethodSearchFiles); len(p) == 0 || p[len(p)-1].(protocol.SearchFilesParams).RootPath != "/srv/repos/capy-swarm" || p[len(p)-1].(protocol.SearchFilesParams).Query != "ma" {
		t.Fatalf("searched %+v", p)
	}
	tapByLabel(t, tt, "Mention cmd/main.go")
	wantPhoneMessage(t, tt, "Look at @cmd/main.go ")
	// The chip fills the space behind the letters. Its translucent
	// background can have several shades across the field.
	changed := 0
	for c, n := range colorsIn(tt.Image(), file) {
		changed += max(0, n-plain[c])
	}
	if changed == 0 || changed < int(file.W*file.H/2) {
		t.Errorf("no chip behind the file at %v, only %d pixels changed color", file, changed)
	}
	tt.Key(0, ui.KeyEnd)
	tt.Key(0, ui.KeyBackspace)
	wantPhoneMessage(t, tt, "Look at @cmd/main.go")
	tt.Key(0, ui.KeyBackspace)
	wantPhoneMessage(t, tt, "Look at ")
}

func TestMobileMentions(t *testing.T) {
	be, st, sh, write, offers, tap := commandsPhone(t, "th-1")
	write("Like in @work")
	if offers("Mention Work elsewhere") {
		t.Error("a thread on another machine is offered")
	}
	tap("Mention The other work")
	if sh.DraftText != "Like in " || len(sh.shownFiles()) != 1 {
		t.Fatalf("the draft is %q, its files %+v", sh.DraftText, sh.DraftFiles())
	}
	tap("Send message")
	if len(be.sent) != 1 || len(be.sent[0].AttachmentIDs) != 0 {
		t.Fatalf("sent %+v", be.sent)
	}
	refs, body := protocol.SplitMessageLinkedThreads(be.sent[0].Text)
	if len(refs) != 1 || refs[0].ThreadID != "th-2" || body != "Like in" {
		t.Errorf("sent %q", be.sent[0].Text)
	}
	if len(sh.shownFiles()) != 0 {
		t.Error("the link stays in the draft")
	}

	write("And @other")
	tap("Mention The other work")
	if !offers("Remove The other work") {
		t.Error("a screen reader doesn't find how to remove the link")
	}
	tap("Remove The other work")
	if len(sh.shownFiles()) != 0 {
		t.Fatal("the link can't be removed")
	}

	// A thread that has gone isn't sent as a link that leads nowhere, by Send
	// or by Send again.
	st.SaveUnsentMessage("th-1", state.UnsentMessage{CommandID: "c-1", Text: be.sent[0].Text})
	write("And @other")
	tap("Mention The other work")
	st.Threads = slices.DeleteFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == "th-2" })
	st.Touch(state.DomainThreads)
	tap("Send message")
	if len(be.sent) != 1 || len(st.Toasts) == 0 || !strings.Contains(st.Toasts[len(st.Toasts)-1].Body, "The other work") {
		t.Errorf("sent %d messages, toasts %+v", len(be.sent), st.Toasts)
	}
	st.Toasts = nil
	tap("Send again: Like in")
	if len(be.sent) != 1 || len(st.Unsent("th-1")) != 1 || len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Body, "The other work") {
		t.Errorf("sent %d messages, kept %d, toasts %+v", len(be.sent), len(st.Unsent("th-1")), st.Toasts)
	}
}

func TestMobileNewChatMentionsAndCommands(t *testing.T) {
	be, _, _, write, offers, tap := commandsPhone(t, "")
	write("/")
	if offers("/fork Fork thread") || !offers("/review Code review") {
		t.Error("a new chat offers the wrong commands")
	}
	write("See @other")
	tap("Mention The other work")
	tap("Send message")
	p := be.asked(protocol.MethodLaunchStart)
	if len(p) != 1 {
		t.Fatalf("launched %+v", p)
	}
	launch := p[0].(protocol.LaunchStartParams)
	if refs, body := protocol.SplitMessageLinkedThreads(launch.Thread.InitialPrompt); launch.Title != "See" || len(refs) != 1 || body != "See" {
		t.Errorf("launched %q with %q", launch.Title, launch.Thread.InitialPrompt)
	}
}

func TestMobileNewChatReviews(t *testing.T) {
	be, _, _, write, _, tap := commandsPhone(t, "")
	write("/review the API")
	tap("Send message")
	p := be.asked(protocol.MethodLaunchStart)
	if len(p) != 1 || p[0].(protocol.LaunchStartParams).Thread.InitialPrompt != "Please review the current git diff for bugs, edge cases, and regressions.\n\nthe API" {
		t.Errorf("launched %+v", p)
	}
}

// With the keyboard open on a small phone, the list leaves the header and the
// composer whole, and its rows are big enough to tap.
func TestMobileOffersFitAboveTheKeyboard(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 568)
	tt.SetInsets(20, 0, 253, 0)
	sh.openThread(st, "th-1")
	tt.Frame()
	tt.Frame()
	typeDraft(tt, sh, "/")
	tt.Frame()
	row, back, send, input := findRect(t, tt, "/compact Compact context"), findRect(t, tt, "Back"), findRect(t, tt, "Send message"), findRect(t, tt, "Message")
	if row.H < HitMin || row.X < 0 || row.X+row.W > 320 || row.Y < back.Y+back.H || row.Y+row.H > input.Y || send.Y+send.H > 568-253 {
		t.Errorf("the first row is at %+v, below Back at %+v, above the text at %+v and Send at %+v", row, back, input, send)
	}
}

// What else is above the text takes the room first. The list gets the rest, and
// goes when that isn't enough for its first rows.
func TestMobileOffersTakeOnlyTheRoomThatIsLeft(t *testing.T) {
	shown := map[bool]int{}
	for height := float32(568); height <= 844; height += 23 {
		st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
		sh := NewShell()
		messagesLoaded(st, sh, "th-1")
		for _, id := range []string{"q-1", "q-2"} {
			st.QueuedMessages["th-1"] = append(st.QueuedMessages["th-1"], protocol.QueuedMessage{ID: id, ThreadID: "th-1", Text: "A follow-up"})
		}
		tt := newPhoneTester(t, st, sh)
		tt.Resize(320, height)
		tt.SetInsets(20, 0, 253, 0)
		sh.openThread(st, "th-1")
		sh.files().Set([]DraftFile{{Attachment: protocol.Attachment{ID: "a-1", Filename: "notes.txt"}, Chat: sh.DraftChat, key: 1}})
		advanceFrames(tt, time.Second)
		before := findRect(t, tt, "Send message")
		typeDraft(tt, sh, "/")
		advanceFrames(tt, time.Second)
		send, back := findRect(t, tt, "Send message"), findRect(t, tt, "Back")
		if send != before {
			t.Errorf("at %v the list moves Send from %+v to %+v", height, before, send)
		}
		_, there := tt.AccessNamed("/compact Compact context")
		shown[there]++
		if there {
			if row := findRect(t, tt, "/compact Compact context"); row.H < HitMin || row.Y < back.Y+back.H {
				t.Errorf("at %v the first row is at %+v, Back at %+v", height, row, back)
			}
		} else if shown[true] > 0 {
			t.Errorf("at %v the list is gone again", height)
		}
	}
	if shown[true] == 0 || shown[false] == 0 {
		t.Errorf("the list shows at %d heights and not at %d", shown[true], shown[false])
	}
}

// The keyboard opens, and grows, while the list is there. The composer stays
// whole from the first frame.
func TestMobileOffersShrinkForTheKeyboard(t *testing.T) {
	const height float32 = 700
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	for _, id := range []string{"q-1", "q-2"} {
		st.QueuedMessages["th-1"] = append(st.QueuedMessages["th-1"], protocol.QueuedMessage{ID: id, ThreadID: "th-1", Text: "A follow-up"})
	}
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, height)
	tt.SetInsets(20, 0, 20, 0)
	sh.openThread(st, "th-1")
	advanceFrames(tt, time.Second)
	bar := func() ui.Rect { return findRect(t, tt, "Send message") }
	below := height - 20 - bar().Y
	typeDraft(tt, sh, "/")
	advanceFrames(tt, time.Second)
	var were []bool
	for _, keyboard := range []float32{20, 253, 336, 253, 20} {
		tt.SetInsets(20, 0, keyboard, 0)
		for frame := range 4 {
			tt.Frame()
			if got := height - keyboard - bar().Y; math.Abs(float64(got-below)) > 1 {
				t.Errorf("with %v of keyboard, Send is %v over it in frame %d, want %v", keyboard, got, frame, below)
			}
		}
		advanceFrames(tt, time.Second)
		_, there := tt.AccessNamed("/compact Compact context")
		were = append(were, there)
	}
	if want := []bool{true, true, false, true, true}; !slices.Equal(were, want) {
		t.Errorf("the list shows %v, want %v", were, want)
	}
}

func TestMobileFilesOfAnotherHubAreNotOffered(t *testing.T) {
	be, st, sh, write, offers, _ := commandsPhone(t, "th-1")
	write("@")
	if !offers("Mention README.md") {
		t.Fatal("no files")
	}
	threads, projects := st.Threads, st.Projects
	be.files = []string{"other.txt"}
	st.ResetForHubSwitch()
	st.Threads, st.Projects = threads, projects // It can have the same ones.
	st.Touch(state.DomainThreads, state.DomainData)
	write("") // The switch closes the chat.
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	write("@")
	if offers("Mention README.md") || !offers("Mention other.txt") {
		t.Error("the files are those of the hub before")
	}
}

// /plan and the switch in the access sheet do the same, in a chat and in a new
// one.
func TestMobilePlanMode(t *testing.T) {
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	for _, id := range []string{"th-1", ""} {
		be, st, sh, write, _, tap := commandsPhone(t, id)
		st.Preferences.DefaultPermissions = full
		had, chip := full, "Access Full access"
		if id != "" { // It gets its own access back, not the default.
			th, _ := st.FindThread(id)
			had, chip = protocol.PermissionAutoEdit, "Access Auto-accept edits"
			th.PermissionMode, be.afterPlan = had, had
		}
		now := func() protocol.PermissionMode {
			if id == "" {
				return sh.newThreadParams(st).PermissionMode
			}
			th, _ := st.FindThread(id)
			return th.PermissionMode
		}
		for _, want := range []protocol.PermissionMode{plan, had} {
			write("/plan")
			tap("Send message")
			if cmp.Or(now(), full) != want || sh.DraftText != "" || len(be.sent) != 0 {
				t.Errorf("chat %q: /plan gives %q, draft %q, sent %+v", id, now(), sh.DraftText, be.sent)
			}
		}
		tt := newPhoneTester(t, st, sh) // For the sheet, which needs time to open.
		tt.Resize(600, 844)          // The chips under the draft all fit.
		tt.Frame()
		tapNow := func(label string) {
			t.Helper()
			tapByLabel(t, tt, label)
			advanceFrames(tt, 600*time.Millisecond)
		}
		tapNow(chip)
		for _, want := range []protocol.PermissionMode{plan, had, plan} {
			sw, ok := tt.AccessByRole(ui.AccessRole(ui.RoleSwitch), "Plan mode")
			if !ok || sw.Checked == (want == plan) {
				t.Fatalf("chat %q: before %q the switch is %+v, %v", id, want, sw, ok)
			}
			tapRect(tt, sw.Bounds)
			advanceFrames(tt, 600*time.Millisecond)
			if cmp.Or(now(), full) != want || !sh.AccessSheetOpen {
				t.Errorf("chat %q: the switch gives %q, sheet open %v", id, now(), sh.AccessSheetOpen)
			}
		}
		tapNow("Auto-accept edits, Edit files without asking; other actions may still ask")
		if now() != protocol.PermissionAutoEdit || sh.AccessSheetOpen {
			t.Errorf("chat %q: a pick after Plan gives %q, sheet open %v", id, now(), sh.AccessSheetOpen)
		}
	}
}

// A new chat gets back what was picked for it, not the default.
func TestMobilePlanModeKeepsThePickOfANewChat(t *testing.T) {
	_, st, sh, write, _, tap := commandsPhone(t, "")
	st.Preferences.DefaultPermissions = protocol.PermissionFullAccess
	mine := protocol.PermissionSupervised
	changeThreadSettings(st, sh, nil, protocol.ThreadUpdateParams{PermissionMode: &mine})
	for _, want := range []protocol.PermissionMode{protocol.PermissionPlan, mine} {
		write("/plan")
		tap("Send message")
		if got := sh.newThreadParams(st).PermissionMode; got != want {
			t.Errorf("/plan gives %q, want %q", got, want)
		}
	}
}

// A chat opened by a link shows before its thread is known. /plan then changes
// neither the thread nor the next new chat, and stays in the draft.
func TestMobilePlanModeWaitsForTheThread(t *testing.T) {
	be, st, sh, write, _, tap := commandsPhone(t, "th-1")
	threads := st.Threads
	st.Threads = nil
	st.Touch(state.DomainThreads)
	before := sh.picks()
	write("/plan")
	tap("Send message")
	sh.togglePlan(st, "th-1")
	full := protocol.PermissionFullAccess
	changeThreadSettings(st, sh, nil, protocol.ThreadUpdateParams{PermissionMode: &full})
	if sh.picks() != before || sh.DraftText != "/plan" || len(be.sent) != 0 || len(st.Toasts) == 0 {
		t.Errorf("picks %+v, were %+v; draft %q, sent %+v, toasts %+v", sh.picks(), before, sh.DraftText, be.sent, st.Toasts)
	}
	st.Threads = threads
	st.Touch(state.DomainThreads)
	tap("Send message")
	if th, _ := st.FindThread("th-1"); th.PermissionMode != protocol.PermissionPlan || sh.DraftText != "" {
		t.Errorf("once it is known: %q, draft %q", th.PermissionMode, sh.DraftText)
	}
}

// A new chat starts in Plan if that is the user's default, as on the desktop.
func TestMobileNewChatWithPlanAsTheDefault(t *testing.T) {
	_, st, sh, _, _, _ := commandsPhone(t, "")
	st.Preferences.DefaultPermissions = protocol.PermissionPlan
	st.Touch(state.DomainThreads, state.DomainData)
	sh.touch()
	if _, _, _, _, perm, _, _ := activeComposerConfig(st, sh, nil); perm != protocol.PermissionPlan || sh.newThreadParams(st).PermissionMode != perm {
		t.Errorf("it shows %q and starts with %q", perm, sh.newThreadParams(st).PermissionMode)
	}
}

// A Captain can only end plan mode, and the next new chat doesn't get its access.
func TestMobilePlanInACaptain(t *testing.T) {
	be, st, sh, write, _, tap := commandsPhone(t, "th-1")
	th, _ := st.FindThread("th-1")
	th.Kind, th.PermissionMode = protocol.ThreadKindCaptain, protocol.PermissionFullAccess
	be.afterPlan = protocol.PermissionSupervised
	const draft = protocol.PermissionAutoEdit
	sh.DraftPermission = draft
	for _, c := range []struct{ now, want protocol.PermissionMode }{
		{protocol.PermissionFullAccess, protocol.PermissionFullAccess},
		{protocol.PermissionPlan, protocol.PermissionSupervised},
	} {
		th, _ = st.FindThread("th-1")
		th.PermissionMode = c.now
		write("/plan")
		tap("Send message")
		if th, _ = st.FindThread("th-1"); th.PermissionMode != c.want || sh.DraftPermission != draft || len(be.sent) != 0 {
			t.Errorf("from %q: it has %q, the draft %q, sent %+v", c.now, th.PermissionMode, sh.DraftPermission, be.sent)
		}
	}
	tt := newPhoneTester(t, st, sh)
	sh.AccessSheetOpen = true
	sh.touch()
	advanceFrames(tt, 600*time.Millisecond)
	if _, ok := tt.AccessNamed("Plan mode"); ok || !tt.HasText("Full access") {
		t.Errorf("the sheet of a Captain: switch %v, %q", ok, tt.Texts())
	}
}

// The access of a chat on another machine is that machine's default if it has
// none of its own, not the hub's.
func TestMobileShowsTheDefaultOfTheMachine(t *testing.T) {
	be, st, sh, write, _, tap := commandsPhone(t, "th-1")
	st.Preferences.DefaultPermissions = protocol.PermissionPlan
	th, _ := st.FindThread("th-1")
	th.PermissionMode, th.DefaultAccess = "", protocol.PermissionFullAccess
	st.Touch(state.DomainThreads)
	if _, _, _, _, perm, _, _ := activeComposerConfig(st, sh, th); perm != protocol.PermissionFullAccess {
		t.Errorf("it shows %q", perm)
	}
	write("/plan")
	tap("Send message")
	if len(be.updated) != 1 || be.updated[0].LeavePlan != nil || *be.updated[0].PermissionMode != protocol.PermissionPlan {
		t.Errorf("the hub was asked %+v", be.updated)
	}
}
