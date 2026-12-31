package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/protocol"
)

// A skill that Nova installed or saved moves away with its folder, and nothing
// in there is lost. The user's own, and a project's, stay (CAP-186).
func TestSkillsOfNovaCanBeRemoved(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir()) // as the hub names a skill's folder
	if err != nil {
		t.Fatal(err)
	}
	home, data, repos, project := filepath.Join(root, "home"), filepath.Join(root, "data"), filepath.Join(root, "repos"), filepath.Join(root, "project")
	for _, dir := range []string{home, data, repos, project} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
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

type skillFolders struct {
	t       *testing.T
	srv     *server.Server
	cli     *client.Client
	data    string
	project protocol.Project
}

func newSkillFolders(t *testing.T) *skillFolders {
	t.Helper()
	ctx := context.Background()
	t.Setenv("HOME", t.TempDir())
	f := &skillFolders{t: t, data: t.TempDir()}
	var err error
	if f.srv, err = server.New(server.Config{DataDir: f.data, ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.srv.Shutdown(ctx) })
	f.cli = newConnectedClient(t, f.srv, f.srv.Tokens().Full, protocol.ScopeFull)
	proj, err := f.cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "P", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.project = *proj
	return f
}

func (f *skillFolders) global(slug string) string { return filepath.Join(f.data, "skills", slug) }

func (f *skillFolders) save(p protocol.SkillSaveParams) *protocol.Skill {
	f.t.Helper()
	sk, err := f.cli.SkillSave(context.Background(), p)
	if err != nil {
		f.t.Fatal(err)
	}
	return sk
}

// refused saves a skill that has to be refused, with nothing written.
func (f *skillFolders) refused(why string, p protocol.SkillSaveParams, says string) {
	f.t.Helper()
	ctx := context.Background()
	before, _ := f.srv.Store().ListSkills(ctx, protocol.SkillListParams{})
	if _, err := f.cli.SkillSave(ctx, p); err == nil || !strings.Contains(err.Error(), says) {
		f.t.Errorf("%s: %v", why, err)
	}
	if after, err := f.srv.Store().ListSkills(ctx, protocol.SkillListParams{}); err != nil || !reflect.DeepEqual(after, before) {
		f.t.Errorf("%s: the database has %+v, %v", why, after, err)
	}
}

func (f *skillFolders) write(file, text string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *skillFolders) read(dir string) string {
	f.t.Helper()
	text, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		f.t.Error(err)
	}
	return string(text)
}

// listed returns the skills in a list by name: those of a project, or all others.
func (f *skillFolders) listed(projectID string) map[string]protocol.Skill {
	f.t.Helper()
	p := protocol.SkillListParams{ProjectID: projectID}
	if projectID != "" {
		p.Scope = "project"
	}
	res, err := f.cli.SkillList(context.Background(), p)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]protocol.Skill{}
	for _, sk := range res.Skills {
		if other, twice := out[sk.Name]; twice {
			f.t.Errorf("listed twice: %+v and %+v", other, sk)
		}
		out[sk.Name] = sk
	}
	return out
}

// remove removes a saved skill, and checks which folder moved: "" for none.
func (f *skillFolders) remove(id, folder string) {
	f.t.Helper()
	res, err := f.cli.SkillDelete(context.Background(), id)
	if err != nil {
		f.t.Errorf("removing %s: %v", id, err)
		return
	}
	if (res.MovedTo != "") != (folder != "") {
		f.t.Errorf("%s: moved to %q, want %q moved", id, res.MovedTo, folder)
	}
	if folder != "" {
		if _, err := os.Lstat(folder); err == nil {
			f.t.Errorf("%s is still there", folder)
		}
	}
}

