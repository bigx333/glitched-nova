package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

func TestStore_VisualArtifactsLifecycle(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	th1, err := s.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:  protocol.ThreadKindThread,
		Title: "Visual Thread 1",
	})
	if err != nil {
		t.Fatalf("CreateThread 1: %v", err)
	}
	th2, err := s.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:  protocol.ThreadKindThread,
		Title: "Visual Thread 2",
	})
	if err != nil {
		t.Fatalf("CreateThread 2: %v", err)
	}

	// 1. Insert v1 visual artifact.
	v1, err := s.UpsertVisualArtifact(ctx, VisualRecord{
		ID:          "vis_widget_kpi_00000001",
		ThreadID:    th1.ID,
		RunID:       "run_1",
		TurnItemID:  "item_1",
		Kind:        protocol.VisualKindWidget,
		Title:       "Latency KPI",
		Description: "P95 latency overview",
		Width:       640,
		Height:      320,
		ContentType: "application/json; charset=utf-8",
		Bytes:       256,
		SHA256:      "aaa111",
		StoragePath: "/tmp/vis_1.v1.json",
		UIStateJSON: `{"env":"prod"}`,
	})
	if err != nil {
		t.Fatalf("UpsertVisualArtifact v1: %v", err)
	}
	if v1.Version != 1 || v1.CreatedAt.IsZero() || v1.UpdatedAt.IsZero() {
		t.Fatalf("unexpected v1 metadata: %+v", v1)
	}

	got, err := s.GetVisualArtifact(ctx, v1.ID)
	if err != nil {
		t.Fatalf("GetVisualArtifact: %v", err)
	}
	if got.Title != "Latency KPI" || got.Version != 1 || got.UIStateJSON != `{"env":"prod"}` || got.StoragePath != "/tmp/vis_1.v1.json" {
		t.Fatalf("GetVisualArtifact mismatch: %+v", got)
	}

	// 2. Missing visual returns ErrNotFound.
	if _, err := s.GetVisualArtifact(ctx, "vis_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetVisualArtifact(missing) = %v, want ErrNotFound", err)
	}

	// 3. In-place update v1 -> v2 preserves created_at and ui_state_json when incoming ui_state_json is empty.
	time.Sleep(2 * time.Millisecond)
	v2, err := s.UpsertVisualArtifact(ctx, VisualRecord{
		ID:          v1.ID,
		ThreadID:    th1.ID,
		RunID:       "run_2",
		TurnItemID:  "item_2",
		Kind:        protocol.VisualKindWidget,
		Title:       "Latency KPI v2",
		Description: "Updated latency overview",
		Width:       720,
		Height:      360,
		ContentType: "application/json; charset=utf-8",
		Bytes:       512,
		SHA256:      "bbb222",
		StoragePath: "/tmp/vis_1.v2.json",
		UIStateJSON: "",
	})
	if err != nil {
		t.Fatalf("UpsertVisualArtifact v2: %v", err)
	}
	if v2.Version != 2 {
		t.Fatalf("v2.Version = %d, want 2", v2.Version)
	}
	if !v2.CreatedAt.Equal(v1.CreatedAt) {
		t.Fatalf("v2.CreatedAt = %v, want preserved %v", v2.CreatedAt, v1.CreatedAt)
	}
	if !v2.UpdatedAt.After(v1.UpdatedAt) {
		t.Fatalf("v2.UpdatedAt = %v, want after %v", v2.UpdatedAt, v1.UpdatedAt)
	}
	if v2.UIStateJSON != `{"env":"prod"}` {
		t.Fatalf("v2.UIStateJSON = %q, want preserved %q", v2.UIStateJSON, `{"env":"prod"}`)
	}
	if v2.Title != "Latency KPI v2" || v2.StoragePath != "/tmp/vis_1.v2.json" {
		t.Fatalf("v2 updated fields mismatch: %+v", v2)
	}

	// 4. Cross-thread hijack is rejected with ErrConflict.
	_, err = s.UpsertVisualArtifact(ctx, VisualRecord{
		ID:          v1.ID,
		ThreadID:    th2.ID,
		Kind:        protocol.VisualKindHTML,
		Title:       "Hijacked",
		ContentType: "text/html; charset=utf-8",
		Bytes:       12,
		SHA256:      "ccc333",
		StoragePath: "/tmp/hijack.html",
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-thread UpsertVisualArtifact = %v, want ErrConflict", err)
	}

	// 5. Second visual on thread 1 to verify ordering in ListVisualArtifacts.
	time.Sleep(2 * time.Millisecond)
	second, err := s.UpsertVisualArtifact(ctx, VisualRecord{
		ID:          "vis_html_arch_00000002",
		ThreadID:    th1.ID,
		Kind:        protocol.VisualKindHTML,
		Title:       "Architecture Diagram",
		ContentType: "text/html; charset=utf-8",
		Bytes:       128,
		SHA256:      "ddd444",
		StoragePath: "/tmp/vis_2.v1.html",
	})
	if err != nil {
		t.Fatalf("UpsertVisualArtifact second: %v", err)
	}

	list, err := s.ListVisualArtifacts(ctx, th1.ID)
	if err != nil {
		t.Fatalf("ListVisualArtifacts: %v", err)
	}
	if len(list) != 2 || list[0].ID != v1.ID || list[1].ID != second.ID {
		t.Fatalf("ListVisualArtifacts order mismatch: %+v", list)
	}

	// 6. UpdateVisualUIState validates JSON object and size limits, and updates persisted state.
	if _, err := s.UpdateVisualUIState(ctx, v1.ID, `["not","an","object"]`); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("UpdateVisualUIState(array) = %v, want ErrInvalidInput", err)
	}
	if _, err := s.UpdateVisualUIState(ctx, v1.ID, `{bad json`); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("UpdateVisualUIState(invalid) = %v, want ErrInvalidInput", err)
	}
	if _, err := s.UpdateVisualUIState(ctx, v1.ID, `null`); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("UpdateVisualUIState(null) = %v, want ErrInvalidInput", err)
	}
	oversized := `{"pad":"` + strings.Repeat("a", visual.MaxUIStateBytes) + `"}`
	if _, err := s.UpdateVisualUIState(ctx, v1.ID, oversized); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("UpdateVisualUIState(oversized) = %v, want ErrInvalidInput", err)
	}
	if _, err := s.UpdateVisualUIState(ctx, "vis_missing", `{}`); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateVisualUIState(missing) = %v, want ErrNotFound", err)
	}

	updatedAt, err := s.UpdateVisualUIState(ctx, v1.ID, `{"env":"staging","budgetMs":200}`)
	if err != nil {
		t.Fatalf("UpdateVisualUIState valid: %v", err)
	}
	if updatedAt.IsZero() {
		t.Fatalf("expected non-zero updatedAt")
	}
	afterState, err := s.GetVisualArtifact(ctx, v1.ID)
	if err != nil {
		t.Fatalf("GetVisualArtifact after state update: %v", err)
	}
	if afterState.UIStateJSON != `{"env":"staging","budgetMs":200}` {
		t.Fatalf("UIStateJSON = %q, want updated JSON", afterState.UIStateJSON)
	}

	// Empty string clears UI state cleanly.
	if _, err := s.UpdateVisualUIState(ctx, v1.ID, ""); err != nil {
		t.Fatalf("UpdateVisualUIState clear: %v", err)
	}
	cleared, err := s.GetVisualArtifact(ctx, v1.ID)
	if err != nil {
		t.Fatalf("GetVisualArtifact after clear: %v", err)
	}
	if cleared.UIStateJSON != "" {
		t.Fatalf("UIStateJSON = %q, want empty", cleared.UIStateJSON)
	}

	// 7. Cascade delete when thread is deleted.
	if err := s.DeleteThread(ctx, th1.ID); err != nil {
		t.Fatalf("DeleteThread: %v", err)
	}
	if _, err := s.GetVisualArtifact(ctx, v1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after DeleteThread, GetVisualArtifact = %v, want ErrNotFound", err)
	}
	remaining, err := s.ListVisualArtifacts(ctx, th1.ID)
	if err != nil {
		t.Fatalf("ListVisualArtifacts after DeleteThread: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected 0 visuals after cascade delete, got %d", len(remaining))
	}
}
