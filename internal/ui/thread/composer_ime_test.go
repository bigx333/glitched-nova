package thread

import "testing"

func TestComposerSendWithComposition(t *testing.T) {
	for _, tc := range []struct {
		prefix, mark string
		touch        bool
	}{
		{"Between thi", "s", false},
		{"caf", "é", false},
		{"Say ", "你好", true},
		{"", "日本語", false},
	} {
		t.Run(tc.prefix+tc.mark, func(t *testing.T) {
			_, cs, tt, sent := composerSubmitFixture(t)
			typeDraft(t, tt, tc.prefix)
			tt.Compose(tc.mark, len([]rune(tc.mark)))
			if !cs.editor.doc.Composing() || cs.Draft.Peek() != tc.prefix {
				t.Fatal("expected uncommitted text")
			}
			if tc.touch {
				send, ok := tt.Find("Send")
				if !ok {
					t.Fatal("missing Send button")
				}
				tt.FingerDown(send.Center())
				tt.FingerUp(send.Center())
			} else if err := tt.Click("Send"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if len(*sent) != 1 || (*sent)[0] != tc.prefix+tc.mark || cs.Draft.Peek() != "" || draftValue(tt) != "" || cs.editor.doc.Composing() {
				t.Fatalf("sent %q, draft %q, field %q", *sent, cs.Draft.Peek(), draftValue(tt))
			}
		})
	}
}
