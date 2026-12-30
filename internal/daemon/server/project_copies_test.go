package server_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func sqlOn(t *testing.T, st *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := st.WriteTx(t.Context(), []sqlite.Statement{{SQL: sql, Args: args}}); err != nil {
		t.Fatal(err)
	}
}

func (f *vmCaptainFixture) projects(t *testing.T) []protocol.Project {
	t.Helper()
	return must[*protocol.ProjectListResult](t, "project.list")(f.app.ProjectList(t.Context(), protocol.ProjectListParams{})).Projects
}

func (f *vmCaptainFixture) copyOf(t *testing.T, hostID string) store.ProjectCopy {
	t.Helper()
	copies, err := f.hub.Store().ProjectCopiesOn(t.Context(), hostID)
	if err != nil || len(copies) != 1 {
		t.Fatalf("the copies on %s are %+v, %v", hostID, copies, err)
	}
	return copies[0]
}

func TestACopyIsAPlaceOfTheHubsProject(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))

	list := f.projects(t)
	if len(list) != 1 || list[0].ID != f.project.ID || len(list[0].Places) != 2 || list[0].RootPath != f.project.RootPath {
		t.Fatalf("the projects are %+v", list)
	}
	for i, id := range []string{f.kirk.ID, painter.ID} {
		th := must[*protocol.Thread](t, "thread")(f.app.ThreadGet(ctx, id))
		there, ok := list[0].At(th.HostID)
		onVM, err := f.vms[i].Store().GetThread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if own, err := f.vms[i].Store().GetProject(ctx, onVM.ProjectID); err != nil || !ok || own.ID == f.project.ID || own.RootPath != there.RootPath || th.ProjectID != f.project.ID {
			t.Errorf("%s is in %q; its machine has %+v, the hub %+v, %v", th.Title, th.ProjectID, own, there, err)
		}
	}

	// The app names the one project, and each machine finds its copy.
	c := f.copyOf(t, painter.HostID)
	made := must[*protocol.Thread](t, "a thread there")(f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: painter.HostID, ProjectID: f.project.ID, Title: "By hand", WorktreeMode: "checkout"}))
	if onVM, err := f.vms[1].Store().GetThread(ctx, made.ID); err != nil || onVM.ProjectID != c.CopyID || made.ProjectID != f.project.ID {
		t.Errorf("made %+v, there it is %+v, %v", made, onVM, err)
	}
	by := must[*protocol.ThreadListResult](t, "threads")(f.app.ThreadList(ctx, protocol.ThreadListParams{ProjectID: f.project.ID, IncludeSubagent: true}))
	for _, id := range []string{f.kirk.ID, painter.ID, made.ID} {
		if !slices.ContainsFunc(by.Threads, func(th protocol.Thread) bool { return th.ID == id }) {
			t.Errorf("%s isn't among the %d threads of the project", id, len(by.Threads))
		}
	}

	// So does an app that still has the copy's own ID, and names no machine.
	if got := must[*protocol.Project](t, "project")(f.app.ProjectGet(ctx, c.CopyID)); got.ID != f.project.ID || got.HostID != painter.HostID {
		t.Errorf("the copy's ID gives %+v", got)
	}
	old := must[*protocol.Thread](t, "a thread by the copy's ID")(f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: c.CopyID, Title: "Old draft", WorktreeMode: "checkout"}))
	if onVM, err := f.vms[1].Store().GetThread(ctx, old.ID); err != nil || onVM.ProjectID != c.CopyID || old.ProjectID != f.project.ID || old.HostID != painter.HostID {
		t.Errorf("made %+v, there it is %+v, %v", old, onVM, err)
	}

	// Without the machine, the project stays.
	if err := f.hub.Store().DeleteHost(ctx, painter.HostID); err != nil {
		t.Fatal(err)
	}
	if left := must[*protocol.Project](t, "project")(f.app.ProjectGet(ctx, f.project.ID)); len(left.Places) != 1 {
		t.Errorf("its places are %+v", left.Places)
	}
}

