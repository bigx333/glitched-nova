package mobile

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// deleteBackend refuses thread.delete with the next of asks, as the hub does
// until the caller has agreed to what is lost.
type deleteBackend struct {
	*mockMobileBackend
	asks    []protocol.SandboxDeletePreview
	losses  []protocol.WorkLoss // asked about after that
	deletes []protocol.ThreadDeleteParams
}

func (b *deleteBackend) DeleteThread(_ context.Context, p protocol.ThreadDeleteParams) error {
	b.deletes = append(b.deletes, p)
	if len(b.asks) == 0 {
		if len(b.losses) > len(p.Agreed) {
			return protocol.NewWorkLossNeedsConfirm(b.losses...)
		}
		return nil
	}
	ask := b.asks[0]
	b.asks = b.asks[1:]
	return protocol.NewSandboxDeleteNeedsConfirm("Nothing was deleted.", "", ask)
}

var (
	askCurrent = protocol.SandboxDeletePreview{SandboxID: "sb", Name: "atlas-box", Copy: protocol.SandboxCopyCurrent, KeptThreads: 2}
	askLoss    = protocol.SandboxDeletePreview{
		SandboxID: "sb", Name: "atlas-box", Copy: protocol.SandboxCopyFailed, CopyError: "the connection to the sandbox was refused after three attempts",
		KeptThreads: 12, UncopiedThreads: 3, WorkingThreads: 2, ShortenedThreads: 4,
	}
)

const deleteQuestion = `Also delete the sandbox "atlas-box"?`

// deletingPhone is a phone on the chat of a failed thread, whose error offers
// to delete it.
func deletingPhone(t *testing.T, w, h float32, asks ...protocol.SandboxDeletePreview) (*ui.Tester, *state.AppState, *Shell, *deleteBackend) {
	t.Helper()
	be := &deleteBackend{mockMobileBackend: &mockMobileBackend{}, asks: asks}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.Threads = []protocol.Thread{{ID: "thr-last", Title: "Last one", HostID: "local", ProjectID: "proj-1", Status: protocol.ThreadStatusError}}
	sh := &Shell{ActiveThreadID: "thr-last"}
	tt := ui.NewTester(func() { RootView(st, sh) }, w, h)
	t.Cleanup(tt.Close)
	tt.SetInsets(20, 0, 20, 0)
	advanceFrames(tt, time.Second)
	return tt, st, sh, be
}

func tapDelete(t *testing.T, tt *ui.Tester) {
	t.Helper()
	tapByLabel(t, tt, "Delete Thread")
	advanceFrames(tt, time.Second)
}

func TestPhoneAsksBeforeASandboxGoesWithItsLastThread(t *testing.T) {
	tt, st, _, be := deletingPhone(t, 390, 844, askCurrent)
	tapDelete(t, tt)
	if len(be.deletes) != 1 || be.deletes[0].DeleteSandbox {
		t.Fatalf("deletes = %+v", be.deletes)
	}
	if !tt.HasText(deleteQuestion) || !tt.HasText(askCurrent.Consequences()) {
		t.Fatalf("the phone does not ask; texts=%q", tt.Texts())
	}
	r, ok := tt.Find("Delete Sandbox Too")
	if !ok {
		t.Fatal("no way to confirm")
	}
	tapRect(tt, r)
	tapRect(tt, r) // Again, while the sheet goes down.
	advanceFrames(tt, time.Second)
	if want := []protocol.ThreadDeleteParams{{ID: "thr-last"}, {ID: "thr-last", Agreed: []string{askCurrent.AgreeID()}}}; !reflect.DeepEqual(be.deletes, want) {
		t.Errorf("deletes = %+v, want %+v", be.deletes, want)
	}
	if st.Modal != nil || tt.HasText(deleteQuestion) {
		t.Error("the question is still there")
	}
	if _, ok := st.FindThread("thr-last"); ok {
		t.Error("the thread is still listed")
	}
}

var askWork = []protocol.WorkLoss{
	{ID: "a", Path: "/home/user/.glitched-nova/worktrees/atlas/subagent-7f21", Branch: "nova/subagent-7f21", Changed: []string{"internal/store/copy.go", "internal/store/copy_test.go"}, ChangedCount: 2,
		Ignored: []string{".env", "node_modules/"}, IgnoredCount: 2, Commits: []string{"“Copy the store in one go”"}, CommitCount: 1, CommitsKept: true},
	{ID: "b", Path: "/home/user/.glitched-nova/worktrees/atlas/subagent-90cc", Changed: []string{"a.go", "b.go", "c.go", "d.go", "e.go"}, ChangedCount: 23},
}

