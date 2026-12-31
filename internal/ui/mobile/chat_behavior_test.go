package mobile

import (
	"image"
	"image/draw"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// CHAT-06, CHAT-08. Hold the hub's answer to an access change. The send has
// to wait for it, but the chat and the empty composer must already be there.
func TestChatBeforeTheHubAnswers(t *testing.T) {
	onBothApps(t, func(*state.AppState, time.Time) {}, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		phone := strings.HasSuffix(t.Name(), "/phone")
		box := "Ask anything, / for commands, @ for context"
		if phone {
			box = "Message"
		}
		if err := tt.Click(box); err != nil {
			t.Fatal(err)
		}
		composer := func(want string) ui.Rect {
			t.Helper()
			// The chat's only text field changes its placeholder on desktop.
			field, ok := tt.AccessByRole(ui.RoleTextField, "")
			if !ok || field.Value != want {
				t.Fatalf("composer present: %v, value %q, want %q", ok, field.Value, want)
			}
			return field.Bounds
		}
		const prompt = "Check the totals"
		tt.Type(prompt)
		composer(prompt)
		hub := &orderedHub{}
		st.Backend = hub
		sent := false
		hub.during = func() {
			sent = true
			if phone {
				tapByLabel(t, tt, "Send message")
			} else {
				tt.Key(0, ui.KeyEnter)
			}
			tt.Frame()
			message := findRect(t, tt, prompt)
			status := findRect(t, tt, state.WorkingTitle)
			input := composer("")
			if status.Y < message.Y+message.H || status.Y+status.H > input.Y {
				t.Errorf("message %v, status %v, composer %v", message, status, input)
			}
		}
		plan := protocol.PermissionPlan
		st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: kindsThread, PermissionMode: &plan}, func(func(*protocol.Thread)) {})
		if !sent {
			t.Fatal("the pending access change didn't reach the hub")
		}
	})
}

func streamingChat(st *state.AppState, at time.Time) {
	addMessage(protocol.Message{ID: "q", Role: user, Text: "Explain the totals"})(st, at)
	addMessage(protocol.Message{ID: "a", Role: agent, Text: "**First paragraph**\n\nSecond paragraph.", RunID: "r", Status: "streaming"})(st, at)
	withThread(func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r" })(st, at)
}

func chatDelta(st *state.AppState, d protocol.DeltaEvent) {
	d.ThreadID, d.RunID = kindsThread, "r"
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &d})
	st.TouchThreadMessages(kindsThread)
	st.Touch(state.DomainThreads, state.DomainMessages, state.DomainData)
}

func streamText(st *state.AppState, text string) {
	chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, Text: &protocol.TextDelta{MessageID: "a-x", Delta: text}})
}

func stopLabel(t *testing.T) string {
	if strings.HasSuffix(t.Name(), "/phone") {
		return "Stop run"
	}
	return "Stop"
}

