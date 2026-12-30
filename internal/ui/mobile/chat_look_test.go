package mobile

import (
	"image"
	"image/color"
	"maps"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const lookThread = "th-look"

// lookChat is a phone in a theme that shows a chat whose last run ended with an
// error. If asks, a request there waits for the user's answer.
func lookChat(t *testing.T, mode string, asks bool) (*state.AppState, *mockMobileBackend, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.ThemeMode = mode
	now := time.Now()
	st.Threads = append(st.Threads, protocol.Thread{ID: lookThread, HostID: "h", Title: "Looks", Status: protocol.ThreadStatusIdle, UpdatedAt: now})
	st.Hosts = append(st.Hosts, protocol.Host{ID: "h", Name: "workshop", Status: protocol.HostStatusOnline})
	st.ActiveMessages[lookThread] = []protocol.Message{
		{ID: "m1", ThreadID: lookThread, Role: protocol.RoleUser, Status: "complete", Text: "Build it", CreatedAt: now, UpdatedAt: now},
		{ID: "m2", ThreadID: lookThread, Role: protocol.RoleAssistant, Status: "error", Text: "no space left", CreatedAt: now, UpdatedAt: now},
	}
	be.messages = map[string][]protocol.Message{lookThread: st.ActiveMessages[lookThread]}
	if asks {
		st.ActiveRequests[lookThread] = []protocol.RuntimeRequest{{ID: "r1", ThreadID: lookThread, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash", ToolName: "Bash", Command: "make paint", CreatedAt: now}}
	}
	sh := NewShell()
	messagesLoaded(st, sh, lookThread)
	tt := newPhoneTester(t, st, sh)
	tt.SetReduceMotion(true)
	sh.openThread(st, lookThread)
	tt.Frame()
	tt.Advance(time.Second)
	return st, be, tt
}

// colorsIn counts the pixels of each color within r.
func colorsIn(img *image.RGBA, r ui.Rect) map[color.RGBA]int {
	scale := float32(img.Bounds().Dx()) / 390
	n := map[color.RGBA]int{}
	for y := int(r.Y * scale); y < int((r.Y+r.H)*scale); y++ {
		for x := int(r.X * scale); x < int((r.X+r.W)*scale); x++ {
			n[img.RGBAAt(x, y)]++
		}
	}
	return n
}

// A chat that is open while the theme changes looks like one that is opened
// after that.
func TestChatFollowsTheTheme(t *testing.T) {
	for _, asks := range []bool{false, true} {
		st, _, tt := lookChat(t, "light", asks)
		st.ThemeMode = "dark"
		st.Touch(state.DomainTheme)
		tt.Frame()
		tt.Advance(time.Second)
		_, _, fresh := lookChat(t, "dark", asks)
		texts := []string{"exclamationmark.triangle", "Run ended with an error.", "no space left", "Retry"}
		if asks {
			texts = append(texts, "Allow Bash", "make paint", "Later")
		}
		got, want := tt.Image(), fresh.Image()
		for _, text := range texts {
			r, ok := tt.Find(text)
			if r2, ok2 := fresh.Find(text); !ok || !ok2 || r != r2 {
				t.Fatalf("%q is at %v, not %v; texts=%q", text, r, r2, tt.Texts())
			}
			a, b := colorsIn(got, r), colorsIn(want, r)
			for c, n := range b {
				if a[c] != n {
					t.Errorf("%q isn't as one that is opened in dark: %v shows %d times, not %d", text, c, a[c], n)
					break
				}
			}
		}
	}
}

// The letter of a chosen answer and what is behind it are of one theme.
func TestChosenAnswerFollowsTheTheme(t *testing.T) {
	look := func(accent string) (*state.AppState, *ui.Tester) {
		st, _, tt := lookChat(t, "light", false)
		st.Accent = accent
		st.ActiveRequests[lookThread] = []protocol.RuntimeRequest{{
			ID: "r1", ThreadID: lookThread, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "Where to?", CreatedAt: time.Now(),
			Questions: []protocol.ClarifyQuestion{{ID: "q", Options: []protocol.ClarifyOption{{ID: "n", Label: "North"}, {ID: "s", Label: "South"}}}},
		}}
		st.Touch(state.DomainTheme, state.DomainThreads, state.DomainMessages)
		tt.Frame()
		tapByLabel(t, tt, "South")
		tt.Advance(time.Second)
		return st, tt
	}
	st, tt := look("Violet")
	before := tt.Image()
	st.Accent = "Orange"
	st.Touch(state.DomainTheme)
	tt.Frame()
	tt.Advance(time.Second)
	_, fresh := look("Orange")
	for _, letter := range []string{"A", "B"} {
		r, ok := tt.Find(letter)
		if r2, ok2 := fresh.Find(letter); !ok || !ok2 || r != r2 {
			t.Fatalf("%s is at %v, not %v; texts=%q", letter, r, r2, tt.Texts())
		}
		r = ui.Rect{X: r.X - 4, Y: r.Y, W: r.W + 8, H: r.H}
		was, got, want := colorsIn(before, r), colorsIn(tt.Image(), r), colorsIn(fresh.Image(), r)
		if !maps.Equal(got, want) {
			t.Errorf("%s has the colors %v, not %v", letter, got, want)
		}
		if letter == "B" && maps.Equal(was, want) {
			t.Error("the two accents look the same")
		}
	}
}

// The header's dot says that the chat waits for the user, as the Inbox does.
func TestChatHeaderDot(t *testing.T) {
	for _, asks := range []bool{false, true} {
		_, _, tt := lookChat(t, "light", asks)
		name, ok := tt.Find("workshop")
		if !ok {
			t.Fatalf("no machine's name; texts=%q", tt.Texts())
		}
		amber := theme.LightPalette(style.Color{}).Amber
		n := colorsIn(tt.Image(), ui.Rect{X: name.X - 14, Y: name.Y, W: 12, H: name.H})[color.RGBA{amber.R, amber.G, amber.B, 255}]
		if (n > 0) != asks {
			t.Errorf("waits %v: %d amber pixels beside the machine's name", asks, n)
		}
	}
}

// The card retries its own message, and never stops a run or another retry.
func TestErrorCardRetries(t *testing.T) {
	st, be, tt := lookChat(t, "light", false)
	retries := func() (n int) {
		_ = tt.Click("Retry") // nothing happens if it is off
		tt.Frame()
		be.mu.Lock()
		defer be.mu.Unlock()
		for _, call := range be.rpcCalls {
			if p, ok := call.Params.(protocol.MessageRetryParams); ok && p.ThreadID == lookThread && p.MessageID == "m2" {
				n++
			}
		}
		return n
	}
	th, _ := st.FindThread(lookThread)
	for _, busy := range []func(){
		func() { th.Status = protocol.ThreadStatusWorking },
		func() { th.Status = protocol.ThreadStatusWaiting },
		func() { th.ActiveRunID = "run" },
	} {
		was := *th
		busy()
		st.Touch(state.DomainThreads)
		tt.Frame()
		if n := retries(); n != 0 {
			t.Errorf("status %s, run %q: retried", th.Status, th.ActiveRunID)
		}
		*th = was
		st.Touch(state.DomainThreads)
		tt.Frame()
	}
	end := st.Retries.Begin(lookThread)
	tt.Frame()
	if n := retries(); n != 0 {
		t.Error("retried while a retry is on its way")
	}
	end()
	tt.Frame()
	if n := retries(); n != 1 {
		t.Errorf("%d retries", n)
	}
}
