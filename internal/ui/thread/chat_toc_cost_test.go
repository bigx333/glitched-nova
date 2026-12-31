package thread_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// The rail doesn't read the other messages again as a reply streams in.
func TestTheRailReadsOnlyTheReplyThatStreamsIn(t *testing.T) {
	p := newPlaceChat(t)
	long := strings.Repeat("word ", 4000)
	p.st.Dispatch(func() {
		msgs := append([]protocol.Message(nil), p.st.ActiveMessages["t"]...)
		for i := range msgs[:20] { // out of view
			msgs[i].Text = fmt.Sprintf("Long %d %s", i, long)
		}
		p.st.ActiveMessages["t"] = msgs
		p.st.Touch(state.DomainMessages, state.DomainData)
	})
	p.message("live", protocol.RoleAssistant, "The reply")
	p.settle()
	const parts = 10
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := range parts {
		p.message("live", protocol.RoleAssistant, fmt.Sprintf("The reply goes on %d", i))
		p.tt.Frame()
	}
	runtime.ReadMemStats(&after)
	if _, ok := p.tt.Find("Agent: The reply goes on 9"); !ok {
		t.Errorf("the rail doesn't name the reply; texts=%q", p.tt.Texts())
	}
	each := (after.TotalAlloc - before.TotalAlloc) / parts
	t.Logf("%d bytes for each part", each)
	if each > uint64(20*len(long)) {
		t.Errorf("each part allocates %d bytes, as much as reading all messages again", each)
	}
}
