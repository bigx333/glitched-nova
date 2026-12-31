package hosts

import (
	"errors"
	"fmt"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestUnreachedText(t *testing.T) {
	t.Parallel()
	box := protocol.Host{ID: "id", Name: "workshop"}
	sandbox := protocol.Host{ID: "id", Name: "workshop", Kind: protocol.HostKindSandbox}
	cause := errors.New("ssh me@10.0.0.7: Permission denied")
	inner := unreached(box, cause)
	explained := &ExplainedError{Text: "Nova isn't running there", Err: cause}
	answer := protocol.NewRPCError(protocol.ErrCodeNotFound, "no thread at http://10.0.0.7", false)
	for _, tc := range []struct {
		name string
		host protocol.Host
		err  error
		want string
	}{
		{"no reason", box, cause, "workshop can't be reached from the hub. Settings > Machines & sandboxes shows why"},
		{"a sandbox", sandbox, cause, "workshop can't be reached from the hub"},
		{"twice", box, fmt.Errorf("hosts: connect id: %w", inner), inner.Error()},
		{"Nova's words", box, fmt.Errorf("hosts: connect id: %w", explained), "Nova isn't running there"},
		{"another machine", box, ErrHostIdentityMismatch, "workshop answers as another machine than the one that was added, so the hub refuses to connect. If that is right, remove it and add it again"},
		{"the machine's answer", box, answer, answer.Error()},
	} {
		got := unreached(tc.host, tc.err)
		if got.Error() != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if tc.err != answer && tc.err != ErrHostIdentityMismatch && !errors.Is(got, cause) {
			t.Errorf("%s: the cause is gone", tc.name)
		}
	}
	if got := explained.Error(); got != "Nova isn't running there: "+cause.Error() {
		t.Errorf("the log and the settings get %q", got)
	}
}
