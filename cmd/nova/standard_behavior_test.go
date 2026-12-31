//go:build !android && !ios

package main

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// CONN-01. Losing the hub must leave the open conversation usable.
func TestReconnectKeepsTheChatAndDraft(t *testing.T) {
	a := openTypingApp(t)
	a.st.SetConnection(state.ConnConnected)
	a.st.ActiveMessages["th-api"] = []protocol.Message{{ID: "m", ThreadID: "th-api", Role: protocol.RoleAssistant, Text: "A saved answer", Status: "complete", CreatedAt: time.Now()}}
	a.click("Speed up the API")
	a.writes("before the break", "a draft")
	for _, step := range []struct {
		connection state.ConnectionStatus
		notices    int
	}{{state.ConnReconnecting, 1}, {state.ConnConnected, 0}} {
		a.st.SetConnection(step.connection)
		a.st.Touch(state.DomainConnection)
		a.Frame()
		if n := strings.Count(strings.Join(a.Texts(), "\n"), "Reconnecting to local Nova daemon"); n != step.notices {
			t.Errorf("%s: got %d notices, want %d: %q", step.connection, n, step.notices, a.Texts())
		}
		if box, _ := a.AccessNamed(composerPrompt); box.Value != "a draft" || !a.HasText("A saved answer") {
			t.Errorf("%s: draft %q, texts %q", step.connection, box.Value, a.Texts())
		}
	}
}

// BACK-04, BACK-05, BACK-06, BACK-07. Replaying a question, approval or
// completion should leave just one notification for the right conversation.
func TestRepeatedEventsNotifyOncePerRequestAndRun(t *testing.T) {
	for _, app := range []string{"desktop", "phone"} {
		t.Run(app, func(t *testing.T) {
			b := newClientBackend(nil)
			f := newFakePhone(true, true)
			st := f.n.st
			st.Threads = []protocol.Thread{{ID: "build", Title: "Build docs"}}
			if app == "phone" {
				b.setPhoneNotifier(f.n)
			} else {
				st.Preferences.SystemNotifications = true
				b.SetNotifyFunc(func(id, title, body, _ string) { f.notes <- phoneNote{id, title, body} })
			}
			repeat := func(d protocol.DeltaEvent, want string) {
				t.Helper()
				d.ThreadID = "build"
				ev := protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d}
				for range 2 {
					st.ApplyRealtimeEvent(ev)
					b.handleSideEffectsOnUI(st, ev, nil)
					if done := f.n.posted; done != nil {
						select {
						case <-done:
						case <-time.After(5 * time.Second):
							t.Fatalf("timed out waiting for the %s notification to finish", d.Kind)
						}
					}
				}
				if want == "" {
					if len(f.notes) != 0 {
						t.Fatalf("stopped run notified: %+v", <-f.notes)
					}
					return
				}
				if len(f.notes) != 1 {
					t.Fatalf("%q: got %d notifications, want one", want, len(f.notes))
				}
				got := <-f.notes
				if got.title != "Build docs" || got.body != want {
					t.Fatalf("notification %+v, want Build docs / %q", got, want)
				}
				route, ok := parseNovaURL(got.id)
				if !ok || route.Kind != state.RouteThread || route.ID != "build" || onOtherHub(got.id, st) {
					t.Fatalf("%q leads to %+v", got.id, route)
				}
			}
			for _, req := range []protocol.RuntimeRequest{
				{ID: "q", ThreadID: "build", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "Which version?"},
				{ID: "p", ThreadID: "build", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash"},
			} {
				repeat(protocol.DeltaEvent{Kind: protocol.DeltaRuntimeRequest, RuntimeRequest: &protocol.RuntimeRequestDelta{Request: req}}, req.Title)
			}
			now := time.Now()
			repeat(protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, Timestamp: now, RunEnd: &protocol.RunEndDelta{RunID: "first", Status: protocol.RunStatusInterrupted}}, "")
			repeat(protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, Timestamp: now.Add(time.Minute), RunEnd: &protocol.RunEndDelta{RunID: "next", Status: protocol.RunStatusCompleted}}, "Finished")
		})
	}
}

// BACK-06. On one live connection, refresh the list, hide a finished
// thread and show it again. Its old reply should stay silent.
func TestRelistingFinishedThreadGivesNoNewNotification(t *testing.T) {
	end := time.Now().UTC().Add(-time.Hour)
	thread := protocol.Thread{ID: "old", Title: "Old work", Status: protocol.ThreadStatusIdle, LastTurnEndedAt: &end}
	var hidden atomic.Bool
	hub := newScriptedHub(t, func(method string, _ int) (any, *protocol.RPCError) {
		switch method {
		case protocol.MethodThreadList:
			if !hidden.Load() {
				return protocol.ThreadListResult{Threads: []protocol.Thread{thread}}, nil
			}
		case protocol.MethodThreadGet:
			return thread, nil
		case protocol.MethodMessageList:
			return protocol.MessageListResult{Messages: []protocol.Message{{
				ID: "reply", ThreadID: thread.ID, RunID: "r", Role: protocol.RoleAssistant, Status: "complete", UpdatedAt: end,
			}}}, nil
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	b.runEndGrace = time.Millisecond
	st.Preferences.SystemNotifications = true
	b.SetNotifyFunc(func(_, title, body, _ string) { t.Errorf("old work notified again: %s / %s", title, body) })
	r := newCDCRefresher(t.Context(), b, st)
	defer r.stop()
	for _, visible := range []bool{true, true, false, true} {
		hidden.Store(!visible)
		if err := r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads}); err != nil {
			t.Fatal(err)
		}
		// Wait for any check of the last reply to finish before the next list.
		ui.eventually(t, "the thread list to settle", func() bool {
			b.mu.RLock()
			defer b.mu.RUnlock()
			return b.turnEnds["old"] != nil && !b.turnEnds["old"].asking
		})
		if _, ok := st.FindThread(thread.ID); ok != visible {
			t.Fatalf("old thread visible = %v, want %v", ok, visible)
		}
	}
}
