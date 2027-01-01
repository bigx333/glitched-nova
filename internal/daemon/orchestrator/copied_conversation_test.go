package orchestrator

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// An agent that had to copy the conversation has all that was said. From then on the
// copy is the thread's conversation, for turns and for compactions.
func TestThreadGoesOnInACopyOfItsConversation(t *testing.T) {
	ctx, st, adapter := t.Context(), openTestStore(t), &resumeTestAdapter{}
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(adapter), EffectPollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(ctx) }()
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "O", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	turn := func(threadID, text string) {
		t.Helper()
		before, _ := st.ListRuns(ctx, threadID)
		if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: threadID, Text: text}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 5*time.Second, func() bool {
			runs, _ := st.ListRuns(ctx, threadID)
			return len(runs) > len(before) && runs[len(runs)-1].Status == protocol.RunStatusCompleted
		}, "the turn did not end")
		if err := eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: threadID, Teardown: true}); err != nil {
			t.Fatal(err)
		}
	}
	latest := func() string { return eng.latestProviderSessionID(ctx, th.ID, provider.MockDriverID) }
	copies := func(on bool) {
		adapter.mu.Lock()
		adapter.copies = on
		adapter.mu.Unlock()
	}

	turn(th.ID, "one")
	old := latest()
	if err := st.SetInstructionsTold(ctx, th.ID, "", store.InstructionsTold{Session: old, Sections: map[string]string{"Your role": "x"}}); err != nil {
		t.Fatal(err)
	}
	copies(true)
	turn(th.ID, "two")
	copies(false)
	copied := latest()
	if copied == old || eng.isProviderSessionStale(th.ID, provider.MockDriverID, old) {
		t.Fatalf("the thread goes on in %q, and had %q", copied, old)
	}
	runs, _ := st.ListRuns(ctx, th.ID)
	for _, r := range runs {
		if r.ProviderSessionID != copied {
			t.Errorf("run %d is still of %q", r.Ordinal, r.ProviderSessionID)
		}
	}
	if told := eng.instructionsTold(ctx, th.ID, copied); told["Your role"] != "x" {
		t.Errorf("the copy was told %v", told)
	}

	// A compaction too, with what the user allowed.
	thread, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	eng.restedMu.Lock()
	eng.rested[th.ID] = restedSession{providerID: provider.MockDriverID, sessionID: copied, permissionMode: thread.PermissionMode}
	eng.restedMu.Unlock()
	copies(true)
	if _, err := eng.compactConversation(ctx, adapter, thread, copied, "mock-fast", "", true, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	copies(false)
	compacted := latest()
	eng.restedMu.Lock()
	kept := eng.rested[th.ID].sessionID
	eng.restedMu.Unlock()
	if compacted == copied || kept != compacted {
		t.Errorf("compacted in a copy of %q, but the thread goes on in %q, and its rights are for %q", copied, compacted, kept)
	}
	turn(th.ID, "three")
	reqs := adapter.RecordedRequests()
	if got := reqs[len(reqs)-1].ProviderSessionID; got != compacted {
		t.Errorf("the next turn resumes %q, want %q", got, compacted)
	}
	adapter.mu.Lock()
	for _, text := range adapter.sent {
		if strings.Contains(text, "Context handoff") {
			t.Errorf("the copy is told what it knows: %.80q", text)
		}
	}
	adapter.mu.Unlock()

	// Another thread's conversation isn't touched.
	if err := st.MoveConversation(ctx, other.ID, compacted, "x"); err != nil || latest() != compacted {
		t.Errorf("moved that of another thread: %q, %v", latest(), err)
	}
}