func TestATextThatIsAnIDStays(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	c := f.copyOf(t, f.kirk.HostID)
	for _, text := range []string{c.CopyID, c.ProjectID, `{"projectId":"` + c.CopyID + `"}`} {
		must[*protocol.MessageSendResult](t, "send")(f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: f.kirk.ID, Text: text, Delivery: "queue"}))
		eventually(t, 10*time.Second, func() bool {
			there, err := f.vms[0].Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: f.kirk.ID, Limit: 50})
			here, herr := f.app.MessageList(ctx, protocol.MessageListParams{ThreadID: f.kirk.ID, Limit: 50})
			return err == nil && herr == nil && hasText(there.Messages, text) && hasText(here.Messages, text)
		}, "the message "+text+" changed on its way")

		must[*protocol.FSWriteResult](t, "write")(f.app.FSWrite(ctx, protocol.FSWriteParams{HostID: f.kirk.HostID, RootPath: c.RootPath, RelPath: "note", Content: text}))
		if raw, err := os.ReadFile(filepath.Join(c.RootPath, "note")); err != nil || string(raw) != text {
			t.Errorf("the file has %q, want %q, %v", raw, text, err)
		}
		if got := must[*protocol.FileContent](t, "read")(f.app.FSRead(ctx, protocol.FSReadParams{HostID: f.kirk.HostID, RootPath: c.RootPath, RelPath: "note"})); got.Content != text {
			t.Errorf("the file reads %q, want %q", got.Content, text)
		}
		putIssue(t, f.vms[0].Store(), protocol.IssueCreateParams{Title: "Is " + text, Description: text, ProjectID: c.CopyID})
	}
	f.reconnect(t, f.kirk.HostID) // The hub takes the issues over.
	eventually(t, 10*time.Second, func() bool {
		return len(must[*protocol.IssueListResult](t, "issues")(f.app.IssueList(ctx, protocol.IssueListParams{})).Issues) == 3
	}, "the hub never took the issues")
	for _, iss := range must[*protocol.IssueListResult](t, "issues")(f.app.IssueList(ctx, protocol.IssueListParams{})).Issues {
		if iss.Title != "Is "+iss.Description || iss.ProjectID != f.project.ID {
			t.Errorf("an issue became %q, %q in %q", iss.Title, iss.Description, iss.ProjectID)
		}
	}
}

func hasText(msgs []protocol.Message, text string) bool {
	for _, m := range msgs {
		if m.Text == text {
			return true
		}
	}
	return false
}

