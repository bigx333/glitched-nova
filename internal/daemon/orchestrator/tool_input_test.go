package orchestrator

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The hub keeps the arguments of a call with their secrets hidden, and lists
// have only a short form of them.
func TestToolInputIsKeptWithoutSecrets(t *testing.T) {
	b := startBlockThread(t, false, nil)
	const secret = "supersecretvalue123"
	if err := b.eng.Vault().Put(b.id, map[string]string{"TOKEN": secret}); err != nil {
		t.Fatal(err)
	}
	// The secret lies where the short form is cut, and where all of it is.
	for id, before := range map[string]int{"short": 90, "short2": 100, "long": 3000, "long2": 3060, "border": 4070} {
		raw, _ := json.Marshal(map[string]string{"message": strings.Repeat("x", before) + secret + strings.Repeat("y", 9000), "to": "thr_1"})
		call := provider.ToolCallUpdateEvent{ItemID: id, ToolCallID: id, Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseRunning, ToolName: "mcp__x__send", InputJSON: string(raw), InputSummary: string(raw[:197]) + "..."}
		b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &call})
		done := call
		done.Phase, done.InputJSON, done.OutputPreview = protocol.TurnPhaseDone, "", strings.Repeat("x", 494)+secret+strings.Repeat("y", 900)
		b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &done})

		item, err := b.st.GetTurnItem(b.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		input, err := b.st.ToolInput(b.ctx, b.id, id)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(input, `"to":"thr_1"`) || len(input) > 4<<10 || !strings.Contains(item.InputSummary, `"to":"thr_1"`) {
			t.Errorf("%s: kept %d bytes, summary %s", id, len(input), item.InputSummary)
		}
		if strings.Contains(input+item.InputSummary+item.OutputPreview, secret[:3]) || len(item.OutputPreview) != 500 {
			t.Errorf("%s: a part of the secret is kept", id)
		}
	}
	items, err := b.st.ListTurnItems(b.ctx, b.id, "")
	if err != nil || len(items) == 0 {
		t.Fatal(items, err)
	}
	if raw, _ := json.Marshal(items); strings.Contains(string(raw), strings.Repeat("x", 600)) {
		t.Error("a list has all the arguments of its calls")
	}
}

// What somebody types is nowhere on the disk, and a secret that is half there
// isn't shown.
func TestTypedInputIsNotJournaled(t *testing.T) {
	b := startBlockThread(t, false, nil)
	const typed, secret = "hunter2hunter2", "supersecretvalue123"
	if err := b.eng.Vault().Put(b.id, map[string]string{"TOKEN": secret}); err != nil {
		t.Fatal(err)
	}
	send := func(id, tool, input string, phase protocol.TurnItemPhase) {
		var raw json.RawMessage
		if phase != protocol.TurnPhaseForming {
			raw = json.RawMessage(`{"name":"` + tool + `","input":` + input + `}`)
		}
		b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, Raw: raw, ToolCallUpdate: &provider.ToolCallUpdateEvent{
			ItemID: id, ToolCallID: id, Kind: protocol.TurnItemToolCall, Phase: phase, ToolName: tool, InputJSON: input, InputSummary: input,
		}})
	}
	send("type", "mcp__nova-browser__browser_type", `{"text":"`+typed+`"}`, protocol.TurnPhaseRunning)
	send("inner", "mcp__nova__tool_call", `{"name":"request_credentials","arguments":{"reason":"`+typed+`"}}`, protocol.TurnPhaseRunning)
	send("part", "Bash", `{"command":"export X=supersecretval`, protocol.TurnPhaseForming)
	// A later message of the call without the name of its tool.
	b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, Raw: json.RawMessage(`{"update":{"toolCallId":"type","rawInput":{"text":"` + typed + `"}}}`),
		ToolCallUpdate: &provider.ToolCallUpdateEvent{ItemID: "type", ToolCallID: "type", Phase: protocol.TurnPhaseRunning, ToolName: "browser_type"}})
	for _, id := range []string{"type", "inner", "part"} {
		item, err := b.st.GetTurnItem(b.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if kept := string(item.Meta) + item.InputSummary; strings.Contains(kept, typed) || strings.Contains(kept, "supersec") {
			t.Errorf("%s keeps %s", id, kept)
		}
	}
	entries, _, err := b.st.Journal().ReadEntries(b.id, 0)
	if err != nil || len(entries) == 0 {
		t.Fatal(len(entries), err)
	}
	for _, e := range entries {
		if strings.Contains(string(e.Payload), typed) {
			t.Errorf("journaled: %s", e.Payload)
		}
	}
}

