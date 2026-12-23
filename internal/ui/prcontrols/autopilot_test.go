package prcontrols

import (
	"context"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type backend struct {
	state.BaseBackend
	a        protocol.PRAutopilot
	triggers int
}

func (b *backend) Call(_ context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodPRAutopilotSet:
		p := params.(protocol.PRAutopilotSetParams)
		b.a.ThreadID, b.a.PRNumber, b.a.RepoFullName = p.ThreadID, p.PRNumber, p.RepoFullName
		if p.Enabled != nil {
			b.a.Enabled = *p.Enabled
		}
		if p.AutoReviewEnabled != nil {
			b.a.AutoReviewEnabled = *p.AutoReviewEnabled
		}
	case protocol.MethodPRAutopilotTrigger:
		b.triggers++
	}
	*result.(*protocol.PRAutopilot) = b.a
	return nil
}

func TestAutopilotControlsLiveAndWrap(t *testing.T) {
	b := &backend{}
	st := state.NewAppState(b)
	pr := protocol.PullRequest{Number: 4, RepoFullName: "org/repo"}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			ui.Dynamic(func() { st.Track(state.DomainData); Render(st, "auto", "th", pr) })
		})
	}, 205, 160)
	tt.Frame()
	for _, label := range []string{"Autopilot", "Auto-Review", "Recheck pull request"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
	}
	if b.a.ThreadID != "th" || !b.a.Enabled || !b.a.AutoReviewEnabled || b.triggers != 1 || !tt.HasText("Watching") {
		t.Fatal(b.a, b.triggers, tt.Texts())
	}
	b.a.ReadinessStatus, b.a.ReadinessReason = protocol.PRWaiting, protocol.PRChecks
	st.ApplyHint(protocol.HintEvent{Table: protocol.TablePRAutopilot, EntityID: "th"})
	tt.Frame()
	if !tt.HasText("CI running") {
		t.Fatal(tt.Texts())
	}
	b.a.NeedsUser, b.a.ReadinessStatus = true, protocol.PRReviewFailed
	st.ApplyHint(protocol.HintEvent{Table: protocol.TablePRAutopilot, EntityID: "th"})
	tt.Frame()
	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		tt.Advance(time.Second)
		var rects []ui.Rect
		for _, label := range []string{"Autopilot", "Auto-Review", "Review failed", "Recheck pull request"} {
			r, ok := tt.Find(label)
			if !ok || r.X < 0 || r.X+r.W > 205 || r.Y+r.H > 160 || r.W <= 0 || r.H <= 0 {
				t.Fatalf("%s clipped %+v %v", label, r, tt.Texts())
			}
			for _, q := range rects {
				if q.X < r.X+r.W && r.X < q.X+q.W && q.Y < r.Y+r.H && r.Y < q.Y+q.H {
					t.Fatalf("%s overlaps %+v %+v", label, r, q)
				}
			}
			rects = append(rects, r)
		}
	}
	if len(tt.Untracked()) > 0 || len(tt.StaticEffects()) > 0 {
		t.Error(tt.Untracked(), tt.StaticEffects())
	}
}
