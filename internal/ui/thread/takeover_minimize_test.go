package thread_test

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func minimizeTestClarify(tid, id, title string, now time.Time) protocol.RuntimeRequest {
	return protocol.RuntimeRequest{
		ID:          id,
		ThreadID:    tid,
		Kind:        protocol.RequestKindClarify,
		Status:      protocol.RequestStatusPending,
		Title:       title,
		Description: "Pick every store that should hold session tokens.",
		CreatedAt:   now,
		Questions: []protocol.ClarifyQuestion{{
			ID:          "q-store",
			Prompt:      "Which stores?",
			AllowOther:  true,
			MultiSelect: true,
			Options: []protocol.ClarifyOption{
				{ID: "redis", Label: "Redis cluster", Recommended: true},
				{ID: "memory", Label: "In-memory LRU"},
			},
		}},
	}
}

func TestNeedsYouTakeoverMinimizeRestoreAndNewRequests(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-needs-you-min"
	now := time.Now()
	st.UpsertThread(protocol.Thread{
		ID:             tid,
		Title:          "Minimize Needs You",
		Status:         protocol.ThreadStatusWaiting,
		NeedsAttention: true,
		CreatedAt:      now,
		UpdatedAt:      now,
	})
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{
		minimizeTestClarify(tid, "req-min-1", "Choose session token stores", now.Add(-3*time.Minute)),
	}

	view := func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 980, 900)
	t.Cleanup(tt.Close)

	// In-progress state: one option picked plus custom Other text.
	if err := tt.Click("Redis cluster"); err != nil {
		t.Fatalf("click option: %v", err)
	}
	if err := tt.Click("Other"); err != nil {
		t.Fatalf("click Other: %v", err)
	}
	tt.Type("badgerdb")
	tt.Frame()
	saveNeedsYouProof(t, "needs-you-expanded.png", tt.Image())

	// 1. Minimize hides the options and shows the one-line bar.
	if err := tt.Click("Minimize"); err != nil {
		t.Fatalf("click Minimize: %v", err)
	}
	tt.Frame()
	for _, gone := range []string{"Redis cluster", "In-memory LRU", "Type a custom answer...", "Confirm", "Dismiss"} {
		if tt.HasText(gone) {
			t.Fatalf("expected %q hidden while minimized; texts=%q", gone, tt.Texts())
		}
	}
	for _, want := range []string{"Needs you", "1/1", "Choose session token stores"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in minimized bar; texts=%q", want, tt.Texts())
		}
	}
	saveNeedsYouProof(t, "needs-you-minimized.png", tt.Image())

	// Option hotkeys are off while minimized, so they can't touch the selection.
	readCard(tt)
	tt.Key(0, ui.KeyB)
	tt.Key(0, ui.KeyEnter)
	if len(mb.resolvedRequests) != 0 {
		t.Fatalf("expected no resolution while minimized, got %+v", mb.resolvedRequests)
	}

	// 2. A second request updates the bar's count and stays minimized.
	st.ActiveRequests[tid] = append(st.ActiveRequests[tid],
		minimizeTestClarify(tid, "req-min-2", "Confirm rollback window", now))
	st.Touch(state.DomainData)
	tt.Frame()
	if !tt.HasText("1/2") || tt.HasText("Redis cluster") {
		t.Fatalf("expected minimized bar showing 1/2; texts=%q", tt.Texts())
	}
	saveNeedsYouProof(t, "needs-you-minimized-2.png", tt.Image())

	// 3. Expand restores the card with the selection and Other text intact.
	if err := tt.Click("Expand"); err != nil {
		t.Fatalf("click Expand: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"Redis cluster", "In-memory LRU", "Confirm", "1/2"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q after Expand; texts=%q", want, tt.Texts())
		}
	}
	if _, ok := tt.Find("Type a custom answer..."); !ok {
		t.Fatalf("expected Other input still open after Expand; texts=%q", tt.Texts())
	}
	readCard(tt)
	if err := tt.Click("Confirm"); err != nil {
		t.Fatalf("click Confirm: %v", err)
	}
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "req-min-1" {
		t.Fatalf("expected req-min-1 confirmed, got %+v", mb.resolvedRequests)
	}
	got := mb.resolvedRequests[0].Resolution.Answers["q-store"]
	if !slices.Equal(got, []string{"redis", "badgerdb"}) {
		t.Fatalf("expected preserved answers [redis badgerdb], got %q", got)
	}

	// 4. Dismiss still works from the expanded state.
	if !tt.HasText("Confirm rollback window") || !tt.HasText("1/1") {
		t.Fatalf("expected req-min-2 expanded as 1/1; texts=%q", tt.Texts())
	}
	readCard(tt)
	if err := tt.Click("Dismiss"); err != nil {
		t.Fatalf("click Dismiss: %v", err)
	}
	if len(mb.resolvedRequests) != 2 || mb.resolvedRequests[1].ID != "req-min-2" ||
		mb.resolvedRequests[1].Resolution.Decision != "dismiss" {
		t.Fatalf("expected req-min-2 dismissed, got %+v", mb.resolvedRequests)
	}
	tt.Frame()

	// 5. Minimize, then resolve everything elsewhere: the next request opens expanded.
	st.ActiveRequests[tid] = append(st.ActiveRequests[tid],
		minimizeTestClarify(tid, "req-min-3", "Third question", now))
	st.Touch(state.DomainData)
	tt.Frame()
	if err := tt.Click("Minimize"); err != nil {
		t.Fatalf("click Minimize on req-min-3: %v", err)
	}
	tt.Frame()
	if tt.HasText("Redis cluster") {
		t.Fatalf("expected req-min-3 minimized; texts=%q", tt.Texts())
	}
	for i := range st.ActiveRequests[tid] {
		st.ActiveRequests[tid][i].Status = protocol.RequestStatusResolved
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if tt.HasText("Needs you") {
		t.Fatalf("expected no takeover once all requests resolved; texts=%q", tt.Texts())
	}
	st.ActiveRequests[tid] = append(st.ActiveRequests[tid],
		minimizeTestClarify(tid, "req-min-4", "Fourth question", now))
	st.Touch(state.DomainData)
	tt.Frame()
	if !tt.HasText("Redis cluster") || !tt.HasText("Fourth question") {
		t.Fatalf("expected the next request to open expanded; texts=%q", tt.Texts())
	}

	// Clicking the bar itself restores too.
	if err := tt.Click("Minimize"); err != nil {
		t.Fatalf("click Minimize on req-min-4: %v", err)
	}
	if err := tt.Click("Needs you: Fourth question"); err != nil {
		t.Fatalf("click minimized bar: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Redis cluster") {
		t.Fatalf("expected bar click to restore the card; texts=%q", tt.Texts())
	}
}

func TestPermissionAndEnvTakeoversMinimize(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-perm-min"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Perm", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{
		{ID: "req-perm", ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
			Title: "Run shell command", Command: "rm -rf build", CreatedAt: now},
		{ID: "req-env", ThreadID: tid, Kind: protocol.RequestKindEnvRequest, Status: protocol.RequestStatusPending,
			Title: "Add API key", CreatedAt: now, EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Required: true}}},
	}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	if err := tt.Click("Minimize"); err != nil {
		t.Fatalf("click Minimize on permission card: %v", err)
	}
	tt.Frame()
	if tt.HasText("$ rm -rf build") || !tt.HasText("1/2") || !tt.HasText("Run shell command") {
		t.Fatalf("expected permission card minimized to 1/2 bar; texts=%q", tt.Texts())
	}
	// Cmd+Enter (Allow) is not registered while minimized.
	readCard(tt)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(mb.resolvedRequests) != 0 {
		t.Fatalf("expected no Allow while minimized, got %+v", mb.resolvedRequests)
	}
	if err := tt.Click("Expand"); err != nil {
		t.Fatalf("click Expand: %v", err)
	}
	readCard(tt)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].Resolution.Decision != "allow" {
		t.Fatalf("expected Cmd+Enter to allow after Expand, got %+v", mb.resolvedRequests)
	}
	tt.Frame()
	if !tt.HasText("API_KEY *") {
		t.Fatalf("expected env card next; texts=%q", tt.Texts())
	}
	// A required value can't be left out.
	readCard(tt)
	for _, label := range []string{"Save to Project", "Save to Thread"} {
		_ = tt.Click(label)
	}
	if len(mb.resolvedRequests) != 1 {
		t.Fatalf("saved without the required value: %+v", mb.resolvedRequests[1:])
	}
	if err := tt.Click("Minimize"); err != nil {
		t.Fatalf("click Minimize on env card: %v", err)
	}
	tt.Frame()
	if tt.HasText("API_KEY *") || !tt.HasText("Add API key") {
		t.Fatalf("expected env card minimized; texts=%q", tt.Texts())
	}
}

func saveNeedsYouProof(t *testing.T, name string, img *image.RGBA) {
	t.Helper()
	dir := os.Getenv("NOVA_PROOF_DIR")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
}
