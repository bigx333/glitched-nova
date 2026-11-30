package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestStoreMigrationV5ThreadSpeedDispositionAndPreferences(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil || ver != 5 {
		t.Fatalf("SchemaVersion = (%d, %v), want (5, nil)", ver, err)
	}

	// 1. Create thread with Speed = fast; defaults to Disposition = open, SnoozedUntil = nil.
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title: "Speed & Disposition Test",
		Speed: protocol.ModelSpeedFast,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if th.Speed != protocol.ModelSpeedFast {
		t.Fatalf("Speed = %q, want %q", th.Speed, protocol.ModelSpeedFast)
	}
	if th.Disposition != protocol.DispositionOpen {
		t.Fatalf("Disposition = %q, want %q", th.Disposition, protocol.DispositionOpen)
	}
	if th.SnoozedUntil != nil {
		t.Fatalf("expected nil SnoozedUntil, got %v", th.SnoozedUntil)
	}

	// 2. Verify ListThreads returns Speed & Disposition.
	listed, err := st.ListThreads(ctx, protocol.ThreadListParams{})
	if err != nil || len(listed.Threads) != 1 {
		t.Fatalf("ListThreads: len=%d err=%v", len(listed.Threads), err)
	}
	if listed.Threads[0].Speed != protocol.ModelSpeedFast || listed.Threads[0].Disposition != protocol.DispositionOpen {
		t.Fatalf("ListThreads mismatch: %+v", listed.Threads[0])
	}

	// 3. Update Speed to ultrafast and Disposition to snoozed with SnoozedUntil.
	ultrafast := protocol.ModelSpeedUltrafast
	snoozed := protocol.DispositionSnoozed
	until := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Microsecond)
	updated, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{
		ID:           th.ID,
		Speed:        &ultrafast,
		Disposition:  &snoozed,
		SnoozedUntil: &until,
	})
	if err != nil {
		t.Fatalf("UpdateThread snooze: %v", err)
	}
	if updated.Speed != protocol.ModelSpeedUltrafast {
		t.Fatalf("Speed = %q, want ultrafast", updated.Speed)
	}
	if updated.Disposition != protocol.DispositionSnoozed {
		t.Fatalf("Disposition = %q, want snoozed", updated.Disposition)
	}
	if updated.SnoozedUntil == nil || !updated.SnoozedUntil.Equal(until) {
		t.Fatalf("SnoozedUntil = %v, want %v", updated.SnoozedUntil, until)
	}

	// 4. ClearSnooze resets SnoozedUntil and returns Disposition to open; Speed can reset to standard "".
	standard := protocol.ModelSpeedStandard
	cleared, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{
		ID:          th.ID,
		Speed:       &standard,
		ClearSnooze: true,
	})
	if err != nil {
		t.Fatalf("UpdateThread clear snooze: %v", err)
	}
	if cleared.Speed != protocol.ModelSpeedStandard {
		t.Fatalf("Speed = %q, want standard", cleared.Speed)
	}
	if cleared.Disposition != protocol.DispositionOpen || cleared.SnoozedUntil != nil {
		t.Fatalf("expected open + nil snoozedUntil, got disp=%q snoozedUntil=%v", cleared.Disposition, cleared.SnoozedUntil)
	}

	// 5. Disposition = settled syncs legacy Settled bool and SetThreadSettled syncs back to open.
	settled := protocol.DispositionSettled
	settledTh, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{
		ID:          th.ID,
		Disposition: &settled,
	})
	if err != nil {
		t.Fatalf("UpdateThread settled: %v", err)
	}
	if !settledTh.Settled || settledTh.Disposition != protocol.DispositionSettled {
		t.Fatalf("expected settled=true disposition=settled, got %v %q", settledTh.Settled, settledTh.Disposition)
	}
	reopened, err := st.SetThreadSettled(ctx, th.ID, false)
	if err != nil {
		t.Fatalf("SetThreadSettled(false): %v", err)
	}
	if reopened.Settled || reopened.Disposition != protocol.DispositionOpen {
		t.Fatalf("expected settled=false disposition=open, got %v %q", reopened.Settled, reopened.Disposition)
	}

	// 6. Preferences preserve WindBackground & AutoUpdateSkills.
	patch, _ := json.Marshal(map[string]any{
		"windBackground":   true,
		"autoUpdateSkills": true,
	})
	prefs, err := st.UpdatePreferences(ctx, patch)
	if err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	if !prefs.WindBackground || !prefs.AutoUpdateSkills {
		t.Fatalf("expected WindBackground & AutoUpdateSkills true, got %+v", prefs)
	}
	reloaded, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatalf("GetPreferences: %v", err)
	}
	if !reloaded.WindBackground || !reloaded.AutoUpdateSkills {
		t.Fatalf("expected persisted WindBackground & AutoUpdateSkills true, got %+v", reloaded)
	}
	if !reloaded.CompactBeforeExpireEnabled() {
		t.Fatalf("expected CompactBeforeExpireEnabled default true when unset")
	}
	offPatch, _ := json.Marshal(map[string]any{"compactBeforeExpire": false})
	prefsOff, err := st.UpdatePreferences(ctx, offPatch)
	if err != nil {
		t.Fatalf("UpdatePreferences compactBeforeExpire=false: %v", err)
	}
	if prefsOff.CompactBeforeExpireEnabled() {
		t.Fatalf("expected CompactBeforeExpireEnabled false after disabling")
	}

	// 7. CacheExpires & LastTurnEndedAt persist as TEXT timestamps and clear cleanly.
	exp := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	ended := time.Now().UTC().Truncate(time.Microsecond)
	if err := st.UpdateThreadCacheExpires(ctx, th.ID, &exp); err != nil {
		t.Fatalf("UpdateThreadCacheExpires: %v", err)
	}
	if err := st.UpdateThreadLastTurnEndedAt(ctx, th.ID, ended); err != nil {
		t.Fatalf("UpdateThreadLastTurnEndedAt: %v", err)
	}
	withCache, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread cache: %v", err)
	}
	if withCache.CacheExpires == nil || !withCache.CacheExpires.Equal(exp) {
		t.Fatalf("CacheExpires = %v, want %v", withCache.CacheExpires, exp)
	}
	if withCache.LastTurnEndedAt == nil || !withCache.LastTurnEndedAt.Equal(ended) {
		t.Fatalf("LastTurnEndedAt = %v, want %v", withCache.LastTurnEndedAt, ended)
	}
	if err := st.UpdateThreadCacheExpires(ctx, th.ID, nil); err != nil {
		t.Fatalf("clear CacheExpires: %v", err)
	}
	clearedCache, err := st.GetThread(ctx, th.ID)
	if err != nil || clearedCache.CacheExpires != nil {
		t.Fatalf("expected nil CacheExpires after clear, got %v err=%v", clearedCache.CacheExpires, err)
	}
}
