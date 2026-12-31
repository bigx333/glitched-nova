//go:build !android && !ios

package main

import (
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
)

// Cut the socket with the request in hand, either before doing the work or
// after it, without sending an answer. Only a new read can tell the two apart.
func TestLostGitReply(t *testing.T) {
	for _, tc := range []struct {
		name         string
		commit, push bool
		want         string
	}{
		{"before commit", false, false, "The connection was lost. The commit may have gone through."},
		{"after commit", true, false, "The connection was lost. The commit may have gone through."},
		{"after push", true, true, "The connection was lost. The push may have gone through."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var commits, pushes, reads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer ws.CloseNow()
				for {
					var req protocol.Request
					if wsjson.Read(r.Context(), ws, &req) != nil {
						return
					}
					var result any
					switch req.Method {
					case protocol.MethodGitDiff:
						reads.Add(1)
						if commits.Load() == 0 || !tc.commit {
							result = protocol.GitDiffResult{Files: []protocol.DiffFile{{Path: "a.go"}}}
						}
					case protocol.MethodGitCommitFiles, protocol.MethodGitCommit:
						commits.Add(1)
						if !tc.push {
							return
						}
						result = protocol.GitCommitResult{SHA: "abcdef123"}
					case protocol.MethodGitPush:
						pushes.Add(1)
						return
					case protocol.MethodGitStatus:
						if tc.commit && commits.Load() > 0 && pushes.Load() == 0 {
							result = protocol.GitStatus{Unpushed: 1}
						}
					}
					resp, _ := protocol.NewOKResponse(req.ID, result)
					if wsjson.Write(r.Context(), ws, resp) != nil {
						return
					}
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cli, err := client.New(client.Options{
				StaticConfig: &protocol.BootstrapConfig{WSURL: "ws" + strings.TrimPrefix(srv.URL, "http")},
				Unreached:    explainHubError,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			if err := cli.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			st, ch := state.NewAppState(newClientBackend(cli)), panes.NewChanges()
			run := func(_ time.Duration, work func(context.Context) error, done func(error)) { done(work(ctx)) }
			ch.Load(st, run, "t")
			ch.CommitMsg.Set("Save")
			var logged logText
			defer log.SetOutput(log.Writer())
			log.SetOutput(&logged)
			ch.Commit(st, run, "t", true, func() { t.Error("claimed success without a reply") })
			if got := ch.ActionErr.Peek(); !strings.Contains(got, tc.want) || tc.push && !strings.Contains(got, "Committed abcdef1") {
				t.Errorf("message %q", got)
			}
			if !strings.Contains(logged.String(), "daemon connection lost:") {
				t.Errorf("log %q", logged.String())
			}
			st.SetConnection(state.ConnReconnecting)
			if err := cli.ProbeOrReconnect(ctx); err != nil {
				t.Fatal(err)
			}
			st.SetConnection(state.ConnConnected)
			if commits.Load() != 1 || pushes.Load() != map[bool]int32{true: 1}[tc.push] || reads.Load() != 2 {
				t.Errorf("commits %d, pushes %d, diff reads %d", commits.Load(), pushes.Load(), reads.Load())
			}
			if ch.Busy.Peek() || !ch.Answered() || (len(ch.Files) == 0) != tc.commit || ch.CanCommit() == tc.commit || (ch.Unsent.Peek() != "") != (tc.commit && !tc.push) {
				t.Errorf("files %+v, can commit %v, unsent %q, error %q", ch.Files, ch.CanCommit(), ch.Unsent.Peek(), ch.Err.Peek())
			}
		})
	}
}
