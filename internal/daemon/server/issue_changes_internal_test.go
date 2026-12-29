package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The hub makes a change, but its answer gets lost. The agent hears that the
// change waits, and it goes out again under the same ID before the next one.
func TestIssueChangeWhoseAnswerIsLost(t *testing.T) {
	t.Parallel()
	open := func() (*store.Store, *accountpool.Service) {
		st, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		svc, err := accountpool.NewService(accountpool.ServiceOptions{Store: st, DataDir: t.TempDir(), DisableUsagePolling: true})
		if err != nil {
			t.Fatal(err)
		}
		return st, svc
	}
	_, hub := open()
	st, pool := open()
	s := &Server{store: st, pool: pool, issueChanges: issueSender{kept: make(chan struct{}, 1)}}

	var mu sync.Mutex
	var got []hubIssueCall
	hub.SetRelayHandler(hubRPCPrefix, func(w http.ResponseWriter, r *http.Request, _ string) {
		var call hubIssueCall
		if r.URL.Path != hubIssueChangePath || json.NewDecoder(r.Body).Decode(&call) != nil {
			t.Errorf("the VM asked for %s", r.URL.Path)
			return
		}
		mu.Lock()
		got = append(got, call)
		first := len(got) == 1
		mu.Unlock()
		if first {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte(`{"result":{"id":"done"}}`))
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	near, far := net.Pipe()
	attached := make(chan struct{})
	go func() { _ = hub.ServeRelay(ctx, near, "sbx", func() { close(attached) }) }()
	go func() { _ = pool.AttachRelay(ctx, far) }()
	select {
	case <-attached:
	case <-time.After(5 * time.Second):
		t.Fatal("no relay")
	}
	if err := pool.WaitRelay(ctx); err != nil {
		t.Fatal(err)
	}
	sender := make(chan struct{})
	go func() { defer close(sender); s.sendIssueChanges(ctx) }()

	res, err := s.changeOnHub(ctx, hubIssueCall{Method: protocol.MethodIssueCreate, Params: json.RawMessage(`{"title":"Leak"}`)})
	iss, ok := res.(protocol.Issue)
	if err != nil || !ok || iss.Title != "Leak" || !strings.Contains(iss.Notice, "Saved on this VM") {
		t.Fatalf("without an answer the agent gets %+v, %v", res, err)
	}
	res, err = s.changeOnHub(ctx, hubIssueCall{Method: protocol.MethodIssueUpdate, Params: json.RawMessage(`{"id":"x"}`)})
	if raw, _ := res.(json.RawMessage); err != nil || string(raw) != `{"id":"done"}` {
		t.Errorf("the next change gets %+v, %v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	var methods []string
	for _, c := range got {
		methods = append(methods, c.Method)
	}
	if want := []string{protocol.MethodIssueCreate, protocol.MethodIssueCreate, protocol.MethodIssueUpdate}; !slices.Equal(methods, want) {
		t.Fatalf("the hub got %q, want %q", methods, want)
	}
	if got[0].ChangeID != got[1].ChangeID || iss.ID != "iss_"+got[0].ChangeID {
		t.Errorf("the tries have the IDs %q and %q, the issue %q", got[0].ChangeID, got[1].ChangeID, iss.ID)
	}
	if c, err := st.NextIssueChange(t.Context()); err != nil || c != nil {
		t.Errorf("the VM still keeps %+v, %v", c, err)
	}
	cancel()
	<-sender
}