// CHAT-01, CHAT-03, CHAT-04, CHAT-05. A reply taller than the screen opens at
// its end. Only the reader can resume following after scrolling away.
func TestReadingDuringAReply(t *testing.T) {
	const lines = "\n\nAnother line."
	onBothApps(t, func(st *state.AppState, at time.Time) {
		streamingChat(st, at)
		st.ActiveMessages[kindsThread][1].Text += strings.Repeat(lines, 40) + "\n\nLatest paragraph."
	}, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		bottom := findRect(t, tt, stopLabel(t)).Y
		visible := func(text string) bool {
			r, ok := tt.Find(text)
			return ok && r.Y > 95 && r.Y+r.H <= bottom
		}
		waitFor := func(text string) {
			t.Helper()
			for range 180 {
				tt.Frame()
				if visible(text) {
					return
				}
			}
			t.Fatalf("%q didn't come into view (above %v)", text, bottom)
		}
		if !visible("Latest paragraph.") {
			t.Errorf("opened away from the end: %v", findRect(t, tt, "Latest paragraph."))
		}
		streamText(st, strings.Repeat(lines, 32)+"\n\nNew paragraph.")
		waitFor("New paragraph.")
		tt.Scroll(ui.Point{X: 200, Y: 400}, 0, -1000)
		waitFor("Jump to latest")
		if visible("New paragraph.") {
			t.Fatal("still at the end after scrolling up")
		}
		tapByLabel(t, tt, "Jump to latest")
		waitFor("New paragraph.")
		streamText(st, strings.Repeat(lines, 32)+"\n\nLast paragraph.")
		waitFor("Last paragraph.")
		tt.Scroll(ui.Point{X: 200, Y: 400}, 0, -1000)
		waitFor("Jump to latest")
		const reading = "New paragraph."
		if !visible(reading) {
			t.Fatalf("not reading the earlier paragraph: %v", findRect(t, tt, reading))
		}
		y := findRect(t, tt, reading).Y
		check := func(when string) {
			t.Helper()
			settle(tt)
			if r := findRect(t, tt, reading); r.Y != y {
				t.Errorf("%s: %q moved from %v to %v", when, reading, y, r.Y)
			}
		}
		streamText(st, strings.Repeat(lines, 20)+"\n\nDone.")
		check("still writing")
		chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaTurnEnd, TurnEnd: &protocol.TurnEndDelta{MessageID: "a-x", Outcome: "settled"}})
		chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, RunEnd: &protocol.RunEndDelta{Status: protocol.RunStatusCompleted}})
		check("finished")
		tapByLabel(t, tt, "Jump to latest")
		waitFor("Done.")
	})
}

// CHAT-31. Compare the actual rendered text with its own pixels before
// streaming, including the bold formatting of a finished paragraph.
func TestFinishedTextWhileStreaming(t *testing.T) {
	onBothApps(t, streamingChat, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		part := func(frame *image.RGBA, r ui.Rect) []byte {
			rect := image.Rect(int(r.X), int(r.Y), int(r.X+r.W), int(r.Y+r.H))
			img := image.NewRGBA(rect)
			draw.Draw(img, rect, frame, rect.Min, draw.Src)
			return img.Pix
		}
		const prompt, paragraph = "Explain the totals", "First paragraph"
		top, first := findRect(t, tt, prompt), findRect(t, tt, paragraph)
		frame := tt.Image()
		before, bold := part(frame, top), part(frame, first)
		for _, piece := range []struct{ delta, visible string }{
			{"\n\nHere is **some", "some"},
			{" more text**.", "more text"},
		} {
			streamText(st, piece.delta)
			for i := 0; !tt.HasText(piece.visible); i++ {
				if i == 120 {
					t.Fatalf("%q never appeared: %q", piece.visible, tt.Texts())
				}
				tt.Frame()
			}
			now := tt.Image()
			if findRect(t, tt, prompt) != top || findRect(t, tt, paragraph) != first ||
				!slices.Equal(before, part(now, top)) || !slices.Equal(bold, part(now, first)) {
				t.Fatalf("finished text changed when %q appeared", piece.visible)
			}
		}
	})
}

// CHAT-32
func TestCopyCodeInAReply(t *testing.T) {
	const code = "echo first\necho second"
	onBothApps(t, addMessage(protocol.Message{Role: agent, Text: "Run this:\n\n```sh\n" + code + "\n```"}), func(t *testing.T, _ *state.AppState, tt *ui.Tester) {
		if err := tt.Hover("Copy code"); err != nil {
			t.Fatal(err)
		}
		if err := tt.Click("Copy code"); err != nil {
			t.Fatal(err)
		}
		// The phone retains the final line break of the fenced block.
		if strings.TrimSuffix(tt.Clipboard(), "\n") != code || !tt.HasExactText("Copied") {
			t.Fatalf("copied %q, texts %q", tt.Clipboard(), tt.Texts())
		}
		for range 180 {
			tt.Frame()
			if !tt.HasExactText("Copied") {
				break
			}
		}
		if tt.HasExactText("Copied") || !tt.HasExactText("Copy") {
			t.Errorf("confirmation stayed: %q", tt.Texts())
		}
	})
}

