package server_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// gatedSandboxAdapter holds sandbox creation until gate is closed.
type gatedSandboxAdapter struct {
	*mockSandboxAdapter
	creating chan struct{}
	gate     chan struct{}
	onDelete func() // optional
	refusal  error  // of Create, optional
}

func (a *gatedSandboxAdapter) Delete(ctx context.Context, creds map[string]string, id string) error {
	if a.onDelete != nil {
		a.onDelete()
	}
	return a.mockSandboxAdapter.Delete(ctx, creds, id)
}

func (a *gatedSandboxAdapter) Create(ctx context.Context, creds map[string]string, p protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	a.creating <- struct{}{}
	select {
	case <-a.gate:
		if a.refusal != nil {
			return protocol.SandboxInstance{}, a.refusal
		}
		return a.mockSandboxAdapter.Create(ctx, creds, p)
	case <-ctx.Done():
		return protocol.SandboxInstance{}, ctx.Err()
	}
}

type launchFixture struct {
	hub     *server.Server
	peer    *server.Server // runs in every sandbox
	adapter *gatedSandboxAdapter
	dir     string
	repo    string // checkout on the hub whose remote is cloneable
	remote  string // the remote, a bare repository
}

func (f *launchFixture) start(t *testing.T) {
	t.Helper()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: f.dir, DisableKeychain: true, DisableEnv: true})
	if f.adapter.ID() == protocol.SandboxProviderInstaBox {
		if err := secrets.Set(f.adapter.ID(), map[string]string{sandbox.CredAPIKey: "ibk_fixture"}); err != nil {
			t.Fatal(err)
		}
	} else {
		seedMockBoatOAuth(t, secrets, "boat_live_launch_1234")
	}
	hub, err := server.New(server.Config{
		DataDir: f.dir, ListenAddr: "127.0.0.1:0", Version: "hub",
		Registry:        provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:       sandbox.NewRegistry(secrets, f.adapter),
		NovadBinaryPath: stubNovadBinary(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	f.hub = hub
}

func newLaunchFixture(t *testing.T, agents ...provider.ProviderAdapter) *launchFixture {
	t.Helper()
	return launchFixtureFor(t, protocol.SandboxProviderBoat, agents...)
}
func launchFixtureFor(t *testing.T, id protocol.SandboxProviderID, agents ...provider.ProviderAdapter) *launchFixture {
	base := t.TempDir()
	f := &launchFixture{dir: t.TempDir(), repo: filepath.Join(base, "app"), remote: filepath.Join(base, "remote.git")}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main", f.repo)
	git("-C", f.repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init")
	git("clone", "-q", "--bare", f.repo, f.remote)
	git("-C", f.repo, "remote", "add", "origin", "https://example.com/acme/app.git")
	cfg := filepath.Join(base, "gitconfig")
	if err := os.WriteFile(cfg, []byte("[url \""+f.remote+"\"]\n\tinsteadOf = https://example.com/acme/app.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("NOVA_LINUX_NOVAD_BIN", stubNovadBinary(t))
	f.peer = startTestSandbox(t, agents...)
	f.adapter = &gatedSandboxAdapter{
		mockSandboxAdapter: newMockSandboxAdapter(t, id, f.peer),
		creating:           make(chan struct{}, 8), gate: make(chan struct{}),
	}
	f.start(t)
	return f
}

func (f *launchFixture) client(t *testing.T) *client.Client {
	return newConnectedClient(t, f.hub, f.hub.Tokens().Full, protocol.ScopeFull)
}

func (f *launchFixture) project(t *testing.T, cli *client.Client) *protocol.Project {
	t.Helper()
	p, err := cli.ProjectCreate(context.Background(), protocol.ProjectCreateParams{Name: "app", RootPath: f.repo, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func startLaunch(t *testing.T, cli *client.Client, p protocol.LaunchStartParams) protocol.Launch {
	t.Helper()
	var l protocol.Launch
	if err := cli.Call(context.Background(), protocol.MethodLaunchStart, p, &l); err != nil {
		t.Fatalf("launch.start: %v", err)
	}
	return l
}

func launchByID(t *testing.T, cli *client.Client, id string) *protocol.Launch {
	t.Helper()
	var res protocol.LaunchListResult
	if err := cli.Call(context.Background(), protocol.MethodLaunchList, nil, &res); err != nil {
		t.Fatalf("launch.list: %v", err)
	}
	if i := slices.IndexFunc(res.Launches, func(l protocol.Launch) bool { return l.ID == id }); i >= 0 {
		return &res.Launches[i]
	}
	return nil
}

func waitLaunch(t *testing.T, cli *client.Client, id string, want protocol.LaunchStatus) protocol.Launch {
	t.Helper()
	var l *protocol.Launch
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if l = launchByID(t, cli, id); l != nil && l.Status == want {
			return *l
		}
	}
	t.Fatalf("launch never became %s: %+v", want, l)
	return protocol.Launch{}
}

func boatThread(project, branch string) *protocol.ThreadCreateParams {
	return &protocol.ThreadCreateParams{
		HostID: "cloud:boat", ProjectID: project, BaseBranch: branch, WorktreeMode: "worktree",
		ProviderID: "mock", ModelID: "mock-sonnet", InitialPrompt: "go",
	}
}

func TestLaunchUsesHubSandboxSize(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	if _, err := f.client(t).SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: []byte(`{"sandboxDefaultSizes":{"boat":"small"}}`)}); err != nil {
		t.Fatal(err)
	}
	cli := f.client(t)
	l := startLaunch(t, cli, protocol.LaunchStartParams{ID: "sized", Thread: boatThread(f.project(t, cli).ID, "")})
	waitLaunch(t, cli, l.ID, protocol.LaunchDone)
	f.adapter.mu.Lock()
	defer f.adapter.mu.Unlock()
	if got := f.adapter.lastCreateParams.Size; got != "small" {
		t.Fatalf("launched size = %q, want small", got)
	}
}

// The client that asked for the launch leaves while the VM is being made. It
// asked twice, as it would after losing the first reply.
func TestLaunchFinishesWithoutItsClient(t *testing.T) {
	f := newLaunchFixture(t)
	phone := f.client(t)
	proj := f.project(t, phone)
	p := protocol.LaunchStartParams{ID: "pending-1", Title: "Go!", ProjectName: "app", Thread: boatThread(proj.ID, "")}
	startLaunch(t, phone, p)
	<-f.adapter.creating
	if l := startLaunch(t, phone, p); l.Status != protocol.LaunchRunning {
		t.Fatalf("repeated start = %+v", l)
	}
	_ = phone.Close()
	close(f.adapter.gate)

	back := f.client(t)
	l := waitLaunch(t, back, p.ID, protocol.LaunchDone)
	if l.Thread == nil || l.Thread.HostID != "sbx_boat_sbx-1" || l.Thread.WorktreeMode != "checkout" || l.Thread.Branch != "main" {
		t.Fatalf("launched thread = %+v", l.Thread)
	}
	for _, s := range l.Steps {
		if s.Status != protocol.LaunchStepDone {
			t.Errorf("step %s is %s: %s", s.Key, s.Status, s.Error)
		}
	}
	msgs, err := back.MessageList(context.Background(), protocol.MessageListParams{ThreadID: l.Thread.ID})
	if err != nil || len(msgs.Messages) == 0 || msgs.Messages[0].Text != "go" {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
	if n := len(f.adapter.creating); n != 0 {
		t.Fatalf("%d extra sandboxes were requested", n)
	}
}

func TestLaunchFailureDeletesSandboxAndRetries(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	cli := f.client(t)
	proj := f.project(t, cli)
	// A Captain whose creation reply got lost must not keep the sandbox alive.
	peer := newConnectedClient(t, f.peer, f.peer.Tokens().Full, protocol.ScopeFull)
	if err := peer.Call(context.Background(), protocol.MethodCaptainCreate, protocol.CaptainCreateParams{
		Title: "Lost", ProjectID: f.project(t, peer).ID, WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet",
	}, nil); err != nil {
		t.Fatal(err)
	}
	// Nothing else can move into a sandbox that may still be deleted.
	var moveErr error
	f.adapter.onDelete = func() {
		moveErr = cli.Call(context.Background(), protocol.MethodThreadMoveHost, protocol.ThreadMoveHostParams{ThreadID: "any", TargetHostID: "sbx_boat_sbx-1"}, nil)
	}
	moved := f.remote + ".moved"
	if err := os.Rename(f.remote, moved); err != nil {
		t.Fatal(err)
	}
	p := protocol.LaunchStartParams{ID: "pending-2", Title: "Captain", Captain: &protocol.CaptainCreateParams{
		HostID: "cloud:boat", ProjectID: proj.ID, Branch: "main", WorktreeMode: "worktree", ProviderID: "mock", ModelID: "mock-sonnet",
	}}
	startLaunch(t, cli, p)
	l := waitLaunch(t, cli, p.ID, protocol.LaunchFailed)
	i := slices.IndexFunc(l.Steps, func(s protocol.LaunchStep) bool { return s.Key == protocol.LaunchStepClone })
	if i < 0 || l.Steps[i].Status != protocol.LaunchStepError ||
		!strings.HasPrefix(l.Error, "Git could not clone the repository: ") || !strings.Contains(l.Error, f.remote) || strings.ContainsAny(l.Error, "\n") || l.Steps[i].Error != l.Error {
		t.Fatalf("failed launch = %+v", l)
	}
	if n := f.adapter.deleteCalls.Load(); n != 1 {
		t.Fatalf("sandbox deletes = %d, want 1", n)
	}
	if moveErr == nil || !strings.Contains(moveErr.Error(), "still being set up") {
		t.Fatalf("move into the failing sandbox = %v", moveErr)
	}

	if err := os.Rename(moved, f.remote); err != nil {
		t.Fatal(err)
	}
	if err := cli.Call(context.Background(), protocol.MethodLaunchRetry, protocol.IDParams{ID: p.ID}, nil); err != nil {
		t.Fatal(err)
	}
	l = waitLaunch(t, cli, p.ID, protocol.LaunchDone)
	if l.Error != "" || l.Thread.Kind != protocol.ThreadKindCaptain || l.Thread.HostID != "sbx_boat_sbx-2" {
		t.Fatalf("retried launch = %+v thread %+v", l, l.Thread)
	}
}

func TestLaunchDismissStopsSetup(t *testing.T) {
	f := newLaunchFixture(t)
	cli := f.client(t)
	startLaunch(t, cli, protocol.LaunchStartParams{ID: "pending-3", Thread: boatThread("", "")})
	<-f.adapter.creating
	if err := cli.Call(context.Background(), protocol.MethodLaunchDismiss, protocol.IDParams{ID: "pending-3"}, nil); err != nil {
		t.Fatal(err)
	}
	close(f.adapter.gate)
	time.Sleep(200 * time.Millisecond)
	if l := launchByID(t, cli, "pending-3"); l != nil {
		t.Fatalf("dismissed launch still listed: %+v", l)
	}
	// A resend of the start that was still on its way does not bring it back.
	if l := startLaunch(t, cli, protocol.LaunchStartParams{ID: "pending-3", Thread: boatThread("", "")}); l.Status != protocol.LaunchDismissed {
		t.Fatalf("late start = %+v", l)
	}
	if list, err := f.adapter.List(context.Background(), nil); err != nil || len(list) != 0 {
		t.Fatalf("dismissed launch left sandboxes %+v, %v", list, err)
	}
}

// A hub restart ends a running launch, but not the memory of it.
func TestLaunchSurvivesHubRestart(t *testing.T) {
	f := newLaunchFixture(t)
	startLaunch(t, f.client(t), protocol.LaunchStartParams{ID: "pending-4", Thread: boatThread("", "")})
	<-f.adapter.creating
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(f.adapter.gate)
	f.start(t)
	cli := f.client(t)
	if l := launchByID(t, cli, "pending-4"); l == nil || l.Status != protocol.LaunchFailed || !strings.Contains(l.Error, "restarted") {
		t.Fatalf("launch after restart = %+v", l)
	}
	if err := cli.Call(context.Background(), protocol.MethodLaunchRetry, protocol.IDParams{ID: "pending-4"}, nil); err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, cli, "pending-4", protocol.LaunchDone); l.Prompt != "go" || l.Thread.WorktreeMode != "scratch" {
		t.Fatalf("retried launch = %+v", l)
	}
}

// Work asked for directly is finished too, and cloning registers the project
// in the same request.
// Any client can give back the files of a launch that failed, also after a
// restart of the hub, and those of one that failed before the hub listed them.
func TestAFailedLaunchListsItsFiles(t *testing.T) {
	ctx := context.Background()
	f := newLaunchFixture(t)
	f.adapter.refusal = errors.New("no more VMs")
	close(f.adapter.gate)
	cli := f.client(t)
	var ids []string
	for _, name := range []string{"notes.txt", "log.txt"} {
		att, err := cli.UploadAttachment(ctx, "", name, "text/plain", strings.NewReader(name))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, att.ID)
	}
	th := boatThread("", "")
	th.InitialPrompt, th.AttachmentIDs = "read these", ids
	startLaunch(t, cli, protocol.LaunchStartParams{ID: "pending-files", Thread: th})
	check := func(when string) {
		t.Helper()
		l := waitLaunch(t, cli, "pending-files", protocol.LaunchFailed)
		var got []string
		for _, att := range l.Attachments {
			if att.LocalPath != "" {
				t.Errorf("%s: %s says where it is on the hub: %s", when, att.Filename, att.LocalPath)
			}
			body, _, err := cli.DownloadAttachment(ctx, att.ID)
			if err != nil {
				t.Fatalf("%s: %s: %v", when, att.Filename, err)
			}
			data, _ := io.ReadAll(body)
			_ = body.Close()
			got = append(got, att.ID+string(data))
		}
		if want := []string{ids[0] + "notes.txt", ids[1] + "log.txt"}; !slices.Equal(got, want) {
			t.Fatalf("%s: files %q, want %q", when, got, want)
		}
	}
	check("failed")
	restart := func() {
		t.Helper()
		if err := f.hub.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		f.start(t)
		cli = f.client(t)
	}
	restart()
	check("after a restart")
	if err := cli.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: "pending-files"}, nil); err != nil {
		t.Fatal(err)
	}
	check("after a retry")

	recs, err := f.hub.Store().ListLaunches(ctx)
	if err != nil || len(recs) != 1 {
		t.Fatalf("records %+v, %v", recs, err)
	}
	recs[0].Launch.Attachments = nil
	if err := f.hub.Store().SaveLaunch(ctx, recs[0]); err != nil {
		t.Fatal(err)
	}
	restart()
	check("from an older hub")
	if l := waitLaunch(t, cli, "pending-files", protocol.LaunchFailed); l.Rev <= recs[0].Launch.Rev {
		t.Errorf("rev %d after the files were added, want more than %d, or apps that have the launch pass them over", l.Rev, recs[0].Launch.Rev)
	}
}

func TestRequestsOutliveTheirConnection(t *testing.T) {
	f := newLaunchFixture(t)
	phone := f.client(t)
	go func() {
		_ = phone.Call(context.Background(), protocol.MethodSandboxCreate, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "box"}, nil)
	}()
	<-f.adapter.creating
	_ = phone.Close()
	time.Sleep(100 * time.Millisecond)
	close(f.adapter.gate)
	cli := f.client(t)
	waitFor(t, func() bool {
		h, err := cli.HostGet(context.Background(), protocol.HostGetParams{ID: "sbx_boat_sbx-1"})
		return err == nil && h.Status == protocol.HostStatusOnline
	}, "the sandbox was not created")

	for _, hostID := range []string{"", "sbx_boat_sbx-1"} {
		var res protocol.ProjectCloneResult
		if err := cli.Call(context.Background(), protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID: hostID, RemoteURL: "https://example.com/acme/app.git", CreateProject: &protocol.ProjectCreateParams{Name: "clone"},
		}, &res); err != nil {
			t.Fatal(err)
		}
		if res.Project == nil || res.Project.ID == "" || res.Project.HostID != hostID || res.Project.RootPath != res.Path || res.Project.DefaultBranch != "main" {
			t.Fatalf("host %q: cloned project = %+v", hostID, res.Project)
		}
	}
}

