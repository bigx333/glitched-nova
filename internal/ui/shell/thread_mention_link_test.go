package shell_test

import "testing"

// A thread picked from the @ popup links as a chip, as a dragged one: the
// @ token leaves the draft, the editor keeps the focus with the caret at
// the end, and the send puts the link before the text.
func TestMentionedThreadLinksAsChipInTheEditor(t *testing.T) {
	st, be, tt := newThreadLinkTester(t)
	st.OpenOrFocusThread("th-3")
	tt.Frame()

	if err := tt.Click(composerPlaceholder); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("Compare @Native")
	if err := tt.Click("Mention Native shell foundation"); err != nil {
		t.Fatalf("pick thread: %v; texts=%q", err, tt.Texts())
	}
	if !hasButton(tt, "Remove linked thread Native shell foundation") {
		t.Fatalf("picking a thread staged no chip; texts=%q", tt.Texts())
	}
	if !tt.Focused(composerPlaceholder) {
		t.Fatal("the editor lost the focus to the pick")
	}
	tt.Type("these")
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("send: %v", err)
	}
	sent, _ := be.snapshot()
	want := "[Native shell foundation](thread:th-1)\n\nCompare these"
	if len(sent) != 1 || sent[0].Text != want {
		t.Fatalf("sent = %+v, want one message with text %q", sent, want)
	}
}