func TestPhoneAsksBeforeTheWorkOfSubagentsGoes(t *testing.T) {
	tt, st, _, be := deletingPhone(t, 390, 844)
	be.losses = askWork
	tapDelete(t, tt)
	if !tt.HasText("Also delete the work in 2 folders?") || st.Modal == nil || !strings.Contains(st.Modal.Body, "internal/store/copy.go") || len(be.deletes) != 1 {
		t.Fatalf("the phone does not ask; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Delete Work Too")
	advanceFrames(tt, time.Second)
	if want := []protocol.ThreadDeleteParams{{ID: "thr-last"}, {ID: "thr-last", Agreed: []string{"a", "b"}}}; !reflect.DeepEqual(be.deletes, want) {
		t.Errorf("deletes = %+v, want %+v", be.deletes, want)
	}
	if _, ok := st.FindThread("thr-last"); ok {
		t.Error("the thread is still listed")
	}
}

func TestPhoneConfirmationCanBeDeclined(t *testing.T) {
	for name, decline := range map[string]func(*testing.T, *ui.Tester){
		"cancel": func(t *testing.T, tt *ui.Tester) { tapByLabel(t, tt, "Cancel") },
		// MyGo sends Android's back as Escape first.
		"back":        func(_ *testing.T, tt *ui.Tester) { tt.Key(0, ui.KeyEscape) },
		"tap outside": func(_ *testing.T, tt *ui.Tester) { tapRect(tt, ui.Rect{X: 190, Y: 60, W: 10, H: 10}) },
	} {
		t.Run(name, func(t *testing.T) {
			tt, st, sh, be := deletingPhone(t, 390, 844, askCurrent)
			tapDelete(t, tt)
			if !tt.HasText(deleteQuestion) {
				t.Fatal("the question does not show")
			}
			decline(t, tt)
			advanceFrames(tt, time.Second)
			if st.Modal != nil || tt.HasText(deleteQuestion) {
				t.Fatal("the question is still there")
			}
			if len(be.deletes) != 1 {
				t.Fatalf("declining called the hub: %+v", be.deletes)
			}
			if sh.ActiveThreadID != "thr-last" {
				t.Fatal("declining left the chat")
			}
		})
	}
}

func TestPhoneAsksAgainAfterADecline(t *testing.T) {
	tt, _, _, be := deletingPhone(t, 390, 844, askCurrent, askCurrent)
	for n := 1; n <= 2; n++ {
		tapDelete(t, tt)
		if len(be.deletes) != n || !tt.HasText(deleteQuestion) {
			t.Fatalf("time %d: deletes=%+v texts=%q", n, be.deletes, tt.Texts())
		}
		tapByLabel(t, tt, "Cancel")
		advanceFrames(tt, time.Second)
	}
}

func TestPhoneTakesAFastFirstAnswer(t *testing.T) {
	tt, st, _, _ := deletingPhone(t, 390, 844)
	confirmed := 0
	st.Confirm("Really?", "", "Do It", func() { confirmed++ })
	advanceFrames(tt, 100*time.Millisecond)
	tapByLabel(t, tt, "Do It")
	if confirmed != 1 {
		t.Fatalf("confirmed %d times", confirmed)
	}
}

func TestOpenPhoneConfirmationFollowsAppearance(t *testing.T) {
	open := func(dark bool) *ui.Tester {
		tt, st, _, _ := deletingPhone(t, 390, 844)
		tt.SetDark(dark)
		st.Confirm("Remove file?", "This cannot be undone.", "Remove", func() {})
		advanceFrames(tt, time.Second)
		return tt
	}
	for _, dark := range []bool{true, false} {
		tt, fresh := open(!dark), open(dark)
		tt.SetDark(dark)
		tt.Advance(time.Second) // Let the button colors finish fading.
		got, want := tt.Image(), fresh.Image()
		for _, text := range []string{"Remove file?", "This cannot be undone.", "Remove", "Cancel"} {
			r, ok := tt.Find(text)
			ref, found := fresh.Find(text)
			if !ok || !found {
				t.Fatalf("missing %q in the open sheet", text)
			}
			if !maps.Equal(colorsIn(got, r), colorsIn(want, ref)) {
				t.Errorf("dark=%t: %q differs from a sheet opened in this appearance", dark, text)
			}
		}
	}
}

// The sandbox can go offline after the first question. Taps meant for that one
// must not answer the second, however fast the hub is.
func TestPhoneAsksAgainWhenHistoryWouldBeLost(t *testing.T) {
	tt, _, _, be := deletingPhone(t, 390, 844, askCurrent, askLoss)
	tapDelete(t, tt)
	confirm, ok := tt.Find("Delete Sandbox Too")
	if !ok {
		t.Fatal("no way to confirm")
	}
	for range 4 {
		tapRect(tt, confirm)
		advanceFrames(tt, 50*time.Millisecond)
	}
	advanceFrames(tt, time.Second)
	if n := len(be.deletes); n != 2 || !slices.Equal(be.deletes[1].Agreed, []string{askCurrent.AgreeID()}) {
		t.Fatalf("the taps on the first question answered the second: %+v", be.deletes)
	}
	if !tt.HasText(askLoss.Consequences()) {
		t.Fatalf("the loss is not named; texts=%q", tt.Texts())
	}
	if _, open := tt.AccessByRole(ui.RoleHeading, "Access"); open {
		t.Fatal("a tap went through to the chat")
	}
	tapByLabel(t, tt, "Delete Sandbox Too")
	advanceFrames(tt, time.Second)
	if n := len(be.deletes); n != 3 || !slices.Equal(be.deletes[2].Agreed, []string{askLoss.AgreeID()}) || be.deletes[2].DeleteSandbox {
		t.Errorf("deletes = %+v", be.deletes)
	}
}

func TestPhoneAsksAgainAboutWorkingChats(t *testing.T) {
	working, unknown := askCurrent, askCurrent
	working.WorkingThreads, unknown.WorkingUnknown = 1, true
	tt, _, _, be := deletingPhone(t, 390, 844, working, unknown)
	tapDelete(t, tt)
	for i, warning := range []string{"1 chat is still working and will be stopped", "Nova can't tell whether any chats are still working"} {
		if !tt.HasText(warning) {
			t.Fatalf("missing %q in %q", warning, tt.Texts())
		}
		tapByLabel(t, tt, "Delete Sandbox Too")
		advanceFrames(tt, time.Second)
		want := []protocol.SandboxDeletePreview{working, unknown}[i]
		if len(be.deletes) != i+2 || be.deletes[i+1].DeleteSandbox || !slices.Equal(be.deletes[i+1].Agreed, []string{want.AgreeID()}) {
			t.Fatalf("deletes = %+v", be.deletes)
		}
	}
}

func TestPhoneConfirmationShowsAboveAnOpenSheet(t *testing.T) {
	tt, st, sh, _ := deletingPhone(t, 390, 844)
	sh.ModelSheetOpen = true
	sh.Sync()
	advanceFrames(tt, time.Second)
	confirmed := 0
	st.Confirm("Really?", "It is gone after that.", "Do It", func() { confirmed++ })
	advanceFrames(tt, time.Second)
	tapByLabel(t, tt, "Do It")
	advanceFrames(tt, time.Second)
	if confirmed != 1 {
		t.Fatalf("confirmed %d times; texts=%q", confirmed, tt.Texts())
	}
	if !sh.ModelSheetOpen {
		t.Error("the sheet below closed too")
	}
	st.Confirm("Really?", "It is gone after that.", "Do It", func() { confirmed++ })
	advanceFrames(tt, time.Second)
	tt.Key(0, ui.KeyEscape)
	advanceFrames(tt, time.Second)
	if st.Modal != nil || tt.HasText("Really?") || !sh.ModelSheetOpen || confirmed != 1 {
		t.Errorf("back: modal=%v sheet=%v confirmed=%d", st.Modal, sh.ModelSheetOpen, confirmed)
	}
}

// On the smallest phone the text scrolls and the buttons stay in reach.
func TestPhoneConfirmationFitsASmallPhone(t *testing.T) {
	const w, h = 320, 568
	tt, _, _, _ := deletingPhone(t, w, h, askLoss)
	tapDelete(t, tt)
	confirm, found := tt.Find("Delete Sandbox Too")
	cancel, found2 := tt.Find("Cancel")
	if !found || !found2 {
		t.Fatalf("buttons missing; texts=%q", tt.Texts())
	}
	for name, r := range map[string]ui.Rect{"confirm": confirm, "cancel": cancel} {
		if r.X < 0 || r.X+r.W > w || r.Y < 0 || r.Y+r.H > h-20 {
			t.Errorf("%s at %+v does not fit", name, r)
		}
	}
	i := slices.IndexFunc(tt.Texts(), func(s string) bool { return strings.HasSuffix(s, askLoss.Consequences()) })
	if i < 0 {
		t.Fatalf("no text; texts=%q", tt.Texts())
	}
	text := tt.Texts()[i]
	body, found := tt.Find(text)
	if !found || body.X < 0 || body.X+body.W > w {
		t.Fatalf("the text does not fit: %+v", body)
	}
	if body.Y+body.H <= confirm.Y {
		t.Fatal("this text is meant to be too long for the screen")
	}
	tt.Scroll(ui.Point{X: w / 2, Y: confirm.Y - 60}, 0, 2000)
	advanceFrames(tt, time.Second)
	if body, _ = tt.Find(text); body.Y+body.H > confirm.Y {
		t.Errorf("the text ends at %v, behind the buttons at %v", body.Y+body.H, confirm.Y)
	}
}

func TestPhoneRemovesASandboxOfAnotherLogin(t *testing.T) {
	ask := askLoss
	ask.SandboxID, ask.OnlyRemove, ask.MadeWith = "sb", true, "ann"
	tt, _, _, be := deletingPhone(t, 390, 844, ask)
	tapDelete(t, tt)
	if !tt.HasText(`Also remove "atlas-box" from Nova?`) || tt.HasText("Delete Sandbox Too") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Remove from Nova Too")
	advanceFrames(tt, time.Second)
	if want := []protocol.ThreadDeleteParams{{ID: "thr-last"}, {ID: "thr-last", RemoveSandboxes: []string{"sb"}, Agreed: []string{"sandbox-remove:sb"}}}; !reflect.DeepEqual(be.deletes, want) {
		t.Errorf("deletes = %+v, want %+v", be.deletes, want)
	}
}