// Work never starts on another branch than the one that was picked.
func TestLaunchNeedsThePickedBranchOnTheRemote(t *testing.T) {
	for _, tc := range []struct {
		kind protocol.ThreadKind
		tag  bool
	}{{protocol.ThreadKindThread, false}, {protocol.ThreadKindCaptain, false}, {protocol.ThreadKindThread, true}, {protocol.ThreadKindCaptain, true}} {
		t.Run(fmt.Sprintf("%s, tag %t", tc.kind, tc.tag), func(t *testing.T) {
			f := newLaunchFixture(t)
			if tc.tag { // Of the same name.
				f.onRemote(t, "tag", "my-work")
			}
			close(f.adapter.gate)
			cli := f.client(t)
			proj := f.project(t, cli)
			p := protocol.LaunchStartParams{ID: "pending-1", Thread: boatThread(proj.ID, "my-work")}
			if tc.kind == protocol.ThreadKindCaptain {
				p.Thread, p.Captain = nil, &protocol.CaptainCreateParams{
					HostID: "cloud:boat", ProjectID: proj.ID, Branch: "my-work", WorktreeMode: "worktree", ProviderID: "mock", ModelID: "mock-sonnet",
				}
			}
			startLaunch(t, cli, p)
			if l := waitLaunch(t, cli, p.ID, protocol.LaunchFailed); l.Error != `Branch "my-work" isn't on the Git remote. Push it first.` {
				t.Errorf("the launch says %q", l.Error)
			}
			if left, _ := f.adapter.List(t.Context(), nil); len(left) != 0 {
				t.Errorf("the failure left VMs: %+v", left)
			}
			// Once it is pushed, a retry goes on.
			f.onRemote(t, "branch", "my-work")
			if err := cli.Call(t.Context(), protocol.MethodLaunchRetry, protocol.IDParams{ID: p.ID}, nil); err != nil {
				t.Fatal(err)
			}
			if l := waitLaunch(t, cli, p.ID, protocol.LaunchDone); l.Thread.Branch != "my-work" {
				t.Errorf("retried on %q", l.Thread.Branch)
			}
		})
	}
}

