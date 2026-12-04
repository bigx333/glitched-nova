package thread

import (
	"testing"

	"glitched-nova/internal/ui/state"
)

func TestApplyChatQuotesDrainsIntoDraft(t *testing.T) {
	st := state.NewAppState(nil)
	cs := &composerState{Draft: "see below"}

	if applyChatQuotes(st, cs, "t1") {
		t.Fatal("applyChatQuotes reported a change with nothing queued")
	}

	st.AddToChat("t1", "first\n\nsecond")
	st.AddToChat("t1", "third")
	st.AddToChat("t2", "elsewhere")

	if !applyChatQuotes(st, cs, "t1") {
		t.Fatal("applyChatQuotes reported no change")
	}
	want := "see below\n> first\n>\n> second\n\n> third\n"
	if cs.Draft != want {
		t.Fatalf("Draft = %q, want %q", cs.Draft, want)
	}
	if !cs.PendingCaretEnd {
		t.Fatal("PendingCaretEnd not set")
	}
	if applyChatQuotes(st, cs, "t1") {
		t.Fatal("queue for t1 not drained")
	}
	if got := st.TakeChatQuotes("t2"); len(got) != 1 {
		t.Fatalf("t2 queue = %q, want untouched", got)
	}
}
