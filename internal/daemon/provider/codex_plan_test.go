package provider

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

func TestCodexPlanFallback(t *testing.T) {
	for _, refusal := range []string{"method", "preset", "field"} {
		t.Run(refusal, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "codex")
			testscript.Write(t, bin, `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$DIR/log"
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
  *'"method":"thread/resume"'*) printf '{"id":%s,"result":{"thread":{"id":"old"},"model":"gpt-x"}}\n' "$id" ;;
  *'"method":"collaborationMode/list"'*)
    case "$REFUSE" in
      method) printf '{"id":%s,"error":{"code":-32601,"message":"Method not found"}}\n' "$id" ;;
      preset) printf '{"id":%s,"result":{"data":[{"mode":"default"}]}}\n' "$id" ;;
      field) printf '{"id":%s,"result":{"data":[{"mode":"plan"},{"mode":"default"}]}}\n' "$id" ;;
    esac ;;
  *'"collaborationMode":'*) printf '{"id":%s,"error":{"code":-32602,"message":"unknown field collaborationMode"}}\n' "$id" ;;
  *'"method":"turn/start"'*)
    printf '{"id":%s,"result":{"turn":{"id":"t"}}}\n' "$id"
    echo '{"method":"item/completed","params":{"item":{"id":"m","type":"agentMessage","text":"## Old plan"}}}'
    echo '{"method":"turn/completed","params":{"turn":{"id":"t","status":"completed"}}}' ;;
  *'"id":'*) printf '{"id":%s,"result":{}}\n' "$id" ;;
  esac
done
`)
			adapter := NewCodexAdapter(CodexConfig{BinaryPath: bin, Env: map[string]string{"DIR": dir, "REFUSE": refusal, "CODEX_HOME": dir}})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			sess, err := adapter.StartSession(ctx, SessionRequest{ProviderSessionID: "old", PermissionMode: protocol.PermissionPlan}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close()
			if err := sess.SendTurn(ctx, TurnInput{Text: "Plan it"}); err != nil {
				t.Fatal(err)
			}
			if got := waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second).TextDelta.Delta; got != "## Old plan" {
				t.Errorf("message: %q", got)
			}
			waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
			raw, err := os.ReadFile(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			log := string(raw)
			want := 0
			if refusal == "field" {
				want = 1
			}
			if adapter.Capabilities().NativePlanMode || !strings.Contains(log, `"sandbox":"read-only"`) || strings.Count(log, `"collaborationMode":`) != want || strings.Count(log, `"method":"turn/start"`) != want+1 {
				t.Errorf("unexpected fallback: %s", log)
			}
		})
	}
}