// A project without a remote starts empty, but not if a branch was picked.
func TestLaunchWithoutAGitRemote(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	cli := f.client(t)
	if out, err := exec.Command("git", "-C", f.repo, "remote", "remove", "origin").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	proj := f.project(t, cli)
	startLaunch(t, cli, protocol.LaunchStartParams{ID: "picked", Thread: boatThread(proj.ID, "feature")})
	if l := waitLaunch(t, cli, "picked", protocol.LaunchFailed); l.Error != `Branch "feature" isn't on the Git remote. Push it first.` {
		t.Errorf("the launch says %q", l.Error)
	}
	if f.adapter.nextSeq != 0 {
		t.Errorf("%d VMs were made", f.adapter.nextSeq)
	}
	startLaunch(t, cli, protocol.LaunchStartParams{ID: "unpicked", Thread: boatThread(proj.ID, "")})
	if l := waitLaunch(t, cli, "unpicked", protocol.LaunchDone); l.Thread.WorktreeMode != "scratch" {
		t.Errorf("started %+v", l.Thread)
	}
}

// Without a pick, the project's default branch counts if the remote has it.
func TestLaunchWithoutAPickedBranch(t *testing.T) {
	for projectDefault, want := range map[string]string{"develop": "develop", "only-on-the-hub": "main", "only-a-tag": "main"} {
		t.Run(projectDefault, func(t *testing.T) {
			f := newLaunchFixture(t)
			close(f.adapter.gate)
			cli := f.client(t)
			f.onRemote(t, "branch", "develop")
			f.onRemote(t, "tag", "only-a-tag")
			proj := f.project(t, cli)
			if _, err := cli.ProjectUpdate(t.Context(), protocol.ProjectUpdateParams{ID: proj.ID, DefaultBranch: &projectDefault}); err != nil {
				t.Fatal(err)
			}
			p := protocol.LaunchStartParams{ID: "pending-1", Thread: boatThread(proj.ID, "")}
			startLaunch(t, cli, p)
			l := waitLaunch(t, cli, p.ID, protocol.LaunchDone)
			if l.Thread.Branch != want {
				t.Errorf("started on %q", l.Thread.Branch)
			}
			told := slices.ContainsFunc(l.Steps, func(s protocol.LaunchStep) bool {
				return strings.Contains(s.Detail, fmt.Sprintf("%q isn't on the Git remote", projectDefault))
			})
			if told != (projectDefault != want) {
				t.Errorf("steps %+v", l.Steps)
			}
		})
	}
}