// A folder belongs to the skill that skill.save made it for. No other name, scope
// or link lets a second one write there (CAP-186).
func TestSavedSkillsDontShareAFolder(t *testing.T) {
	f := newSkillFolders(t)
	first := f.save(protocol.SkillSaveParams{Name: "Tidy up", Scope: "global", Content: "first"})
	inProject := f.save(protocol.SkillSaveParams{Name: "Tidy up!", Scope: "project", ProjectID: f.project.ID, Content: "the project's"})
	tidy := f.global("tidy-up")
	before := f.read(tidy)
	link := filepath.Join(t.TempDir(), "link")
	elsewhere := t.TempDir()
	for from, to := range map[string]string{link: t.TempDir(), f.global("beta"): tidy, f.global("gamma"): elsewhere} {
		if err := os.Symlink(to, from); err != nil {
			t.Skip(err)
		}
	}
	linked, err := f.cli.ProjectCreate(context.Background(), protocol.ProjectCreateParams{Name: "Linked", RootPath: link})
	if err != nil {
		t.Fatal(err)
	}
	// A new project can't have the folder of another, but its link can lead there later.
	if err := errors.Join(os.Remove(link), os.Symlink(f.project.RootPath, link)); err != nil {
		t.Fatal(err)
	}
	for why, p := range map[string]protocol.SkillSaveParams{
		"another name":           {Name: "tidy-up", Scope: "global"},
		"the same name":          {Name: "Tidy up"},
		"another scope":          {Name: "tidy.up", Scope: "drive"},
		"over a project's link":  {Name: "tidy-up", Scope: "project", ProjectID: linked.ID},
		"renamed to the other's": {ID: inProject.ID, Name: "tidy up", Scope: "global"},
	} {
		f.refused(why, p, `belongs to the skill "Tidy up`)
	}
	for _, name := range []string{"beta", "gamma"} {
		f.refused("over the link "+name, protocol.SkillSaveParams{Name: name, Scope: "global"}, "is a link")
	}
	if files, err := os.ReadDir(elsewhere); err != nil || len(files) != 0 {
		t.Errorf("behind the link: %v, %v", files, err)
	}
	if got := f.read(tidy); got != before {
		t.Errorf("the first one's folder has %q", got)
	}
	f.save(protocol.SkillSaveParams{ID: first.ID, Name: "Tidy up", Scope: "drive", Content: "changed"})
	if got := f.listed(""); len(got) != 2 || got["Tidy up"].Folder != tidy { // No copy as a third.
		t.Errorf("listed %+v", got)
	}
	f.remove(first.ID, tidy)
}

// What is in the place of a skill's folder, but wasn't made for it, stays listed
// and in place (CAP-186).
func TestRemoveLeavesWhatIsNotTheSkills(t *testing.T) {
	f := newSkillFolders(t)
	ctx := context.Background()
	own := filepath.Join(f.project.RootPath, ".agents", "skills", "release-notes")
	f.write(filepath.Join(own, "SKILL.md"), "---\nname: Team release checklist\n---\nOurs\n")
	same := filepath.Join(f.project.RootPath, ".agents", "skills", "same", "SKILL.md")
	f.write(same, "---\nname: same\n---\n\nOurs too\n") // Just as skill.save writes it.
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("Imported")) }))
	defer page.Close()
	res, err := f.cli.SkillInstall(ctx, protocol.SkillInstallParams{SourceURL: page.URL + "/release-notes.md", Scope: "project", ProjectID: f.project.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := f.listed(f.project.ID)
	if _, ok := got["Team release checklist"]; !ok || got["release-notes"].Folder != "" || !got["release-notes"].Removable {
		t.Errorf("listed %+v", got)
	}
	f.refused("over the team's", protocol.SkillSaveParams{Name: "Release notes", Scope: "project", ProjectID: f.project.ID}, own)
	f.refused("the import over the team's", protocol.SkillSaveParams{ID: res.Skill.ID, Name: "release-notes", Scope: "project", ProjectID: f.project.ID}, own)
	f.remove(res.Skill.ID, "")
	if res, err = f.cli.SkillInstall(ctx, protocol.SkillInstallParams{SourceURL: same, Scope: "project", ProjectID: f.project.ID}); err != nil {
		t.Fatal(err)
	}
	f.remove(res.Skill.ID, "")
	f.read(filepath.Dir(same))
	if text := f.read(own); !strings.Contains(text, "Ours") {
		t.Errorf("the team's skill has %q", text)
	}

	// Also if it took the place of the skill's own folder.
	saved := f.save(protocol.SkillSaveParams{Name: "swap", Scope: "global", Content: "Saved"})
	if err := os.RemoveAll(f.global("swap")); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(f.global("swap"), "SKILL.md"), "---\nname: Mine\n---\n")
	if got := f.listed(""); got["Mine"].Name == "" || got["swap"].Folder != "" {
		t.Errorf("listed %+v", got)
	}
	f.remove(saved.ID, "")
	f.read(f.global("swap"))
}

