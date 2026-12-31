package server_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// oldNovadHub has a sandbox whose novad is of the hub's build, until hubUpdate.
func oldNovadHub(t *testing.T, scripts ...provider.MockTurnScript) *tokenHub {
	t.Helper()
	h := newTokenHub(t)
	h.box.agent.SetScripts(scripts...)
	h.sleep()
	if err := h.start(); err != nil { // It renews the login, which replaces novad too.
		t.Fatal(err)
	}
	return h
}

func (h *tokenHub) hubUpdate() { h.box.hubBuild.Add(1) }

// boatStops is a stop by Boat itself, which the user didn't ask for.
func (h *tokenHub) boatStops() {
	h.t.Helper()
	if _, err := h.box.Stop(h.t.Context(), nil, h.id); err != nil {
		h.t.Fatal(err)
	}
	h.hub.ReapIdleSandboxesOnceForTest(h.t.Context(), time.Now())
}

func (h *tokenHub) connect() error {
	_, err := h.cli.HostConnect(h.t.Context(), h.hostID)
	return err
}

func (h *tokenHub) thread(prompt string) *protocol.Thread {
	h.t.Helper()
	th, err := h.cli.ThreadCreate(h.t.Context(), protocol.ThreadCreateParams{
		HostID: h.hostID, WorktreeMode: "scratch", Title: prompt, ProviderID: "mock", ModelID: "mock-sonnet", InitialPrompt: prompt,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return th
}

func (h *tokenHub) works() bool {
	health, err := h.hub.Hosts().ProbeHostHealth(h.t.Context(), h.hostID)
	return err == nil && health.ActiveRuns+health.ActiveTerminals > 0
}

func (h *tokenHub) arrived(text string) bool {
	return slices.ContainsFunc(h.box.agent.Sessions(), func(s *provider.MockSession) bool {
		return slices.ContainsFunc(s.SentTurns(), func(turn provider.TurnInput) bool { return strings.Contains(turn.Text, text) })
	})
}

// The hub was updated, and a sandbox wakes with the novad from before, which still
// works. That one is used as it is, and replaced at the first use after its work.
func TestAWakeKeepsAnOldNovadThatWorks(t *testing.T) {
	asks := func(kind protocol.RuntimeRequestKind) provider.MockTurnScript {
		return provider.MockTurnScript{TextChunks: []string{"done"}, Requests: []provider.MockRequestScript{{ID: "ask", Kind: kind, Title: "May I?", ToolName: "Bash", Command: "make"}}}
	}
	for name, script := range map[string]provider.MockTurnScript{
		"a turn":          {WaitUntilStopped: true},
		"background work": {TextChunks: []string{"It runs."}, Background: []provider.BackgroundWork{{Name: "suite", Started: time.Now()}}},
		"a question":      asks(protocol.RequestKindClarify),
		"a permission":    asks(protocol.RequestKindPermission),
		"a terminal":      {},
	} {
		t.Run(name, func(t *testing.T) {
			h := oldNovadHub(t, script)
			th := h.thread("work")
			waitUntil(t, "the work", func() bool { return h.arrived("work") })
			threads := []*protocol.Thread{th} // Each has the script from its start.
			end := func() (err error) {
				for _, th := range threads {
					_, serr := h.cli.ThreadStop(t.Context(), protocol.ThreadStopParams{ThreadID: th.ID})
					err = errors.Join(err, serr)
				}
				return err
			}
			typed := func() {}
			if name == "a terminal" {
				term, err := h.cli.TerminalCreate(t.Context(), protocol.TerminalCreateParams{ThreadID: th.ID, Cols: 80, Rows: 24})
				if err != nil {
					t.Fatal(err)
				}
				typed = func() {
					h.box.asked.Store(0)
					if _, err := h.cli.TerminalWrite(t.Context(), protocol.TerminalWriteParams{TerminalID: term.ID, DataBase64: "eA=="}); err != nil || h.box.asked.Load() != 0 {
						t.Errorf("a key: %v, novad was asked %d times how it is", err, h.box.asked.Load())
					}
				}
				end = func() error { _, err := h.cli.TerminalClose(t.Context(), term.ID); return err }
			}
			waitUntil(t, "novad to say so", h.works)
			time.Sleep(100 * time.Millisecond) // The end of a turn must not count as its work.
			launches := len(h.box.launches())
			for i, use := range []func() error{h.connect, h.start} { // The hub is updated twice.
				h.hubUpdate()
				h.boatStops()
				if err := use(); err != nil {
					t.Fatalf("use %d: %v", i, err)
				}
				h.hub.FindOldNovadsForTest(t.Context())
				if n := len(h.box.launches()) - launches; n != 0 || !h.works() {
					t.Fatalf("use %d replaced it %d times, it works: %v", i, n, h.works())
				}
				if meta := h.sandboxMeta(); meta.NeedsBootstrap || !meta.SetupFailed {
					t.Errorf("use %d: %+v", i, meta)
				}
				typed()
				text := []string{"first message", "second message"}[i]
				threads = append(threads, h.thread(text))
				waitUntil(t, "a message to reach it", func() bool { return h.arrived(text) })
			}
			if err := end(); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "the end of its work", func() bool { return !h.works() })
			if name == "background work" || name == "a question" { // Otherwise the next use comes before the hub looks.
				h.hub.FindOldNovadsForTest(t.Context())
			}
			if n := len(h.box.launches()) - launches; n != 0 {
				t.Errorf("it was replaced %d times before the next use", n)
			}
			var err error
			switch text := "after the work"; name {
			case "a question", "a permission":
				h.thread(text)
			case "a terminal":
				_, err = h.cli.TerminalCreate(t.Context(), protocol.TerminalCreateParams{ThreadID: th.ID, Cols: 80, Rows: 24})
			default:
				_, err = h.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: text})
			}
			if err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "the new work", func() bool { return h.arrived("after the work") || name == "a terminal" })
			if n := len(h.box.launches()) - launches; n != 1 || h.box.build.Load() != 2 {
				t.Errorf("the next use replaced it %d times, build %d", n, h.box.build.Load())
			}
			if meta := h.sandboxMeta(); meta.NeedsBootstrap || meta.SetupFailed {
				t.Errorf("at the end: %+v", meta)
			}
		})
	}
}