// A chat does not go on without the project's files. It says why in a sentence,
// and a retry goes on once the cause is gone.
func TestLaunchFailsWhenTheCloneFails(t *testing.T) {
	const address = "https://someone:s3cret@example.com/acme/app.git"
	for name, tc := range map[string]struct{ stderr, want string }{
		"no login":      {"Cloning into 'app'...\nfatal: could not read Username for 'https://example.com': terminal prompts disabled", "could not read Username for 'https://example.com': terminal prompts disabled"},
		"no access":     {"remote: Repository not found.\nfatal: repository '" + address + "/' not found", "Repository not found"},
		"ssh":           {"git@example.com: Permission denied (publickey).\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.", "git@example.com: Permission denied (publickey)"},
		"ssh timeout":   {"Cloning into 'app'...\nssh: connect to host example.com port 22: Connection timed out\r\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.", "connect to host example.com port 22: Connection timed out"},
		"ssh closed":    {"Warning: Permanently added 'example.com' (ED25519) to the list of known hosts.\nConnection closed by 192.0.2.1 port 22\nfatal: Could not read from remote repository.", "Connection closed by 192.0.2.1 port 22"},
		"only generic":  {"fatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.", "Could not read from remote repository"},
		"token":         {"fatal: unable to access 'https://example.com/acme/app.git?private_token=s3cret%2Bquery#s3cret-part/': Failed to connect to example.com port 443", "unable to access 'https://example.com/acme/app.git': Failed to connect to example.com port 443"},
		"network":       {"fatal: unable to access '" + address + "/': Could not resolve host: example.com", "unable to access 'https://example.com/acme/app.git/': Could not resolve host: example.com"},
		"wrong address": {"fatal: repository '" + address + "/' not found", "repository 'https://example.com/acme/app.git/' not found"},
		"full disk":     {"fatal: write error: No space left on device\nfatal: fetch-pack: invalid index-pack output", "write error: No space left on device"},
		"nothing said":  {"Cloning into 'app'...", "git gave no reason"},
		"stopped":       {"Cloning into 'app'...\nsignal: killed", "signal: killed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLaunchFixture(t)
			close(f.adapter.gate)
			cli := f.client(t)
			proj := f.project(t, cli)
			// A git that fails to clone as long as the file is there.
			dir := t.TempDir()
			says := filepath.Join(dir, "says")
			if err := os.WriteFile(says, []byte(tc.stderr+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			real, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf("#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = clone ] && [ -f '%s' ]; then cat '%s' >&2; exit 128; fi; done\nexec '%s' \"$@\"\n", says, says, real)
			if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

			p := protocol.LaunchStartParams{ID: "pending-1", Thread: boatThread(proj.ID, "")}
			startLaunch(t, cli, p)
			l := waitLaunch(t, cli, p.ID, protocol.LaunchFailed)
			if want := "Git could not clone the repository: " + tc.want + "."; l.Error != want {
				t.Errorf("the launch says %q, want %q", l.Error, want)
			}
			if i := slices.IndexFunc(l.Steps, func(s protocol.LaunchStep) bool { return s.Key == protocol.LaunchStepClone }); l.Steps[i].Error != l.Error {
				t.Errorf("the step says %q", l.Steps[i].Error)
			}
			if said := fmt.Sprintf("%+v", l); strings.Contains(said, "s3cret") || strings.Contains(said, "someone") || strings.Contains(said, "exit 128") {
				t.Errorf("the launch shows the login or the command: %s", said)
			}
			if l.Prompt != "go" {
				t.Errorf("the message is %q", l.Prompt)
			}
			if left, _ := f.adapter.List(t.Context(), nil); len(left) != 0 {
				t.Errorf("the failure left VMs: %+v", left)
			}
			if err := os.Remove(says); err != nil {
				t.Fatal(err)
			}
			if err := cli.Call(t.Context(), protocol.MethodLaunchRetry, protocol.IDParams{ID: p.ID}, nil); err != nil {
				t.Fatal(err)
			}
			if l := waitLaunch(t, cli, p.ID, protocol.LaunchDone); l.Thread.WorktreeMode != "checkout" || l.Thread.Branch != "main" {
				t.Errorf("retried as %+v", l.Thread)
			}
		})
	}
}

// A token in the query of a project's address stays out of all that a clone says.
func TestCloneShowsNoQuery(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	cli := f.client(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close() // Nothing listens there any more.
	address := closed.URL + "/acme/app.git"
	proj, err := cli.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "app", RootPath: t.TempDir(), RepoURL: address + "?private_token=s3cret-query#s3cret-part"})
	if err != nil {
		t.Fatal(err)
	}
	progress := collectSetupProgress(t, t.Context(), f.hub, cli)
	startLaunch(t, cli, protocol.LaunchStartParams{ID: "pending-1", Thread: boatThread(proj.ID, "")})
	l := waitLaunch(t, cli, "pending-1", protocol.LaunchFailed)
	said := fmt.Sprintf("%+v %+v", l, progress())
	if strings.Contains(said, "s3cret") || !strings.Contains(said, "Cloning "+address+"…") || !strings.Contains(l.Error, "'"+address+"'") {
		t.Errorf("the clone says %s", said)
	}
	_, err = cli.ProjectClone(t.Context(), protocol.ProjectCloneParams{RemoteURL: address + "?private_token=s3cret-query", TargetDir: filepath.Join(t.TempDir(), "app")})
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("the clone on the hub says %v", err)
	}

	// Git shows the whole address of a redirect that it can't use.
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login" {
			http.Redirect(w, r, strings.Replace(srv.URL, "://", "://ann:s3cret-login@", 1)+"/login?token=s3cret-query#s3cret-part", http.StatusFound)
		}
	}))
	defer srv.Close()
	_, err = cli.ProjectClone(t.Context(), protocol.ProjectCloneParams{RemoteURL: srv.URL + "/acme/app.git", TargetDir: filepath.Join(t.TempDir(), "app"), LaunchID: "redirect"})
	if err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), srv.URL+"/login") {
		t.Errorf("the redirected clone says %v", err)
	}
	failed := func() bool {
		return slices.ContainsFunc(progress(), func(p protocol.SetupProgressDelta) bool { return p.LaunchID == "redirect" && p.Phase == "error" })
	}
	eventually(t, 5*time.Second, failed, "the redirected clone showed no error")
	if said := fmt.Sprintf("%+v", progress()); strings.Contains(said, "s3cret") || !strings.Contains(said, srv.URL+"/login") {
		t.Errorf("the redirected clone shows %s", said)
	}
}

func (f *launchFixture) onRemote(t *testing.T, kind, name string) {
	t.Helper()
	if out, err := exec.Command("git", "-C", f.remote, kind, name, "main").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