// CHAT-10, CHAT-33. The same interleaved turn, live and loaded from history.
// Copy takes the whole answer without the thoughts or tools.
func TestCopyTheWholeReply(t *testing.T) {
	for name, open := range map[string]func(*testing.T, float32, ...messageKind) *ui.Tester{"desktop": desktopKinds, "phone": phoneKinds} {
		t.Run(name, func(t *testing.T) {
			live := open(t, 1100, orderedTurn("streaming"))
			order := []string{"The user sees a wrong sum.", "I look at the cart first.", "Read a file, asked a helper", "The discount is applied twice.", "The sum is wrong. I fix it.", "Ran a command", "Fixed: the discount counted twice."}
			inOrder(t, name, live, order...)
			live.Close()

			var st *state.AppState
			tt := open(t, 1100, messageKind{name: "empty", add: func(s *state.AppState, _ time.Time) { st = s }})
			history := kindsState(tt.Now(), orderedTurn("complete"))
			st.ApplyMessageList(kindsThread, protocol.MessageListResult{Messages: history.ActiveMessages[kindsThread], TurnItems: history.ActiveTurnItems[kindsThread]})
			st.TouchThreadMessages(kindsThread)
			settle(tt)
			inOrder(t, name, tt, order...)
			if name == "phone" {
				holdByLabel(t, tt, "Fixed: the discount counted twice.")
				tapByLabel(t, tt, "Copy")
			} else if err := tt.Click("Copy message"); err != nil {
				t.Fatal(err)
			}
			const want = "I look at the cart first.\n\nThe sum is wrong. I fix it.\n\nFixed: the discount counted twice."
			if tt.Clipboard() != want {
				t.Errorf("copied %q, want %q", tt.Clipboard(), want)
			}
		})
	}
}

// CHAT-23. Finishing compaction leaves one marker between the old and new text.
func TestChatAcrossCompaction(t *testing.T) {
	onBothApps(t, func(st *state.AppState, at time.Time) {
		addMessage(protocol.Message{ID: "old", Role: agent, Text: "Before compaction"})(st, at)
		addMessage(protocol.Message{ID: "compact", Role: system, Parts: compactPart, Status: "streaming", RunID: "r"})(st, at.Add(time.Second))
		withThread(func(th *protocol.Thread) { th.ActiveRunID, th.Status = "r", protocol.ThreadStatusWorking })(st, at)
	}, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		saysNow(t, tt, "compacting", true, state.CompactingTitle)
		saysNow(t, tt, "compacting", false, state.WorkingTitle)
		msgs := slices.Clone(st.ActiveMessages[kindsThread])
		msgs[1].Status = "complete"
		msgs[1].Text = protocol.CompactionText(180000, 21000, false, "")
		changeChat(st, tt, func() {
			st.ActiveMessages[kindsThread] = msgs
			addMessage(protocol.Message{ID: "after", Role: agent, Text: "After compaction"})(st, tt.Now())
			st.TouchThreadMessages(kindsThread)
		})
		inOrder(t, t.Name(), tt, "Before compaction", "Context compacted · 180K → 21K tokens", "After compaction")
		if tt.HasText(state.CompactingTitle) || strings.Count(strings.Join(tt.Texts(), "\n"), "Context compacted") != 1 {
			t.Errorf("after compaction: %q", tt.Texts())
		}
	})
}

// CHAT-27
func TestProviderRetriesInPlace(t *testing.T) {
	onBothApps(t, streamingChat, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		var y float32
		for i, title := range []string{"Provider is overloaded, retry 1 of 10", "Provider is overloaded, retry 2 of 10"} {
			st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) { th.Retry = &protocol.ProviderRetry{Attempt: i + 1, Of: 10, Status: 529} })
			tt.Frame()
			r := findRect(t, tt, title)
			if i > 0 && r.Y != y || strings.Count(strings.Join(tt.Texts(), "\n"), "retry ") != 1 || tt.HasText(state.WorkingTitle) {
				t.Errorf("retry at %v, previous %v: %q", r, y, tt.Texts())
			}
			y = r.Y
		}
		st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) { th.Retry = nil })
		tt.Frame()
		saysNow(t, tt, "provider recovered", false, "retry ")
	})
}

