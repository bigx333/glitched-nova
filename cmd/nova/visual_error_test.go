package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestExplainVisualError(t *testing.T) {
	const asleep = "build-box is asleep. Wake it, then try again."
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"the hub's words":  {&client.HubHTTPError{Op: "download visual v", StatusCode: 503, Message: asleep}, asleep},
		"a proxy's page":   {&client.HubHTTPError{Op: "download visual v", StatusCode: 502, Message: "<html>Bad Gateway</html>"}, "couldn't be loaded"},
		"gone":             {&client.HubHTTPError{Op: "download visual v", StatusCode: 404, Message: "visual not found"}, "no longer available"},
		"too slow":         {context.DeadlineExceeded, "took too long"},
		"connection ended": {client.ErrConnectionLost, "connection dropped"},
	} {
		got := explainVisualError(tc.err)
		if !strings.Contains(got.Error(), tc.want) || strings.Contains(got.Error(), "HTTP") || strings.Contains(got.Error(), "client:") {
			t.Errorf("%s: %q", name, got)
		}
		if !errors.Is(got, tc.err) {
			t.Errorf("%s: the cause is lost", name)
		}
	}
	if explainVisualError(nil) != nil {
		t.Error("success became an error")
	}
}

// catchUpBackend has version 2 of a visual the app knows version 1 of.
type catchUpBackend struct {
	state.BaseBackend
	err error
}

func (b *catchUpBackend) VisualDownload(context.Context, string, int) ([]byte, string, error) {
	return []byte("x"), "image/png", b.err
}

func (*catchUpBackend) VisualGet(context.Context, protocol.VisualGetParams) (*protocol.VisualGetResult, error) {
	return &protocol.VisualGetResult{Artifact: protocol.VisualArtifact{ID: "v", ThreadID: "th", Version: 2}}, nil
}

func (*catchUpBackend) VisualList(_ context.Context, p protocol.VisualListParams) (*protocol.VisualListResult, error) {
	return &protocol.VisualListResult{Visuals: []protocol.VisualArtifact{{ID: "v", ThreadID: p.ThreadID, Version: 2}}}, nil
}

// A visual replaced while its machine was away is caught up with once it is
// asked for again; one that just loads needs no more requests.
func TestVisualCatchesUpAfterFailure(t *testing.T) {
	be := &catchUpBackend{}
	applied := make(chan int, 4)
	f := backendVisualFetcher{backend: be, catchUp: &visualCatchUp{backend: be, failed: map[string]bool{}, apply: func(_ string, l []protocol.VisualArtifact) {
		applied <- l[0].Version
	}}}
	load := func(err error, want bool) {
		t.Helper()
		be.err = err
		_, _, _ = f.FetchContent(context.Background(), "v", 1, "")
		wait := 5 * time.Second
		if !want {
			wait = 50 * time.Millisecond
		}
		select {
		case v := <-applied:
			if !want || v != 2 {
				t.Fatalf("after %v: applied version %d, want a refresh: %v", err, v, want)
			}
		case <-time.After(wait):
			if want {
				t.Fatalf("after %v: the versions weren't read again", err)
			}
		}
	}
	load(nil, false)
	load(explainVisualError(&client.HubHTTPError{StatusCode: 503, Message: "build-box is asleep."}), false)
	load(nil, true)
	load(nil, false)
	load(explainVisualError(&client.HubHTTPError{StatusCode: 404}), true)
}