// Older hubs didn't mark the folders, so they are nobody's: they stay listed and
// in place. The next save of the skill marks its folder, if the skill's text is
// still in it (CAP-186).
func TestFoldersOfOlderHubs(t *testing.T) {
	f := newSkillFolders(t)
	ctx := context.Background()
	old := func(name, content string) protocol.Skill {
		t.Helper()
		sk, err := f.srv.Store().SaveSkill(ctx, protocol.SkillSaveParams{Name: name, Description: "Mine: all ", Globs: []string{"*.go", "a, b"}, AlwaysApply: true, Scope: "global", Content: content})
		if err != nil {
			t.Fatal(err)
		}
		unmarked := sk
		unmarked.ID = ""
		if err := workspace.MakeSkillDir(f.data, workspace.SkillCopyDir(f.global(""), name)); err != nil {
			t.Fatal(err)
		}
		if _, err := workspace.SaveSkill(filepath.Join(f.data, "skills"), unmarked); err != nil {
			t.Fatal(err)
		}
		return sk
	}

	left, kept := old("left", "a"), old("kept", "a\r\n\r\nb\n")
	if got := f.listed(""); got["left"].Folder != "" || !got["left"].Removable {
		t.Errorf("listed %+v", got)
	}
	f.remove(left.ID, "")
	if got := f.listed(""); got["left"].SourcePath == "" || got["left"].Removable {
		t.Errorf("its file is listed as %+v", got["left"])
	}
	f.refused("renamed to what is left", protocol.SkillSaveParams{ID: kept.ID, Name: "left", Scope: "global"}, f.global("left"))
	f.save(protocol.SkillSaveParams{ID: kept.ID, Name: "kept", Scope: "drive", Content: "b"})
	f.remove(kept.ID, f.global("kept"))

	// Of two that share a folder, the one whose text is in it gets it.
	one, two := old("Two words", "one"), old("two-words", "two")
	f.refused("the one written over", protocol.SkillSaveParams{ID: one.ID, Name: "Two words", Scope: "global"}, "belongs to something else")
	f.save(protocol.SkillSaveParams{ID: two.ID, Name: "two-words", Scope: "global", Content: "three"})
	f.refused("the other of two", protocol.SkillSaveParams{ID: one.ID, Name: "Two words", Scope: "global"}, `belongs to the skill "two-words"`)
	f.remove(one.ID, "")
	f.remove(two.ID, f.global("two-words"))

	// An import had no folder there either: what is in its place is another's.
	imported, err := f.srv.Store().SaveSkill(ctx, protocol.SkillSaveParams{Name: "imported", Scope: "global", Content: "Imported"})
	if err != nil {
		t.Fatal(err)
	}
	const text = "---\nname: imported\n---\nOurs\n"
	f.write(filepath.Join(f.global("imported"), "SKILL.md"), text)
	f.refused("an older import", protocol.SkillSaveParams{ID: imported.ID, Name: "imported", Scope: "global", Content: "Ours"}, "belongs to something else")
	f.remove(imported.ID, "")
	if got := f.read(f.global("imported")); got != text {
		t.Errorf("the other's skill has %q", got)
	}
}

