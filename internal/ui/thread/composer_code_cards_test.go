package thread

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// TestComposerCodeBlockKeysAndSend types a block the T3 Code way: the
// fence and Enter open it, Enter keeps the indent instead of sending, Tab
// indents, trailing blank lines exit it, and Enter then sends the same
// Markdown the draft holds.
func TestComposerCodeBlockKeysAndSend(t *testing.T) {
	_, _, tt, sent := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "look\n")
	tt.Type("```go")
	tt.Key(0, ui.KeyEnter)
	if got := draftValue(tt); got != "look\n```go\n\n```" {
		t.Fatalf("fence + Enter must open a closed block, draft %q", got)
	}
	tt.Type("if x {")
	tt.Key(0, ui.KeyEnter)
	tt.Key(0, ui.KeyTab)
	tt.Type("foo()")
	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 0 {
		t.Fatalf("Enter inside a code block must not send, sent %q", *sent)
	}
	if got := draftValue(tt); got != "look\n```go\nif x {\n  foo()\n  \n```" {
		t.Fatalf("Tab must indent and Enter keep the indent, draft %q", got)
	}
	tt.Key(0, ui.KeyEnter) // a second blank line
	tt.Key(0, ui.KeyEnter) // exits, dropping the blank lines
	if got := draftValue(tt); got != "look\n```go\nif x {\n  foo()\n```\n" {
		t.Fatalf("trailing blank lines must exit the block, draft %q", got)
	}
	tt.Type("after")
	tt.Key(0, ui.KeyEnter)
	want := "look\n```go\nif x {\n  foo()\n```\nafter"
	if len(*sent) != 1 || (*sent)[0] != want {
		t.Fatalf("sent %q, want the draft's Markdown %q", *sent, want)
	}
}

// Tab outside a block is the composer's, as before: it doesn't indent.
func TestComposerTabOutsideCodeBlockUntouched(t *testing.T) {
	_, _, tt, _ := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "prose")
	tt.Key(0, ui.KeyTab)
	if got := draftValue(tt); got != "prose" {
		t.Fatalf("Tab in prose changed the draft: %q", got)
	}
}

// twoBlocksDraft fits the composer's ten lines: 2 is "func main()…", 4
// the prose between the cards, 6 "def call():".
const twoBlocksDraft = "Here is the server:\n```go\nfunc main() { serve(\"0.0.0.0:80\") }\n```\nand the client, between the cards:\n```py\ndef call():\n    return 1\n```\nThanks!"

func TestComposerCodeBlockLanguagePickerRewritesOnlyThatBlock(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t, "enter")
	cs.Draft = twoBlocksDraft
	tt.Frame()
	if _, ok := tt.Find("Code language: Go"); !ok {
		t.Fatalf("first card has no language button; texts %q", tt.Texts())
	}
	if err := tt.Click("Code language: Python"); err != nil {
		t.Fatalf("open second card's picker: %v", err)
	}
	if !tt.HasText("TypeScript") || !tt.HasText("Plain text") {
		t.Fatalf("picker lists no languages: %q", tt.Texts())
	}
	tt.Type("ts")
	if dir := os.Getenv("NOVA_PROOF_DIR"); dir != "" {
		tt.Advance(time.Second) // past the popover's entrance
		writeProofPNG(t, filepath.Join(dir, "composer-code-picker.png"), tt.Image())
	}
	tt.Key(0, ui.KeyEnter) // the alias match leads the list
	want := strings.Replace(twoBlocksDraft, "```py", "```typescript", 1)
	if got := draftValue(tt); got != want {
		t.Fatalf("language pick:\n got %q\nwant %q", got, want)
	}
	if tt.HasText("Search languages") {
		t.Fatalf("picker still open after a pick")
	}
	if _, ok := tt.Find("Code language: TypeScript"); !ok {
		t.Fatalf("button doesn't show the new language")
	}
}

func TestComposerCodeBlockPickerKeepsUnknownLanguage(t *testing.T) {
	_, cs, tt, _ := composerSubmitFixture(t, "enter")
	cs.Draft = "```foobar\nx\n```"
	tt.Frame()
	if err := tt.Click("Code language: foobar"); err != nil {
		t.Fatalf("unknown language button: %v; texts %q", err, tt.Texts())
	}
	if _, ok := tt.Find("foobar"); !ok {
		t.Fatalf("picker dropped the unknown language")
	}
	tt.Type("ru")
	if err := tt.Click("Rust"); err != nil {
		t.Fatalf("pick Rust: %v", err)
	}
	if got := draftValue(tt); got != "```rust\nx\n```" {
		t.Fatalf("draft %q", got)
	}
}

