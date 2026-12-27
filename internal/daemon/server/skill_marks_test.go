package server_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// A prefix that git could make no branch of is refused, and what the
// preferences say of commits goes with one made from the window (150).
func TestGitPreferencesCount(t *testing.T) {
	ctx := context.Background()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(`{"branchPrefix":"a b/"}`)}); err == nil {
		t.Fatal("a prefix with a space is saved")
	}
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(`{"branchPrefix":"ada/","userName":"Ada","userEmail":"ada@example.com","gitSign":true}`)}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-b", "main", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "P", RootPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	_ = proj
	var res protocol.GitCommitResult
	err = cli.Call(ctx, protocol.MethodGitCommit, protocol.GitCommitParams{WorktreePath: dir, Message: "one"}, &res)
	if err == nil || !strings.Contains(err.Error(), "no key to sign with") {
		t.Fatalf("signing without a key: %+v, %v", res, err)
	}
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(`{"gitSign":false}`)}); err != nil {
		t.Fatal(err)
	}
	if err := cli.Call(ctx, protocol.MethodGitCommit, protocol.GitCommitParams{WorktreePath: dir, Message: "one"}, &res); err != nil {
		t.Fatal(err)
	}
	if out, _ := exec.Command("git", "-C", dir, "log", "-1", "--format=%an <%ae>").Output(); strings.TrimSpace(string(out)) != "Ada <ada@example.com>" {
		t.Fatalf("the commit is by %s", out)
	}
}
