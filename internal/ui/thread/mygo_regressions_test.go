package thread_test

import (
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// composerHolds reports whether a text field on screen holds text.
func composerHolds(tt *ui.Tester, text string) bool {
	for _, a := range tt.AccessAll() {
		if strings.Contains(a.Value, text) {
			return true
		}
	}
	return false
}

func seedChatThread(st *state.AppState, tid string, msgs ...protocol.Message) {
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Regression thread", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(tid)
	for i := range msgs {
		msgs[i].ThreadID, msgs[i].CreatedAt, msgs[i].UpdatedAt = tid, now, now
	}
	st.ActiveMessages[tid] = msgs
}

// "Add to chat" reaches a composer already on screen, Home's or a thread's.
func TestAddToChatDrainsIntoMountedComposer(t *testing.T) {
	t.Run("ChatView", func(t *testing.T) {
		st := state.NewAppState(&mockBackend{})
		st.Sound.SetMuted(true)
		const tid = "thr-quote-mounted"
		seedChatThread(st, tid)
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			thread.ChatView(st, tid)
		}, 980, 800)
		t.Cleanup(tt.Close)
		st.AddToChat(tid, "quoted for the thread")
		tt.Frame()
		if !composerHolds(tt, "quoted for the thread") {
			t.Fatalf("mounted ChatView composer did not take the quote; access=%+v", tt.AccessAll())
		}
		if q := st.TakeChatQuotes(tid); len(q) != 0 {
			t.Fatalf("quote left queued: %q", q)
		}
	})
	t.Run("HomeView", func(t *testing.T) {
		st := state.NewAppState(&mockBackend{})
		st.Sound.SetMuted(true)
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			thread.HomeView(st)
		}, 1200, 800)
		t.Cleanup(tt.Close)
		st.AddToChat("", "quoted for home")
		tt.Frame()
		if !composerHolds(tt, "quoted for home") {
			t.Fatalf("mounted HomeView composer did not take the quote; access=%+v", tt.AccessAll())
		}
		if q := st.TakeChatQuotes(""); len(q) != 0 {
			t.Fatalf("quote left queued: %q", q)
		}
	})
}

// Requests reconciled from the daemon touch Messages and Threads; the
// takeover stack above the composer must show them without other updates.
func TestTakeoverStackShowsReconciledRequests(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	const tid = "thr-takeover-wake"
	seedChatThread(st, tid)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)
	const title = "Choose session token stores"
	if tt.HasText(title) {
		t.Fatal("takeover shown before any request")
	}
	st.ReconcileRuntimeRequests(tid, []protocol.RuntimeRequest{minimizeTestClarify(tid, "req-wake-1", title, time.Now())}, false)
	tt.Frame()
	if !tt.HasText(title) {
		t.Fatalf("takeover stack did not wake for the reconciled request; texts=%q", tt.Texts())
	}
}

// luminanceRange returns the darkest and brightest luminance in r of img.
func luminanceRange(img *image.RGBA, r ui.Rect) (lo, hi float64) {
	lo, hi = 1, 0
	for y := int(r.Y); y < int(r.Y+r.H); y++ {
		for x := int(r.X); x < int(r.X+r.W); x++ {
			c := img.RGBAAt(x, y)
			l := (0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)) / 255
			lo, hi = min(lo, l), max(hi, l)
		}
	}
	return lo, hi
}

// Mounted messages follow the window from Light to Dark and back: prose
// reads dark on Light and light on Dark, and a code block's surface turns.
func TestChatMarkdownFollowsAppearance(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	const tid = "thr-md-appearance"
	seedChatThread(st, tid, protocol.Message{
		ID: "a1", Role: protocol.RoleAssistant, Status: "complete",
		Text: "Plain prose sentence for contrast.\n\n```go\nfmt.Println(\"hi\")\n```",
	})
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 980, 800)
	t.Cleanup(tt.Close)
	tt.Advance(time.Second)

	check := func(dark bool) {
		t.Helper()
		img := tt.Image()
		prose, ok := tt.Find("Plain prose sentence for contrast.")
		if !ok {
			t.Fatalf("no prose; texts=%q", tt.Texts())
		}
		code, ok := tt.Find("fmt.Println(\"hi\")")
		if !ok {
			t.Fatalf("no code; texts=%q", tt.Texts())
		}
		lo, hi := luminanceRange(img, prose)
		_, codeBgHi := luminanceRange(img, ui.Rect{X: code.X - 6, Y: code.Y + code.H/2, W: 3, H: 1})
		if dark && (hi < 0.5 || codeBgHi > 0.3) {
			t.Fatalf("dark: prose brightest %.2f (want light text), code surface %.2f (want dark)", hi, codeBgHi)
		}
		if !dark && (lo > 0.5 || codeBgHi < 0.7) {
			t.Fatalf("light: prose darkest %.2f (want dark text), code surface %.2f (want light)", lo, codeBgHi)
		}
	}
	check(false)
	tt.SetDark(true)
	tt.Advance(time.Second)
	check(true)
	tt.SetDark(false)
	tt.Advance(time.Second)
	check(false)

	// New custom colors remake the mounted views with them.
	codeSurface := func() color.RGBA {
		t.Helper()
		code, ok := tt.Find("fmt.Println(\"hi\")")
		if !ok {
			t.Fatalf("no code; texts=%q", tt.Texts())
		}
		return tt.Image().RGBAAt(int(code.X-5), int(code.Y+code.H/2))
	}
	before := codeSurface()
	st.BackgroundColor = s.Hex("#fbf7ef")
	st.SurfaceColor = s.Hex("#f3ecdf")
	st.Touch(state.DomainTheme)
	tt.Advance(time.Second)
	if after := codeSurface(); after == before {
		t.Fatalf("code surface stayed %v after new custom colors", after)
	}

	// Applying many distinct custom dark themes must keep dark markdown colors
	// without exhausting MyGo's process-wide LightDark pair table.
	for i := range 120 {
		st.ApplyThemePreset(theme.Preset{
			ID:         fmt.Sprintf("custom-studio-%d", i),
			Appearance: "dark",
			AccentHex:  fmt.Sprintf("#%02x%02x%02x", 80+i, 180-i, 100+i),
			BgHex:      fmt.Sprintf("#%02x%02x%02x", 16+i%32, 18+i/2, 26+i%64),
			SurfaceHex: fmt.Sprintf("#%02x%02x%02x", 24+i%64, 26+i/2, 34+i%64),
		})
		tt.SetDark(true)
		tt.Frame()
	}
	tt.Advance(time.Second)
	check(true)
}
