package mobile

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

func modelSheetPhone(t *testing.T, width float32) (*Shell, *ui.Tester) {
	t.Helper()
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.SetProviders(manyProviders())
	st.UpsertThread(protocol.Thread{ID: "x", Title: "Kirk", ProviderID: "claude", ModelID: "claude-opus-4-6", Effort: protocol.EffortHigh, Status: protocol.ThreadStatusIdle})
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	tt.Resize(width, 700)
	sh.openThread(st, "x")
	sh.ModelSheetOpen = true
	sh.Sync()
	advanceFrames(tt, time.Second)
	return sh, tt
}

// However many providers and models there are, the effort and the speed are on
// screen, under the lists, and stay where they are for another provider.
func TestModelSheetKeepsTheEffortInView(t *testing.T) {
	check := func(name string, width float32) {
		_, tt := modelSheetPhone(t, width)
		var before ui.Rect
		for _, lab := range []string{"Anthropic", "Opencode", "xAI"} {
			tapRect(tt, findRect(t, tt, lab))
			advanceFrames(tt, 300*time.Millisecond)
			slider, _ := tt.AccessByRole(ui.RoleSlider, "Effort")
			effort, smarter, fast := slider.Bounds, findRect(t, tt, "Smarter"), findRect(t, tt, "Fast")
			if smarter.Y+smarter.H > 700 || effort.H < HitMin || fast.H < HitMin || fast.X+fast.W > width {
				t.Errorf("%s, %s: effort %+v, Smarter %+v, Fast %+v", name, lab, effort, smarter, fast)
			}
			if before != (ui.Rect{}) && effort != before {
				t.Errorf("%s, %s: the effort moved from %+v to %+v", name, lab, before, effort)
			}
			before = effort
		}
	}
	for _, w := range []float32{320, 360, 430} {
		check("usual text", w)
	}
	largerText(t, 1.3)
	check("larger text", 320)
}

// The last model of a long list can be scrolled to and chosen.
func TestModelSheetScrollsEachList(t *testing.T) {
	sh, tt := modelSheetPhone(t, 360)
	tapByLabel(t, tt, "Opencode")
	advanceFrames(tt, 300*time.Millisecond)
	rail, first := findRect(t, tt, "Anthropic"), findRect(t, tt, "Model 0 with a longer name")
	tt.Scroll(ui.Point{X: first.X + first.W/2, Y: first.Y + first.H/2}, 0, 5000)
	advanceFrames(tt, time.Second)
	if now := findRect(t, tt, "Anthropic"); now != rail {
		t.Errorf("the providers moved from %+v to %+v", rail, now)
	}
	tapByLabel(t, tt, "Model 23 with a longer name")
	advanceFrames(tt, 300*time.Millisecond)
	if sh.DraftProviderID != "opencode" || sh.DraftModelID != "m23" {
		t.Errorf("it chose %q of %q", sh.DraftModelID, sh.DraftProviderID)
	}
}

// A provider without models says why, or offers its default.
func TestModelSheetSaysWhyThereAreNoModels(t *testing.T) {
	sh, tt := modelSheetPhone(t, 360)
	tt.Resize(360, 1000) // all providers without scrolling
	advanceFrames(tt, time.Second)
	for lab, want := range map[string]string{
		"Antigravity": "Run agy acp --login",
		"xAI":         "grok: executable file not found in $PATH",
		"Copilot":     "Not logged in",
		"Cursor":      "Cursor Default",
	} {
		tapRect(tt, findRect(t, tt, lab))
		advanceFrames(tt, 200*time.Millisecond)
		if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, want) }) {
			t.Errorf("%s doesn't say %q; texts=%q", lab, want, tt.Texts())
		}
	}
	// It opens at the provider in use again.
	for _, open := range []bool{false, true} {
		sh.ModelSheetOpen = open
		sh.Sync()
		advanceFrames(tt, time.Second)
	}
	findRect(t, tt, "Claude Sonnet 4.5")
}

