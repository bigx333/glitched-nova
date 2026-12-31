package server

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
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
	if got := mapRPCError(client.NotSent(client.ErrConnectionLost)); got.Code == protocol.ErrCodeOutcomeUnknown {
		t.Errorf("nothing was sent: %+v", got)
	}
}
