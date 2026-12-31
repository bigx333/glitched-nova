package mobile

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A chat without an effort of its own runs with the one of the settings, as on
// the desktop, and not with that of the chat before.
func TestPhoneModelNamesTheEffort(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	sh := NewShell()
	sh.DraftEffort = protocol.EffortXHigh
	th := &protocol.Thread{ID: "t", ProviderID: "claude", ModelID: "m"}
	effort := func() protocol.ReasoningEffort {
		_, _, effort, _, _, _, _ := activeComposerConfig(st, sh, th)
		return effort
	}
	if got := effort(); got != protocol.EffortMedium {
		t.Errorf("nothing is set: %q", got)
	}
	st.Preferences.DefaultEffort = protocol.EffortLow
	if got := effort(); got != protocol.EffortLow {
		t.Errorf("the settings say low: %q", got)
	}
	th.Effort = protocol.EffortHigh
	if got := effort(); got != protocol.EffortHigh {
		t.Errorf("the chat says high: %q", got)
	}
}

func diffStatLabel(tt *ui.Tester) string {
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Diff stat ") {
			return a.Name
		}
	}
	return ""
}

func TestPhoneDiffStatOpensDiffs(t *testing.T) {
	_, st, sh, tt := diffsPhone(t)
	sh.openThread(st, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	th, _ := st.FindThread("th-1")
	changed := *th
	for _, c := range []struct {
		stat *protocol.DiffStat
		want string
	}{{nil, ""}, {&protocol.DiffStat{FilesChanged: 1}, ""}, {&protocol.DiffStat{Additions: 1234, Deletions: 56}, "Diff stat +1234 -56"}} {
		changed.DiffStat = c.stat
		st.UpsertThread(changed)
		st.Touch(state.DomainThreads)
		advanceFrames(tt, 100*time.Millisecond)
		if got := diffStatLabel(tt); got != c.want {
			t.Fatalf("%+v shows %q, want %q", c.stat, got, c.want)
		}
	}
	tapByLabel(t, tt, "Diff stat +1234 -56")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "README.md")
	if sh.Page.Key != diffsPage {
		t.Errorf("it leads to %+v", sh.Page)
	}
}

// A swipe that starts on "Jump to latest" scrolls the chat, and isn't a tap.
func TestPhoneSwipeFromJumpToLatest(t *testing.T) {
	_, tt := openLongChat(t, newLongChat(30), nil)
	tt.Scroll(ui.Point{X: 190, Y: 400}, 0, -900)
	advanceFrames(tt, 600*time.Millisecond)
	pill, ok := tt.Find("Jump to latest")
	if !ok {
		t.Fatal("no way to the end")
	}
	place := func() (y float32) {
		for i := range 30 {
			if r, ok := tt.Find(longText(i)); ok {
				return r.Y + float32(i)*10000 // rows above it may come and go
			}
		}
		return 0
	}
	before := place()
	at := pill.Center()
	tt.FingerDown(at)
	for range 10 {
		at.Y += 12
		tt.FingerMove(at)
		advanceFrames(tt, 16*time.Millisecond)
	}
	tt.FingerUp(at)
	advanceFrames(tt, 2*time.Second)
	if after := place(); after == before {
		t.Errorf("the chat stayed at %v", after)
	}
	wantTexts(t, tt, "Jump to latest")
}

// The form that a link filled in opens without the keyboard, with Connect in
// view also while the hubs nearby are listed.
func TestPhonePairingLinkShowsConnect(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Hubs = &mockDiscoverMobileHubs{mockMobileHubs: &mockMobileHubs{st: st}}
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	sh.OfferHub(st, "Nova VPS", "https://vps.ts.net:3773", "NOVA-1234-5678")
	advanceFrames(tt, 700*time.Millisecond)
	if active, _ := tt.TextInputActive(); active {
		t.Error("the keyboard is up")
	}
	if r, ok := tt.Find("Connect"); !ok || r.Y+r.H > 844-34 {
		t.Errorf("Connect is at %v", r)
	}
	if !tt.HasText("Rescan Tailscale for hubs") {
		t.Errorf("the hubs nearby are gone; texts=%q", tt.Texts())
	}
	if err := tt.Click("Hub name"); err != nil {
		t.Fatal(err)
	}
	if active, _ := tt.TextInputActive(); !active {
		t.Error("a tap on a field doesn't open the keyboard")
	}
}
