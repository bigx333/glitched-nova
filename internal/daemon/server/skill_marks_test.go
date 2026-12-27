package server_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/protocol"
)

// A skill found on disk can be turned off, and its file stays the user's
// (34). A name that one place lacks and another has is no error (77).
func TestSkillOnDiskCanBeTurnedOff(t *testing.T) {
	ctx := context.Background()
	home, data := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	file := filepath.Join(home, ".agents", "skills", "tidy", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("---\nname: tidy\ndescription: Tidy up\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Config{DataDir: data, ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true, SkillRegistry: &skills.Registry{HomeDir: home, DataDir: data}})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(ctx)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	find := func() protocol.Skill {
		t.Helper()
		res, err := cli.SkillList(ctx, protocol.SkillListParams{})
		if err != nil {
			t.Fatal(err)
		}
		for _, sk := range res.Skills {
			if sk.Name == "tidy" {
				return sk
			}
		}
		t.Fatalf("tidy isn't listed: %+v", res.Skills)
		return protocol.Skill{}
	}
	for _, on := range []bool{false, true} {
		var got protocol.Skill
		if err := cli.Call(ctx, protocol.MethodSkillToggle, protocol.SkillToggleParams{ID: find().ID, Enabled: on}, &got); err != nil {
			t.Fatalf("turning it to %v: %v", on, err)
		}
		if got.Enabled != on || find().Enabled != on {
			t.Fatalf("asked for %v, got %+v, listed %+v", on, got, find())
		}
	}
	// It is no skill of the database, whose deletion would take the file.
	if err := cli.Call(ctx, protocol.MethodSkillDelete, protocol.IDParams{ID: find().ID}, nil); err == nil {
		t.Fatal("a skill on disk was deleted")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}

	reg := &skills.Registry{HomeDir: home, DataDir: data}
	for scope, name := range map[string]string{"global": "one", "drive": "two"} {
		_, lock, err := reg.ScopePaths(scope, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lock, []byte(`{"version":2,"skills":{"`+name+`":{"source":"nowhere","commit":"abc"}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := cli.SkillUpdate(ctx, protocol.SkillUpdateParams{Names: []string{"one", "two", "three"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || res.Errors[0] != "three"+skills.NotInLockFile {
		t.Fatalf("result %+v", res)
	}
}
