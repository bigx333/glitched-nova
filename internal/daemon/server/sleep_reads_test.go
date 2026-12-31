package server_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func (h *sandboxHub) sleepDocker() {
	h.t.Helper()
	if _, err := h.cli.SandboxStop(h.ctx, protocol.SandboxActionParams{HostID: h.hostID}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *sandboxHub) expectAsleep(err error, starts int32) {
	h.t.Helper()
	var rpc *protocol.RPCError
	if !errors.As(err, &rpc) || rpc.Code != protocol.ErrCodeUnavailable || h.adapter.startCalls.Load() != starts {
		h.t.Fatalf("expected sleeping machine after %d starts, got %v, starts=%d", starts, err, h.adapter.startCalls.Load())
	}
}

func TestDockerTerminalAttachAndCloseDoNotWake(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	h.sleepDocker()
	term, err := h.cli.TerminalCreate(h.ctx, protocol.TerminalCreateParams{HostID: h.hostID, Cwd: t.TempDir(), Shell: "/bin/sh"})
	if err != nil || h.adapter.startCalls.Load() != 1 {
		t.Fatalf("create terminal: %v, starts=%d", err, h.adapter.startCalls.Load())
	}
	h.sleepDocker()
	ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
	defer cancel()
	stream, err := h.cli.TerminalAttach(ctx, protocol.TerminalAttachParams{TerminalID: term.ID})
	if err == nil {
		defer stream.Cancel()
		_, err = stream.NextContext(ctx, nil)
	}
	h.expectAsleep(err, 1)
	closed, err := h.cli.TerminalClose(h.ctx, term.ID)
	if err != nil || closed == nil || !closed.OK || h.adapter.startCalls.Load() != 1 {
		t.Fatalf("close stopped terminal: result=%+v, err=%v, starts=%d", closed, err, h.adapter.startCalls.Load())
	}
}

func TestDockerUnsupportedStreamsDoNotWake(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	h.sleepDocker()
	for _, surface := range []string{"", "desktop", "browser"} {
		_, err := h.cli.SandboxStreamURL(h.ctx, protocol.SandboxStreamURLParams{HostID: h.hostID, Surface: surface})
		var rpc *protocol.RPCError
		if !errors.As(err, &rpc) || rpc.Code != protocol.ErrCodeUnsupported || h.adapter.startCalls.Load() != 0 {
			t.Fatalf("%q: %v, starts=%d", surface, err, h.adapter.startCalls.Load())
		}
	}
}

func TestDockerSubagentReadsDoNotWake(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	parent, err := h.cli.ThreadCreate(h.ctx, protocol.ThreadCreateParams{Title: "Parent", ProviderID: "mock"})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := h.cli.SubagentDraft(h.ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, HostID: h.hostID, Title: "Child", Prompt: "inspect", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	id := draft.Thread.ID
	h.sleepDocker()
	_, err = h.cli.SubagentStart(h.ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: id, Placement: protocol.SubagentPlacementShared})
	if err != nil || h.adapter.startCalls.Load() != 1 {
		t.Fatalf("start child: %v, starts=%d", err, h.adapter.startCalls.Load())
	}
	waitUntil(t, "child's final report", func() bool {
		th, err := h.hub.Store().GetThread(h.ctx, id)
		return err == nil && th.Subagent.Status == protocol.SubagentStatusDone
	})
	h.sleepDocker()
	// Simulate a missed final update. Reading the child requests the same
	// snapshot as the watcher before asking for its messages.
	if _, err := h.hub.Store().SetPeerActive(h.ctx, id, true); err != nil {
		t.Fatal(err)
	}
	_, err = h.cli.SubagentRead(h.ctx, protocol.SubagentReadParams{ParentThreadID: parent.ID, Ref: id})
	h.expectAsleep(err, 1)
	_, err = h.cli.SubagentDiff(h.ctx, protocol.SubagentDiffParams{ParentThreadID: parent.ID, Ref: id})
	h.expectAsleep(err, 1)
	h.expectAsleep(h.hub.AcknowledgeSubagentForTest(h.ctx, h.hostID, parent.ID, id, time.Now()), 1)
	res, err := h.cli.SubagentMessage(h.ctx, protocol.SubagentMessageParams{ParentThreadID: parent.ID, Ref: id, Text: "check again"})
	if err != nil || res.RunID == "" || h.adapter.startCalls.Load() != 2 {
		t.Fatalf("message child: %+v, %v, starts=%d", res, err, h.adapter.startCalls.Load())
	}
}