// An old novad without work is replaced at once, and one with work if the user has
// stopped and started the machine.
func TestWhatReplacesAnOldNovad(t *testing.T) {
	for name, works := range map[string]bool{"it is idle": false, "the user's stop and start": true} {
		t.Run(name, func(t *testing.T) {
			h := oldNovadHub(t, provider.MockTurnScript{WaitUntilStopped: true})
			launches := len(h.box.launches())
			h.hubUpdate()
			use, stop := h.connect, h.boatStops
			if works {
				h.thread("work")
				waitUntil(t, "the work", h.works)
				use, stop = h.start, h.sleep
			}
			stop()
			if err := use(); err != nil {
				t.Fatal(err)
			}
			if n := len(h.box.launches()) - launches; n != 1 || h.box.build.Load() != 1 {
				t.Errorf("replaced %d times, build %d", n, h.box.build.Load())
			}
			if meta := h.sandboxMeta(); meta.NeedsBootstrap || meta.SetupFailed {
				t.Errorf("%+v", meta)
			}
		})
	}
}

// It isn't clear whether one that doesn't answer has work. Only the user's stop and
// start ends it.
func TestAnOldNovadThatDoesNotAnswerStays(t *testing.T) {
	h := oldNovadHub(t)
	h.hubUpdate()
	h.disconnect()
	h.box.hangs.Store(true)
	h.boatStops()
	before := h.box.bootstraps()
	for name, use := range map[string]func() error{
		"connect": h.connect, "message": func() error { return h.hub.PrepareMessageHostForTest(t.Context(), h.hostID) }, "start": h.start,
	} {
		if err := use(); err == nil || !strings.Contains(err.Error(), "doesn't answer") || h.box.bootstraps() != before {
			t.Errorf("%s: %v, set up %d times", name, err, h.box.bootstraps()-before)
		}
	}
	h.sleep()
	if err := h.start(); err != nil || h.box.build.Load() != 1 {
		t.Errorf("the user's stop and start: %v, build %d", err, h.box.build.Load())
	}
}