// Where the room is short, the name loses the maker before what tells the
// model from its others.
func TestModelNameLosesItsMakerFirst(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.SetProviders(galProviders())
	st.UpsertThread(protocol.Thread{ID: "x", Title: "Kirk", ProviderID: "claude", ModelID: "claude-opus-4-6", Effort: protocol.EffortMedium, Status: protocol.ThreadStatusIdle})
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, "x")
	for _, w := range []float32{430, 360, 430} {
		tt.Resize(w, 800)
		advanceFrames(tt, 200*time.Millisecond)
		texts := tt.Texts()
		if short, long := slices.Contains(texts, "Opus 4.6"), slices.Contains(texts, "Claude Opus 4.6"); short != (w == 360) || long != (w == 430) {
			t.Errorf("%v wide: short name %v, long name %v", w, short, long)
		}
		findRect(t, tt, "Model Claude Opus 4.6 · Medium")
	}
	for in, want := range map[string]string{"Claude Opus 4.6": "Opus 4.6", "GPT-5 Codex": "GPT-5 Codex", "Claude ": "Claude "} {
		if got := withoutMaker(in); got != want {
			t.Errorf("%q becomes %q", in, got)
		}
	}
}

// The search is there, and waits for a tap to open the keyboard. It finds the
// models of every provider.
func TestModelSheetSearch(t *testing.T) {
	sh, tt := modelSheetPhone(t, 360)
	if tt.Focused("Search models") {
		t.Fatal("the search has the keyboard as the sheet opens")
	}
	tapByLabel(t, tt, "Search models")
	if !tt.Focused("Search models") {
		t.Fatal("a tap doesn't start the search")
	}
	tt.Type("openai gpt")
	advanceFrames(tt, 200*time.Millisecond)
	if texts := tt.Texts(); slices.Contains(texts, "Claude Sonnet 4.5") || !slices.Contains(texts, "GPT-5.3 Codex") {
		t.Fatalf("found %q", texts)
	}
	tapByLabel(t, tt, "GPT-5.3 Codex")
	advanceFrames(tt, 300*time.Millisecond)
	if sh.DraftProviderID != "codex" || sh.DraftText != "" {
		t.Errorf("it chose %q of %q, and the message has %q", sh.DraftModelID, sh.DraftProviderID, sh.DraftText)
	}
	// The model shows among those of its provider, with the effort.
	findRect(t, tt, "Provider")
	findRect(t, tt, "Smarter")
}

// A model without effort levels has no effort, here and in the message box, and
// the lists stay where they are.
func TestModelSheetWithoutEffortLevels(t *testing.T) {
	_, tt := modelSheetPhone(t, 360)
	before := findRect(t, tt, "Claude Haiku 4.5")
	tapByLabel(t, tt, "Claude Haiku 4.5")
	advanceFrames(tt, 300*time.Millisecond)
	if _, ok := tt.AccessByRole(ui.RoleSlider, "Effort"); ok || slices.Contains(tt.Texts(), "High") {
		t.Errorf("there is an effort for it; texts=%q", tt.Texts())
	}
	if after := findRect(t, tt, "Claude Haiku 4.5"); after != before {
		t.Errorf("its row moved from %+v to %+v", before, after)
	}
}

// The keyboard's Search key takes the first model found and closes the
// keyboard, which hides the effort. Without one it stays.
func TestModelSheetSearchKey(t *testing.T) {
	sh, tt := modelSheetPhone(t, 360)
	if tt.Focused("Search models") {
		t.Fatal("the sheet opened with the keyboard")
	}
	tapByLabel(t, tt, "Search models")
	tt.Type("no such model")
	tt.Key(0, ui.KeyEnter)
	advanceFrames(tt, 200*time.Millisecond)
	if !tt.Focused("Search models") || sh.DraftModelID != "claude-opus-4-6" {
		t.Fatalf("without a hit: focused %v, model %q", tt.Focused("Search models"), sh.DraftModelID)
	}
	tapByLabel(t, tt, "Clear search")
	tapByLabel(t, tt, "Search models")
	tt.Type("model 7")
	tt.Key(0, ui.KeyEnter)
	advanceFrames(tt, 200*time.Millisecond)
	if tt.Focused("Search models") || sh.DraftModelID != "m7" {
		t.Errorf("with a hit: focused %v, model %q", tt.Focused("Search models"), sh.DraftModelID)
	}
}