// A project's skills can be a link to a folder that is shared. Save goes there, as
// ever, and Remove leaves the file (CAP-186).
func TestSkillsInALinkedFolder(t *testing.T) {
	f := newSkillFolders(t)
	shared := t.TempDir()
	if err := os.Mkdir(filepath.Join(f.project.RootPath, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(f.project.RootPath, ".agents", "skills")); err != nil {
		t.Skip(err)
	}
	sk := f.save(protocol.SkillSaveParams{Name: "tidy", Scope: "project", ProjectID: f.project.ID, Content: "a"})
	f.save(protocol.SkillSaveParams{ID: sk.ID, Name: "tidy", Scope: "project", ProjectID: f.project.ID, Content: "b"})
	if got := f.listed(f.project.ID); got["tidy"].Folder != "" || !got["tidy"].Removable {
		t.Errorf("listed %+v", got)
	}
	f.remove(sk.ID, "")
	if text := f.read(filepath.Join(shared, "tidy")); !strings.Contains(text, "b") {
		t.Errorf("the shared folder has %q", text)
	}
}

// Saving a project's skill never writes among the global ones: without a
// project, or a folder of it, nothing is saved at all (CAP-224).
func TestSkillSaveStaysInItsScope(t *testing.T) {
	ctx := context.Background()
	t.Setenv("HOME", t.TempDir())
	data := t.TempDir()
	srv, err := server.New(server.Config{DataDir: data, ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(ctx)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	bare, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "No folder", RepoURL: "https://github.com/acme/tools"})
	if err != nil {
		t.Fatal(err)
	}
	// Its checkout has moved away.
	root := filepath.Join(t.TempDir(), "checkout")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	moved, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Moved", RootPath: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, root+"-2"); err != nil {
		t.Fatal(err)
	}
	global, err := cli.SkillSave(ctx, protocol.SkillSaveParams{Name: "tidy", Scope: "global", Content: "the global one"})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(data, "skills", "tidy", "SKILL.md")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	for name, p := range map[string]protocol.SkillSaveParams{
		"no project": {Scope: "project"},
		// What the scope picker of the apps sends.
		"no project, moved there":      {ID: global.ID, Scope: "project"},
		"a project without a folder":   {Scope: "project", ProjectID: bare.ID},
		"a project that isn't there":   {Scope: "project", ProjectID: "gone"},
		"no scope, but such a project": {ProjectID: bare.ID},
		"a project that moved away":    {Scope: "project", ProjectID: moved.ID},
		"no project, spelled Project":  {Scope: "Project"},
		"no project, with spaces":      {Scope: " project "},
		"a scope that isn't one":       {Scope: "team"},
	} {
		p.Content = "another one"
		for _, p.Name = range []string{"tidy", "new", "!!!"} { // The second has a free folder, the third none.
			if sk, err := cli.SkillSave(ctx, p); err == nil {
				t.Errorf("%s: saved as %+v", name, sk)
			}
		}
		if _, err := os.Lstat(filepath.Join(data, "skills", "new")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: it has a folder among the global ones: %v", name, err)
		}
		if now, err := os.ReadFile(file); err != nil || string(now) != string(before) {
			t.Errorf("%s: the global copy has %q, %v", name, now, err)
		}
		rows, err := srv.Store().ListSkills(ctx, protocol.SkillListParams{})
		if err != nil || len(rows) != 1 || rows[0].Scope != "global" || rows[0].Content != "the global one" {
			t.Errorf("%s: the database has %+v, %v", name, rows, err)
		}
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder that moved away is back: %v", err)
	}
	if sk, err := cli.SkillSave(ctx, protocol.SkillSaveParams{Name: "日本語"}); err != nil || sk.Name != "日本語" {
		t.Errorf("a name without a folder: %+v, %v", sk, err)
	}
	// Any other scope is still a change away.
	if sk, err := cli.SkillSave(ctx, protocol.SkillSaveParams{ID: global.ID, Name: "tidy", Scope: " Drive "}); err != nil || sk.Scope != "drive" {
		t.Errorf("to drive: %+v, %v", sk, err)
	}
	// If only the file can't be written, the error says what is saved.
	if err := errors.Join(os.Remove(file), os.Mkdir(file, 0o755)); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.SkillSave(ctx, protocol.SkillSaveParams{ID: global.ID, Name: "tidy", Content: "new"}); err == nil || !strings.Contains(err.Error(), "saved in Nova, but not its file") {
		t.Errorf("without its file: %v", err)
	}
	if sk, err := srv.Store().GetSkill(ctx, global.ID); err != nil || sk.Content != "new" {
		t.Errorf("without its file: %+v, %v", sk, err)
	}
}
