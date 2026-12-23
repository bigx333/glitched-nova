package store

import (
	"errors"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestDriveConditionPreservesVersionAndQuota(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	v, err := s.CreateDriveVolume(ctx, protocol.DriveVolumeCreateParams{Scope: "user", Name: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"x/../y", "nul\x00byte"} {
		if _, err := s.PutDriveEntry(ctx, v.ID, p, nil, "", "", false); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("accepted %q: %v", p, err)
		}
	}
	data := make([]byte, 1<<20)
	guard := &DriveCondition{MaxBytes: 1 << 20}
	if _, err := s.PutDriveEntryIf(ctx, v.ID, "one", data, "", "first", false, guard); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutDriveEntryIf(ctx, v.ID, "one", nil, "", "overwrite", false, guard); !errors.Is(err, ErrConflict) {
		t.Fatalf("unconditional overwrite: %v", err)
	}
	if _, err := s.PutDriveEntryIf(ctx, v.ID, "two", []byte("x"), "", "over quota", false, guard); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Fatalf("quota was not enforced: %v", err)
	}
	if _, err := s.DeleteDriveEntryIf(ctx, v.ID, "one", "delete", &DriveCondition{BaseSHA256: "stale"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale deletion: %v", err)
	}
	_, entry, err := s.ReadDriveContent(ctx, v.ID, "one", 0)
	if err != nil {
		t.Fatal(err)
	}
	guard.BaseSHA256 = entry.SHA256
	ver, err := s.PutDriveEntryIf(ctx, v.ID, "one", []byte("smaller"), "", "replace", false, guard)
	if err != nil || ver.Version != 2 {
		t.Fatal(ver, err)
	}
}
