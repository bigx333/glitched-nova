package thread_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// Every kind of card in a chat that is open while the appearance changes looks
// like one that is opened after that.
func TestChatCardsFollowAppearance(t *testing.T) {
	const tid = "thr-live-colors"
	request := func(kind protocol.RuntimeRequestKind, fill func(*protocol.RuntimeRequest)) func(*state.AppState) {
		return func(st *state.AppState) {
			req := protocol.RuntimeRequest{ID: "r", ThreadID: tid, Kind: kind, Status: protocol.RequestStatusPending, Title: "Decide", Description: "Why it asks", CreatedAt: time.Now()}
			fill(&req)
			st.ActiveRequests[tid] = []protocol.RuntimeRequest{req}
		}
	}
	permission := request(protocol.RequestKindPermission, func(r *protocol.RuntimeRequest) { r.ToolName, r.Command = "Bash", "make paint" })
	for name, c := range map[string]struct {
		seed  func(*state.AppState)
		click string // opens the card, by the start of its text
		texts []string
	}{
		"tools": {
			seed: func(st *state.AppState) {
				now := time.Now()
				st.ActiveTurnItems[tid] = []protocol.TurnItem{
					{ID: "i1", ThreadID: tid, RunID: "run", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone, ToolName: "edit_file", Title: "Update a.go", InputSummary: "two files", TouchedPaths: []string{"pkg/a.go", "lib/b.go"}, DurationMs: 4200, CreatedAt: now, UpdatedAt: now},
					{ID: "i2", ThreadID: tid, RunID: "run", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseFailed, ToolName: "bash", Title: "make test", Error: "exit 1", CreatedAt: now, UpdatedAt: now},
					{ID: "i3", ThreadID: tid, RunID: "run", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseRunning, ToolName: "bash", Title: "make paint", CreatedAt: now, UpdatedAt: now},
				}
			},
			click: "Edited 2 files, ran 2 commands",
			texts: []string{"Edited two files and 1 more", "4.2s", "make test", "failed", "make paint", "Open diff for pkg/a.go", "a.go", "pkg/", "b.go", "lib/"},
		},
		"notification": {
			seed: func(st *state.AppState) {
				now := time.Now()
				st.ActiveTurnItems[tid] = []protocol.TurnItem{{ID: "n", ThreadID: tid, RunID: "run", Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone, Title: "Crew is done", OutputPreview: "It built the thing", CreatedAt: now, UpdatedAt: now}}
			},
			texts: []string{"Crew is done", "It built the thing"},
		},
		"error": {
			seed: func(st *state.AppState) {
				st.ActiveMessages[tid][1].Status, st.ActiveMessages[tid][1].Text = "error", "no space left"
			},
			texts: []string{"exclamationmark.triangle", "no space left"},
		},
		"visual": {
			seed: func(st *state.AppState) {
				now := time.Now()
				st.ActiveTurnItems[tid] = []protocol.TurnItem{{ID: "v", ThreadID: tid, RunID: "run", Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseFailed, ToolName: "mcp_nova_show_visual", InputSummary: `{"title":"Broken Chart"}`, Error: "no such color", CreatedAt: now, UpdatedAt: now}}
			},
			texts: []string{"exclamationmark.triangle", "Broken Chart", "· no such color"},
		},
		"permission": {seed: permission, texts: []string{"Why it asks", "$ make paint"}},
		"minimized":  {seed: permission, click: "Minimize", texts: []string{"Needs you", "1/1", "Decide"}},
		"question": {
			seed: request(protocol.RequestKindClarify, func(r *protocol.RuntimeRequest) {
				r.Questions = []protocol.ClarifyQuestion{{ID: "q", Prompt: "Where to?", AllowOther: true, MultiSelect: true, Options: []protocol.ClarifyOption{{ID: "n", Label: "North", Description: "Cold", Recommended: true}, {ID: "s", Label: "South"}}}}
			}),
			texts: []string{"Needs you", "1/1", "Decide", "Why it asks", "Where to?", "Select one or more options", "North", "Cold", "· Recommended", "Other"},
		},
		"values": {
			seed: request(protocol.RequestKindEnvRequest, func(r *protocol.RuntimeRequest) {
				r.EnvFields, r.EnvFile = []protocol.EnvRequestField{{Key: "API_KEY", Description: "From the console", Required: true}}, ".env"
			}),
			texts: []string{"Why it asks", "API_KEY *", "From the console", "Enter API_KEY"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			open := func(dark bool) (*ui.Tester, *ui.Signal[bool]) {
				st := state.NewAppState(&mockBackend{})
				st.Sound.SetMuted(true)
				seedChatThread(st, tid,
					protocol.Message{ID: "u", Role: protocol.RoleUser, Status: "complete", Text: "Build it"},
					protocol.Message{ID: "a", RunID: "run", Role: protocol.RoleAssistant, Status: "complete", Text: "Built."})
				c.seed(st)
				var appearance *ui.Signal[bool]
				tt := ui.NewTester(func() {
					// As in the app: a chat opened in dark is never light, and a new
					// theme doesn't make an open one again.
					appearance = ui.NewSignal(dark)
					ui.Effect(func() { theme.ApplyThemeWithOverrides(appearance.Get(), theme.Overrides{}) })
					ui.Untrack(func() ui.Element { return thread.ChatView(st, tid) })
				}, 980, 1000)
				t.Cleanup(tt.Close)
				tt.SetReduceMotion(true)
				tt.Advance(time.Second)
				if c.click != "" {
					i := slices.IndexFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, c.click) })
					if i < 0 {
						t.Fatalf("no %q; texts=%q", c.click, tt.Texts())
					}
					if err := tt.Click(tt.Texts()[i]); err != nil {
						t.Fatal(err)
					}
					tt.MoveTo(ui.Point{})
					tt.Advance(time.Second)
				}
				return tt, appearance
			}
			tt, appearance := open(false)
			fresh, _ := open(true)
			appearance.Set(true)
			tt.Advance(time.Second)
			got, want := tt.Image(), fresh.Image()
			for _, text := range c.texts {
				r, ok := tt.Find(text)
				if r2, ok2 := fresh.Find(text); !ok || !ok2 || r != r2 {
					t.Errorf("%q is at %v, not %v; texts=%q", text, r, r2, tt.Texts())
					continue
				}
				off := 0
				for y := int(r.Y); y < int(r.Y+r.H); y++ {
					for x := int(r.X); x < int(r.X+r.W); x++ {
						if got.RGBAAt(x, y) != want.RGBAAt(x, y) {
							off++
						}
					}
				}
				if off > 0 {
					t.Errorf("%q isn't as in a chat opened in dark: %d pixels differ", text, off)
				}
			}
			if !slices.Equal(got.Pix, want.Pix) {
				t.Errorf("the chat isn't as one opened in dark")
			}
		})
	}
}
