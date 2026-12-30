package server_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/ownership"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// lostWithSandbox lists the data that is lost today when a sandbox vanishes,
// with the issue that covers it. This list only gets shorter: the test fails
// when something on it survives, until its line is removed. Don't add to it to
// make a new feature pass. Store the feature's data on the hub instead.
//
// CAP-12 is the plan for the hub to own all of it.
var lostWithSandbox = map[string]string{
	// Belongs on the hub, but tools on a sandbox write to its own daemon.
	"automations": "CAP-12", "automation runs": "CAP-12", "drive": "CAP-12", "memories": "CAP-12",
	"skills": "CAP-12", "MCP servers": "CAP-12", "settings": "CAP-12", "folders": "CAP-12", "tags": "CAP-12",
	"projects": "CAP-12", "project setup": "CAP-12", "environment variables": "CAP-12",
	"linked pull requests": "CAP-12", "secrets": "CAP-12", "provider accounts": "CAP-12",

	// Made by threads and never sent to the hub.
	"artifacts": "CAP-12", "attachments": "CAP-12", "runs": "CAP-12", "usage": "CAP-12", "tool output": "CAP-12", "diffs": "CAP-12",
	// The hub copies a draft only when an app asks for it.
	"subagents": "CAP-12",

	"commits": "CAP-12", "uncommitted changes": "CAP-12",

	// They wait on the sandbox because the hub can't be reached.
	"waiting issue changes": "CAP-101",
}

// openedChat is a second way to read messages, so it isn't in the ownership
// list: what the app asks for after it has shown the hub's copy.
const openedChat = "messages of an opened chat"

// place is a daemon to look for data on.
type place struct {
	cli     *client.Client
	dataDir string
}

// check reports whether a daemon has the data that was made on the sandbox. The
// error says what is wrong.
type check func(ctx context.Context, at place) error

var errMissing = errors.New("missing")

// has is for the usual check: ask, then look in the answer.
func has[T any](ask func(context.Context, place) (T, error), found func(T) bool) check {
	return func(ctx context.Context, at place) error {
		got, err := ask(ctx, at)
		if err == nil && !found(got) {
			err = errMissing
		}
		return err
	}
}

// must is for calls that have to work while the test sets things up.
func must[T any](t *testing.T, what string) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return v
	}
}

// A sandbox can disappear at any moment. This makes one of each kind of data
// that the user would miss on a sandbox, destroys the sandbox without warning,
// and asks the hub for all of it, as the app would.
func TestSandboxVanishes(t *testing.T) {
	t.Parallel()
	longOutput := strings.Repeat("a line of tool output\n", 200) + "the last line"
	h := startHubWithVM(t, vmProviders{
		"mock": {
			// The turn waits for the answer, so that the test can change a file in it.
			Requests:   []provider.MockRequestScript{{ID: "may-build", Kind: protocol.RequestKindPermission, Title: "Build?", ToolName: "Bash"}},
			Tools:      []provider.MockToolScript{{ToolName: "Bash", Title: "Run the build", OutputChunks: []string{longOutput}}},
			TextChunks: []string{"The build is done."},
			Usage:      &protocol.TokenUsage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120},
		},
		"busy":   {TextChunks: []string{"Still at it."}, WaitUntilStopped: true},
		"broken": {Outcome: "failed", Error: "no fuel"},
	})
	checks := makeOneOfEach(t, h)
	onVM, onHub := place{h.vm.cli, h.vm.dataDir()}, place{h.cli, h.hubDir}

	owned := ownership.Durable()
	for data := range owned {
		if checks[data] == nil {
			t.Errorf("%q is in the ownership list, but this test doesn't make any and look for it on the hub. Add it to makeOneOfEach.", data)
		}
	}
	for data := range checks {
		if owned[data] == "" && data != openedChat {
			t.Errorf("%q isn't in the ownership list (internal/daemon/ownership)", data)
		}
	}
	for data, issue := range lostWithSandbox {
		if checks[data] == nil || issue == "" {
			t.Errorf("lostWithSandbox has %q (issue %q), which isn't a kind of data with an issue", data, issue)
		}
	}

	// The checks find the data where it was made, so when the hub doesn't have
	// it, that isn't the fault of the check.
	for data, err := range runChecks(t, checks, onVM) {
		if err != nil {
			t.Errorf("the sandbox itself doesn't have the %s: %v", data, err)
		}
	}
	checkFilesAreOwned(t, h.vm.dataDir())
	if t.Failed() {
		t.FailNow()
	}

	// The rest is copied to the hub in the background. Nova promises to lose no
	// more than the last few seconds, so the sandbox lives until that is done.
	// These checks have to read the hub's own copy: one that the hub passes on
	// to the sandbox says nothing here.
	for data, look := range checks {
		if _, lost := lostWithSandbox[data]; !lost {
			eventually(t, vmPatience, func() bool { return look(t.Context(), onHub) == nil },
				"the "+data+" never reached the hub, so they are lost with the sandbox")
		}
	}

	h.destroyVM(t)

	for data, err := range runChecks(t, checks, onHub) {
		issue, known := lostWithSandbox[data]
		switch {
		case err != nil && !known:
			t.Errorf("the %s (%s) are lost with the sandbox: %v", data, owned[data], err)
		case err == nil && known:
			t.Errorf("the %s now survive the sandbox. Remove them from lostWithSandbox, and update %s.", data, issue)
		case known:
			t.Logf("known gap, %s: %s (%v)", issue, data, err)
		}
	}
}