// CHAT-14, CHAT-16. Each new call joins the group the reader opened.
func TestChatKeepsAnOpenToolGroup(t *testing.T) {
	onBothApps(t, streamingChat, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		command := func(name string) {
			chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaToolActivity, ToolActivity: &protocol.ToolActivityDelta{
				ItemID: name, Kind: protocol.TurnItemCommand, Title: "Bash", ToolName: "Bash", Phase: protocol.TurnPhaseDone, Input: name, MessageID: "a-x",
			}})
			tt.Frame()
		}
		command("go test")
		command("go vet")
		tapByLabel(t, tt, "Ran 2 commands")
		const first = "Ran go test"
		row := findRect(t, tt, first)
		prompt := findRect(t, tt, "Explain the totals")
		command("go build")
		inOrder(t, t.Name(), tt, "Ran 3 commands", first, "Ran go vet", "Ran go build")
		if findRect(t, tt, first) != row || findRect(t, tt, "Explain the totals") != prompt || tt.HasText("Bash") || tt.HasText("Ran 2 commands") {
			t.Errorf("the group changed: %q", tt.Texts())
		}
	})
}

// CHAT-24, CHAT-25. Replay the stop and then reload the messages from the hub.
func TestChatAfterStoppingATool(t *testing.T) {
	onBothApps(t, streamingChat, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		hub := &mockMobileBackend{}
		st.Backend = hub
		call := protocol.ToolActivityDelta{ItemID: "build", Kind: protocol.TurnItemCommand, ToolName: "Bash", Title: "Bash", Input: "make", MessageID: "a-x", Phase: protocol.TurnPhaseRunning}
		chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaToolActivity, ToolActivity: &call})
		tt.Frame()
		saysNow(t, tt, "building", true, "1 running", "Second paragraph.")
		if strings.HasSuffix(t.Name(), "/phone") {
			tt.Advance(stopGuard) // Fire the phone's double-tap guard timer.
			tapByLabel(t, tt, "Stop run")
		} else if err := tt.Click("Stop"); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(hub.stopped, []string{kindsThread}) {
			t.Fatalf("stopped %v, want this thread", hub.stopped)
		}
		call.Phase, call.Error, call.Preview = protocol.TurnPhaseFailed, protocol.ToolStopped, "Compiled main.go"
		chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaToolActivity, ToolActivity: &call})
		check := func(when string) {
			t.Helper()
			settle(tt)
			saysNow(t, tt, when, true, "Second paragraph.", "Ran a command · 1 stopped")
			saysNow(t, tt, when, false, "1 running", "1 failed", state.WorkingTitle)
			if strings.Count(strings.Join(tt.Texts(), "\n"), "Stopped") != 1 {
				t.Fatalf("%s: %q", when, tt.Texts())
			}
		}
		for _, when := range []string{"stopped", "stopped again"} {
			chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaTurnEnd, TurnEnd: &protocol.TurnEndDelta{MessageID: "a-x", Outcome: "aborted"}})
			chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, RunEnd: &protocol.RunEndDelta{Status: protocol.RunStatusAborted}})
			check(when)
		}
		saved := protocol.MessageListResult{Messages: st.ActiveMessages[kindsThread], TurnItems: st.ActiveTurnItems[kindsThread]}
		changeChat(st, tt, func() {
			delete(st.ActiveMessages, kindsThread)
			delete(st.ActiveTurnItems, kindsThread)
			st.TouchThreadMessages(kindsThread)
		})
		st.ApplyMessageList(kindsThread, saved)
		st.TouchThreadMessages(kindsThread)
		check("reloaded")
		tapByLabel(t, tt, "Ran a command · 1 stopped")
		tapByLabel(t, tt, "Ran make")
		saysNow(t, tt, "opened", true, "Compiled main.go")
	})
}

