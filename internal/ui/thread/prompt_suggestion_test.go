package thread_test

import (
	"context"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type promptSuggestionBackend struct {
	mockBackend
	sugMu          sync.Mutex
	sugCalls       []string
	suggestions    map[string]*protocol.PromptSuggestionDelta
	promptSugError error
}

func (b *promptSuggestionBackend) Call(ctx context.Context, method string, params any, result any) error {
	if method == protocol.MethodThreadPromptSuggestion {
		b.sugMu.Lock()
		defer b.sugMu.Unlock()
		if p, ok := params.(protocol.IDParams); ok {
			b.sugCalls = append(b.sugCalls, p.ID)
			if b.promptSugError != nil {
				return b.promptSugError
			}
			if out, ok := result.(*protocol.ThreadPromptSuggestionResult); ok && b.suggestions != nil {
				if sug, exists := b.suggestions[p.ID]; exists && sug != nil {
					cp := *sug
					out.Suggestion = &cp
				}
			}
		}
		return nil
	}
	return b.mockBackend.Call(ctx, method, params, result)
}

func (b *promptSuggestionBackend) promptSuggestionCalls() []string {
	b.sugMu.Lock()
	defer b.sugMu.Unlock()
	out := make([]string, len(b.sugCalls))
	copy(out, b.sugCalls)
	return out
}

func TestComposerPromptSuggestionRegularThreadTabEscapeAndClick(t *testing.T) {
	mb := &promptSuggestionBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-ps-1"
	now := time.Now()
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Kind:      protocol.ThreadKindThread,
		Title:     "Prompt Prediction Thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.SetPromptSuggestion(tid, &protocol.PromptSuggestionDelta{
		ThreadID: tid,
		RunID:    "run-1",
		Text:     "Run the test suite",
	})

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 980, 760)
	t.Cleanup(tt.Close)

	// 1. Idle thread with active suggestion renders ghost placeholder + ⇥ Tab pill + Dismiss button.
	if _, ok := tt.Find("Run the test suite"); !ok {
		t.Fatalf("expected ghost suggestion placeholder text; texts=%q", tt.Texts())
	}
	if !tt.HasText("⇥ Tab") || !tt.HasText("Accept suggested prompt") || !tt.HasText("Dismiss suggested prompt") {
		t.Fatalf("expected ⇥ Tab accept pill and dismiss button; texts=%q", tt.Texts())
	}

	// 2. Focus composer and press Tab -> fills draft without auto-sending, places caret at end for editing.
	if err := tt.Click("Run the test suite"); err != nil {
		t.Fatalf("click composer textarea failed: %v", err)
	}
	tt.Key(0, ui.KeyTab)
	tt.Frame()

	if len(mb.sentMessages) != 0 {
		t.Fatalf("expected Tab to fill draft without sending, got %+v", mb.sentMessages)
	}
	if tt.HasText("⇥ Tab") {
		t.Fatalf("expected ⇥ Tab hint bar hidden once draft is filled; texts=%q", tt.Texts())
	}

	// Typing appends at the end of the filled suggestion, then Enter submits the edited message.
	tt.Type(" with -race")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()

	if len(mb.sentMessages) != 1 || mb.sentMessages[0].Text != "Run the test suite with -race" {
		t.Fatalf("expected edited accepted prompt sent, got %+v", mb.sentMessages)
	}

	// 3. After run settles with a new suggestion, Escape dismisses it so Tab no longer fills.
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Kind:      protocol.ThreadKindThread,
		Title:     "Prompt Prediction Thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.SetPromptSuggestion(tid, &protocol.PromptSuggestionDelta{
		ThreadID: tid,
		RunID:    "run-2",
		Text:     "Commit the fix",
	})
	tt.Frame()

	if _, ok := tt.Find("Commit the fix"); !ok || !tt.HasText("⇥ Tab") {
		t.Fatalf("expected new suggestion rendered; texts=%q", tt.Texts())
	}
	if err := tt.Click("Commit the fix"); err != nil {
		t.Fatalf("focus composer before Escape failed: %v", err)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	if _, ok := tt.Find("Commit the fix"); ok || tt.HasText("⇥ Tab") {
		t.Fatalf("expected Escape to dismiss suggestion; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Ask anything, / for commands, @ for context"); !ok {
		t.Fatalf("expected default placeholder restored after Escape; texts=%q", tt.Texts())
	}
	// Subsequent Tab does NOT fill dismissed suggestion.
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("re-focus composer after Escape+Tab failed: %v", err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(mb.sentMessages) != 1 {
		t.Fatalf("expected Tab after Escape not to fill/send dismissed suggestion, got %+v", mb.sentMessages)
	}

	// 4. Clicking the ⇥ Tab accept pill fills draft without auto-sending, then Enter submits it.
	st.SetPromptSuggestion(tid, &protocol.PromptSuggestionDelta{
		ThreadID: tid,
		RunID:    "run-3",
		Text:     "Open a draft PR",
	})
	tt.Frame()
	if err := tt.Click("Accept suggested prompt"); err != nil {
		t.Fatalf("click Accept suggested prompt failed: %v", err)
	}
	tt.Frame()
	if len(mb.sentMessages) != 1 {
		t.Fatalf("expected clicking ⇥ Tab not to auto-send, got %+v", mb.sentMessages)
	}
	if tt.HasText("⇥ Tab") {
		t.Fatalf("expected ⇥ Tab pill hidden after clicking accept; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(mb.sentMessages) != 2 || mb.sentMessages[1].Text != "Open a draft PR" {
		t.Fatalf("expected Enter to send clicked suggestion, got %+v", mb.sentMessages)
	}

	// 5. Clicking × dismiss button dismisses suggestion.
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Kind:      protocol.ThreadKindThread,
		Title:     "Prompt Prediction Thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.SetPromptSuggestion(tid, &protocol.PromptSuggestionDelta{
		ThreadID: tid,
		RunID:    "run-4",
		Text:     "Check CI logs",
	})
	tt.Frame()
	if err := tt.Click("Dismiss suggested prompt"); err != nil {
		t.Fatalf("click Dismiss suggested prompt failed: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Check CI logs"); ok || tt.HasText("⇥ Tab") {
		t.Fatalf("expected suggestion dismissed after clicking ×; texts=%q", tt.Texts())
	}
}

func TestComposerPromptSuggestionCaptainAndNeedsYouGuard(t *testing.T) {
	mb := &promptSuggestionBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	capID := "cap-ps-1"
	now := time.Now()
	st.UpsertThread(protocol.Thread{
		ID:        capID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Release Captain",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.SetPromptSuggestion(capID, &protocol.PromptSuggestionDelta{
		ThreadID: capID,
		RunID:    "cap-run-1",
		Text:     "Check crew status",
	})

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, capID)
	}
	tt := ui.NewTester(view, 980, 760)
	t.Cleanup(tt.Close)

	// 1. Captain shows ghost suggestion + ⇥ Tab button.
	if _, ok := tt.Find("Check crew status"); !ok || !tt.HasText("⇥ Tab") {
		t.Fatalf("expected Captain prompt suggestion + ⇥ Tab button; texts=%q", tt.Texts())
	}

	// 2. Pending Needs you (RequestKindClarify) hides suggestion on Captain!
	st.ActiveRequests[capID] = []protocol.RuntimeRequest{
		{
			ID:       "req-clarify-1",
			ThreadID: capID,
			Kind:     protocol.RequestKindClarify,
			Status:   protocol.RequestStatusPending,
			Title:    "Pick release target",
			Questions: []protocol.ClarifyQuestion{
				{ID: "q1", Prompt: "Which track?", Options: []protocol.ClarifyOption{{ID: "beta", Label: "Beta"}}},
			},
			CreatedAt: now,
		},
	}
	st.Touch(state.DomainData)
	tt.Frame()

	if _, ok := tt.Find("Check crew status"); ok || tt.HasText("⇥ Tab") {
		t.Fatalf("expected Captain suggestion hidden while pending Needs you Clarify card exists; texts=%q", tt.Texts())
	}

	// 3. Once Clarify request is cleared, suggestion returns and Tab fills draft without auto-sending.
	delete(st.ActiveRequests, capID)
	st.Touch(state.DomainData)
	tt.Frame()

	if _, ok := tt.Find("Check crew status"); !ok || !tt.HasText("⇥ Tab") {
		t.Fatalf("expected Captain suggestion restored after Needs you clears; texts=%q", tt.Texts())
	}
	if err := tt.Click("Check crew status"); err != nil {
		t.Fatalf("focus Captain composer failed: %v", err)
	}
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if len(mb.sentMessages) != 0 {
		t.Fatalf("expected Captain Tab to fill without sending, got %+v", mb.sentMessages)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(mb.sentMessages) != 1 || mb.sentMessages[0].Text != "Check crew status" {
		t.Fatalf("expected Captain accepted prompt sent on Enter, got %+v", mb.sentMessages)
	}
}

func TestComposerPromptSuggestionGuardrailsAndDeltaRunStart(t *testing.T) {
	mb := &promptSuggestionBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-guard-1"
	now := time.Now()
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Kind:      protocol.ThreadKindThread,
		Title:     "Guardrails Thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.SetPromptSuggestion(tid, &protocol.PromptSuggestionDelta{
		ThreadID: tid,
		RunID:    "run-g1",
		Text:     "Inspect failing logs",
	})

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 980, 760)
	t.Cleanup(tt.Close)

	if _, ok := tt.Find("Inspect failing logs"); !ok || !tt.HasText("⇥ Tab") {
		t.Fatalf("expected initial suggestion visible; texts=%q", tt.Texts())
	}

	// 1. Typing non-empty draft hides suggestion and Tab does NOT overwrite or prepend.
	if err := tt.Click("Inspect failing logs"); err != nil {
		t.Fatalf("focus composer failed: %v", err)
	}
	tt.Type("custom")
	tt.Frame()
	if _, ok := tt.Find("Inspect failing logs"); ok || tt.HasText("⇥ Tab") {
		t.Fatalf("expected suggestion hidden when draft != empty; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("re-focus composer failed: %v", err)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(mb.sentMessages) != 1 || mb.sentMessages[0].Text != "custom" {
		t.Fatalf("expected typed draft 'custom' untouched by Tab, got %+v", mb.sentMessages)
	}

	// Re-seed idle thread + suggestion.
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Kind:      protocol.ThreadKindThread,
		Title:     "Guardrails Thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.SetPromptSuggestion(tid, &protocol.PromptSuggestionDelta{
		ThreadID: tid,
		RunID:    "run-g2",
		Text:     "Review diff summary",
	})
	tt.Frame()
	if _, ok := tt.Find("Review diff summary"); !ok {
		t.Fatalf("expected suggestion visible again; texts=%q", tt.Texts())
	}

	// 2. Composer popup open (Attach files bar) hides suggestion; closing popup restores it without dismissing.
	if err := tt.Click("Attach files"); err != nil {
		t.Fatalf("click Attach files failed: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Review diff summary"); ok || tt.HasText("⇥ Tab") {
		t.Fatalf("expected suggestion hidden while attach bar popup is open; texts=%q", tt.Texts())
	}
	if err := tt.Click("Close"); err != nil {
		t.Fatalf("click Close attach bar failed: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Review diff summary"); !ok || !tt.HasText("⇥ Tab") {
		t.Fatalf("expected suggestion visible again after closing attach bar; texts=%q", tt.Texts())
	}

	// 3. PromptSuggestions preference false hides suggestion.
	off := false
	st.Preferences.PromptSuggestions = &off
	st.Touch(state.DomainData)
	tt.Frame()
	if _, ok := tt.Find("Review diff summary"); ok || tt.HasText("⇥ Tab") {
		t.Fatalf("expected suggestion hidden when PromptSuggestions preference is false; texts=%q", tt.Texts())
	}
	on := true
	st.Preferences.PromptSuggestions = &on
	st.Touch(state.DomainData)
	tt.Frame()
	if _, ok := tt.Find("Review diff summary"); !ok || !tt.HasText("⇥ Tab") {
		t.Fatalf("expected suggestion visible when PromptSuggestions preference is re-enabled; texts=%q", tt.Texts())
	}

	// 4. Thread running hides suggestion.
	if th, ok := st.FindThread(tid); ok {
		th.Status = protocol.ThreadStatusWorking
		th.ActiveRunID = "run-live"
		st.Touch(state.DomainThreads)
	}
	tt.Frame()
	if _, ok := tt.Find("Review diff summary"); ok || tt.HasText("⇥ Tab") {
		t.Fatalf("expected suggestion hidden while thread is running; texts=%q", tt.Texts())
	}

	// 5. DeltaRunStart clears and hides suggestion immediately.
	if th, ok := st.FindThread(tid); ok {
		th.Status = protocol.ThreadStatusIdle
		th.ActiveRunID = ""
		st.Touch(state.DomainThreads)
	}
	tt.Frame()
	if _, ok := tt.Find("Review diff summary"); !ok {
		t.Fatalf("expected suggestion visible before DeltaRunStart; texts=%q", tt.Texts())
	}
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:     protocol.DeltaRunStart,
			ThreadID: tid,
			RunStart: &protocol.RunStartDelta{RunID: "run-new"},
		},
	})
	tt.Frame()
	if _, ok := tt.Find("Review diff summary"); ok || tt.HasText("⇥ Tab") {
		t.Fatalf("expected DeltaRunStart to hide suggestion; texts=%q", tt.Texts())
	}
}

