package thread

import (
	"os"
	"strings"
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
		t.Fatalf("t2 queue = %+v, want untouched", got)
	}
}

func TestApplyChatQuotesInsertsBlocksVerbatimAndAttachesImages(t *testing.T) {
	st := state.NewAppState(nil)
	cs := &composerState{Draft: "look:"}
	png := []byte("\x89PNG\r\n\x1a\nfake")

	st.AddBlockToChat("t1", "Browser annotation:\n```annotation\n{}\n```", png)
	st.AddToChat("t1", "after")

	if !applyChatQuotes(st, cs, "t1") {
		t.Fatal("applyChatQuotes reported no change")
	}
	want := "look:\nBrowser annotation:\n```annotation\n{}\n```\n\n> after\n"
	if cs.Draft != want {
		t.Fatalf("Draft = %q, want %q", cs.Draft, want)
	}
	if len(cs.Attachments) != 1 || !strings.HasPrefix(cs.Attachments[0].Filename, "pasted-image-") {
		t.Fatalf("attachments = %+v, want the block's image", cs.Attachments)
	}
	data, err := os.ReadFile(cs.Attachments[0].Path)
	if err != nil || string(data) != string(png) {
		t.Fatalf("attached file = %q, %v", data, err)
	}
}
