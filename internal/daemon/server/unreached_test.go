package server_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"glitched-nova/internal/protocol"
)

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}

// Whatever call doesn't get through to a machine, its error doesn't say where that
// is. The hub's log and the machine's settings do.
func TestACallToAMachineThatIsAwayHidesItsAddress(t *testing.T) {
	ctx := t.Context()
	var logged lockedBuffer
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))

	f := newCrewFixture(t, 0)
	machine, link := startTestServer(t), newSilentLink(t)
	there := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull)
	go link.serve(strings.TrimPrefix(machine.URL(), "http://"))
	pair, err := there.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	address := link.Addr().String()
	host, err := f.app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, Address: "http://" + address, PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	th, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: host.ID, WorktreeMode: "scratch", Title: "Away", ProviderID: "mock", ModelID: "mock-model"})
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, code protocol.ErrorCode, err error) {
		t.Helper()
		var answer *protocol.RPCError
		if !errors.As(err, &answer) || answer.Code != code || answer.Retryable {
			t.Errorf("%s: %+v, want the code %s and no retry", what, err, code)
			return
		}
		if !strings.Contains(answer.Message, "workshop can't be reached from the hub") || strings.Contains(answer.Message, address) || strings.Contains(answer.Message, "127.0.0.1") {
			t.Errorf("%s says %q", what, answer.Message)
		}
	}
	calls := map[string]func(context.Context) error{
		"stop": func(ctx context.Context) error {
			_, err := f.app.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: th.ID})
			return err
		},
		"archive": func(ctx context.Context) error {
			_, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: th.ID, Value: true})
			return err
		},
		"connect": func(ctx context.Context) error {
			_, err := f.app.HostConnect(ctx, host.ID)
			return err
		},
	}

	link.hold.Lock()
	lost := make(chan error, 1)
	go func() { lost <- calls["archive"](ctx) }()
	waitFor(t, func() bool {
		got, err := there.ThreadGet(ctx, th.ID)
		return err == nil && got.ArchivedAt != nil
	}, "the machine archives the thread")
	link.down.Store(true)
	link.breakAll()
	link.hold.Unlock()
	check("an archive whose connection breaks", protocol.ErrCodeOutcomeUnknown, <-lost)

	for what, call := range calls {
		check(what, protocol.ErrCodeInternal, call(ctx))
	}
	if !strings.Contains(logged.String(), address) {
		t.Error("the hub's log doesn't have the address")
	}
	if h, err := f.app.HostGet(ctx, protocol.HostGetParams{ID: host.ID}); err != nil || !strings.Contains(h.LastError, address) {
		t.Errorf("the machine's settings say %+v, %v", h, err)
	}
	if _, err := there.ThreadGet(ctx, th.ID); err != nil {
		t.Error(err)
	}
}
