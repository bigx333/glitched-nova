package mobile

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestMobileContextMeter(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	fill := func(pct float64) {
		st.UpdateThreadCopies("th-1", func(th *protocol.Thread) {
			th.ContextUsage = &protocol.ContextUsage{UsedTokens: int64(pct * 2000), LimitTokens: 200_000, PercentUsed: pct, CompactAtTokens: 160_000,
				Segments: []protocol.ContextSegment{{ID: "messages", Label: "Messages", Tokens: int64(pct * 2000)}}}
		})
		st.Touch(state.DomainThreads)
	}
	fill(25)
	sh := NewShell()
	sh.MessagesLoaded["th-1"] = true
	tt := newPhoneTester(st, sh)
	tt.Resize(320, 640)
	tt.Frame()
	if tt.HasText("25%") {
		t.Error("the list of threads has a context meter")
	}
	sh.openThread(st, "th-1")
	tt.Frame()
	tt.Frame()
	btn, bar := findRect(t, tt, "Context 50K / 200K (25%)"), findRect(t, tt, "Project and host Prod VPS · capy-swarm")
	if btn.H < HitMin || btn.W < HitMin || btn.X+btn.W > 320 || overlaps(btn, bar) {
		t.Errorf("the button is at %+v, the project at %+v", btn, bar)
	}
	fill(75)
	tt.Frame()
	if !tt.HasText("75%") {
		t.Fatalf("the meter doesn't follow; texts=%q", tt.Texts())
	}

	tapByLabel(t, tt, "Context 150K / 200K (75%)")
	advanceFrames(tt, 600*time.Millisecond)
	for _, want := range []string{"150K / 200K (75%)", "Messages", "Free space", "Compact at", "This thread"} {
		if !tt.HasText(want) {
			t.Errorf("the sheet doesn't say %q; texts=%q", want, tt.Texts())
		}
	}
	if m, ok := tt.AccessByRole(ui.RoleMeter, "Context used"); !ok || m.Value != "75%" || m.Bounds.X < 0 || m.Bounds.X+m.Bounds.W > 320 {
		t.Errorf("the bar is %+v", m)
	}
	tt.Resize(320, 844)
	tt.Frame()
	tapByLabel(t, tt, "Compact")
	advanceFrames(tt, 600*time.Millisecond)
	be.mu.Lock()
	defer be.mu.Unlock()
	if !slices.ContainsFunc(be.rpcCalls, func(c rpcCallRecord) bool {
		p, ok := c.Params.(protocol.ThreadCompactParams)
		return c.Method == protocol.MethodThreadCompact && ok && p.ThreadID == "th-1"
	}) {
		t.Errorf("nothing asks for the compaction: %+v", be.rpcCalls)
	}
	if sh.anySheetOpen() {
		t.Error("the sheet is still open")
	}
}

func TestMobileLimitNotice(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.ProviderID = "claude" })
	th, _ := st.FindThread("th-1")
	sh := NewShell()
	sh.MessagesLoaded["th-1"] = true
	tt := newPhoneTester(st, sh)
	tt.Resize(320, 640)
	sh.openThread(st, "th-1")
	tt.Frame()
	shows := func() bool {
		tt.Frame()
		return slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, "Claude Code: ") })
	}
	if shows() {
		t.Fatalf("a limit is shown; texts=%q", tt.Texts())
	}
	reset, full := time.Now().Add(time.Hour), 100.0
	limits := protocol.ProviderRateLimits{HostID: th.HostID, ProviderID: "claude", Windows: []protocol.RateLimitWindow{{ID: "five_hour", Kind: protocol.RateLimitSession, UsedPercent: &full, ResetsAt: &reset, Status: protocol.RateLimitStatusRejected}}}
	st.SetRateLimits([]protocol.ProviderRateLimits{limits})
	st.Touch(state.DomainData)
	if !shows() {
		t.Fatalf("the limit isn't shown; texts=%q", tt.Texts())
	}
	past := time.Now().Add(-time.Minute)
	limits.Windows[0].ResetsAt = &past
	st.SetRateLimits([]protocol.ProviderRateLimits{limits})
	st.Touch(state.DomainData)
	if shows() {
		t.Error("the limit is still shown after its reset")
	}
}
