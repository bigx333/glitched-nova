//go:build !android && !ios

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
)

func TestPluginsSQLiteSmoke(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "smoke.sqlite")

	db, err := sqlite.Open(ctx, dbPath, sqlite.OpenOptions{BusyTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()

	rows, err := db.Query(ctx, "PRAGMA journal_mode = WAL")
	if err != nil {
		t.Fatalf("PRAGMA journal_mode: %v", err)
	}
	if len(rows.Values) != 1 || len(rows.Values[0]) != 1 || rows.Values[0][0] != "wal" {
		t.Fatalf("unexpected journal_mode result: %+v", rows)
	}

	pragmas := []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA checkpoint_fullfsync = ON",
		"PRAGMA temp_store = MEMORY",
		"PRAGMA journal_size_limit = 67108864",
	}
	for _, p := range pragmas {
		if _, err := db.Execute(ctx, p); err != nil {
			t.Fatalf("%s failed: %v", p, err)
		}
	}

	if _, err := db.Execute(ctx, "CREATE TABLE items (id TEXT PRIMARY KEY, name TEXT NOT NULL)"); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}

	if _, err := db.Transaction(ctx, []sqlite.Statement{
		{SQL: "INSERT INTO items (id, name) VALUES (?, ?)", Args: []any{"1", "alpha"}},
		{SQL: "INSERT INTO items (id, name) VALUES (?, ?)", Args: []any{"2", "beta"}},
	}); err != nil {
		t.Fatalf("Transaction: %v", err)
	}

	// Open a concurrent read-only connection to verify WAL reader pool works.
	ro, err := sqlite.Open(ctx, dbPath, sqlite.OpenOptions{ReadOnly: true, BusyTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("sqlite.Open RO: %v", err)
	}
	defer ro.Close()

	got, err := ro.Query(ctx, "SELECT id, name FROM items ORDER BY id")
	if err != nil {
		t.Fatalf("SELECT: %v", err)
	}
	if len(got.Values) != 2 || got.Values[0][1] != "alpha" || got.Values[1][1] != "beta" {
		t.Fatalf("unexpected rows: %+v", got)
	}
}