// A VM may do the same with the ID of the hub's project and with that of its copy as
// when the hub doesn't know the copy.
func TestACopyGivesAVMNoRights(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	c := f.copyOf(t, f.kirk.HostID)
	must[*protocol.Issue](t, "the user's issue")(f.app.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Secret", ProjectID: f.project.ID}))
	outcome := func(project string, err error) string {
		var refused *protocol.RPCError
		if errors.As(err, &refused) {
			return string(refused.Code)
		} else if err != nil {
			return err.Error()
		}
		return project
	}
	n := 0
	try := func() map[string]string {
		out := map[string]string{}
		for name, id := range map[string]string{"the hub's": c.ProjectID, "its own": c.CopyID, "none": "proj_none"} {
			n++
			iss, err := f.agent.IssueCreate(ctx, protocol.IssueCreateParams{Title: fmt.Sprint("Made ", n), ProjectID: id})
			if err != nil {
				iss = &protocol.Issue{}
			} else if _, derr := f.app.IssueDelete(ctx, iss.ID); derr != nil {
				t.Fatal(derr)
			}
			out[name+", make an issue"] = outcome(iss.ProjectID, err)
			list, err := f.agent.IssueList(ctx, protocol.IssueListParams{ProjectID: id})
			if err != nil {
				list = &protocol.IssueListResult{}
			}
			out[name+", list issues"] = outcome(fmt.Sprint(len(list.Issues)), err)
			p := crewParams(fmt.Sprint("Crew ", n))
			p.ID, p.ProjectID, p.WorktreeMode, p.HostID = fmt.Sprint("crew_", n), id, "worktree", f.kirk.HostID
			_, err = f.agent.CaptainCrewStart(ctx, p)
			out[name+", start crew on its own VM"] = outcome("started", err)
			_, err = f.agent.ProjectGet(ctx, id)
			out[name+", read the project"] = outcome("read", err)
		}
		return out
	}
	linked := try()
	sqlOn(t, f.hub.Store(), `DELETE FROM project_copies`)
	f.reconnect(t, f.kirk.HostID)
	eventually(t, 10*time.Second, func() bool {
		_, err := f.agent.IssueList(ctx, protocol.IssueListParams{})
		return err == nil
	}, "the VM never reached the hub again")
	for what, got := range linked {
		t.Logf("%s: %s", what, got)
	}
	for what, before := range try() {
		if linked[what] != before {
			t.Errorf("%s: %q with the copy on record, %q without", what, linked[what], before)
		}
	}
}

// Copies from before the hub recorded them.
func TestOldCopiesAreRecognized(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, f *vmCaptainFixture, vm *store.Store, copyID string)
		want   int // projects in the list
	}{
		"a copy": {func(*testing.T, *vmCaptainFixture, *store.Store, string) {}, 1},
		"a copy without a remote": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, vm, `DELETE FROM project_repos`)
		}, 1},
		"a fork": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, vm, `UPDATE project_repos SET remote_url = 'https://example.com/fork/app.git'`)
		}, 2},
		"a folder of the user": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, vm, `UPDATE projects SET root_path = '/home/me/app' WHERE id = ?`, id)
		}, 2},
		"a clones folder of the user": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, vm, `UPDATE projects SET root_path = '/home/me/work/clones/app' WHERE id = ?`, id)
		}, 2},
		"a remote in another case": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, f.hub.Store(), `UPDATE project_repos SET remote_url = 'https://example.com/team/app.git'`)
			sqlOn(t, vm, `UPDATE project_repos SET remote_url = 'https://example.com/Team/App.git'`)
		}, 2},
		"remotes known only without their server": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			for st, project := range map[*store.Store]string{f.hub.Store(): f.project.ID, vm: id} {
				sqlOn(t, st, `DELETE FROM project_repos`)
				sqlOn(t, st, `UPDATE projects SET repo_identity = 'remote:team/app' WHERE id = ?`, project)
			}
		}, 2},
		"a remote of another server": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, f.hub.Store(), `UPDATE project_repos SET remote_url = 'https://github.com/team/app.git', repo_full_name = 'team/app'`)
			sqlOn(t, vm, `UPDATE project_repos SET remote_url = 'deploy@example.com:team/app.git', repo_full_name = 'team/app'`)
		}, 2},
		"a project of the hub without a folder": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, f.hub.Store(), `DELETE FROM project_repos`)
			sqlOn(t, f.hub.Store(), `UPDATE projects SET repo_identity = 'https://github.com/team/app' WHERE id = ?`, f.project.ID)
			sqlOn(t, vm, `UPDATE project_repos SET remote_url = 'https://github.com/team/app.git'`)
		}, 1},
		"a remote that ends in .git": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, f.hub.Store(), `UPDATE project_repos SET remote_url = 'https://example.com/team/app'`)
			sqlOn(t, vm, `UPDATE project_repos SET remote_url = 'https://example.com/team/app.git'`)
		}, 2},
		"a GitHub remote in another case": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, f.hub.Store(), `UPDATE project_repos SET remote_url = 'https://github.com/team/app.git'`)
			sqlOn(t, vm, `UPDATE project_repos SET remote_url = 'git@github.com:Team/App.git'`)
		}, 1},
		"made since": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, f.hub.Store(), `UPDATE schema_migrations SET applied_at = 1`)
		}, 2},
		"from a snapshot": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, f.hub.Store(), `UPDATE schema_migrations SET applied_at = 1`)
			sqlOn(t, f.hub.Store(), `INSERT INTO hosts (id, name, created_at, updated_at) VALUES ('original', 'x', 1, 1)`)
			sqlOn(t, f.hub.Store(), `INSERT INTO project_copies VALUES ('original', ?, ?, '', 1)`, id, f.project.ID)
		}, 1},
		"a machine of the user": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			sqlOn(t, f.hub.Store(), `DELETE FROM sandbox_instances`)
		}, 2},
		"two on the hub": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			f.second(t)
		}, 3},
		"two on the hub, one with its Captain": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			f.second(t)
			if err := f.hub.Store().SaveCrewLink(t.Context(), store.CrewLink{ThreadID: "t", HostID: f.kirk.HostID, CaptainID: f.captain.ID, ParentThreadID: f.captain.ID}); err != nil {
				t.Fatal(err)
			}
		}, 2},
		"two on the hub, both with Captains there": {func(t *testing.T, f *vmCaptainFixture, vm *store.Store, id string) {
			spock, err := f.hub.Store().CreateCaptain(t.Context(), protocol.CaptainCreateParams{ProjectID: f.second(t), Title: "Spock", ProviderID: "mock", ModelID: "mock-sonnet"})
			if err != nil {
				t.Fatal(err)
			}
			for _, captain := range []string{f.captain.ID, spock.ID} {
				if err := f.hub.Store().SaveCrewLink(t.Context(), store.CrewLink{ThreadID: "t" + captain, HostID: f.kirk.HostID, CaptainID: captain, ParentThreadID: captain}); err != nil {
					t.Fatal(err)
				}
			}
		}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			f := newVMCaptainFixture(t, 0)
			ctx, vm := t.Context(), f.vms[0].Store()
			copyID := f.copyOf(t, f.kirk.HostID).CopyID
			sqlOn(t, f.hub.Store(), `DELETE FROM project_copies`)
			sqlOn(t, f.hub.Store(), `UPDATE schema_migrations SET applied_at = ?`, time.Now().Add(time.Hour).UnixNano())
			sqlOn(t, vm, `UPDATE projects SET root_path = '/home/vm/.glitched-nova/clones/app' WHERE id = ?`, copyID)
			c.change(t, f, vm, copyID)
			f.reconnect(t, f.kirk.HostID)

			list := f.projects(t)
			want := f.project.ID
			if len(list) != c.want {
				t.Errorf("the projects are %+v", list)
			}
			if copies, err := f.hub.Store().ProjectCopiesOn(ctx, f.kirk.HostID); err != nil || len(copies) == 0 {
				want = copyID
			}
			h, err := f.hub.Store().GetHost(ctx, f.kirk.HostID)
			if err != nil || len(h.Sandbox.CachedProjects) != 0 != (want == copyID) {
				t.Errorf("kept for when it sleeps: %+v, %v", h.Sandbox, err)
			}
			if th := must[*protocol.Thread](t, "Kirk")(f.app.ThreadGet(ctx, f.kirk.ID)); th.ProjectID != want {
				t.Errorf("Kirk is in %q, want %q", th.ProjectID, want)
			}
			if own, err := vm.GetProject(ctx, copyID); err != nil || own.ArchivedAt != nil {
				t.Errorf("the VM's own project is %+v, %v", own, err)
			}
		})
	}
}

