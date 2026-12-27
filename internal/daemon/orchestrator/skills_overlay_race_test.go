package orchestrator

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/protocol"
)

type blockingStartAdapter struct {
	*provider.MockAdapter
	threadID string
	started  chan provider.SessionRequest
	release  chan struct{}
}

func (a *blockingStartAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	if req.ThreadID == a.threadID {
		a.started <- req
		select {
		case <-a.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return a.MockAdapter.StartSession(ctx, req, ctrl)
}

func writeOverlayTestSkill(t *testing.T, dir, name, description string) {
	t.Helper()
	folder := filepath.Join(dir, name)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: "+description+"\n---\n\nTest skill.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEngineKeepsOverlayDuringConcurrentProviderStartup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	st := openTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	adapter := &blockingStartAdapter{
		MockAdapter: provider.NewMockAdapter(),
		started:     make(chan provider.SessionRequest, 1),
		release:     make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(adapter.release) }) }
	defer release()
	engine, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(adapter)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = engine.Shutdown(ctx)
	}()

	createThread := func(name string) (protocol.Thread, string) {
		t.Helper()
		dir := t.TempDir()
		proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: name, RootPath: dir})
		if err != nil {
			t.Fatal(err)
		}
		thread, err := st.CreateThread(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: name, ProviderID: adapter.DriverID(), ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		return thread, dir
	}
	a, aDir := createThread("Project A")
	b, bDir := createThread("Project B")
	adapter.threadID = b.ID
	aSkills := filepath.Join(aDir, ".glitched-nova", "skills")
	writeOverlayTestSkill(t, aSkills, "first", "First version")
	writeOverlayTestSkill(t, filepath.Join(bDir, ".glitched-nova", "skills"), "second", "Second project skill")
	if _, err := engine.ensureSession(ctx, a, adapter, "mock-fast", aDir, "", "", ""); err != nil {
		t.Fatal(err)
	}
	bDone := make(chan error, 1)
	go func() {
		_, err := engine.ensureSession(ctx, b, adapter, "mock-fast", bDir, "", "", "")
		bDone <- err
	}()
	released := false
	defer func() {
		if !released {
			release()
			<-bDone
		}
	}()
	var req provider.SessionRequest
	select {
	case req = <-adapter.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if len(req.Skills.List) != 1 {
		t.Fatalf("startup skills = %+v", req.Skills)
	}
	staged := req.Skills.List[0].Path
	if _, err := os.ReadFile(staged); err != nil {
		t.Fatalf("B's staged skill before A restarts: %v", err)
	}
	writeOverlayTestSkill(t, aSkills, "first", "Updated version")
	if _, err := engine.ensureSession(ctx, a, adapter, "mock-fast", aDir, "", "", ""); err != nil {
		t.Fatal(err)
	}
	release()
	released = true
	if err := <-bDone; err != nil {
		t.Fatal(err)
	}
	_, err = os.ReadFile(staged)
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatal("B's provider started with a SKILL.md path deleted by A's replacement sweep")
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestEngineDisabledGlobalSkillStaysDisabledInProjectThreads(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	st := openTestStore(t)
	projDir := t.TempDir()
	proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "Project", RootPath: projDir})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Shutdown(ctx)
	writeOverlayTestSkill(t, filepath.Join(st.DataDir(), "skills"), "global-helper", "Global skill")
	sk, err := st.SaveSkill(ctx, protocol.SkillSaveParams{Name: "global-helper", Scope: "global"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ToggleSkill(ctx, sk.ID, false); err != nil {
		t.Fatal(err)
	}
	unscoped := engine.prepareRunSkills(ctx, protocol.Thread{}, projDir)
	scoped := engine.prepareRunSkills(ctx, protocol.Thread{ProjectID: proj.ID}, projDir)
	if len(unscoped.List) != 0 || len(scoped.List) != 0 {
		t.Fatalf("disabled global-helper staged in %d project skill(s) and %d unscoped skill(s), want 0 in both", len(scoped.List), len(unscoped.List))
	}
}

// A skill on disk that is off stays out of the next turn, also in a work tree
// and where the CLI finds it, but not another of that name (34).
func TestSkillOnDiskThatIsOffStaysOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	st := openTestStore(t)
	projDir, tree := t.TempDir(), filepath.Join(st.DataDir(), "worktrees", "copy")
	proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "Project", RootPath: projDir})
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(Config{Store: st, Skills: workspace.NewSkillStore(), Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Shutdown(ctx)
	writeOverlayTestSkill(t, filepath.Join(st.DataDir(), "skills"), "helper", "The global one")
	for _, dir := range []string{projDir, tree} {
		writeOverlayTestSkill(t, filepath.Join(dir, ".glitched-nova", "skills"), "helper", "The project's")
		writeOverlayTestSkill(t, filepath.Join(dir, ".claude", "skills"), "native", "Found by the CLI")
	}
	found, err := engine.skills.Discover(projDir, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range found {
		if sk.ProjectID == proj.ID {
			if err := st.MarkSkill(ctx, sk, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := engine.prepareRunSkills(ctx, protocol.Thread{ProjectID: proj.ID}, tree)
	if len(got.List) != 1 || got.List[0].Description != "The global one" {
		t.Fatalf("staged %+v", got.List)
	}
	if !slices.ContainsFunc(got.Off, func(o provider.SkillOff) bool {
		return o.Folder == "native" && strings.Contains(o.Path, filepath.Join("worktrees", "copy"))
	}) {
		t.Fatalf("the CLI isn't told of the copy in the work tree: %+v", got.Off)
	}
	if other := engine.prepareRunSkills(ctx, protocol.Thread{}, t.TempDir()); len(other.Off) != 0 {
		t.Fatalf("another thread is told of %+v", other.Off)
	}
}