// runChecks runs the checks at the same time, because those for a machine that
// is gone may each wait for it.
func runChecks(t *testing.T, checks map[string]check, at place) map[string]error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*vmPatience)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := map[string]error{}
	for data, look := range checks {
		wg.Go(func() {
			err := look(ctx, at)
			mu.Lock()
			defer mu.Unlock()
			out[data] = err
		})
	}
	wg.Wait()
	return out
}

// checkFilesAreOwned looks at what a daemon that did a bit of everything has
// put in its data directory.
func checkFilesAreOwned(t *testing.T, dataDir string) {
	t.Helper()
	files, err := os.ReadDir(dataDir)
	if err != nil || len(files) == 0 {
		t.Fatalf("read the data directory: %d files, %v", len(files), err)
	}
	for _, f := range files {
		if _, ok := ownership.Find(ownership.Files, f.Name()); !ok {
			t.Errorf("the daemon wrote %q to its data directory, which has no owner. Add it to Files in internal/daemon/ownership/ownership.go.", f.Name())
		}
	}
}

// makeOneOfEach makes one of each kind of durable data on the sandbox and
// returns how to look for it. The names are those in the ownership list.
func makeOneOfEach(t *testing.T, h *hubWithVM) map[string]check {
	t.Helper()
	ctx := t.Context()
	vm := h.vm.cli // tools on the sandbox talk to its own daemon
	checks := map[string]check{}

	// A project with one repository.
	repo := filepath.Join(h.vm.dir, "repo")
	vmGit(t, h.vm.dir, "init", "-q", "-b", "main", repo)
	writeFile(t, filepath.Join(repo, "README.md"), "hello\n")
	vmGit(t, repo, "add", ".")
	vmGit(t, repo, "commit", "-q", "-m", "first")
	project := must[*protocol.Project](t, "ProjectCreate")(vm.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Rocket", RootPath: repo}))
	checks["projects"] = has(func(ctx context.Context, at place) (*protocol.ProjectListResult, error) {
		return at.cli.ProjectList(ctx, protocol.ProjectListParams{})
	}, func(r *protocol.ProjectListResult) bool {
		return slices.ContainsFunc(r.Projects, func(p protocol.Project) bool { return p.Name == "Rocket" })
	})
	must[*protocol.ProjectSetup](t, "ProjectSetupUpdate")(vm.ProjectSetupUpdate(ctx, protocol.ProjectSetupUpdateParams{ProjectID: project.ID, InstallScript: "make deps"}))
	checks["project setup"] = has(func(ctx context.Context, at place) (*protocol.ProjectSetup, error) {
		return at.cli.ProjectSetupGet(ctx, project.ID)
	}, func(s *protocol.ProjectSetup) bool { return s.InstallScript == "make deps" })
	must[*protocol.EnvVar](t, "ProjectEnvSet")(vm.ProjectEnvSet(ctx, protocol.ProjectEnvSetParams{Scope: protocol.EnvScopeProject, ScopeID: project.ID, Key: "STAGE", Value: "test"}))
	checks["environment variables"] = has(func(ctx context.Context, at place) (*protocol.ProjectEnvListResult, error) {
		return at.cli.ProjectEnvList(ctx, protocol.ProjectEnvListParams{Scope: protocol.EnvScopeProject, ScopeID: project.ID})
	}, func(r *protocol.ProjectEnvListResult) bool {
		return slices.ContainsFunc(r.Vars, func(v protocol.EnvVar) bool { return v.Key == "STAGE" })
	})

	// A thread, started from the app, that has finished its first turn.
	th := must[*protocol.Thread](t, "ThreadCreate")(h.cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID: h.hostID, ProjectID: project.ID, WorktreeMode: "worktree", Title: "Build it", ProviderID: "mock", ModelID: "mock-sonnet",
	}))
	writeFile(t, filepath.Join(th.WorktreePath, "committed.txt"), "one\n")
	vmGit(t, th.WorktreePath, "add", ".")
	vmGit(t, th.WorktreePath, "commit", "-q", "-m", "second")
	must[*protocol.MessageSendResult](t, "MessageSend")(h.cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Build the rocket"}))
	eventually(t, vmPatience, func() bool {
		_, err := vm.RequestGet(ctx, "may-build")
		return err == nil
	}, "the first turn did not ask")
	writeFile(t, filepath.Join(th.WorktreePath, "uncommitted.txt"), "two\n")
	must[*protocol.RequestResolveResult](t, "RequestResolve")(vm.RequestResolve(ctx, protocol.RequestResolveParams{ID: "may-build", Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}))
	eventually(t, vmPatience, func() bool {
		got, err := vm.ThreadGet(ctx, th.ID)
		turns, terr := vm.GitTurns(ctx, th.ID)
		return err == nil && terr == nil && got.ActiveRunID == "" && len(turns.Turns) > 0
	}, "the first turn did not finish")

	// A thread there that works for a Captain on the hub.
	home := must[*protocol.Project](t, "ProjectCreate")(h.cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Mission control", RootPath: t.TempDir()}))
	captain := captaintest.OnHub(t, h.hub.Store(), protocol.CaptainCreateParams{ProjectID: home.ID, Title: "Gemini", ProviderID: "mock", ModelID: "mock-sonnet"})
	painter := must[*protocol.Thread](t, "ThreadCreate")(h.cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID: h.hostID, ProjectID: project.ID, WorktreeMode: "worktree", Title: "Painter", ProviderID: "mock", ModelID: "mock-sonnet",
	}))
	must[*protocol.OKResult](t, "CaptainCrewAdd")(h.cli.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captain.ID, ThreadID: painter.ID}))
	checks["crew"] = has(func(ctx context.Context, at place) (*protocol.ThreadListResult, error) {
		return at.cli.CaptainCrewList(ctx, captain.ID)
	}, func(r *protocol.ThreadListResult) bool {
		return slices.ContainsFunc(r.Threads, func(x protocol.Thread) bool { return x.ID == painter.ID && x.Title == "Painter" })
	})

	// The app reads the hub's copy of a chat first.
	messages := func(cacheOnly bool, found func(*protocol.MessageListResult) bool) check {
		return has(func(ctx context.Context, at place) (*protocol.MessageListResult, error) {
			return at.cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 100, CacheOnly: cacheOnly})
		}, found)
	}
	chat := func(found func(*protocol.MessageListResult) bool) check { return messages(true, found) }
	checks["threads"] = has(func(ctx context.Context, at place) (*protocol.ThreadListResult, error) {
		return at.cli.ThreadList(ctx, protocol.ThreadListParams{})
	}, func(r *protocol.ThreadListResult) bool {
		return slices.ContainsFunc(r.Threads, func(x protocol.Thread) bool { return x.ID == th.ID })
	})
	hasBothMessages := func(r *protocol.MessageListResult) bool {
		var text strings.Builder
		for _, m := range r.Messages {
			text.WriteString(m.Text + "\n")
		}
		return strings.Contains(text.String(), "Build the rocket") && strings.Contains(text.String(), "The build is done.")
	}
	checks["messages"], checks[openedChat] = chat(hasBothMessages), messages(false, hasBothMessages)
	isBuild := func(it protocol.TurnItem) bool { return it.Title == "Run the build" }
	checks["turn items"] = chat(func(r *protocol.MessageListResult) bool { return slices.ContainsFunc(r.TurnItems, isBuild) })
	first := must[*protocol.MessageListResult](t, "MessageList")(vm.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 100}))
	build := slices.IndexFunc(first.TurnItems, isBuild)
	if build < 0 {
		t.Fatalf("the first turn has no tool call: %+v", first.TurnItems)
	}
	checks["tool output"] = has(func(ctx context.Context, at place) (*protocol.ThreadReadToolOutputResult, error) {
		return at.cli.ThreadReadToolOutput(ctx, protocol.ThreadReadToolOutputParams{ThreadID: th.ID, ItemID: first.TurnItems[build].ID, Limit: 1 << 20})
	}, func(r *protocol.ThreadReadToolOutputResult) bool { return strings.Contains(r.Content, "the last line") })
	usage := func(found func(*protocol.UsageThreadResult) bool) check {
		return has(func(ctx context.Context, at place) (*protocol.UsageThreadResult, error) {
			return at.cli.UsageThread(ctx, th.ID)
		}, found)
	}
	checks["runs"] = usage(func(r *protocol.UsageThreadResult) bool { return len(r.Runs) > 0 })
	checks["usage"] = usage(func(r *protocol.UsageThreadResult) bool { return r.Usage.TotalTokens > 0 })
	checks["diffs"] = has(func(ctx context.Context, at place) (*protocol.GitDiffResult, error) {
		turns, err := at.cli.GitTurns(ctx, th.ID)
		if err != nil || len(turns.Turns) == 0 {
			return &protocol.GitDiffResult{}, err
		}
		turn := turns.Turns[0]
		return at.cli.GitDiff(ctx, protocol.GitDiffParams{ThreadID: th.ID, Scope: protocol.DiffScopeTurn, FromSHA: turn.FromSHA, ToSHA: turn.ToSHA})
	}, func(r *protocol.GitDiffResult) bool {
		return slices.ContainsFunc(r.Files, func(f protocol.DiffFile) bool {
			return f.Path == "uncommitted.txt" && strings.Contains(f.Patch, "+two")
		})
	})
	diff := func(scope protocol.DiffScope, file string) check {
		return has(func(ctx context.Context, at place) (*protocol.GitDiffResult, error) {
			return at.cli.GitDiff(ctx, protocol.GitDiffParams{ThreadID: th.ID, Scope: scope})
		}, func(r *protocol.GitDiffResult) bool {
			return slices.ContainsFunc(r.Files, func(f protocol.DiffFile) bool { return f.Path == file })
		})
	}
	checks["commits"] = diff(protocol.DiffScopePRPreview, "committed.txt")
	checks["uncommitted changes"] = diff(protocol.DiffScopeUncommitted, "uncommitted.txt")

	// Things that the agent leaves on its thread.
	todos := []protocol.TodoItem{{ID: "1", Title: "Paint the rocket", Status: "pending"}}
	must[*protocol.Thread](t, "ThreadUpdate")(vm.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Todos: &todos}))
	checks["todos"] = has(func(ctx context.Context, at place) (*protocol.Thread, error) { return at.cli.ThreadGet(ctx, th.ID) },
		func(got *protocol.Thread) bool {
			return len(got.Todos) == 1 && got.Todos[0].Title == "Paint the rocket"
		})
	must[*protocol.SubagentResult](t, "SubagentDraft")(vm.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: th.ID, Title: "Helper", Prompt: "Help"}))
	checks["subagents"] = has(func(ctx context.Context, at place) (*protocol.ThreadChildrenResult, error) {
		return at.cli.ThreadChildren(ctx, th.ID)
	},
		func(r *protocol.ThreadChildrenResult) bool {
			return slices.ContainsFunc(r.Children, func(x protocol.Thread) bool { return x.Title == "Helper" })
		})
	picture := testImage(t)
	must[*protocol.VisualPublishResult](t, "VisualPublish")(vm.VisualPublish(ctx, protocol.VisualPublishParams{
		ID: "vis_rocket", ThreadID: th.ID, Kind: protocol.VisualKindImage, Title: "Rocket", ContentType: "image/png", ContentBase64: base64.StdEncoding.EncodeToString(picture),
	}))
	checks["visuals"] = func(ctx context.Context, at place) error {
		// Asking the hub for it would make it fetch and keep a copy.
		files, _ := filepath.Glob(filepath.Join(at.dataDir, "visuals", "*", "vis_rocket.*"))
		if len(files) == 0 {
			return errMissing
		}
		data, _, err := at.cli.VisualDownload(ctx, "vis_rocket", 1)
		if err == nil && string(data) != string(picture) {
			err = errMissing
		}
		return err
	}
	saved := must[*protocol.ArtifactGetResult](t, "ArtifactSave")(vm.ArtifactSave(ctx, protocol.ArtifactSaveParams{
		ThreadID: th.ID, FileName: "report.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("all good")),
	}))
	checks["artifacts"] = func(ctx context.Context, at place) error {
		body, _, err := at.cli.DownloadArtifact(ctx, th.ID, saved.Artifact.SHA256)
		return holds(body, err, "all good")
	}
	file := must[*protocol.Attachment](t, "UploadAttachment")(vm.UploadAttachment(ctx, th.ID, "notes.txt", "text/plain", strings.NewReader("notes")))
	checks["attachments"] = func(ctx context.Context, at place) error {
		body, _, err := at.cli.DownloadAttachment(ctx, file.ID)
		return holds(body, err, "notes")
	}

	// What belongs to the user rather than to one thread.
	state := must[*protocol.IssueState](t, "IssueStateUpsert")(h.cli.IssueStateUpsert(ctx, protocol.IssueState{Name: "On the pad", Category: protocol.IssueCategoryStarted}))
	label := must[*protocol.IssueLabel](t, "IssueLabelUpsert")(h.cli.IssueLabelUpsert(ctx, protocol.IssueLabel{Name: "engine"}))
	blocker := must[*protocol.Issue](t, "IssueCreate")(vm.IssueCreate(ctx, protocol.IssueCreateParams{ProjectID: project.ID, Title: "Buy fuel"}))
	issue := must[*protocol.Issue](t, "IssueCreate")(vm.IssueCreate(ctx, protocol.IssueCreateParams{
		ProjectID: project.ID, Title: "Leaking tank", StateID: state.ID, LabelIDs: []string{label.ID},
	}))
	must[*protocol.IssueComment](t, "IssueAddComment")(vm.IssueAddComment(ctx, protocol.IssueAddCommentParams{IssueID: issue.ID, Body: "Found the hole"}))
	must[*protocol.IssueRelation](t, "IssueRelationAdd")(h.cli.IssueRelationAdd(ctx, protocol.IssueRelationAddParams{IssueID: issue.ID, TargetIssueID: blocker.ID, Kind: protocol.IssueRelationBlockedBy}))
	must[*protocol.Issue](t, "IssueUpdate")(vm.IssueUpdate(ctx, protocol.IssueUpdateParams{ID: issue.ID, LinkedThreadIDs: []string{th.ID}}))
	getIssue := func(found func(*protocol.Issue) bool) check {
		return has(func(ctx context.Context, at place) (*protocol.Issue, error) { return at.cli.IssueGet(ctx, issue.ID) }, found)
	}
	checks["issues"] = getIssue(func(i *protocol.Issue) bool { return i.Title == "Leaking tank" })
	checks["issue relations"] = getIssue(func(i *protocol.Issue) bool { return len(i.Relations) > 0 })
	checks["issue links"] = getIssue(func(i *protocol.Issue) bool { return slices.Contains(i.LinkedThreadIDs, th.ID) })
	checks["issue comments"] = has(func(ctx context.Context, at place) (*protocol.IssueCommentsResult, error) {
		return at.cli.IssueComments(ctx, issue.ID)
	},
		func(r *protocol.IssueCommentsResult) bool { return len(r.Comments) == 1 })
	checks["issue states"] = has(func(ctx context.Context, at place) (*protocol.IssueStateListResult, error) {
		return at.cli.IssueStateList(ctx)
	},
		func(r *protocol.IssueStateListResult) bool {
			return slices.ContainsFunc(r.States, func(s protocol.IssueState) bool { return s.Name == "On the pad" })
		})
	checks["issue labels"] = has(func(ctx context.Context, at place) (*protocol.IssueLabelListResult, error) {
		return at.cli.IssueLabelList(ctx)
	},
		func(r *protocol.IssueLabelListResult) bool {
			return slices.ContainsFunc(r.Labels, func(l protocol.IssueLabel) bool { return l.Name == "engine" })
		})

	auto := must[*protocol.Automation](t, "AutomationCreate")(vm.AutomationCreate(ctx, protocol.AutomationCreateParams{Name: "Nightly", Prompt: "Check the tank", ProviderID: "mock", ModelID: "mock-sonnet"}))
	must[*protocol.AutomationRun](t, "AutomationTrigger")(vm.AutomationTrigger(ctx, auto.ID))
	checks["automations"] = has(func(ctx context.Context, at place) (*protocol.AutomationListResult, error) {
		return at.cli.AutomationList(ctx, protocol.AutomationListParams{})
	}, func(r *protocol.AutomationListResult) bool {
		return slices.ContainsFunc(r.Automations, func(a protocol.Automation) bool { return a.Name == "Nightly" })
	})
	checks["automation runs"] = has(func(ctx context.Context, at place) (*protocol.AutomationRunsResult, error) {
		return at.cli.AutomationRuns(ctx, protocol.AutomationRunsParams{AutomationID: auto.ID})
	}, func(r *protocol.AutomationRunsResult) bool { return len(r.Runs) > 0 })

	volume := must[*protocol.DriveVolume](t, "DriveVolumeCreate")(vm.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{Scope: protocol.DriveScopeUser, Name: "Plans"}))
	must[*protocol.DriveEntry](t, "DriveWrite")(vm.DriveWrite(ctx, protocol.DriveWriteParams{VolumeID: volume.ID, Path: "plan.md", Content: "To the moon"}))
	checks["drive"] = has(func(ctx context.Context, at place) (*protocol.FileContent, error) {
		return at.cli.DriveRead(ctx, protocol.DriveReadParams{VolumeID: volume.ID, Path: "plan.md"})
	}, func(f *protocol.FileContent) bool { return f.Content == "To the moon" })
	must[*protocol.MemoryTopic](t, "MemorySave")(vm.MemorySave(ctx, protocol.MemorySaveParams{Scope: protocol.MemoryScopeUser, File: "fuel.md", Title: "Fuel", Body: "Kerosene"}))
	checks["memories"] = has(func(ctx context.Context, at place) (*protocol.MemoryListResult, error) {
		return at.cli.MemoryList(ctx, protocol.MemoryListParams{})
	}, func(r *protocol.MemoryListResult) bool {
		return slices.ContainsFunc(r.Topics, func(m protocol.MemoryTopic) bool { return m.Title == "Fuel" })
	})
	must[*protocol.Skill](t, "SkillSave")(vm.SkillSave(ctx, protocol.SkillSaveParams{Name: "launch-rocket", Scope: "global", Content: "Count down"}))
	checks["skills"] = has(func(ctx context.Context, at place) (*protocol.SkillListResult, error) {
		return at.cli.SkillList(ctx, protocol.SkillListParams{})
	}, func(r *protocol.SkillListResult) bool {
		return slices.ContainsFunc(r.Skills, func(s protocol.Skill) bool { return s.Name == "launch-rocket" })
	})
	must[*protocol.MCPServer](t, "MCPUpsert")(vm.MCPUpsert(ctx, protocol.MCPServer{Name: "telemetry", Scope: "global", Transport: protocol.MCPTransportStdio, Command: "telemetry"}))
	checks["MCP servers"] = has(func(ctx context.Context, at place) (*protocol.MCPListResult, error) {
		return at.cli.MCPList(ctx, protocol.MCPListParams{})
	}, func(r *protocol.MCPListResult) bool {
		return slices.ContainsFunc(r.Servers, func(s protocol.MCPServer) bool { return s.Name == "telemetry" })
	})
	must[*protocol.AppPreferences](t, "SettingsUpdate")(vm.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"globalInstructions":"Be careful with fuel"}`)}))
	checks["settings"] = has(func(ctx context.Context, at place) (*protocol.AppPreferences, error) { return at.cli.SettingsGet(ctx) },
		func(p *protocol.AppPreferences) bool { return p.GlobalInstructions == "Be careful with fuel" })
	folder := must[*protocol.Folder](t, "FolderCreate")(vm.FolderCreate(ctx, protocol.FolderCreateParams{Name: "Space"}))
	must[*protocol.OKResult](t, "FolderAssignThread")(vm.FolderAssignThread(ctx, protocol.FolderThreadParams{FolderID: folder.ID, ThreadID: th.ID}))
	checks["folders"] = has(func(ctx context.Context, at place) (*protocol.FolderListResult, error) { return at.cli.FolderList(ctx) },
		func(r *protocol.FolderListResult) bool {
			return slices.ContainsFunc(r.Folders, func(f protocol.Folder) bool { return f.Name == "Space" && slices.Contains(f.ThreadIDs, th.ID) })
		})
	must[*protocol.Tag](t, "TagCreate")(vm.TagCreate(ctx, protocol.TagCreateParams{Name: "urgent"}))
	checks["tags"] = has(func(ctx context.Context, at place) (*protocol.TagListResult, error) { return at.cli.TagList(ctx) },
		func(r *protocol.TagListResult) bool {
			return slices.ContainsFunc(r.Tags, func(x protocol.Tag) bool { return x.Name == "urgent" })
		})
	must[*protocol.PoolAccountAddResult](t, "PoolAccountAdd")(vm.PoolAccountAdd(ctx, protocol.PoolAccountAddParams{
		Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: "not-a-key", Label: "Launch crew",
	}))
	checks["provider accounts"] = has(func(ctx context.Context, at place) (*protocol.PoolAccountListResult, error) {
		return at.cli.PoolAccountList(ctx)
	},
		func(r *protocol.PoolAccountListResult) bool {
			return slices.ContainsFunc(r.Accounts, func(a protocol.PoolAccountSummary) bool { return a.Label == "Launch crew" })
		})
	off := false // Turned on, it would ask GitHub about the pull request.
	must[*protocol.PRAutopilot](t, "PRAutopilotSet")(vm.PRAutopilotSet(ctx, protocol.PRAutopilotSetParams{ThreadID: th.ID, RepoFullName: "nova/rocket", PRNumber: 7, Enabled: &off}))
	checks["linked pull requests"] = has(func(ctx context.Context, at place) (*protocol.PRAutopilot, error) {
		return at.cli.PRAutopilotGet(ctx, protocol.PRAutopilotParams{ThreadID: th.ID})
	}, func(a *protocol.PRAutopilot) bool { return a.PRNumber == 7 })

	// The only notification that a daemon stores is about a Captain that could
	// not start.
	must[*protocol.Thread](t, "CaptainCreate")(vm.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: project.ID, Title: "Apollo", ProviderID: "broken", ModelID: "mock-sonnet", AutoStart: true}))
	checks["notifications"] = has(func(ctx context.Context, at place) (*protocol.SettingsNotifListResult, error) {
		return at.cli.SettingsNotificationList(ctx, protocol.SettingsNotifListParams{Limit: 50})
	}, func(r *protocol.SettingsNotifListResult) bool {
		return slices.ContainsFunc(r.Notifications, func(n protocol.NotificationItem) bool { return strings.Contains(n.Title, "Apollo") })
	})
	eventually(t, vmPatience, func() bool { return checks["notifications"](ctx, place{cli: vm}) == nil }, "the Captain did not fail to start")

	// A question with a secret as its answer, buttons, and a queued message, all
	// on the thread while it works. The steer comes last: the hub copies a chat
	// when a message changes, not when only one of the others does.
	must[*protocol.MessageSendResult](t, "MessageSend")(h.cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Now paint it", ProviderID: "busy", ModelID: "mock-sonnet"}))
	eventually(t, vmPatience, func() bool {
		r, err := vm.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 100})
		return err == nil && slices.ContainsFunc(r.Messages, func(m protocol.Message) bool { return strings.Contains(m.Text, "Still at it.") })
	}, "the second turn did not start")
	ask := must[*protocol.RuntimeRequest](t, "RequestCreate")(vm.RequestCreate(ctx, protocol.RequestCreateParams{
		ThreadID: th.ID, Kind: protocol.RequestKindEnvRequest, Title: "Launch code", EnvFields: []protocol.EnvRequestField{{Key: "LAUNCH_CODE", Secret: true, Required: true}},
	}))
	must[*protocol.RequestResolveResult](t, "RequestResolve")(vm.RequestResolve(ctx, protocol.RequestResolveParams{
		ID: ask.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "submit", EnvValues: map[string]string{"LAUNCH_CODE": "four-eight-fifteen"}, EnvScope: protocol.EnvScopeThread},
	}))
	checks["requests"] = chat(func(r *protocol.MessageListResult) bool {
		return slices.ContainsFunc(r.Requests, func(x protocol.RuntimeRequest) bool { return x.ID == ask.ID })
	})
	// No call returns a secret, so this looks for it on disk.
	checks["secrets"] = func(_ context.Context, at place) error {
		return findInFiles(filepath.Join(at.dataDir, "secrets"), "four-eight-fifteen")
	}
	must[*protocol.ReplyActionCreateResult](t, "ReplyActionCreate")(vm.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{
		ThreadID: th.ID, Actions: []protocol.ReplyActionInput{{Label: "Launch", Prompt: "Launch it", Target: protocol.ReplyActionTargetThread}},
	}))
	checks["reply actions"] = chat(func(r *protocol.MessageListResult) bool {
		return slices.ContainsFunc(r.ReplyActions, func(a protocol.ReplyAction) bool { return a.Label == "Launch" })
	})
	must[*protocol.MessageSendResult](t, "queue")(h.cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Then clean up", Delivery: "queue"}))
	checks["queued messages"] = chat(func(r *protocol.MessageListResult) bool {
		return slices.ContainsFunc(r.Queue, func(q protocol.QueuedMessage) bool { return q.Text == "Then clean up" })
	})
	must[*protocol.MessageSendResult](t, "steer")(h.cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "In red", Delivery: "steer"}))

	// An issue from while the hub was away. The hub is here, and the sandbox only
	// looks for more when there is a new one, so this one is put there.
	sql := func(ctx context.Context, query string) (sqlite.Rows, error) {
		db, err := sqlite.Open(ctx, filepath.Join(h.vm.dataDir(), "nova.sqlite"), sqlite.OpenOptions{})
		if err != nil {
			return sqlite.Rows{}, err
		}
		defer db.Close()
		return db.Query(ctx, query)
	}
	must[sqlite.Rows](t, "keep an issue")(sql(ctx, `INSERT INTO issue_outbox (id, thread_id, call_json) VALUES ('8c3f0f2e-52a5-4c39-9d0c-0d6a3f1f7b11', '', '{"method":"issue.create","params":{"title":"Late idea"},"changeId":"8c3f0f2e-52a5-4c39-9d0c-0d6a3f1f7b11"}') RETURNING id`))
	checks["waiting issue changes"] = func(ctx context.Context, at place) error {
		if at.cli == vm {
			rows, err := sql(ctx, `SELECT 1 FROM issue_outbox WHERE call_json LIKE '%Late idea%'`)
			if err == nil && len(rows.Values) == 0 {
				err = errMissing
			}
			return err
		}
		return has(func(ctx context.Context, at place) (*protocol.IssueListResult, error) {
			return at.cli.IssueList(ctx, protocol.IssueListParams{})
		}, func(r *protocol.IssueListResult) bool {
			return slices.ContainsFunc(r.Issues, func(iss protocol.Issue) bool { return iss.Title == "Late idea" })
		})(ctx, at)
	}

	// The hub keeps a message only while it can't deliver it, so this one is
	// put there. The sandbox never has it.
	if err := h.hub.Store().AddWaitingMessage(ctx, store.WaitingMessage{
		HostID: h.hostID, Params: protocol.MessageSendParams{ThreadID: th.ID, CommandID: "waits", Text: "Wake up"},
		Shown: protocol.QueuedMessage{ID: "waits", ThreadID: th.ID, Text: "Wake up", Mode: protocol.QueuedMessageModeWaiting},
	}); err != nil {
		t.Fatal(err)
	}
	onHub := chat(func(r *protocol.MessageListResult) bool {
		return slices.ContainsFunc(r.Queue, func(q protocol.QueuedMessage) bool { return q.ID == "waits" })
	})
	checks["waiting messages"] = func(ctx context.Context, at place) error {
		if at.cli == vm {
			return nil
		}
		return onHub(ctx, at)
	}
	return checks
}

func vmGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=VM", "GIT_AUTHOR_EMAIL=vm@nova.local", "GIT_COMMITTER_NAME=VM", "GIT_COMMITTER_EMAIL=vm@nova.local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// testImage is a PNG of one pixel.
func testImage(t *testing.T) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// holds is for downloads: it compares all of body, and passes on err.
func holds(body io.ReadCloser, err error, want string) error {
	if err != nil {
		return err
	}
	defer body.Close()
	got, err := io.ReadAll(body)
	if err == nil && string(got) != want {
		err = errMissing
	}
	return err
}

// findInFiles looks for text in the files under dir.
func findInFiles(dir, text string) error {
	found := errMissing
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if data, rerr := os.ReadFile(path); rerr == nil && strings.Contains(string(data), text) {
			found = nil
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("%w: %v", errMissing, err)
	}
	return found
}
