package state

import (
	"slices"
	"testing"
)

func TestQuoteMarkdown(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"blank", " \n\t\r\n ", ""},
		{"single", "hello", "> hello"},
		{"trimmed", "\n  hello  \n\n", "> hello"},
		{"multi", "a\nb", "> a\n> b"},
		{"empty line", "a\n\nb", "> a\n>\n> b"},
		{"whitespace line", "a\n   \nb", "> a\n>\n> b"},
		{"crlf", "a\r\nb\rc", "> a\n> b\n> c"},
		{"keeps indent", "a\n  b", "> a\n>   b"},
	}
	for _, tc := range cases {
		if got := QuoteMarkdown(tc.in); got != tc.want {
			t.Errorf("%s: QuoteMarkdown(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestAppendQuoteToDraft(t *testing.T) {
	cases := []struct{ name, draft, text, want string }{
		{"empty draft", "", "hi\nthere", "> hi\n> there\n\n"},
		{"existing draft", "look:", "hi", "look:\n\n> hi\n\n"},
		{"draft ending in newline", "look:\n", "hi", "look:\n\n> hi\n\n"},
		{"draft ending in blank lines", "look:\n \n\t\n\n", "hi", "look:\n\n> hi\n\n"},
		{"whitespace-only draft", " \n\n", "hi", "> hi\n\n"},
		{"empty text", "keep", "  \n", "keep"},
		{"stacked", "> a\n\n", "b", "> a\n\n> b\n\n"},
	}
	for _, tc := range cases {
		if got := AppendQuoteToDraft(tc.draft, tc.text); got != tc.want {
			t.Errorf("%s: AppendQuoteToDraft(%q, %q) = %q, want %q", tc.name, tc.draft, tc.text, got, tc.want)
		}
	}
}

func TestAppendQuoteToDraftTwiceKeepsQuotesApart(t *testing.T) {
	draft := AppendQuoteToDraft("", "one")
	draft = AppendQuoteToDraft(draft, "two")
	draft = AppendQuoteToDraft(draft, "three")
	if want := "> one\n\n> two\n\n> three\n\n"; draft != want {
		t.Fatalf("draft = %q, want %q", draft, want)
	}
}

func TestAddToChatQueuesPerThread(t *testing.T) {
	st := NewAppState(nil)
	st.Navigate(Route{Kind: RouteThread, ID: "t1"})

	st.AddToChat("t1", "one")
	st.AddToChat("t2", "other")
	st.AddToChat("t1", "two")
	st.AddToChat("t1", "   ")

	if got := quoteTexts(st.TakeChatQuotes("t1")); !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("TakeChatQuotes(t1) = %q", got)
	}
	if got := st.TakeChatQuotes("t1"); len(got) != 0 {
		t.Fatalf("second TakeChatQuotes(t1) = %+v, want empty", got)
	}
	if got := quoteTexts(st.TakeChatQuotes("t2")); !slices.Equal(got, []string{"other"}) {
		t.Fatalf("TakeChatQuotes(t2) = %q", got)
	}
	if r := st.ActiveRoute(); r.Kind != RouteThread || r.ID != "t1" {
		t.Fatalf("route changed to %+v for a thread quote", r)
	}
}

func TestAddToChatWithoutThreadTargetsHome(t *testing.T) {
	st := NewAppState(nil)
	st.Navigate(Route{Kind: RouteThread, ID: "t1"})

	st.AddToChat("", "quoted")

	if r := st.ActiveRoute(); r.Kind != RouteNew {
		t.Fatalf("route = %+v, want Home", r)
	}
	if got := quoteTexts(st.TakeChatQuotes("")); !slices.Equal(got, []string{"quoted"}) {
		t.Fatalf("TakeChatQuotes(home) = %q", got)
	}
}

func TestAddToChatRevealsThreadChat(t *testing.T) {
	st := NewAppState(nil)
	st.Navigate(Route{Kind: RouteThread, ID: "t1"})
	l := st.LayoutForThread("t1")
	main, side := l.Root.FirstLeaf(), l.Root.LastLeaf()
	// Hide Chat behind another tab in its leaf, then maximise the Diffs leaf.
	st.OpenPaneTab("t1", main.ID, PaneTab{Kind: PaneShell})
	st.FocusPaneTab("t1", side.ID, "tab-diffs")
	l.ExpandedPaneID = side.ID
	if main.ActiveTabID == "tab-chat" || l.ActivePaneID != side.ID {
		t.Fatalf("setup: main active=%q, active pane=%q", main.ActiveTabID, l.ActivePaneID)
	}

	st.AddToChat("t1", "quoted")

	if l.ExpandedPaneID != "" {
		t.Fatalf("ExpandedPaneID = %q, want cleared", l.ExpandedPaneID)
	}
	if main.ActiveTabID != "tab-chat" || l.ActivePaneID != main.ID {
		t.Fatalf("chat not revealed: main active=%q, active pane=%q", main.ActiveTabID, l.ActivePaneID)
	}
}

func TestRemoveThreadDropsQueuedQuotes(t *testing.T) {
	st := NewAppState(nil)
	st.AddToChat("t1", "quoted")
	st.RemoveThread("t1")
	if got := st.TakeChatQuotes("t1"); len(got) != 0 {
		t.Fatalf("quotes left after RemoveThread: %+v", got)
	}
}

func TestAddToChatDoesNotCreateLayout(t *testing.T) {
	st := NewAppState(nil)
	st.AddToChat("nested", "quoted")
	if _, ok := st.Layouts["nested"]; ok {
		t.Fatal("AddToChat created a layout for a thread without one")
	}
	if got := st.TakeChatQuotes("nested"); len(got) != 1 {
		t.Fatalf("quote not queued: %+v", got)
	}
}

func quoteTexts(qs []ChatQuote) []string {
	var out []string
	for _, q := range qs {
		out = append(out, q.Text)
	}
	return out
}

func TestAddAnnotationToChatKeepsOrderAndFiles(t *testing.T) {
	st := NewAppState(nil)
	png := []byte("\x89PNG fake")

	st.AddToChat("t1", "quoted")
	st.AddAnnotationToChat("t1", "browser-annotation-1", []byte(`{"kind":"browser-annotation"}`), png)
	st.AddAnnotationToChat("t1", "browser-annotation-2", nil, nil) // nothing to add

	got := st.TakeChatQuotes("t1")
	if len(got) != 2 {
		t.Fatalf("queued %d, want 2: %+v", len(got), got)
	}
	if got[0].Text != "quoted" || got[0].Annotation != nil {
		t.Fatalf("first = %+v, want the plain quote", got[0])
	}
	a := got[1]
	if a.Text != "" || a.Name != "browser-annotation-1" || string(a.Annotation) != `{"kind":"browser-annotation"}` || string(a.Image) != string(png) {
		t.Fatalf("second = %+v, want the annotation with no draft text", a)
	}
}

func TestAddAnnotationToChatRevealsThreadChat(t *testing.T) {
	st := NewAppState(nil)
	st.Navigate(Route{Kind: RouteThread, ID: "t1"})
	l := st.LayoutForThread("t1")
	main, side := l.Root.FirstLeaf(), l.Root.LastLeaf()
	st.FocusPaneTab("t1", side.ID, "tab-diffs")

	st.AddAnnotationToChat("t1", "a", []byte("{}"), nil)

	if main.ActiveTabID != "tab-chat" || l.ActivePaneID != main.ID {
		t.Fatalf("chat not revealed: main active=%q, active pane=%q", main.ActiveTabID, l.ActivePaneID)
	}
}

func TestResetForHubSwitchDropsQueuedQuotes(t *testing.T) {
	st := NewAppState(nil)
	st.AddToChat("t1", "quoted")
	st.AddAnnotationToChat("t1", "a", []byte("{}"), []byte("png"))
	st.ResetForHubSwitch()
	if got := st.TakeChatQuotes("t1"); len(got) != 0 {
		t.Fatalf("quotes left after a hub switch: %+v", got)
	}
}

func TestResetForHubSwitchBumpsHubEpoch(t *testing.T) {
	st := NewAppState(nil)
	before := st.HubEpoch()
	st.ResetForHubSwitch()
	if st.HubEpoch() == before {
		t.Fatal("HubEpoch unchanged by a hub switch")
	}
}
