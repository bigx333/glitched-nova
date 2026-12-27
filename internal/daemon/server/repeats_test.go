package server_test

import (
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestRepeatedCreateMakesOneThread(t *testing.T) {
	srv := startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"hi"}}))
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	ctx := t.Context()
	var ids [2]string
	for i := range ids {
		var th protocol.Thread
		if err := cli.CallWithCommandID(ctx, protocol.MethodThreadCreate, "c1", protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", InitialPrompt: "go"}, &th); err != nil {
			t.Fatal(err)
		}
		ids[i] = th.ID
	}
	if ids[0] != ids[1] {
		t.Fatal("the repeat made a second thread")
	}
	runs := func() []protocol.Run { r, _ := srv.Store().ListRuns(ctx, ids[0]); return r }
	eventually(t, 5*time.Second, func() bool { r := runs(); return len(r) == 1 && r[0].Status == protocol.RunStatusCompleted }, "the turn did not end")
	for i := range ids {
		var side protocol.Thread
		if err := cli.CallWithCommandID(ctx, protocol.MethodThreadCreateSide, "c2", protocol.ThreadCreateSideParams{ParentThreadID: ids[0]}, &side); err != nil {
			t.Fatal(err)
		}
		ids[i] = side.ID
	}
	if ids[0] != ids[1] {
		t.Fatal("the repeat made a second side thread")
	}
}

func TestQuestionAnsweredTwiceWakesTheThreadOnce(t *testing.T) {
	srv := startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"ok"}}, provider.MockTurnScript{TextChunks: []string{"ok"}}))
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	ctx := t.Context()
	th, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	var req protocol.RuntimeRequest
	if err := cli.Call(ctx, protocol.MethodRequestCreate, protocol.RequestCreateParams{ThreadID: th.ID, Kind: protocol.RequestKindClarify, Title: "Which?"}, &req); err != nil {
		t.Fatal(err)
	}
	runs := func() []protocol.Run { r, _ := srv.Store().ListRuns(ctx, th.ID); return r }
	for _, note := range []string{"this", "that"} {
		if err := cli.Call(ctx, protocol.MethodRequestResolve, protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "submit", Note: note}}, nil); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Second, func() bool { r := runs(); return len(r) > 0 && r[len(r)-1].Status == protocol.RunStatusCompleted }, "the turn did not end")
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(runs()); n != 1 {
		t.Fatalf("%d turns for one question", n)
	}
	if got, _ := srv.Store().GetRuntimeRequest(ctx, req.ID); got.Resolution == nil || got.Resolution.Note != "this" {
		t.Fatalf("the second answer took the place of the first: %+v", got.Resolution)
	}
}