func TestComposerPromptSuggestionLazyHydration(t *testing.T) {
	now := time.Now()

	// 1. Opening an idle thread without cached suggestion fetches thread.promptSuggestion once and renders it.
	tid := "th-hydrate-1"
	mb := &promptSuggestionBackend{
		suggestions: map[string]*protocol.PromptSuggestionDelta{
			tid: {
				ThreadID: tid,
				RunID:    "run-hyd-1",
				Text:     "Push the branch",
			},
		},
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Kind:      protocol.ThreadKindThread,
		Title:     "Hydration Thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 980, 760)
	t.Cleanup(tt.Close)
	// Pump extra frames to confirm hydration only runs once per thread/state key.
	tt.Frame()
	tt.Frame()

	calls := mb.promptSuggestionCalls()
	if len(calls) != 1 || calls[0] != tid {
		t.Fatalf("expected exactly 1 thread.promptSuggestion call for %q, got %+v", tid, calls)
	}
	if _, ok := tt.Find("Push the branch"); !ok || !tt.HasText("⇥ Tab") {
		t.Fatalf("expected hydrated suggestion rendered; texts=%q", tt.Texts())
	}

	// 2. ErrBackendUnavailable is ignored quietly without error toasts or retry loops.
	tidErr := "th-hydrate-offline"
	mbErr := &promptSuggestionBackend{
		promptSugError: state.ErrBackendUnavailable,
	}
	stErr := state.NewAppState(mbErr)
	stErr.Sound.SetMuted(true)
	stErr.UpsertThread(protocol.Thread{
		ID:        tidErr,
		Kind:      protocol.ThreadKindThread,
		Title:     "Offline Thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	ttErr := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(stErr, tidErr)
	}, 980, 760)
	t.Cleanup(ttErr.Close)
	ttErr.Frame()
	ttErr.Frame()

	if got := mbErr.promptSuggestionCalls(); len(got) != 1 {
		t.Fatalf("expected single best-effort call on ErrBackendUnavailable without retry loop, got %+v", got)
	}
	if len(stErr.Toasts) != 0 {
		t.Fatalf("expected no error toast on ErrBackendUnavailable, got %+v", stErr.Toasts)
	}
	if ttErr.HasText("⇥ Tab") {
		t.Fatalf("expected no suggestion pill on ErrBackendUnavailable; texts=%q", ttErr.Texts())
	}

	// 3. Disabled preference skips thread.promptSuggestion RPC completely.
	tidOff := "th-hydrate-disabled"
	mbOff := &promptSuggestionBackend{
		suggestions: map[string]*protocol.PromptSuggestionDelta{
			tidOff: {ThreadID: tidOff, RunID: "run-off", Text: "Should not fetch"},
		},
	}
	stOff := state.NewAppState(mbOff)
	stOff.Sound.SetMuted(true)
	off := false
	stOff.Preferences.PromptSuggestions = &off
	stOff.UpsertThread(protocol.Thread{
		ID:        tidOff,
		Kind:      protocol.ThreadKindThread,
		Title:     "Disabled Pref Thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	ttOff := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.ChatView(stOff, tidOff)
	}, 980, 760)
	t.Cleanup(ttOff.Close)
	ttOff.Frame()

	if got := mbOff.promptSuggestionCalls(); len(got) != 0 {
		t.Fatalf("expected zero thread.promptSuggestion calls when preference disabled, got %+v", got)
	}
	if ttOff.HasText("Should not fetch") {
		t.Fatalf("expected no suggestion rendered when preference disabled; texts=%q", ttOff.Texts())
	}
}