// An app compares the offset of a piece with what it has, so that has to count
// what the hub shows and not what the agent printed.
func TestOutputOffsetsCountWhatIsShown(t *testing.T) {
	b := startBlockThread(t, false, nil)
	if err := b.eng.Vault().Put(b.id, map[string]string{"A_RATHER_LONG_NAME": "secret12"}); err != nil {
		t.Fatal(err)
	}
	sub := b.eng.Hub().Subscribe(EventFilter{ThreadID: b.id})
	defer sub.Close()
	var at int64
	for _, chunk := range []string{"one secret12\n", "two\n", "three secr", "et12 four\n"} {
		b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventCommandOutputChunk, CommandOutputChunk: &provider.CommandOutputChunkEvent{ItemID: "cmd", ToolCallID: "cmd", Stream: "combined", Chunk: chunk, Offset: at}})
		at += int64(len(chunk))
	}
	const want = "one [A_RATHER_LONG_NAME]\ntwo\nthree [A_RATHER_LONG_NAME] four\n"
	got := ""
	for deadline := time.After(10 * time.Second); len(got) < len(want); {
		select {
		case ev := <-sub.Events():
			if ev.Delta == nil || ev.Delta.CommandOutput == nil {
				continue
			}
			co := ev.Delta.CommandOutput
			if co.Offset != int64(len(got)) {
				t.Errorf("%q comes at %d, after %d bytes", co.Chunk, co.Offset, len(got))
			}
			got += co.Chunk
		case <-deadline:
			t.Fatalf("only %q came", got)
		}
	}
	if got != want {
		t.Errorf("shown %q", got)
	}
}

// A secret that ends with a backslash is held back until the command ends: what
// follows may be the second half of how JSON writes it.
func TestHeldOutputIsHiddenWhenTheCommandEnds(t *testing.T) {
	b := startBlockThread(t, false, nil)
	const secret = `pass-12345\`
	if err := b.eng.Vault().Put(b.id, map[string]string{"KEY": secret}); err != nil {
		t.Fatal(err)
	}
	call := provider.ToolCallUpdateEvent{ItemID: "cmd", ToolCallID: "cmd", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseRunning, ToolName: "commandExecution"}
	b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &call})
	b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventCommandOutputChunk, CommandOutputChunk: &provider.CommandOutputChunkEvent{ItemID: "cmd", ToolCallID: "cmd", Stream: "combined", Chunk: secret}})
	done := call
	done.Phase = protocol.TurnPhaseDone
	b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &done})
	item, err := b.st.GetTurnItem(b.ctx, "cmd")
	if err != nil || item.OutputPreview != "[KEY]" {
		t.Errorf("shows %q, %v", item.OutputPreview, err)
	}
}

// A call can have private arguments even with an empty vault.
func TestImportedToolInputWithoutKnownValues(t *testing.T) {
	const typed = `{"text":"made-up-text"}`
	const batch = `[{"token":"made-up-token","label":"keep"}]`
	session := provider.ImportedSession{TurnItems: []provider.ImportedToolCall{
		{ToolCallUpdateEvent: provider.ToolCallUpdateEvent{ToolName: "browser_type", InputJSON: typed, InputSummary: typed}},
		{ToolCallUpdateEvent: provider.ToolCallUpdateEvent{ToolName: "batch", InputJSON: batch, InputSummary: batch}},
	}}
	var e Engine
	e.RedactImport(&session)
	if call := session.TurnItems[0]; call.InputJSON != "" || call.InputSummary != "" {
		t.Error("kept typed input")
	}
	const want = `[{"token":"[hidden]","label":"keep"}]`
	if call := session.TurnItems[1]; call.InputJSON != want || call.InputSummary != want {
		t.Error("expected private fields to be hidden in the arguments and their summary")
	}
}

func TestImportOnlyShortensPlainToolPreviews(t *testing.T) {
	const fake = "fictional-preview-key"
	before := strings.Repeat("x", 193)
	summary := before + fake + strings.Repeat("y", 100)
	call := provider.ToolCallUpdateEvent{ToolName: "apply_patch", InputSummary: summary}
	var e Engine
	e.SetExtraRedactions(func() map[string]string { return map[string]string{"K": fake} })
	live := prepareAgentEvent(provider.AgentEvent{ToolCallUpdate: &call}, e.redactValues("thread"))
	if live.ToolCallUpdate.InputSummary != strings.ReplaceAll(summary, fake, "[K]") {
		t.Error("the live preview was shortened")
	}
	session := provider.ImportedSession{TurnItems: []provider.ImportedToolCall{{ToolCallUpdateEvent: call}}}
	e.RedactImport(&session)
	if session.TurnItems[0].InputSummary != before+"[K]y..." {
		t.Error("the import should shorten the preview after redaction")
	}
}

func TestImportedWorkingFolderFallsBackToProject(t *testing.T) {
	e, st, _ := newMockEngine(t)
	ctx := t.Context()
	project, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "example", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	e.SetExtraRedactions(func() map[string]string { return map[string]string{"KEY": "fictional-folder"} })
	const dir = "/work/fictional-folder"
	session := provider.ImportedSession{
		Candidate: protocol.ImportCandidate{ProjectPath: dir},
		Thread:    protocol.Thread{ProjectID: project.ID, WorktreePath: dir},
	}
	e.RedactImport(&session)
	if session.Candidate.ProjectPath != "/work/[KEY]" || e.resolveThreadCwd(ctx, session.Thread) != project.RootPath {
		t.Error("the next turn should use the project root instead of the redacted display path")
	}
}