// Of two lists that a machine sent before its copy was recorded, both get the hub's ID.
func TestTwoListsWithAnOldCopy(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx, st := t.Context(), f.hub.Store()
	c := f.copyOf(t, f.kirk.HostID)
	sqlOn(t, st, `DELETE FROM project_copies`)
	sqlOn(t, st, `UPDATE schema_migrations SET applied_at = ?`, time.Now().Add(time.Hour).UnixNano())
	old := must[protocol.Project](t, "the VM's project")(f.vms[0].Store().GetProject(ctx, c.CopyID))
	old.RootPath = "/home/vm/.glitched-nova/clones/app"
	for _, list := range []string{"first", "second"} {
		there := []protocol.Project{old}
		if f.hub.RecordOldCopiesForTest(ctx, c.HostID, there); there[0].ID != c.ProjectID {
			t.Errorf("the %s list names %s, want %s", list, there[0].ID, c.ProjectID)
		}
	}
	// Apps read the machine again, whose kept projects are fewer now.
	events, _, err := st.EventSink().ListEventsAfter(ctx, "", 0, 1000, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-3:]
	if !slices.ContainsFunc(last, func(e store.StoredEvent) bool {
		var h protocol.HintEvent
		return json.Unmarshal(e.Payload, &h) == nil && h.Table == protocol.TableHosts && h.EntityID == c.HostID
	}) {
		t.Errorf("after the link the apps were told %+v", last)
	}
	second := f.second(t)
	if err := st.LinkProjectCopy(ctx, store.ProjectCopy{HostID: c.HostID, CopyID: c.CopyID, ProjectID: second}); err == nil {
		t.Error("a copy is of two projects")
	}
}