func TestCodexOnlyOffersFinishedPlan(t *testing.T) {
	for _, tc := range []struct {
		thread, turn, status, text string
		ask                        bool
	}{
		{"own", "t", "completed", "Final", true},
		{"sub", "t", "completed", "Child", false},
		{"own", "old", "completed", "Earlier", false},
		{"own", "t", "interrupted", "Partial", false},
		{"own", "t", "failed", "Partial", false},
		{"own", "t", "completed", "  ", false},
	} {
		s := newFrameCodexSession()
		s.plan.model = "gpt-x"
		s.handleMessage([]byte(`{"method":"item/completed","params":{"threadId":"` + tc.thread + `","turnId":"` + tc.turn + `","item":{"id":"p","type":"plan","text":"` + tc.text + `"}}}`))
		if evs := drainEvents(s.events); len(evs) > 0 {
			t.Fatalf("before turn completion: %+v", evs)
		}
		s.handleMessage([]byte(`{"method":"turn/completed","params":{"turn":{"id":"t","status":"` + tc.status + `"}}}`))
		evs := drainEvents(s.events)
		if !tc.ask {
			if len(evs) != 1 || evs[0].TurnCompleted == nil {
				t.Errorf("%+v: %+v", tc, evs)
			}
			continue
		}
		if len(evs) != 1 || evs[0].RuntimeRequest == nil || evs[0].RuntimeRequest.Request.Plan() != tc.text {
			t.Fatalf("expected one request: %+v", evs)
		}
		req := evs[0].RuntimeRequest.Request
		if err := s.StopTurn(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.RespondRequest(t.Context(), req.ID, map[string]any{"decision": "allow", "afterPlan": "full_access"}); !errors.Is(err, ErrRequestNotFound) {
			t.Errorf("late approval: %v", err)
		}
		evs = drainEvents(s.events)
		if len(evs) != 2 || evs[0].RuntimeRequest == nil || evs[0].RuntimeRequest.Request.Status != protocol.RequestStatusCanceled || evs[1].TurnCompleted == nil || evs[1].TurnCompleted.Outcome != "interrupted" {
			t.Errorf("stop: %+v", evs)
		}
	}
}

// watchedInput calls closing before it closes.
type watchedInput struct {
	io.WriteCloser
	closing func()
}

func (w watchedInput) Close() error {
	w.closing()
	return w.WriteCloser.Close()
}

// If Codex can't begin to carry out the plan, its session is closed. It may quit at
// once and without an error then, so by that time the turn has to have failed.
func TestCodexPlanFailsBeforeItsSessionCloses(t *testing.T) {
	for name, wait := range map[string]time.Duration{"no sandbox": 5 * time.Second, "no answer": 300 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "codex")
			testscript.Write(t, bin, `#!/bin/sh
while IFS= read -r line; do
  id=${line#*'"id":'}
  id=${id%%[!0-9]*}
  case "$line" in
  *'"method":"thread/start"'*) printf '{"id":%s,"result":{"thread":{"id":"own"},"model":"gpt-x"}}\n' "$id" ;;
  *'"method":"collaborationMode/list"'*) printf '{"id":%s,"result":{"data":[{"mode":"plan"},{"mode":"default"}]}}\n' "$id" ;;
  *'"method":"turn/start"'*)
    printf '{"id":%s,"result":{"turn":{"id":"t"}}}\n' "$id"
    echo '{"method":"item/completed","params":{"threadId":"own","turnId":"t","item":{"id":"p","type":"plan","text":"Do it"}}}'
    echo '{"method":"turn/completed","params":{"turn":{"id":"t","status":"completed"}}}' ;;
  *'"method":"config/read"'*) [ "$CASE" = "no answer" ] || printf '{"id":%s,"result":{}}\n' "$id" ;;
  *'"id":'*) printf '{"id":%s,"result":{}}\n' "$id" ;;
  esac
done
`)
			adapter := NewCodexAdapter(CodexConfig{BinaryPath: bin, Env: map[string]string{"CASE": name, "CODEX_HOME": dir}})
			sess, err := adapter.StartSession(t.Context(), SessionRequest{PermissionMode: protocol.PermissionPlan}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close()
			if err := sess.SendTurn(t.Context(), TurnInput{Text: "Plan it"}); err != nil {
				t.Fatal(err)
			}
			req := waitEvent(t, sess.Events(), EventRuntimeRequest, 10*time.Second).RuntimeRequest.Request
			s := sess.(*codexSession)
			open := make(chan string, 1)
			s.writeMu.Lock()
			s.stdin = watchedInput{s.stdin, func() {
				s.stateMu.Lock()
				defer s.stateMu.Unlock()
				open <- s.activeTurnID
			}}
			s.writeMu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), wait)
			defer cancel()
			if err := s.RespondRequest(ctx, req.ID, map[string]any{"decision": "allow", "afterPlan": string(protocol.PermissionAutoEdit)}); err == nil {
				t.Error("the plan began")
			}
			if turn := <-open; turn != "" {
				t.Errorf("turn %s was still open as the session closed", turn)
			}
			if end := waitEvent(t, sess.Events(), EventTurnCompleted, 10*time.Second).TurnCompleted; end.Outcome != "error" || end.Error == "" {
				t.Errorf("the turn ended as %+v", end)
			}
		})
	}
}
