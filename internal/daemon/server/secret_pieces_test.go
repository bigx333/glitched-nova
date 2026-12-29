package server_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// A credential reaches the agent it is for and nothing else that the daemon
// writes or sends, also when it comes in pieces, is cut off or is asked about.
func TestSecretStaysHiddenInPiecesCutsAndRequests(t *testing.T) {
	ctx := t.Context()
	const secret = `sk-"quoted"-0123456789abcdef`
	first, second := secret[:13], secret[13:]
	mock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"it is " + first, second + " indeed"},
		Tools: []provider.MockToolScript{{
			Kind: protocol.TurnItemCommand, ToolName: "sh", Title: "echo " + secret[:20] + "...", InputSummary: "sh",
			OutputChunks: []string{"out " + first, second + " end\n", "tail " + secret[:4]},
		}},
		Requests: []provider.MockRequestScript{{
			ID: "ask-1", Kind: protocol.RequestKindPermission, Title: "Run", Description: "with " + secret, Command: "curl -H " + secret,
			Questions: []protocol.ClarifyQuestion{{ID: "q", Prompt: "use " + secret + "?"}},
		}},
	})
	srv := startTestServer(t, mock)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Secrets", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	ask, err := callRequestCreate(ctx, user, protocol.RequestCreateParams{ThreadID: th.ID, Kind: protocol.RequestKindEnvRequest, Title: "Key", EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Secret: true}}})
	if err != nil {
		t.Fatal(err)
	}
	// Before the credentials are saved: saving them starts the turn.
	stream, err := user.SubscribeThread(ctx, protocol.SubscribeThreadParams{ThreadID: th.ID})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var text, output strings.Builder
	var sent []string
	go func() {
		for {
			var ev protocol.RealtimeEvent
			if ok, err := stream.NextContext(ctx, &ev); err != nil || !ok {
				return
			}
			raw, _ := json.Marshal(ev)
			mu.Lock()
			sent = append(sent, string(raw))
			if ev.Delta != nil && ev.Delta.Text != nil {
				text.WriteString(ev.Delta.Text.Delta)
			}
			if ev.Delta != nil && ev.Delta.CommandOutput != nil {
				output.WriteString(ev.Delta.CommandOutput.Chunk)
			}
			mu.Unlock()
		}
	}()

	if _, err := user.RequestResolve(ctx, protocol.RequestResolveParams{ID: ask.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "submit", EnvScope: protocol.EnvScopeThread, EnvValues: map[string]string{"API_KEY": secret}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := user.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	var pending []protocol.RuntimeRequest
	eventually(t, 5*time.Second, func() bool {
		res, err := user.RequestList(ctx, protocol.RequestListParams{ThreadID: th.ID, Status: protocol.RequestStatusPending})
		if err == nil {
			pending = res.Requests
		}
		return len(pending) == 1
	}, "the agent's question never came")
	if pending[0].ID != "ask-1" || pending[0].Command != "curl -H [API_KEY]" || pending[0].Questions[0].Prompt != "use [API_KEY]?" {
		t.Errorf("request: %+v", pending[0])
	}
	if _, err := callRequestCreate(ctx, user, protocol.RequestCreateParams{ThreadID: th.ID, Kind: protocol.RequestKindClarify, Title: "Is it " + secret}); err != nil {
		t.Fatal(err)
	}
	if _, err := user.RequestResolve(ctx, protocol.RequestResolveParams{ID: "ask-1", Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Contains(text.String(), "indeed") && strings.Contains(output.String(), "tail "+secret[:4])
	}, "the turn's text or output is not complete")
	time.Sleep(300 * time.Millisecond) // Let the last writes settle.
	_ = srv.Store().Journal().FlushAll()

	mu.Lock()
	if got := output.String(); got != "out [API_KEY] end\ntail "+secret[:4] {
		t.Errorf("output: %q", got)
	}
	all := strings.Join(sent, "\n")
	mu.Unlock()
	escaped, _ := json.Marshal(secret)
	parts := []string{secret, strings.Trim(string(escaped), `"`), "0123456789abcdef", secret[4:12], `\"quoted\"`}
	check := func(where, text string) {
		for _, part := range parts {
			if strings.Contains(text, part) {
				i := strings.Index(text, part)
				t.Errorf("%s has %q: …%s", where, part, text[max(0, i-120):min(len(text), i+60)])
				return
			}
		}
	}
	check("a live event", all)
	dataDir := filepath.Dir(srv.Store().Journal().Dir())
	_ = filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && !strings.Contains(path, "secret") && !strings.Contains(path, "vault") {
			raw, _ := os.ReadFile(path)
			check(strings.TrimPrefix(path, dataDir), string(raw))
		}
		return nil
	})
}
