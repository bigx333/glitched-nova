package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Only the machine's connection drops. The same app connection must get the
// uncertainty and be able to check that machine for the result.
func TestLostMachineReply(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	hub, cli := startInternalHub(t)
	if info, err := cli.DaemonInfo(ctx); err != nil || !slices.Contains(info.Capabilities, protocol.CapabilityThreadPulls) {
		t.Fatalf("hub didn't advertise thread pull requests: %v", err)
	}
	var writes, reads atomic.Int32
	dir := t.TempDir()
	url, token := startFakePeerWS(t, "worker", func(_ context.Context, req protocol.Request) (any, error) {
		switch req.Method {
		case protocol.MethodPRPushCreate:
			writes.Add(1)
			return nil, dropPeerReply
		case protocol.MethodPRList:
			p, err := decodeParams[protocol.PRListParams](req.Params)
			if err != nil || p.ThreadID != "t" || p.RepoPath != dir || !p.Refresh {
				t.Errorf("list on worker: %+v, %v", p, err)
			}
			reads.Add(1)
			return protocol.PRListResult{Pulls: []protocol.PullRequest{{ID: "created"}}}, nil
		}
		return protocol.OKResult{OK: true}, nil
	})
	host := connectFakePeer(t, cli, "worker", url, token)
	hub.rememberRemoteThread("t", host)
	err := cli.Call(ctx, protocol.MethodPRPushCreate, protocol.PRCreateParams{ThreadID: "t", RepoPath: dir, Title: "New"}, nil)
	if rpc, ok := errors.AsType[*protocol.RPCError](err); !ok || rpc.Code != protocol.ErrCodeOutcomeUnknown || rpc.Retryable || !cli.CanSend() {
		t.Errorf("lost reply: %#v, app connected: %v", err, cli.CanSend())
	}
	res, err := cli.PRList(ctx, protocol.PRListParams{ThreadID: "t", RepoPath: dir, Refresh: true})
	if err != nil || len(res.Pulls) != 1 || res.Pulls[0].ID != "created" || writes.Load() != 1 || reads.Load() != 1 {
		t.Fatalf("list %+v, error %v, writes %d, reads %d", res, err, writes.Load(), reads.Load())
	}
}

func TestMachineRequestNotSent(t *testing.T) {
	for _, req := range []protocol.Request{
		{Method: protocol.MethodGitCommit},
		{Method: protocol.MethodGitCommitFiles},
		{Method: protocol.MethodGitPush},
		{Method: protocol.MethodPRPushCreate},
		{Method: protocol.MethodPRAutopilotSet},
		{Method: protocol.MethodPRAutopilotTrigger},
		{Method: protocol.MethodThreadRollback},
		{Method: protocol.MethodThreadRollbackUndo},
		{Method: protocol.MethodPRAction, Params: json.RawMessage(`{"action":"close"}`)},
	} {
		if got := unaryRPCError(req, client.NotSent(client.ErrConnectionLost)); got.Code == protocol.ErrCodeOutcomeUnknown {
			t.Errorf("%s not sent: %+v", req.Method, got)
		}
		if got := unaryRPCError(req, client.ErrConnectionLost); got.Code != protocol.ErrCodeOutcomeUnknown || got.Retryable {
			t.Errorf("%s lost reply: %+v", req.Method, got)
		}
	}
}

func TestLostPullRequestRead(t *testing.T) {
	for _, req := range []protocol.Request{
		{Method: protocol.MethodPRAutopilotGet},
		{Method: protocol.MethodPRAutopilotList},
		{Method: protocol.MethodThreadRollbackPreview},
		{Method: protocol.MethodThreadRollbackState},
		{Method: protocol.MethodPRAction, Params: json.RawMessage(`{"action":"refresh"}`)},
	} {
		if got := unaryRPCError(req, client.ErrConnectionLost); got.Code != protocol.ErrCodeInternal {
			t.Errorf("%s lost read: %+v", req.Method, got)
		}
	}
}

// Even older apps know to ask for the table again after an internal error.
func TestLostProxiedRead(t *testing.T) {
	hub, cli := startInternalHub(t)
	var reads atomic.Int32
	url, token := startFakePeerWS(t, "worker", func(_ context.Context, req protocol.Request) (any, error) {
		if req.Method == protocol.MethodThreadGet {
			if reads.Add(1) == 1 {
				return nil, dropPeerReply
			}
			return protocol.Thread{ID: "t"}, nil
		}
		return protocol.OKResult{OK: true}, nil
	})
	hub.rememberRemoteThread("t", connectFakePeer(t, cli, "worker", url, token))
	_, err := cli.ThreadGet(t.Context(), "t")
	if rpc, ok := errors.AsType[*protocol.RPCError](err); !ok || rpc.Code != protocol.ErrCodeInternal || reads.Load() != 1 {
		t.Fatalf("lost read: %#v, reads %d", err, reads.Load())
	}
	if th, err := cli.ThreadGet(t.Context(), "t"); err != nil || th.ID != "t" {
		t.Fatalf("second read: %+v, %v", th, err)
	}
}

// A sandbox uses the hub's HTTP reply to decide whether to keep trying the
// same command. The target machine going away is not a refusal.
func TestLostAgentMessageReplyThroughHub(t *testing.T) {
	hub, cli := startInternalHub(t)
	var sends atomic.Int32
	url, token := startFakePeerWS(t, "worker", func(_ context.Context, req protocol.Request) (any, error) {
		if req.Method == protocol.MethodMessageSend {
			if req.CommandID != "one" {
				t.Errorf("agent command ID: %q", req.CommandID)
			}
			sends.Add(1)
			return nil, dropPeerReply
		}
		return protocol.OKResult{OK: true}, nil
	})
	m := &store.WaitingMessage{HostID: connectFakePeer(t, cli, "worker", url, token), Agent: &store.AgentMessage{Message: true}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", hubCallPath, strings.NewReader(`{"method":"message.send","commandId":"one","params":{"threadId":"t","text":"hello"}}`))
	answerHubCall(w, r, func(ctx context.Context, call hubCall) (any, error) {
		if err := json.Unmarshal(call.Params, &m.Params); err != nil {
			t.Fatal(err)
		}
		m.Params.CommandID = call.CommandID
		return hub.sendAgentMessage(ctx, m)
	})
	var reply hubReply
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Error == nil || sends.Load() != 1 {
		t.Fatalf("hub reply %s, sends %d", w.Body, sends.Load())
	}
	if why, retry := hub.whyNotDelivered(t.Context(), m, reply.Error, true); !retry || reply.Error.Code != protocol.ErrCodeInternal {
		t.Errorf("lost send: %+v, %q, retry %v", reply.Error, why, retry)
	}
}
