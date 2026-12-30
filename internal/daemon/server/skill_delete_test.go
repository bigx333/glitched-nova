package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/protocol"
)

// A skill that Nova installed or saved moves away with its folder, and nothing
// in there is lost. The user's own, and a project's, stay (CAP-186).
func TestSkillsOfNovaCanBeRemoved(t *testing.T) {
	ctx := context.Background()
	home, data, repos, project := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	write := func(file, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	there := func(path string) bool { _, err := os.Lstat(path); return err == nil }

	repo := filepath.Join(repos, "acme", "tools.git")
	for _, name := range []string{"one", "two", "three"} {
		write(filepath.Join(repo, "skills", name, "SKILL.md"), "---\nname: "+name+"\n---\nDo it\n")
	}
	runSkillGitTest(t, repo, "init", "-b", "main")
	runSkillGitTest(t, repo, "add", ".")
	runSkillGitTest(t, repo, "commit", "-m", "skills")
	write(filepath.Join(home, ".agents", "skills", "mine", "SKILL.md"), "---\nname: mine\n---\n")

	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"skills":[{"id":"acme/tools/one","source":"acme/tools","skill_id":"one","name":"one"}]}`))
	}))
	defer search.Close()
	srv, err := server.New(server.Config{DataDir: data, ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true, SkillRegistry: &skills.Registry{HomeDir: home, DataDir: data, GitCloneBase: repos, BaseURL: search.URL}})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(ctx)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "P", RootPath: project})
	if err != nil {
		t.Fatal(err)
	}
	for name, scope := range map[string]string{"one": "global", "two": "drive", "three": "project"} {
		p := protocol.SkillInstallParams{Source: "acme/tools", SkillID: name, Scope: scope}
		if scope == "project" {
			p.ProjectID = proj.ID
		}
		if _, err := cli.SkillInstall(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"saved", "edited"} {
		if _, err := cli.SkillSave(ctx, protocol.SkillSaveParams{Name: name, Description: "Mine: all", Globs: []string{"*.go"}, Content: "Line\r\nline"}); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(data, "skills", "edited", "SKILL.md"), "---\nname: edited\n---\nOther\n")

	find := func(name string) (protocol.Skill, bool) {
		t.Helper()
		res, err := cli.SkillList(ctx, protocol.SkillListParams{})
		if err != nil {
			t.Fatal(err)
		}
		inProject, err := cli.SkillList(ctx, protocol.SkillListParams{ProjectID: proj.ID, Scope: "project"})
		if err != nil {
			t.Fatal(err)
		}
		for _, sk := range append(res.Skills, inProject.Skills...) {
			if sk.Name == name {
				return sk, true
			}
		}
		return protocol.Skill{}, false
	}
	remove := func(name string) (*protocol.SkillDeleteResult, error) {
		t.Helper()
		sk, ok := find(name)
		if !ok {
			t.Fatalf("%s isn't listed", name)
		}
		return cli.SkillDelete(ctx, sk.ID)
	}

	one := filepath.Join(home, ".agents", "skills", "one")
	two := filepath.Join(data, "drive", "skills", "two")
	saved, edited := filepath.Join(data, "skills", "saved"), filepath.Join(data, "skills", "edited")
	write(filepath.Join(one, "notes.md"), "my notes")
	for name, folder := range map[string]string{"one": one, "two": two, "saved": saved, "edited": edited, "mine": "", "three": ""} {
		if sk, ok := find(name); !ok || sk.Removable != (folder != "") || sk.Folder != folder {
			t.Errorf("%s: listed %v as %+v, want the folder %q", name, ok, sk, folder)
		}
	}
	for _, name := range []string{"mine", "three"} {
		if _, err := remove(name); err == nil {
			t.Errorf("%s was removed", name)
		}
		if _, ok := find(name); !ok {
			t.Errorf("%s is gone", name)
		}
	}

	for name, folder := range map[string]string{"one": one, "two": two, "saved": saved, "edited": edited} {
		text, err := os.ReadFile(filepath.Join(folder, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		res, err := remove(name)
		if err != nil {
			t.Errorf("removing %s: %v", name, err)
			continue
		}
		if _, listed := find(name); listed || there(folder) {
			t.Errorf("%s is still there: listed %v", name, listed)
		}
		if moved, err := os.ReadFile(filepath.Join(res.MovedTo, "SKILL.md")); err != nil || string(moved) != string(text) || filepath.Dir(filepath.Dir(res.MovedTo)) != filepath.Join(data, "removed-skills") {
			t.Errorf("%s: moved to %q with %q, %v", name, res.MovedTo, moved, err)
		}
		if name == "one" && !there(filepath.Join(res.MovedTo, "notes.md")) {
			t.Error("the user's notes are lost")
		}
	}

	// A project's saved skill never takes the global one of the same name, also
	// not when its project has no folder or is gone.
	bare, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "No folder", RepoURL: "https://github.com/acme/tools"})
	if err != nil {
		t.Fatal(err)
	}
	save := func(scope, projectID string) string {
		t.Helper()
		sk, err := cli.SkillSave(ctx, protocol.SkillSaveParams{Name: "both", Scope: scope, ProjectID: projectID})
		if err != nil {
			t.Fatal(err)
		}
		return sk.ID
	}
	save("global", "")
	here := save("project", proj.ID)
	// Older hubs saved this one, with its copy in the global one's folder.
	old, err := srv.Store().SaveSkill(ctx, protocol.SkillSaveParams{Name: "both", Scope: "project", ProjectID: bare.ID})
	if err != nil {
		t.Fatal(err)
	}
	nowhere := old.ID
	global, inProject := filepath.Join(data, "skills", "both"), filepath.Join(project, ".agents", "skills", "both")
	refused := func(why string) {
		t.Helper()
		if res, err := cli.SkillDelete(ctx, nowhere); err == nil || !there(global) {
			t.Errorf("%s: %+v, %v", why, res, err)
		}
		if _, err := srv.Store().GetSkill(ctx, nowhere); err != nil {
			t.Errorf("%s: %v", why, err)
		}
		res, err := cli.SkillList(ctx, protocol.SkillListParams{})
		if err != nil {
			t.Fatal(err)
		}
		for _, sk := range res.Skills {
			if sk.ID == nowhere && (sk.Removable || sk.Folder != "") {
				t.Errorf("%s: listed as %+v", why, sk)
			}
		}
	}
	refused("the project has no folder")
	if err := srv.Store().DeleteProject(ctx, bare.ID, true); err != nil {
		t.Fatal(err)
	}
	refused("the project is gone")
	if _, err := cli.SkillDelete(ctx, here); err != nil || !there(global) || there(inProject) {
		t.Errorf("the project's: %v", err)
	}

	// A saved skill without a copy has only its row.
	if _, err := cli.SkillSave(ctx, protocol.SkillSaveParams{Name: "bare"}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(data, "skills", "bare")); err != nil {
		t.Fatal(err)
	}
	if sk, _ := find("bare"); !sk.Removable || sk.Folder != "" {
		t.Errorf("without a copy: %+v", sk)
	}
	if res, err := remove("bare"); err != nil || res.MovedTo != "" {
		t.Errorf("without a copy: %+v, %v", res, err)
	}

	// A lock entry whose folder is gone, as after a crash between the two
	// steps, is no installed skill, and can be installed again.
	install := protocol.SkillInstallParams{Source: "acme/tools", SkillID: "one", Scope: "global"}
	if _, err := cli.SkillInstall(ctx, install); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(one); err != nil {
		t.Fatal(err)
	}
	if chk, err := cli.SkillCheckUpdates(ctx, protocol.SkillCheckUpdatesParams{Scope: "global"}); err != nil || len(chk.Updates) != 0 {
		t.Errorf("updates for a skill that is gone: %+v, %v", chk, err)
	}
	if res, err := cli.SkillSearch(ctx, protocol.SkillSearchParams{Query: "one"}); err != nil || len(res.Skills) != 1 || res.Skills[0].Installed {
		t.Errorf("found as installed: %+v, %v", res, err)
	}
	if res, err := cli.SkillUpdate(ctx, protocol.SkillUpdateParams{Scope: "global"}); err != nil || len(res.Errors) != 0 || there(one) {
		t.Errorf("updating: %+v, %v", res, err)
	}
	if _, err := cli.SkillInstall(ctx, install); err != nil || !there(one) {
		t.Errorf("installing again: %v", err)
	}
}

// A folder belongs to one saved skill. A second one that would get it, by a name
// that leads to the same folder, is refused. Of two that share one since an older
// hub, removing the first leaves the folder to the other (CAP-186).
func TestSavedSkillsDontShareAFolder(t *testing.T) {
	ctx := context.Background()
	t.Setenv("HOME", t.TempDir())
	data, project := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(project, link); err != nil {
		t.Skip(err)
	}
	srv, err := server.New(server.Config{DataDir: data, ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(ctx)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	ids := map[string]string{}
	for name, root := range map[string]string{"real": project, "linked": link} {
		p, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: name, RootPath: root})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = p.ID
	}
	save := func(p protocol.SkillSaveParams) *protocol.Skill {
		t.Helper()
		sk, err := cli.SkillSave(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return sk
	}
	first := save(protocol.SkillSaveParams{Name: "Tidy up", Scope: "global", Content: "first"})
	save(protocol.SkillSaveParams{Name: "Tidy up", Scope: "project", ProjectID: ids["real"], Content: "the project's"})
	file := filepath.Join(data, "skills", "tidy-up", "SKILL.md")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for why, p := range map[string]protocol.SkillSaveParams{
		"another name":  {Name: "tidy-up", Scope: "global"},
		"the same name": {Name: "Tidy up"},
		"another scope": {Name: "tidy.up", Scope: "drive"},
		"over a link":   {Name: "tidy-up", Scope: "project", ProjectID: ids["linked"]},
	} {
		if _, err := cli.SkillSave(ctx, p); err == nil || !strings.Contains(err.Error(), `"Tidy up"`) {
			t.Errorf("%s: %v", why, err)
		}
	}
	if rows, err := srv.Store().ListSkills(ctx, protocol.SkillListParams{}); err != nil || len(rows) != 2 {
		t.Errorf("the database has %+v, %v", rows, err)
	}
	if now, err := os.ReadFile(file); err != nil || string(now) != string(before) {
		t.Errorf("the copy has %q, %v", now, err)
	}
	save(protocol.SkillSaveParams{ID: first.ID, Name: "Tidy up", Scope: "drive", Content: "first"}) // Itself is no other.

	second, err := srv.Store().SaveSkill(ctx, protocol.SkillSaveParams{Name: "tidy-up", Scope: "global", Content: "second"})
	if err != nil {
		t.Fatal(err)
	}
	folder := func(id string) string {
		t.Helper()
		res, err := cli.SkillList(ctx, protocol.SkillListParams{})
		if err != nil {
			t.Fatal(err)
		}
		for _, sk := range res.Skills {
			if sk.ID == id && sk.Removable {
				return sk.Folder
			}
		}
		t.Fatalf("%s isn't listed as removable: %+v", id, res.Skills)
		return ""
	}
	if a, b := folder(first.ID), folder(second.ID); a != "" || b != "" {
		t.Errorf("the shared folder is listed as %q and %q", a, b)
	}
	if res, err := cli.SkillDelete(ctx, first.ID); err != nil || res.MovedTo != "" {
		t.Errorf("removing the first: %+v, %v", res, err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Error("the other's folder went away")
	}
	// The first wrote the copy last. It isn't a skill of its own.
	if res, err := cli.SkillList(ctx, protocol.SkillListParams{Scope: "global"}); err != nil || len(res.Skills) != 1 || res.Skills[0].ID != second.ID {
		t.Errorf("after removing the first: %+v, %v", res, err)
	}
	if got := folder(second.ID); got != filepath.Dir(file) {
		t.Errorf("left alone, the second has the folder %q", got)
	}
	if res, err := cli.SkillDelete(ctx, second.ID); err != nil || res.MovedTo == "" {
		t.Errorf("removing the second: %+v, %v", res, err)
	}
}