// A list names the hub's project once the copy is recorded, also if the connection
// can't use that yet and closes.
func TestAListWithACopyThatTheConnectionCantUse(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx, st := t.Context(), f.hub.Store()
	c := f.copyOf(t, f.kirk.HostID)
	old := must[protocol.Project](t, "the VM's project")(f.vms[0].Store().GetProject(ctx, c.CopyID))
	old.RootPath = "/home/vm/.glitched-nova/clones/app"
	sqlOn(t, st, `UPDATE schema_migrations SET applied_at = ?`, time.Now().Add(time.Hour).UnixNano())
	// The table takes a link, but fails when one is read whole.
	sqlOn(t, st, `DROP TABLE project_copies`)
	sqlOn(t, st, `CREATE TABLE links (host_id, copy_id, project_id, created_at)`)
	sqlOn(t, st, `CREATE VIEW project_copies AS SELECT host_id, copy_id, project_id, created_at, json_extract(copy_id, '$') AS root_path FROM links`)
	sqlOn(t, st, `CREATE TRIGGER link INSTEAD OF INSERT ON project_copies BEGIN INSERT INTO links VALUES (NEW.host_id, NEW.copy_id, NEW.project_id, NEW.created_at); END`)
	there := []protocol.Project{old}
	if f.hub.RecordOldCopiesForTest(ctx, c.HostID, there); there[0].ID != c.ProjectID {
		t.Errorf("the list names %s, want %s", there[0].ID, c.ProjectID)
	}
	if h, err := st.GetHost(ctx, c.HostID); err != nil || h.Status != protocol.HostStatusOffline {
		t.Errorf("the machine is %s, %v", h.Status, err)
	}
}

// second adds another checkout of the same repository to the hub.
func (f *vmCaptainFixture) second(t *testing.T) string {
	t.Helper()
	p, err := f.hub.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "app 2", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range must[*protocol.Project](t, "project")(f.app.ProjectGet(t.Context(), f.project.ID)).Repos {
		r.ID, r.ProjectID = "", p.ID
		if _, err := f.hub.Store().UpsertProjectRepo(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	return p.ID
}

// What the hub keeps of a machine that sleeps is under the one project too.
func TestThreadsKeptOfAMachineNameTheHubsProject(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx, st := t.Context(), f.hub.Store()
	c := f.copyOf(t, f.kirk.HostID)
	sqlOn(t, st, `DELETE FROM project_copies`)
	kept := `{"providerId":"boat","cachedThreads":[{"id":"t","title":"` + c.CopyID + `","projectId":"` + c.CopyID + `"}],"cachedProjects":[{"id":"` + c.CopyID + `"},{"id":"own","name":"Its own"}]}`
	sqlOn(t, st, `UPDATE hosts SET sandbox_json = ? WHERE id = ?`, kept, c.HostID)
	sqlOn(t, st, `INSERT INTO remote_threads_replica (thread_id, host_id, thread_json, updated_at) VALUES ('kept', ?, ?, 1)`, c.HostID, `{"id":"kept","title":"`+c.CopyID+`","projectId":"`+c.CopyID+`"}`)
	if err := st.LinkProjectCopy(ctx, c); err != nil {
		t.Fatal(err)
	}
	// What the machine said before the link is stored after it, under either ID.
	if err := st.SetSandboxProjects(ctx, c.HostID, []protocol.Project{{ID: c.CopyID}, {ID: c.ProjectID}, {ID: "own", Name: "Its own"}}); err != nil {
		t.Fatal(err)
	}
	h, err := st.GetHost(ctx, c.HostID)
	if err != nil {
		t.Fatal(err)
	}
	if th := h.Sandbox.CachedThreads[0]; th.ProjectID != c.ProjectID || th.Title != c.CopyID || len(h.Sandbox.CachedProjects) != 1 || h.Sandbox.CachedProjects[0].Name != "Its own" {
		t.Errorf("kept %+v and %+v", th, h.Sandbox.CachedProjects)
	}
	replicas := must[[]protocol.Thread](t, "replicas")(st.ListRemoteThreadReplicas(ctx, c.HostID))
	i := slices.IndexFunc(replicas, func(th protocol.Thread) bool { return th.ID == "kept" })
	if i < 0 || replicas[i].ProjectID != c.ProjectID || replicas[i].Title != c.CopyID {
		t.Errorf("the replicas are %+v", replicas)
	}
	if err := st.LinkProjectCopy(ctx, store.ProjectCopy{HostID: c.HostID, CopyID: "proj_second", ProjectID: c.ProjectID}); err == nil {
		t.Error("a machine has two copies of one project")
	}
}