// CHAT-18. Use the same changed files as the phone, with the edit in the
// second file, so opening the default file instead can't pass.
func TestDesktopDiffFromTheChat(t *testing.T) {
	files := phoneDiffFiles()[:2]
	const file = "docs/README.md"
	files[1].Path = file
	files[1].OldContent, files[1].NewContent = "# Nova\n", "# Nova\nOn a phone, too.\n"
	hub := &diffsHub{mockMobileBackend: &mockMobileBackend{}, files: files}
	st := kindsState(time.Now(), messageKind{name: "edit", add: addMessage(protocol.Message{Role: agent, Text: "Updated the guide.", Parts: []protocol.ContentPart{{Type: "diff_ref", Path: file}}})})
	st.Backend = hub
	hub.messages = st.ActiveMessages
	manager := panes.NewManager()
	t.Cleanup(manager.Close)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ThreadWorkspaceView(st, kindsThread, manager.RendererForThread(st, kindsThread, nil))
	}, 1440, 900)
	t.Cleanup(tt.Close)
	if err := tt.Click("Open diff for " + file); err != nil {
		t.Fatal(err)
	}
	for range 180 {
		tt.Frame()
		if tt.HasExactText("New text") && tt.HasExactText(file) {
			return
		}
	}
	t.Errorf("no diff for %s: %q", file, tt.Texts())
}

// CHAT-19, CHAT-20, CHAT-21. Successive lists replace the same strip.
// An unfinished item is no longer active once the turn stops.
func TestChatToDoUpdates(t *testing.T) {
	onBothApps(t, streamingChat, func(t *testing.T, st *state.AppState, tt *ui.Tester) {
		set := func(items []protocol.TodoItem) {
			st.UpdateThreadCopies(kindsThread, func(th *protocol.Thread) { th.Todos = items })
			tt.Frame()
		}
		set(someTodos())
		first := findRect(t, tt, "To-dos: 1 of 3 done. Write the fix")
		next := someTodos()
		next[1].Status, next[2].Status = "completed", "in_progress"
		set(next)
		second := findRect(t, tt, "To-dos: 2 of 3 done. Run the tests")
		if first.Y != second.Y || tt.HasText("Write the fix") || strings.Count(strings.Join(tt.Texts(), "\n"), "To-dos:") != 1 {
			t.Errorf("to-dos moved or repeated: %v to %v, %q", first, second, tt.Texts())
		}
		chatDelta(st, protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, RunEnd: &protocol.RunEndDelta{Status: protocol.RunStatusAborted}})
		tt.Frame()
		findRect(t, tt, "To-dos: 2 of 3 done. 1 left")
		set(nil)
		saysNow(t, tt, "list cleared", false, "To-dos")
	})
}

// CHAT-26. The reason is readable without opening the work. The phone colors
// the heading and the desktop colors the reason itself.
func TestChatFailureNotice(t *testing.T) {
	const why = "No space left on the build machine"
	onBothApps(t, func(st *state.AppState, at time.Time) {
		addMessage(protocol.Message{ID: "q", Role: user, Text: "Build this."})(st, at)
		addItem(protocol.TurnItem{RunID: "r", MessageID: "a-x", Kind: protocol.TurnItemCommand, ToolName: "Bash", InputSummary: "make"})(st, at)
		addMessage(protocol.Message{ID: "a", RunID: "r", Role: agent, Status: "error", Text: why})(st, at)
		withThread(func(th *protocol.Thread) { th.Status, th.LastError = protocol.ThreadStatusError, why })(st, at)
	}, func(t *testing.T, _ *state.AppState, tt *ui.Tester) {
		findRect(t, tt, why)
		title := why
		if strings.HasSuffix(t.Name(), "/phone") {
			title = "Run ended with an error."
		}
		r := findRect(t, tt, title)
		img := tt.Image()
		for y := int(r.Y); y < int(r.Y+r.H); y++ {
			for x := int(r.X); x < int(r.X+r.W); x++ {
				c := img.RGBAAt(x, y)
				if int(c.R) > int(c.G)+40 && int(c.R) > int(c.B)+40 {
					return
				}
			}
		}
		t.Errorf("no warning color in %q", title)
	})
}
