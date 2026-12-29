package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"glitched-nova/internal/client"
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