// TestComposerCodeBlocksRenderAsCards renders two blocks with prose
// between them and checks each code line sits on a card while the prose
// does not. With NOVA_PROOF_DIR set it writes the frame there as a PNG.
func TestComposerCodeBlocksRenderAsCards(t *testing.T) {
	for _, dark := range []bool{true, false} {
		name := "light"
		if dark {
			name = "dark"
		}
		t.Run(name, func(t *testing.T) {
			_, cs, tt, _ := composerSubmitFixture(t, "enter")
			tt.SetDark(dark)
			cs.Draft = twoBlocksDraft
			tt.Frame()
			img := tt.Image()
			if dir := os.Getenv("NOVA_PROOF_DIR"); dir != "" {
				writeProofPNG(t, filepath.Join(dir, "composer-code-cards-"+name+".png"), img)
			}
			for _, b := range []string{"Code language: Go", "Code language: Python"} {
				if _, ok := tt.Find(b); !ok {
					t.Fatalf("missing %s", b)
				}
			}
			scale := float32(img.Bounds().Dx()) / 900
			px := func(x, y float32) [3]uint32 {
				r, g, b, _ := img.At(int(x*scale), int(y*scale)).RGBA()
				return [3]uint32{r >> 8, g >> 8, b >> 8}
			}
			// A point near the right edge of each line, inside the cards'
			// reach and past any text.
			ta, ok := tt.Find(submitTestPlaceholder)
			if !ok {
				t.Fatalf("no text area")
			}
			lines := &cs.code.lines
			lineBg := func(line int) [3]uint32 {
				y := ta.Y + composerTextPadTop - cs.code.scroll.Y + (lines.Top(line)+lines.Top(line+1))/2
				return px(ta.X+ta.W-composerTextPadX, y)
			}
			code1, code2, prose := lineBg(2), lineBg(6), lineBg(4)
			if code1 == prose || code2 == prose {
				t.Fatalf("code lines aren't on a card: code %v %v, prose %v", code1, code2, prose)
			}
			if code1 != code2 {
				t.Fatalf("the two cards differ: %v vs %v", code1, code2)
			}
		})
	}
}

func writeProofPNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("proof: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("proof: %v", err)
	}
	t.Logf("wrote %s", path)
}

// Cards ask for a frame only while their buttons move or a big block's
// colors wait: idle, a composer with cards builds no more frames than one
// with prose, whose caret blinks the same.
func TestComposerCodeCardsIdleAsksNoFrames(t *testing.T) {
	idleBuilds := func(draft string) (untouched, afterEdit int) {
		st := state.NewAppState(nil)
		st.Sound.SetMuted(true)
		cs := &composerState{Draft: draft}
		builds := 0
		tt := ui.NewTester(func(c *ui.Context) {
			builds++
			theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
			renderComposer(c, st, cs, composerOptions{KeyPrefix: "idle", IsHome: true})
		}, 900, 500)
		tt.Advance(time.Second)
		settled := builds
		tt.Advance(10 * time.Second)
		untouched = builds - settled
		if err := tt.Click(submitTestPlaceholder); err != nil {
			t.Fatalf("focus: %v", err)
		}
		tt.Type("x")
		tt.Advance(time.Second)
		settled = builds
		tt.Advance(10 * time.Second)
		return untouched, builds - settled
	}
	cardsIdle, cardsEdit := idleBuilds(twoBlocksDraft)
	proseIdle, proseEdit := idleBuilds("just prose\nover a few\nlines")
	if cardsIdle != 0 || cardsIdle != proseIdle {
		t.Fatalf("untouched composer built %d frames in 10s (prose: %d)", cardsIdle, proseIdle)
	}
	if cardsEdit != proseEdit {
		t.Fatalf("after an edit, cards built %d frames in 10s, prose %d", cardsEdit, proseEdit)
	}
}

// While the caret is on an opening fence, its text shows to edit and the
// language button stays off it; Enter into the code brings the button.
func TestComposerCodeLanguageButtonLeavesFenceUnderCaret(t *testing.T) {
	_, _, tt, _ := composerSubmitFixture(t, "enter")
	typeDraft(t, tt, "```go")
	if _, ok := tt.Find("Code language: Go"); ok {
		t.Fatalf("button covers the fence being typed")
	}
	tt.Key(0, ui.KeyEnter)
	if _, ok := tt.Find("Code language: Go"); !ok {
		t.Fatalf("no button once the caret is in the code; texts %q", tt.Texts())
	}
}
