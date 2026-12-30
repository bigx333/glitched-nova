//go:build !android && !ios

package main

import (
	"context"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// A real hub has one project and copies of it on 12 VMs, of which one runs. Both apps
// show the project once, and open the files of a thread on the VM.
func TestAProjectWithTwelveCopiesOnScreen(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	base := t.TempDir()
	bin := filepath.Join(base, "novad")
	if err := os.WriteFile(bin, []byte("FAKE-NOVAD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", bin)
	t.Setenv("HOME", base)
	work, bare, gitCfg := filepath.Join(base, "work"), filepath.Join(base, "bare.git"), filepath.Join(base, "gitconfig")
	put := func(name, text string) {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main", work)
	put(filepath.Join(work, "everywhere.md"), "# Everywhere\n")
	git("-C", work, "add", ".")
	git("-C", work, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-m", "init")
	git("clone", "--bare", work, bare)
	git("-C", work, "remote", "add", "origin", "https://example.com/acme/capy-swarm.git")
	put(filepath.Join(work, "only-on-the-hub.md"), "x")
	put(gitCfg, "[url \""+bare+"\"]\n\tinsteadOf = https://example.com/acme/capy-swarm.git\n")
	t.Setenv("GIT_CONFIG_GLOBAL", gitCfg)

	vm := startMockDaemon(t, provider.MockTurnScript{TextChunks: []string{"Hello from the VM"}, Outcome: "settled"})
	dir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	if err := secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		sandbox.CredAuthMethod: "oauth", sandbox.CredAccessToken: "tok", sandbox.CredRefreshToken: "ref",
		sandbox.CredOAuthLogin: "t", sandbox.CredOAuthEmail: "t@boat.dev",
	}); err != nil {
		t.Fatal(err)
	}
	boat := &boatStub{vm: vm, edge: startBoatEdge(t, vm), creating: make(chan struct{}), gate: make(chan struct{})}
	close(boat.gate)
	hub, err := server.New(server.Config{
		DataDir: dir, ListenAddr: "127.0.0.1:0", Version: "0.1.0-test",
		Registry: provider.NewRegistry(provider.NewMockAdapter()), Sandboxes: sandbox.NewRegistry(secrets, boat),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	cli := dialDaemon(t, hub, hub.Addr())
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "capy-swarm", RootPath: work, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	launch := protocol.LaunchStartParams{ID: "l", Title: "On a VM", Thread: &protocol.ThreadCreateParams{HostID: "cloud:boat", ProjectID: proj.ID, Title: "On a VM", ProviderID: "mock", ModelID: "mock-sonnet"}}
	if err := cli.Call(ctx, protocol.MethodLaunchStart, launch, nil); err != nil {
		t.Fatal(err)
	}
	var th protocol.Thread
	for th.ID == "" {
		var res protocol.LaunchListResult
		if err := cli.Call(ctx, protocol.MethodLaunchList, nil, &res); err != nil {
			t.Fatal(err)
		}
		for _, l := range res.Launches {
			if l.Status == protocol.LaunchFailed {
				t.Fatalf("the launch failed: %+v", l)
			} else if l.Status == protocol.LaunchDone && l.Thread != nil {
				th = *l.Thread
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	for i := 2; i <= 12; i++ {
		id := fmt.Sprint("sbx_boat_vm-", i)
		if _, err := hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `INSERT INTO hosts (id, name, kind, status, created_at, updated_at) VALUES (?, ?, 'sandbox', 'stopped', 1, 1)`, Args: []any{id, id}}}); err != nil {
			t.Fatal(err)
		}
		if err := hub.Store().LinkProjectCopy(ctx, store.ProjectCopy{HostID: id, CopyID: "proj_" + id, ProjectID: proj.ID, RootPath: "/home/user/.glitched-nova/clones/capy-swarm"}); err != nil {
			t.Fatal(err)
		}
	}

	backend := newClientBackend(cli)
	backend.cliUpdateInitialDelay = -1
	var queue uiQueue
	backend.SetDispatcher(queue.Post)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	st.ActiveHub = state.HubProfileView{ID: "hub", Name: "My VPS", Kind: "remote", Active: true}
	st.Connection = state.ConnConnected
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatal(err)
	}
	queue.Drain()
	if len(st.Projects) != 1 || len(st.Projects[0].Places) != 12 {
		t.Fatalf("the projects are %+v", st.Projects)
	}

	waitFor := func(tt *ui.Tester, want string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			queue.Drain()
			st.Notify()
			tt.Advance(16 * time.Millisecond)
			if _, ok := tt.Find(want); ok {
				return
			}
		}
		t.Fatalf("no %q on screen: %q", want, tt.Texts())
	}
	click := func(tt *ui.Tester, label string) {
		t.Helper()
		waitFor(tt, label)
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(600 * time.Millisecond)
	}
	save := func(tt *ui.Tester, name string) {
		dir := os.Getenv("NOVA_PROOF_DIR")
		if dir == "" {
			return
		}
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	// asOftenAs compares with an entry that is there once, as an entry can have a name
	// and a label.
	asOftenAs := func(tt *ui.Tester, entry, text string) {
		t.Helper()
		times := func(want string) (n int) {
			for _, s := range tt.Texts() {
				if s == want {
					n++
				}
			}
			return n
		}
		if times(text) != times(entry) || times(entry) == 0 {
			t.Errorf("%q is there %d times: %q", text, times(text), tt.Texts())
		}
	}
	filesOfTheVM := func(tt *ui.Tester, what string) {
		t.Helper()
		waitFor(tt, "everywhere.md")
		if _, ok := tt.Find("only-on-the-hub.md"); ok {
			t.Errorf("%s shows the files of the hub", what)
		}
	}

	desktop := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, th.ID)
	}, 960, 760)
	click(desktop, "Workspace Checkout · capy-swarm")
	asOftenAs(desktop, "Move to Machine / Sandbox", "capy-swarm")
	save(desktop, "desktop-menu")

	// As a thread that only names its project, so that the folder is the VM's copy.
	shown, _ := st.FindThread(th.ID)
	shown.WorktreePath = ""
	st.UpsertThread(*shown)
	if host, root := panes.ThreadFolder(st, th.ID); host != th.HostID || root != th.WorktreePath || root == "" {
		t.Errorf("its folder is %q on %q, want %q", root, host, th.WorktreePath)
	}
	mgr := panes.NewManager()
	defer mgr.Close()
	files := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, th.ID, state.PaneTab{ID: "files", Kind: state.PaneFiles, Title: "Files"}, "side", true)
	}, 480, 640)
	filesOfTheVM(files, "the desktop")
	save(files, "desktop-files")

	sh := mobile.NewShell()
	phone := ui.NewTester(func() { mobile.RootView(st, sh) }, 390, 844)
	phone.Frame()
	sh.ActiveThreadID = th.ID
	sh.Sync()
	click(phone, "Thread menu")
	click(phone, "Files")
	filesOfTheVM(phone, "the phone")
	save(phone, "phone-files")

	sh = mobile.NewShell()
	sh.ComposingNew, sh.ProjectSheetOpen = true, true
	sh.Sync()
	phone = ui.NewTester(func() { mobile.RootView(st, sh) }, 390, 844)
	phone.Advance(time.Second)
	asOftenAs(phone, "Run without attaching a project directory", work)
	save(phone, "phone-projects")
}
