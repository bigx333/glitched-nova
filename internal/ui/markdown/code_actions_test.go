package markdown

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

func TestCodeBlockWithActionsRendersAndFiresCallback(t *testing.T) {
	const src = "```bash\necho hello\n```\n"
	var ran []string
	showAction := ui.NewSignal(true)

	o := &Options{
		CodeBlock: func(b *CodeBlockView) {
			CodeBlockWithActions(b, func() {
				ui.Show(showAction, func() {
					ui.ButtonBase().
						Label("Run in terminal").
						OnClick(func() {
							ran = append(ran, b.Code())
						}).
						Children(func() {
							theme.Icon("play", theme.IconControl, style.Palette.Text)
							ui.Text("Run")
						})
				})
			})
		},
	}

	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			View(src, o)
		})
	}, 600, 300)
	tt.Frame()

	if !tt.HasText("bash") || !tt.HasText("Run") || !tt.HasText("Copy") {
		t.Fatalf("header missing expected labels: %q", tt.Texts())
	}

	if err := tt.Click("Run"); err != nil {
		t.Fatalf("click Run: %v", err)
	}
	tt.Frame()
	if len(ran) != 1 || ran[0] != "echo hello\n" {
		t.Fatalf("Run callback got %q, want [\"echo hello\\n\"]", ran)
	}

	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	tt.Frame()
	if got := tt.Clipboard(); got != "echo hello\n" {
		t.Fatalf("Copy clipboard = %q, want %q", got, "echo hello\n")
	}

	showAction.Set(false)
	tt.Frame()
	if tt.HasText("Run") {
		t.Fatalf("Run action still visible after hiding: %q", tt.Texts())
	}
	showAction.Set(true)
	tt.Frame()
	if err := tt.Click("Run"); err != nil {
		t.Fatalf("click restored Run: %v", err)
	}
	tt.Frame()
	if len(ran) != 2 {
		t.Fatalf("Run callback count = %d after restore, want 2", len(ran))
	}
}

func TestDefaultCodeBlockUnchanged(t *testing.T) {
	const src = "```go\nfmt.Println(\"ok\")\n```\n"
	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			View(src, nil)
		})
	}, 600, 300)
	tt.Frame()

	if !tt.HasText("go") || !tt.HasText("Copy") || !tt.HasText(`fmt.Println("ok")`) {
		t.Fatalf("DefaultCodeBlock texts = %q", tt.Texts())
	}
	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	tt.Frame()
	if got := tt.Clipboard(); got != "fmt.Println(\"ok\")\n" {
		t.Fatalf("Copy clipboard = %q", got)
	}
}
