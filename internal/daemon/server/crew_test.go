package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// crewFixture is a hub with a sandbox account and a Captain. The app is only a
// client of it, as it is of a hub on another computer.
type crewFixture struct {
	*launchFixture
	app     *client.Client
	project *protocol.Project
	captain *protocol.Thread
	vms     []*server.Server // the daemons of its sandboxes, in the order they are made
}

// newCrewFixture gives each of its sandboxes the next of these agents, or a mock.
func newCrewFixture(t *testing.T, vms int, agents ...provider.ProviderAdapter) *crewFixture {
	t.Helper()
	agent := func(i int) []provider.ProviderAdapter { return agents[min(i, len(agents)):min(i+1, len(agents))] }
	f := &crewFixture{launchFixture: newLaunchFixture(t, agent(0)...)}
	for i := range vms {
		vm := f.peer
		if i > 0 {
			vm = startTestSandbox(t, agent(i)...)
		}
		f.vms = append(f.vms, vm)
	}
	f.adapter.targetServers = slices.Clone(f.vms)
	f.app = f.client(t)
	f.project = f.launchFixture.project(t, f.app)
	f.captain = f.newCaptain(t, "Apollo")
	return f
}

func (f *crewFixture) newCaptain(t *testing.T, title string) *protocol.Thread {
	t.Helper()
	return captaintest.OnHub(t, f.hub.Store(), protocol.CaptainCreateParams{
		Title: title, ProjectID: f.project.ID, WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionAutoEdit,
	})
}

// agent connects as the agent of a thread on the hub.
func (f *crewFixture) agent(t *testing.T, threadID string) *client.Client {
	t.Helper()
	return newAgentClient(t, f.hub, threadID)
}

func crewParams(title string) protocol.CrewStartParams {
	return protocol.CrewStartParams{ID: "crew_" + title, Title: title, Prompt: "Do " + title}
}

// spawn starts crew as the Captain and waits until it runs.
func (f *crewFixture) spawn(t *testing.T, p protocol.CrewStartParams) protocol.Thread {
	t.Helper()
	res, err := f.agent(t, f.captain.ID).CaptainCrewStart(t.Context(), p)
	if err != nil {
		t.Fatalf("start crew %s: %v", p.Title, err)
	}
	if res.Starting {
		waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
	}
	th, err := f.app.ThreadGet(t.Context(), res.Thread.ID)
	if err != nil {
		t.Fatalf("get crew %s: %v", p.Title, err)
	}
	return *th
}

func (f *crewFixture) places(t *testing.T, captainID string) map[string]string {
	t.Helper()
	res, err := f.app.CaptainCrewList(t.Context(), captainID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, th := range res.Threads {
		if th.CrewPlace == nil {
			t.Fatalf("crew thread %q has no place", th.Title)
		}
		out[th.Title] = th.CrewPlace.String()
	}
	return out
}

// told counts the notices in a thread whose content has all of the texts.
func told(t *testing.T, cli *client.Client, threadID string, texts ...string) (n int) {
	t.Helper()
	res, err := cli.MessageList(context.Background(), protocol.MessageListParams{ThreadID: threadID, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range res.TurnItems {
		raw, _ := json.Marshal(it)
		if it.Kind == protocol.TurnItemKindNotification && !slices.ContainsFunc(texts, func(s string) bool { return !strings.Contains(string(raw), s) }) {
			n++
		}
	}
	return n
}

func (f *crewFixture) waitTold(t *testing.T, texts ...string) {
	t.Helper()
	eventually(t, 20*time.Second, func() bool { return told(t, f.app, f.captain.ID, texts...) > 0 }, fmt.Sprintf("the Captain was never told %q", texts))
}

func wantRefusal(t *testing.T, what string, err error, code protocol.ErrorCode, texts ...string) {
	t.Helper()
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != code {
		t.Errorf("%s: got %v, want a refusal with code %s", what, err, code)
		return
	}
	for _, s := range texts {
		if !strings.Contains(rpcErr.Message, s) {
			t.Errorf("%s: the message %q doesn't say %q", what, rpcErr.Message, s)
		}
	}
}

func TestCrewGetVMsOfTheirOwn(t *testing.T) {
	f := newCrewFixture(t, 2)
	agent := f.agent(t, f.captain.ID)
	p := crewParams("Painter")
	res, err := agent.CaptainCrewStart(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	<-f.adapter.creating
	if !res.Starting || res.Place.String() != "a new boat.dev VM of its own" {
		t.Fatalf("reply = %+v", res)
	}
	if got := f.places(t, f.captain.ID)["Painter"]; got != "a new boat.dev VM of its own" {
		t.Errorf("while it starts the crew list says %q", got)
	}
	_, err = agent.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: res.Thread.ID, Text: "hi"})
	wantRefusal(t, "a message while it starts", err, protocol.ErrCodeConflict, "still starting")
	// The reply got lost, and the Captain asks again.
	if again, err := agent.CaptainCrewStart(t.Context(), p); err != nil || again.Thread.ID != res.Thread.ID {
		t.Fatalf("the same request again = %+v, %v", again, err)
	}
	close(f.adapter.gate)
	waitLaunch(t, f.app, p.ID, protocol.LaunchDone)

	painter, err := f.app.ThreadGet(t.Context(), res.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if painter.HostID != "sbx_boat_sbx-1" || painter.CaptainID != f.captain.ID || painter.ParentThreadID != f.captain.ID ||
		painter.WorktreeMode != "checkout" || painter.PermissionMode != protocol.PermissionAutoEdit {
		t.Fatalf("crew thread = %+v", painter)
	}
	builder := f.spawn(t, crewParams("Builder"))
	if builder.HostID == "" || builder.HostID == painter.HostID {
		t.Fatalf("the second crew thread runs on %q, the first on %q", builder.HostID, painter.HostID)
	}
	for title, place := range f.places(t, f.captain.ID) {
		if !strings.HasPrefix(place, "VM ") || !strings.HasSuffix(place, ", its own") {
			t.Errorf("%s is on %q", title, place)
		}
	}
	list, err := f.app.CaptainList(t.Context())
	if err != nil || len(list.Captains) != 1 || list.Captains[0].CaptainMeta == nil || len(list.Captains[0].CaptainMeta.CrewIDs) != 2 {
		t.Errorf("the Captain's crew = %+v, %v", list, err)
	}

	// The app puts away the launch of a thread that runs. The thread stays.
	if err := f.app.Call(t.Context(), protocol.MethodLaunchDismiss, protocol.IDParams{ID: p.ID}, nil); err != nil {
		t.Fatal(err)
	}

	// The Captain hears of each run once, also after the hub restarted.
	f.waitTold(t, "Painter")
	f.waitTold(t, "Builder")
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.app = f.client(t)
	if got := f.places(t, f.captain.ID); len(got) != 2 {
		t.Errorf("after a restart the crew are %v", got)
	}
	time.Sleep(2500 * time.Millisecond) // two collections
	for _, title := range []string{"Painter", "Builder"} {
		if n := told(t, f.app, f.captain.ID, title); n != 1 {
			t.Errorf("the Captain was told of %s %d times, want 1", title, n)
		}
	}
}

func TestCrewPlacementRules(t *testing.T) {
	f := newCrewFixture(t, 4)
	close(f.adapter.gate)
	ctx := t.Context()
	newVM := func(name string) string {
		t.Helper()
		res, err := f.app.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: name})
		if err != nil || res.Host == nil {
			t.Fatalf("SandboxCreate: %+v %v", res, err)
		}
		return res.Host.ID
	}
	crew := f.spawn(t, crewParams("Painter"))
	users := newVM("notes")
	captains := newVM("bridge")
	on := newConnectedClient(t, f.vms[2], f.vms[2].Tokens().Full, protocol.ScopeFull)
	remoteProject, err := on.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "bridge", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: captains, ProjectID: remoteProject.ID, Title: "Kirk", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"}); err != nil {
		t.Fatal(err)
	}
	other := f.newCaptain(t, "Gemini")
	made := f.adapter.nextSeq

	agent := f.agent(t, f.captain.ID)
	for what, c := range map[string]struct {
		change func(*protocol.CrewStartParams)
		code   protocol.ErrorCode
		says   []string
	}{
		"both places":                      {func(p *protocol.CrewStartParams) { p.ShareWith, p.HostID = crew.ID, crew.HostID }, protocol.ErrCodeInvalidRequest, []string{"not both"}},
		"share with Captain":               {func(p *protocol.CrewStartParams) { p.ShareWith = f.captain.ID }, protocol.ErrCodeInvalidRequest, []string{"not the Captain"}},
		"share with a stranger":            {func(p *protocol.CrewStartParams) { p.ShareWith = other.ID }, protocol.ErrCodeInvalidRequest, []string{"isn't crew of this Captain"}},
		"the checkout on a VM of the user": {func(p *protocol.CrewStartParams) { p.HostID, p.WorktreeMode = users, "checkout" }, protocol.ErrCodeInvalidRequest, []string{"worktree of their own"}},
		"a Captain's VM":                   {func(p *protocol.CrewStartParams) { p.HostID = captains }, protocol.ErrCodeForbidden, []string{"Kirk"}},
		"the hub's checkout": {func(p *protocol.CrewStartParams) { p.HostID, p.WorktreeMode = "local", "checkout" }, protocol.ErrCodeInvalidRequest,
			[]string{"worktree of their own", hostname(t)}},
		"more rights": {func(p *protocol.CrewStartParams) { p.PermissionMode = protocol.PermissionFullAccess }, protocol.ErrCodeForbidden, nil},
		"a model of another provider": {func(p *protocol.CrewStartParams) { p.ProviderID, p.ModelID = "codex", "claude-opus-5-6" }, protocol.ErrCodeInvalidRequest,
			[]string{`belongs to provider "claude", not "codex"`}},
		"unknown host": {func(p *protocol.CrewStartParams) { p.HostID = "host_nowhere" }, protocol.ErrCodeNotFound, nil},
	} {
		p := crewParams("Refused")
		c.change(&p)
		_, err := agent.CaptainCrewStart(ctx, p)
		wantRefusal(t, what, err, c.code, c.says...)
	}
	p := crewParams("Refused")
	p.HostID = crew.HostID
	_, err = f.agent(t, other.ID).CaptainCrewStart(ctx, p)
	wantRefusal(t, "a VM with crew of another Captain", err, protocol.ErrCodeForbidden, "another Captain", "share_with")
	_, err = f.agent(t, startedThread(t, f).ID).CaptainCrewStart(ctx, crewParams("Refused"))
	wantRefusal(t, "a thread without a Captain", err, protocol.ErrCodeForbidden)
	_, err = f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: crew.HostID, ProjectID: crew.ProjectID, Title: "Intruder", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
	wantRefusal(t, "a Captain on a crew VM", err, protocol.ErrCodeForbidden, "Painter")

	if f.adapter.nextSeq != made {
		t.Errorf("refusals made %d VMs", f.adapter.nextSeq-made)
	}
	if got := f.places(t, f.captain.ID); len(got) != 1 {
		t.Errorf("refusals left crew behind: %v", got)
	}
}

func hostname(t *testing.T) string {
	t.Helper()
	name, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func startedThread(t *testing.T, f *crewFixture) *protocol.Thread {
	t.Helper()
	th, err := f.app.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "Loner", ProjectID: f.project.ID, WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	return th
}

func TestCrewShareAVM(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))

	p := crewParams("Reviewer")
	p.ShareWith, p.WorktreeMode = painter.ID, "checkout"
	reviewer := f.spawn(t, p)
	if reviewer.HostID != painter.HostID || reviewer.WorktreePath != painter.WorktreePath {
		t.Fatalf("the reviewer is in %s on %q, the painter in %s on %q", reviewer.WorktreePath, reviewer.HostID, painter.WorktreePath, painter.HostID)
	}
	p = crewParams("Helper")
	p.ShareWith = painter.ID
	helper := f.spawn(t, p)
	if helper.HostID != painter.HostID || helper.WorktreePath == painter.WorktreePath || helper.WorktreeMode != "worktree" {
		t.Fatalf("the helper is in %s (%s) on %q", helper.WorktreePath, helper.WorktreeMode, helper.HostID)
	}
	if got := f.places(t, f.captain.ID)["Painter"]; !strings.Contains(got, "shared with") || !strings.Contains(got, "Reviewer") || !strings.Contains(got, "Helper") {
		t.Errorf("the painter is on %q", got)
	}

	// Crew there can start more beside them.
	agent := newAgentClient(t, f.vms[0], painter.ID)
	p = crewParams("Mate")
	p.ShareWith = painter.ID
	res, err := agent.CaptainCrewStart(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool { return f.places(t, f.captain.ID)["Mate"] != "" }, "the hub never learned of crew that crew started")
	eventually(t, 10*time.Second, func() bool { return told(t, f.app, painter.ID, "Crew completed: Mate") == 1 }, "the painter wasn't told of the crew it started")
	if n := told(t, f.app, f.captain.ID, "Crew completed: Mate"); n != 0 {
		t.Errorf("the Captain was told %d times of crew that its crew started", n)
	}
	if th, err := f.app.ThreadGet(t.Context(), res.Thread.ID); err != nil || th.CaptainID != f.captain.ID || th.ParentThreadID != painter.ID {
		t.Errorf("crew of crew = %+v, %v", th, err)
	}
	if n := f.adapter.nextSeq; n != 1 {
		t.Errorf("%d VMs were made, want 1", n)
	}

	// Once the painter is archived, the Captain hears of its crew.
	if _, err := f.app.ThreadArchive(t.Context(), protocol.ThreadToggleParams{ID: painter.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: res.Thread.ID, Text: "Finish it"}); err != nil {
		t.Fatal(err)
	}
	f.waitTold(t, "mock reply: Finish it", "Mate") // The Painter repeats the notice of the first run.
}

// Without a sandbox account on the hub, crew run on the Captain's machine. For a
// Captain on the hub that is the hub's, wherever the app is.
func TestCrewWithoutSandboxAccount(t *testing.T) {
	hub := startTestServer(t)
	f := &crewFixture{launchFixture: &launchFixture{hub: hub, repo: initTempGitRepo(t)}}
	f.app = f.client(t)
	f.project = f.launchFixture.project(t, f.app)
	f.captain = f.newCaptain(t, "Apollo")
	res, err := f.agent(t, f.captain.ID).CaptainCrewStart(t.Context(), crewParams("Painter"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Starting || res.RunID == "" || res.Place.String() != hostname(t) {
		t.Errorf("reply = %+v", res)
	}
	if th := res.Thread; th.WorktreeMode != "worktree" || th.WorktreePath == f.repo || th.CaptainID != f.captain.ID {
		t.Errorf("crew thread = %+v", th)
	}
	if got := f.places(t, f.captain.ID)["Painter"]; got != hostname(t) {
		t.Errorf("the crew list says %q", got)
	}
	f.waitTold(t, "Painter")
}

// A failure to make a VM is an error, and never a thread somewhere else.
func TestCrewStartFails(t *testing.T) {
	f := newCrewFixture(t, 3)
	close(f.adapter.gate)
	agent := f.agent(t, f.captain.ID)

	p := crewParams("Painter")
	p.BaseBranch = "only-here"
	f.onRemote(t, "tag", "only-here") // Not a branch.
	res, err := agent.CaptainCrewStart(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchFailed); !strings.Contains(l.Error, `Branch "only-here" isn't on the Git remote`) {
		t.Fatalf("launch = %+v", l)
	}
	f.waitTold(t, "Painter", "only-here")
	crew, err := f.app.CaptainCrewList(t.Context(), f.captain.ID)
	if err != nil || len(crew.Threads) != 1 || crew.Threads[0].ID != res.Thread.ID || !strings.Contains(crew.Threads[0].LastError, "only-here") {
		t.Fatalf("crew after the failure = %+v, %v", crew, err)
	}
	if left, _ := f.adapter.List(t.Context(), nil); len(left) != 0 {
		t.Errorf("the failure left VMs: %+v", left)
	}

	// Archiving a failed one is the end of it.
	if _, err := f.app.ThreadArchive(t.Context(), protocol.ThreadToggleParams{ID: res.Thread.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	if got := f.places(t, f.captain.ID); len(got) != 0 {
		t.Errorf("crew after archiving = %v", got)
	}

	// The provider's reason reaches the Captain in words.
	f.adapter.refusal = &sandbox.APIError{Provider: protocol.SandboxProviderBoat, StatusCode: 402, Message: "add a card"}
	p = crewParams("Poor")
	if _, err = agent.CaptainCrewStart(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	f.waitTold(t, "Poor", "boat.dev refused because of billing or credit: add a card")
	f.adapter.refusal = nil

	// A retry gives the thread the ID that the Captain already has.
	moved := f.remote + ".moved"
	if err := os.Rename(f.remote, moved); err != nil {
		t.Fatal(err)
	}
	p = crewParams("Builder")
	if res, err = agent.CaptainCrewStart(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	if err := os.Rename(moved, f.remote); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Call(t.Context(), protocol.MethodLaunchRetry, protocol.IDParams{ID: p.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchDone); l.Thread == nil || l.Thread.ID != res.Thread.ID {
		t.Fatalf("retried launch = %+v", l)
	}
	locals, err := f.hub.Store().ListThreads(t.Context(), protocol.ThreadListParams{})
	if err != nil || slices.ContainsFunc(locals.Threads, func(th protocol.Thread) bool { return th.Title != "Apollo" }) {
		t.Errorf("a failed start left a thread on the hub: %+v, %v", locals, err)
	}
}

// A chosen provider that isn't set up never hands crew on to another one.
func TestCrewStayWithTheChosenProvider(t *testing.T) {
	f := newCrewFixture(t, 2)
	choose := func(id string) {
		t.Helper()
		if _, err := f.app.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"crewSandboxProvider":"` + id + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	choose("instabox")
	agent := f.agent(t, f.captain.ID)
	_, err := agent.CaptainCrewStart(t.Context(), crewParams("Painter"))
	wantRefusal(t, "no InstaBox account", err, protocol.ErrCodePrecondition, "set to InstaBox", "Settings > Machines & sandboxes")
	if got := f.places(t, f.captain.ID); len(got) != 0 {
		t.Fatalf("crew after the refusal: %v", got)
	}
	close(f.adapter.gate)
	named := crewParams("Named")
	named.HostID = "cloud:boat"
	if th := f.spawn(t, named); !strings.HasPrefix(th.HostID, "sbx_boat_") {
		t.Errorf("crew for Boat runs on %q", th.HostID)
	}
	choose("")
	if th := f.spawn(t, crewParams("Painter")); !strings.HasPrefix(th.HostID, "sbx_boat_") {
		t.Errorf("with Automatic, crew runs on %q", th.HostID)
	}
}

// When Automatic's first provider clearly has no room for a new machine, the next one
// makes it. Nothing else moves a crew thread to another provider.
func TestCrewMoveOnFromAFullProvider(t *testing.T) {
	f := newCrewFixture(t, 2)
	full := &gatedSandboxAdapter{
		mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderInstaBox, f.vms[1]),
		creating:           make(chan struct{}, 8), gate: f.adapter.gate,
	}
	close(f.adapter.gate)
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.more = []sandbox.Adapter{full}
	f.start(t)
	f.app = f.client(t)
	if _, err := f.app.SandboxSetCredentials(t.Context(), protocol.SandboxSetCredentialsParams{ProviderID: protocol.SandboxProviderInstaBox, APIKey: "ibk_example"}); err != nil {
		t.Fatal(err)
	}
	refuse := func(provider protocol.SandboxProviderID, status int, code string) error {
		return &sandbox.APIError{Provider: provider, StatusCode: status, Code: code, Message: "no"}
	}
	choose := func(id string) {
		t.Helper()
		if _, err := f.app.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"crewSandboxProvider":"` + id + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	boat, instaBox := protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox

	full.refusal = refuse(instaBox, 429, "quota_exceeded")
	th := f.spawn(t, crewParams("Painter"))
	if !strings.HasPrefix(th.HostID, "sbx_boat_") {
		t.Errorf("runs on %q", th.HostID)
	}
	notices := func() (texts []string) {
		msgs, err := f.app.MessageList(t.Context(), protocol.MessageListParams{ThreadID: th.ID})
		if err != nil {
			return nil
		}
		for _, m := range msgs.Messages {
			if protocol.IsNotice(m) {
				texts = append(texts, m.Text)
			}
		}
		return texts
	}
	want := []string{"InstaBox is at its machine limit, so this runs on boat.dev."}
	eventually(t, 10*time.Second, func() bool { return slices.Equal(notices(), want) }, "the thread doesn't say why it is on Boat")

	fails := func(title, what string) {
		t.Helper()
		p := crewParams(title)
		if _, err := f.agent(t, f.captain.ID).CaptainCrewStart(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		if l := waitLaunch(t, f.app, p.ID, protocol.LaunchFailed); !strings.Contains(l.Error, what) {
			t.Errorf("%s failed with %q, not %q", title, l.Error, what)
		}
	}
	onBoat := func() int { f.adapter.mu.Lock(); defer f.adapter.mu.Unlock(); return f.adapter.nextSeq }
	before := onBoat()
	full.refusal = refuse(instaBox, 500, "internal")
	fails("Unclear", "no")
	full.refusal = context.DeadlineExceeded
	fails("Silent", "deadline")
	full.refusal = refuse(instaBox, 402, "spend_limit_reached")
	named := crewParams("Named")
	named.HostID = "cloud:instabox"
	if _, err := f.agent(t, f.captain.ID).CaptainCrewStart(t.Context(), named); err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, named.ID, protocol.LaunchFailed)
	choose("instabox")
	fails("Chosen", "no")
	if got := onBoat(); got != before {
		t.Errorf("Boat made %d machines that it shouldn't have", got-before)
	}

	choose("")
	f.adapter.refusal = refuse(boat, 429, "limit_reached")
	fails("Nowhere", "InstaBox has no credit for a new machine. ")
	// A choice made since counts for the retry.
	choose("instabox")
	f.adapter.refusal = nil
	before = onBoat()
	if err := f.app.Call(t.Context(), protocol.MethodLaunchRetry, protocol.IDParams{ID: "crew_Nowhere"}, nil); err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, "crew_Nowhere", protocol.LaunchFailed)
	if onBoat() != before {
		t.Error("the retry went to Boat, though InstaBox was chosen")
	}
	// With Automatic, a retry asks the first one again.
	choose("")
	full.refusal = nil
	if err := f.app.Call(t.Context(), protocol.MethodLaunchRetry, protocol.IDParams{ID: "crew_Nowhere"}, nil); err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, "crew_Nowhere", protocol.LaunchDone); l.Thread == nil || !strings.HasPrefix(l.Thread.HostID, "sbx_instabox_") {
		t.Errorf("after the retry: %+v", l.Thread)
	}
}

func TestCrewVMLimit(t *testing.T) {
	f := newCrewFixture(t, 2)
	if _, err := f.app.SettingsUpdate(t.Context(), protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"crewVmLimit":2}`)}); err != nil {
		t.Fatal(err)
	}
	agent := f.agent(t, f.captain.ID)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var started []protocol.CrewStartParams
	var refused []error
	for i := range 6 {
		wg.Go(func() {
			p := crewParams(fmt.Sprintf("Worker-%d", i))
			_, err := agent.CaptainCrewStart(t.Context(), p)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				started = append(started, p)
			} else {
				refused = append(refused, err)
			}
		})
	}
	wg.Wait()
	if len(started) != 2 {
		t.Fatalf("%d of 6 started at a limit of 2", len(started))
	}
	for _, err := range refused {
		wantRefusal(t, "over the limit", err, protocol.ErrCodeRateLimited, "may run 2", started[0].Title, started[1].Title, "Settings")
	}
	close(f.adapter.gate)
	for _, p := range started {
		waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
	}

	extra := crewParams("Extra")
	_, err := agent.CaptainCrewStart(t.Context(), extra)
	wantRefusal(t, "with both running", err, protocol.ErrCodeRateLimited)
	// Threads that share a VM count once.
	first, err := f.app.CaptainCrewList(t.Context(), f.captain.ID)
	if err != nil || len(first.Threads) != 2 {
		t.Fatalf("crew = %+v, %v", first, err)
	}
	share := crewParams("Sharer")
	share.ShareWith = first.Threads[0].ID
	f.spawn(t, share)

	// A VM that sleeps doesn't count, but an agent can't wake it past the limit.
	sleeper := first.Threads[1]
	eventually(t, 10*time.Second, func() bool {
		th, err := f.app.ThreadGet(t.Context(), sleeper.ID)
		return err == nil && th.ActiveRunID == ""
	}, "the crew never finished")
	if _, err := f.app.SandboxStop(t.Context(), protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(sleeper.HostID, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
	f.adapter.mu.Lock()
	f.adapter.targetServers = []*server.Server{startTestServer(t)}
	f.adapter.mu.Unlock()
	f.spawn(t, extra)
	_, err = agent.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: sleeper.ID, Text: "wake up"})
	wantRefusal(t, "waking a third VM", err, protocol.ErrCodeRateLimited)
	late := protocol.ThreadNotifyParams{ThreadID: sleeper.ID, FromThreadID: f.captain.ID, Summary: "wake up later"}
	_, err = agent.ThreadNotify(t.Context(), late)
	wantRefusal(t, "a message to a third VM", err, protocol.ErrCodeRateLimited)
	// One that was kept before the others took the places.
	if err := f.hub.Store().AddWaitingMessage(t.Context(), store.WaitingMessage{HostID: sleeper.HostID, Agent: &store.AgentMessage{ThreadNotifyParams: late},
		Params: protocol.MessageSendParams{ThreadID: sleeper.ID, CommandID: "late"}, Shown: protocol.QueuedMessage{ID: "late", ThreadID: sleeper.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Call(t.Context(), protocol.MethodMessageQueueNow, protocol.MessageQueueItemParams{ThreadID: sleeper.ID, ItemID: "late"}, nil); err != nil {
		t.Fatal(err)
	}
	f.waitTold(t, "not delivered", "may run 2", "wake up later")
	// What Nova has to say to its thread waits until the VM runs again. An older
	// message of the user that failed doesn't take it there.
	if err := f.hub.Store().AddWaitingMessage(t.Context(), store.WaitingMessage{HostID: sleeper.HostID, Params: protocol.MessageSendParams{ThreadID: sleeper.ID, CommandID: "mine", Text: "mine"},
		Shown: protocol.QueuedMessage{ID: "mine", ThreadID: sleeper.ID, Text: "mine"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Store().FailWaitingMessages(t.Context(), sleeper.HostID, "", "not reached"); err != nil {
		t.Fatal(err)
	}
	if err := f.hub.Store().AddWaitingMessage(t.Context(), store.WaitingMessage{HostID: sleeper.HostID, Params: protocol.MessageSendParams{ThreadID: sleeper.ID, CommandID: "notice:x"},
		Agent: &store.AgentMessage{ThreadNotifyParams: protocol.ThreadNotifyParams{ThreadID: sleeper.ID, FromTitle: "Nova", Summary: "It was not delivered"}, Notice: true}, Shown: protocol.QueuedMessage{ID: "notice:x", ThreadID: sleeper.ID}}); err != nil {
		t.Fatal(err)
	}
	f.hub.DeliverWaiting(sleeper.HostID)
	eventually(t, 10*time.Second, func() bool {
		waiting, err := f.hub.Store().WaitingMessages(t.Context(), sleeper.ID)
		return err == nil && len(waiting) == 2 && waiting[0].Shown.Error == "not reached" && strings.Contains(waiting[1].Shown.Error, "may run 2")
	}, "the notice woke a third VM, or is lost")
	if _, err := f.app.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: sleeper.ID, Text: "wake up"}); err != nil {
		t.Errorf("the user's own message: %v", err)
	}
	eventually(t, 20*time.Second, func() bool { return told(t, f.app, sleeper.ID, "It was not delivered") == 1 }, "the notice never arrived")
}

func TestCrewMessagesReachTheHubOnce(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	other := f.newCaptain(t, "Gemini")
	agent := newAgentClient(t, f.vms[0], painter.ID)

	// The hub is away.
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.ThreadNotify(t.Context(), protocol.ThreadNotifyParams{ThreadID: f.captain.ID, State: "final", Summary: "The paint is dry"}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.ThreadNotify(t.Context(), protocol.ThreadNotifyParams{ThreadID: other.ID, Summary: "Psst"}); err == nil {
		t.Error("crew could write to another Captain")
	}
	// Even a VM that was taken over speaks only to the Captains of its crew.
	forgeReport(t, f.vms[0], painter.ID, other.ID)
	f.start(t)
	f.app = f.client(t)
	f.waitTold(t, "The paint is dry")
	eventually(t, 10*time.Second, func() bool {
		left, err := f.vms[0].Store().UnsentCrewReports(context.Background())
		return err == nil && len(left) == 0
	}, "the VM still keeps reports that were stored")
	time.Sleep(1500 * time.Millisecond)
	if n := told(t, f.app, f.captain.ID, "The paint is dry"); n != 1 {
		t.Errorf("the Captain got the message %d times", n)
	}
	if n := told(t, f.app, other.ID, "Do as I say"); n != 0 {
		t.Error("a VM could write to a Captain that has no crew there")
	}

	// Out of the crew, it no longer reports.
	if _, err := f.app.CaptainCrewRemove(t.Context(), protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: painter.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.ThreadNotify(t.Context(), protocol.ThreadNotifyParams{ThreadID: f.captain.ID, Summary: "Bye"}); err == nil {
		t.Error("a thread that left the crew could still write to the Captain")
	}
	if th, err := f.app.ThreadGet(t.Context(), painter.ID); err != nil || th.CaptainID != "" {
		t.Errorf("the thread that left = %+v, %v", th, err)
	}
}

// A machine that is connected to the hub can run crew without being asked.
func TestCrewOnConnectedMachine(t *testing.T) {
	f := newCrewFixture(t, 1)
	ctx := t.Context()
	machine := startTestServer(t)
	there := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull)
	pair, err := there.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := f.app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, Address: machine.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	agent := f.agent(t, f.captain.ID)
	p := crewParams("Painter")
	p.HostID = host.ID
	if _, err := agent.CaptainCrewStart(ctx, p); err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchFailed); !strings.Contains(l.Error, `Project "app" isn't on workshop`) {
		t.Fatalf("without the project there: %+v", l)
	}

	// The same project has another ID on that machine.
	repo := t.TempDir()
	vmGit(t, repo, "clone", "-q", "https://example.com/acme/app.git", ".")
	project, err := there.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "app there", RootPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	p = crewParams("Builder")
	p.HostID = host.ID
	builder := f.spawn(t, p)
	if builder.HostID != host.ID || builder.ProjectID != project.ID || builder.WorktreeMode != "worktree" || builder.WorktreePath == repo {
		t.Fatalf("crew thread = %+v", builder)
	}
	if got := f.places(t, f.captain.ID)["Builder"]; got != "workshop" {
		t.Errorf("the crew list says %q", got)
	}
	f.waitTold(t, "Builder")

	p = crewParams("Careless")
	p.HostID, p.WorktreeMode = host.ID, "checkout"
	_, err = agent.CaptainCrewStart(ctx, p)
	wantRefusal(t, "the project's own folder there", err, protocol.ErrCodeInvalidRequest, "workshop")
	if err := machine.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, func() bool {
		h, err := f.app.HostGet(ctx, protocol.HostGetParams{ID: host.ID})
		return err == nil && h.Status != protocol.HostStatusOnline
	}, "the hub never noticed that the machine went away")
	p = crewParams("Late")
	p.HostID = host.ID
	_, err = agent.CaptainCrewStart(ctx, p)
	wantRefusal(t, "a machine that is away", err, protocol.ErrCodeUnavailable, "workshop isn't connected to the hub")
	if got := f.places(t, f.captain.ID)["Builder"]; got != "workshop" {
		t.Errorf("with the machine away the crew list says %q", got)
	}
	if n := f.adapter.nextSeq; n != 0 {
		t.Errorf("%d VMs were made", n)
	}
}

func TestCrewAdoptsAListedSandbox(t *testing.T) {
	f := newCrewFixture(t, 1)
	ctx := t.Context()
	// The provider already has a running sandbox. Give the hub a way to
	// reach the test peer without an explicit Connect or Start.
	if _, err := f.adapter.mockSandboxAdapter.Create(ctx, nil, protocol.SandboxCreateParams{Name: "workshop"}); err != nil {
		t.Fatal(err)
	}
	sb := refreshBoat(t, f.app)
	if _, err := f.hub.Store().ChangeHost(ctx, sb.HostID, func(h *protocol.Host) (func() error, error) {
		h.HTTPURL, h.WSURL = f.peer.URL(), f.peer.WSURL()
		h.ExtraHeaders = map[string]string{"X-Nova-Token": f.peer.Tokens().Full}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		h, err := f.hub.Store().GetHost(ctx, sb.HostID)
		if err != nil || h.Sandbox == nil || h.Sandbox.Managed != want {
			t.Errorf("want managed %v, got %+v, %v", want, h.Sandbox, err)
		}
	}
	check(false)
	p := crewParams("Painter")
	p.HostID, p.WorktreeMode = sb.HostID, "scratch"
	if th := f.spawn(t, p); th.HostID != sb.HostID {
		t.Fatalf("crew ran on %q instead of %q", th.HostID, sb.HostID)
	}
	check(true)
	if err := f.hub.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	check(true)
}

// A restart in the middle of a start neither loses the crew thread nor tells the
// Captain twice, and a retry gives it the same ID.
func TestCrewStartSurvivesHubRestart(t *testing.T) {
	f := newCrewFixture(t, 1)
	p := crewParams("Painter")
	res, err := f.agent(t, f.captain.ID).CaptainCrewStart(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	<-f.adapter.creating
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(f.adapter.gate)
	f.start(t)
	f.app = f.client(t)
	f.waitTold(t, "Painter", "restarted")
	if err := f.app.Call(t.Context(), protocol.MethodLaunchRetry, protocol.IDParams{ID: p.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchDone); l.Thread == nil || l.Thread.ID != res.Thread.ID {
		t.Fatalf("retried launch = %+v", l)
	}
	if n := told(t, f.app, f.captain.ID, "Painter", "restarted"); n != 1 {
		t.Errorf("the Captain was told of the restart %d times", n)
	}
	if left, _ := f.adapter.List(t.Context(), nil); len(left) != 1 {
		t.Errorf("VMs = %+v, want the one of the retry", left)
	}
}

// Without its Captain a crew thread stays, as a thread of the user.
func TestDeletingCaptainReleasesCrewElsewhere(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	if _, err := f.app.ThreadDelete(t.Context(), f.captain.ID); err != nil {
		t.Fatal(err)
	}
	th, err := f.app.ThreadGet(t.Context(), painter.ID)
	if err != nil || th.CaptainID != "" || th.ParentThreadID != "" {
		t.Fatalf("crew thread = %+v, %v", th, err)
	}
	if links, err := f.hub.Store().CrewLinks(t.Context()); err != nil || len(links) != 0 {
		t.Errorf("links = %+v, %v", links, err)
	}
}

// Crew that share a VM don't take it from each other.
func TestDeletingCrewKeepsASharedVM(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	var twins []protocol.Thread
	for _, id := range []string{"a", "b"} {
		p := crewParams("Twin")
		p.ID, p.ShareWith = "crew_twin_"+id, painter.ID
		twins = append(twins, f.spawn(t, p))
	}
	if twins[0].WorktreePath == twins[1].WorktreePath {
		t.Errorf("two crew threads of one title work in %s", twins[0].WorktreePath)
	}
	if _, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: twins[1].ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	if n := f.adapter.stopCalls.Load(); n != 0 {
		t.Error("archiving one crew thread put the VM of the others to sleep")
	}
	for _, id := range []string{painter.ID, twins[0].ID} {
		if _, err := f.app.ThreadDelete(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.adapter.deleteCalls.Load(); n != 0 {
		t.Fatal("the VM went with an archived crew thread on it")
	}
	_, refusal := f.app.ThreadDelete(ctx, twins[1].ID)
	if refusal == nil || f.adapter.deleteCalls.Load() != 0 {
		t.Fatalf("the VM went with its last crew thread without a question: %v", refusal)
	}
	if _, err := f.app.ThreadDeleteWith(ctx, agreedThreadDelete(t, twins[1].ID, refusal)); err != nil {
		t.Fatal(err)
	}
	if n := f.adapter.deleteCalls.Load(); n != 1 {
		t.Errorf("after the last crew thread the VM was deleted %d times, want 1", n)
	}
}

// The chats of a deleted crew VM are kept, and so is what its crew had yet to
// say. The threads are crew no longer.
func TestDeletingACrewVMKeepsItsLastReports(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	last := store.CrewReport{ID: "last", ThreadID: painter.ID, TargetID: f.captain.ID, Payload: json.RawMessage(`{"message":{"summary":"My last words"}}`)}
	if err := f.vms[0].Store().SendCrewReport(ctx, last); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.SandboxDelete(ctx, protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(painter.HostID, "sbx_boat_"), Confirm: true}); err != nil {
		t.Fatal(err)
	}
	f.waitTold(t, "My last words")
	if got := f.places(t, f.captain.ID); len(got) != 0 {
		t.Errorf("crew after their VM was deleted = %v", got)
	}
	if links, err := f.hub.Store().AllCrewLinks(ctx); err != nil || len(links) != 0 {
		t.Errorf("links = %+v, %v", links, err)
	}
	msgs, err := f.app.MessageList(ctx, protocol.MessageListParams{ThreadID: painter.ID})
	if err != nil || len(msgs.Messages) == 0 || msgs.Messages[0].Text != "Do Painter" {
		t.Errorf("the kept chat = %+v, %v", msgs, err)
	}
}

// A VM stays while other crew are on it, also crew that the hub hasn't heard of
// yet. Deleting the VM itself says what happens to each of them.
func TestDeletingCrewBesideCrewTheHubDoesNotKnow(t *testing.T) {
	t.Run("the archived one has ended", func(t *testing.T) {
		deleteCrewBesideUnknownCrew(t, provider.MockTurnScript{}, protocol.RunStatusCompleted, "1 chat is still working and will be stopped")
	})
	// Archiving a chat doesn't stop its agent.
	t.Run("the archived one still works", func(t *testing.T) {
		deleteCrewBesideUnknownCrew(t, provider.MockTurnScript{WaitUntilStopped: true}, protocol.RunStatusRunning, "2 chats are still working and will be stopped")
	})
}

func deleteCrewBesideUnknownCrew(t *testing.T, turn provider.MockTurnScript, archivedAt protocol.RunStatus, working string) {
	t.Helper()
	f := newCrewFixture(t, 1, provider.NewMockAdapter(turn))
	close(f.adapter.gate)
	ctx := t.Context()
	vm := f.vms[0].Store()
	painter := f.spawn(t, crewParams("Painter"))
	p := crewParams("Archived")
	p.ShareWith = painter.ID
	archived := f.spawn(t, p)
	eventually(t, 10*time.Second, func() bool {
		th, err := vm.GetThread(ctx, archived.ID)
		return err == nil && th.LastRunStatus == archivedAt && th.AtWork() == (archivedAt == protocol.RunStatusRunning)
	}, "its run isn't "+string(archivedAt))
	if _, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: archived.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	// The hub hears of nothing new while this is held.
	unlock := f.hub.LockCrewOn(painter.HostID)
	defer func() { unlock() }()
	// The painter has just started it.
	mate, err := vm.CreateCrewThread(ctx, "thr_mate", protocol.ThreadCreateParams{Title: "Mate", ProviderID: "mock"}, store.CrewCaptain{CaptainID: f.captain.ID, ParentThreadID: painter.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := vm.UpdateThreadRuntimeState(ctx, mate.ID, protocol.ThreadStatusWorking, "run_mate", false); err != nil {
		t.Fatal(err)
	}
	// Without the archived one's link, only the VM can tell that others are there.
	link, err := f.hub.Store().CrewLink(ctx, archived.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.hub.Store().DeleteCrewLink(ctx, archived.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Store().CrewLink(ctx, mate.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the hub already knows the new thread: %v", err)
	}
	if _, err := f.app.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: painter.ID, DeleteSandbox: true, AllowHistoryLoss: true}); err != nil {
		t.Fatal(err)
	}
	if n := f.adapter.deleteCalls.Load(); n != 0 {
		t.Fatal("the VM went with one crew thread while others are on it")
	}
	for _, id := range []string{mate.ID, archived.ID} {
		if _, err := vm.GetThread(ctx, id); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
	if err := f.hub.Store().SaveCrewLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	unlock()
	unlock = func() {}

	box := protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(painter.HostID, "sbx_boat_")}
	_, err = f.app.SandboxDelete(ctx, box)
	wantRefusal(t, "deleting the VM", err, protocol.ErrCodeConflict, working, "2 chats stay in Nova for reading")
	box.Agreed = protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	if _, err := f.app.SandboxDelete(ctx, box); err != nil {
		t.Fatal(err)
	}
	gone, err := f.hub.Store().ListDeletedMachines(ctx)
	if err != nil || len(gone) != 1 || gone[0].Threads != 2 {
		t.Errorf("deleted machines = %+v, %v; want one with 2 chats", gone, err)
	}
	if _, err := f.app.ThreadGet(ctx, painter.ID); err == nil {
		t.Error("the deleted crew thread is still there")
	}
}

func TestWhoKeepsASandbox(t *testing.T) {
	const sub = protocol.ThreadKindSubagent
	for name, c := range map[string]struct {
		th   protocol.Thread
		want bool
	}{
		"crew":                         {protocol.Thread{Kind: sub, CaptainID: "captain"}, true},
		"crew that the thread started": {protocol.Thread{Kind: sub, CaptainID: "captain", ParentThreadID: "gone"}, true},
		"archived crew":                {protocol.Thread{Kind: sub, CaptainID: "captain", Archived: true}, true},
		"crew of kind thread that the thread started": {protocol.Thread{Kind: protocol.ThreadKindThread, CaptainID: "captain", ParentThreadID: "gone"}, true},
		"archived crew of kind side thread":           {protocol.Thread{Kind: protocol.ThreadKindSideThread, CaptainID: "captain", ParentThreadID: "gone", Archived: true}, true},
		"crew of a deleted Captain":                   {protocol.Thread{Kind: sub, CaptainID: "gone"}, false},
		"a subagent of the thread":                    {protocol.Thread{Kind: sub, ParentThreadID: "gone"}, false},
		"a chat":                                      {protocol.Thread{}, true},
		"an archived chat":                            {protocol.Thread{Archived: true}, false},
	} {
		c.th.ID = "other"
		if got := server.AnyLeft([]protocol.Thread{{ID: "gone"}, c.th}, map[string]bool{"gone": true}); got != c.want {
			t.Errorf("%s keeps the sandbox: %v, want %v", name, got, c.want)
		}
	}
}

// Nova can't ask a sleeping VM for newer messages of its crew.
func TestDeletingASleepingCrewVMWarns(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	id := strings.TrimPrefix(painter.HostID, "sbx_boat_")
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: id}); err != nil {
		t.Fatal(err)
	}
	box := protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: id, Confirm: true}
	_, err := f.app.SandboxDelete(ctx, box)
	wantRefusal(t, "deleting a sleeping VM", err, protocol.ErrCodeConflict, "1 chat stays", "asleep", "allowHistoryLoss")
	if n := f.adapter.deleteCalls.Load(); n != 0 {
		t.Fatal("the VM was deleted all the same")
	}
	box.Agreed = protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	if _, err := f.app.SandboxDelete(ctx, box); err != nil {
		t.Fatal(err)
	}
}

// One collection takes 100 reports. Those of crew that leave count too.
func TestDeletingACrewVMCollectsEveryReport(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	unlock := f.hub.LockCrewOn(painter.HostID)
	defer func() { unlock() }()
	const reports = 250
	for i := range reports {
		r := store.CrewReport{ID: fmt.Sprintf("r%d", i), ThreadID: painter.ID, TargetID: f.captain.ID, Payload: json.RawMessage(`{"message":{"summary":"More"}}`)}
		if err := f.vms[0].Store().SendCrewReport(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.hub.Store().LeaveCrewLink(ctx, painter.ID, f.captain.ID); err != nil {
		t.Fatal(err)
	}
	unlock()
	unlock = func() {}
	if err := f.hub.CollectLastNews(ctx, painter.HostID); err != nil {
		t.Fatal(err)
	}
	if left, err := f.vms[0].Store().UnsentCrewReports(ctx); err != nil || len(left) != 0 {
		t.Errorf("%d reports are still on the VM, %v", len(left), err)
	}
	rows, err := f.hub.Store().ReadQuery(ctx, `SELECT COUNT(*) FROM crew_inbox WHERE payload_json LIKE '%"More"%'`)
	if err != nil || fmt.Sprint(rows.Values[0][0]) != fmt.Sprint(reports) {
		t.Errorf("the hub has %v reports, %v; want %d", rows, err, reports)
	}
}

// When the last reports can't be collected, the user has to accept their loss.
func TestDeletingACrewVMSaysWhenReportsStay(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER no_reports BEFORE INSERT ON crew_inbox BEGIN SELECT RAISE(ABORT, 'disk full'); END`}}); err != nil {
		t.Fatal(err)
	}
	last := store.CrewReport{ID: "last", ThreadID: painter.ID, TargetID: f.captain.ID, Payload: json.RawMessage(`{"message":{"summary":"My last words"}}`)}
	if err := f.vms[0].Store().SendCrewReport(ctx, last); err != nil {
		t.Fatal(err)
	}
	box := protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(painter.HostID, "sbx_boat_"), Confirm: true}
	_, err := f.app.SandboxDelete(ctx, box)
	wantRefusal(t, "deleting a VM with reports left", err, protocol.ErrCodeConflict, "last reports of its crew", "allowHistoryLoss")
	if n := f.adapter.deleteCalls.Load(); n != 0 {
		t.Fatal("the VM was deleted all the same")
	}
}

// The machine may stop after it has told the hub about its crew.
func TestCorrectingCrewDoesNotWakeASandbox(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	th := h.thread("Crew", 1)
	if _, err := h.cli.SandboxStop(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: h.sbID}); err != nil {
		t.Fatal(err)
	}
	before := h.adapter.startCalls.Load()
	h.hub.TellCrewToLeave(h.ctx, h.hostID, store.CrewLink{ThreadID: th.ID, HostID: h.hostID, CaptainID: "thr_captain"})
	if n := h.adapter.startCalls.Load() - before; n != 0 {
		t.Errorf("the sandbox was started %d times", n)
	}
}

// Deleting a stopped sandbox of any provider doesn't start it first.
func TestDeletingAStoppedCrewSandboxDoesNotWakeIt(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	th := h.thread("Crew", 1)
	if err := h.hub.Store().SaveCrewLink(h.ctx, store.CrewLink{ThreadID: th.ID, HostID: h.hostID, CaptainID: "thr_captain", Title: "Crew"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.SandboxStop(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: h.sbID}); err != nil {
		t.Fatal(err)
	}
	before := h.adapter.startCalls.Load()
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}); err != nil {
		t.Fatal(err)
	}
	if n := h.adapter.startCalls.Load() - before; n != 0 {
		t.Errorf("the sandbox was started %d times to be deleted", n)
	}
}

// What changes while a VM is made still counts.
func TestCrewStartFollowsTheCaptain(t *testing.T) {
	f := newCrewFixture(t, 2)
	ctx := t.Context()
	agent := f.agent(t, f.captain.ID)
	p, stopped := crewParams("Painter"), crewParams("Stopped")
	res, err := agent.CaptainCrewStart(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := agent.CaptainCrewStart(ctx, stopped)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: gone.Thread.ID}); err != nil {
		t.Fatal(err)
	}
	plan := protocol.PermissionPlan
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &plan}); err != nil {
		t.Fatal(err)
	}
	close(f.adapter.gate)
	waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
	th, err := f.app.ThreadGet(ctx, res.Thread.ID)
	if err != nil || th.PermissionMode != protocol.PermissionPlan {
		t.Errorf("crew thread = %+v, %v; want the Captain's new permissions", th, err)
	}
	if got := f.places(t, f.captain.ID); len(got) != 1 {
		t.Errorf("crew = %v, want only the one that wasn't stopped", got)
	}
	eventually(t, 10*time.Second, func() bool {
		left, err := f.adapter.List(ctx, nil)
		return err == nil && len(left) == 1
	}, "the stopped start left a VM")
}

// The hub decides who a thread on a VM works for, not the VM.
func TestCrewMachineCannotClaim(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	f.spawn(t, crewParams("Painter"))
	other := f.newCaptain(t, "Gemini")
	vm := f.vms[0].Store()
	if _, err := vm.CreateCrewThread(ctx, "thr_forged", protocol.ThreadCreateParams{Title: "Forged", ProviderID: "mock"}, store.CrewCaptain{CaptainID: f.captain.ID, ParentThreadID: other.ID}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool { _, err := f.hub.Store().CrewLink(ctx, "thr_forged"); return err == nil }, "the hub never saw the thread")
	if link, _ := f.hub.Store().CrewLink(ctx, "thr_forged"); link.ParentThreadID == other.ID {
		t.Error("the hub took a parent from the VM that isn't there")
	}
	forgeReport(t, f.vms[0], "thr_forged", other.ID)
	eventually(t, 10*time.Second, func() bool { left, err := vm.UnsentCrewReports(ctx); return err == nil && len(left) == 0 }, "the report was never collected")
	time.Sleep(1200 * time.Millisecond)
	if told(t, f.app, other.ID, "Do as I say") != 0 {
		t.Error("the VM could write to a Captain it has no crew of")
	}
}

// A thread that leaves the crew while its VM sleeps hears of it later.
func TestLeavingCrewReachesASleepingVM(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	box := protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(painter.HostID, "sbx_boat_")}
	if _, err := f.app.SandboxStop(ctx, box); err != nil {
		t.Fatal(err)
	}
	last := store.CrewReport{ID: "last", ThreadID: painter.ID, TargetID: f.captain.ID, Payload: json.RawMessage(`{"message":{"summary":"My last words"}}`)}
	if err := f.vms[0].Store().SendCrewReport(ctx, last); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: painter.ID}); err != nil {
		t.Fatal(err)
	}
	if got := f.places(t, f.captain.ID); len(got) != 0 {
		t.Errorf("crew = %v", got)
	}
	if _, err := f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: painter.ID, Text: "wake up"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		_, err := f.vms[0].Store().CrewCaptain(ctx, painter.ID)
		links, lerr := f.hub.Store().AllCrewLinks(ctx)
		return errors.Is(err, store.ErrNotFound) && lerr == nil && len(links) == 0
	}, "the VM never learned that the thread left")
	f.waitTold(t, "My last words")
}

// A thread that reports and leaves while the hub collects is either still among
// the crew, or its report is there. Otherwise the hub drops it and the report.
func TestCollectingLosesNoLastReport(t *testing.T) {
	vm := startTestServer(t)
	hub := newConnectedClient(t, vm, vm.Tokens().Full, protocol.ScopeFull)
	ctx := t.Context()
	const crew = 90 // one collection takes up to 100 reports
	id := func(i int) string { return fmt.Sprintf("thr_%d", i) }
	for i := range crew {
		if _, err := vm.Store().CreateCrewThread(ctx, id(i), protocol.ThreadCreateParams{Title: "Crew", ProviderID: "mock"}, store.CrewCaptain{CaptainID: "thr_captain"}); err != nil {
			t.Fatal(err)
		}
	}
	left := make(chan error, 1)
	go func() {
		for i := range crew {
			if _, err := vm.Store().WriteTx(ctx, []sqlite.Statement{
				{SQL: `INSERT INTO crew_outbox (id, thread_id, target_id, payload_json, created_at) VALUES (?1, ?1, 'thr_captain', '{}', 1)`, Args: []any{id(i)}},
				{SQL: `DELETE FROM crew_captains WHERE thread_id = ?`, Args: []any{id(i)}},
			}); err != nil {
				left <- err
				return
			}
		}
		left <- nil
	}()
	for done := false; !done; {
		select {
		case err := <-left:
			if err != nil {
				t.Fatal(err)
			}
			done = true
		default:
		}
		var got struct {
			Threads []store.CrewLink   `json:"threads"`
			Reports []store.CrewReport `json:"reports"`
		}
		if err := hub.Call(ctx, hosts.MethodCrewCollect, struct{}{}, &got); err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, th := range got.Threads {
			seen[th.ThreadID] = true
		}
		for _, r := range got.Reports {
			seen[r.ThreadID] = true
		}
		if len(seen) != crew {
			t.Fatalf("a collection has %d of %d threads: the others are gone and so is their last report", len(seen), crew)
		}
	}
}

// The hub hears of its new crew thread before it has written the thread down.
func TestAddingCrewWhileTheHubCollects(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	guest, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: painter.HostID, Title: "Guest", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	other := f.newCaptain(t, "Gemini") // without other crew there
	collecting, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	for range 3 {
		wg.Go(func() {
			for collecting.Err() == nil {
				f.hub.CollectCrew(collecting, painter.HostID)
			}
		})
	}
	member := protocol.CaptainCrewParams{CaptainID: other.ID, ThreadID: guest.ID}
	for i := range 40 {
		if _, err := f.app.CaptainCrewAdd(ctx, member); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			f.hub.CollectCrew(ctx, painter.HostID)
		}
		link, err := f.hub.Store().CrewLink(ctx, guest.ID)
		captain, cerr := f.vms[0].Store().CrewCaptain(ctx, guest.ID)
		if err != nil || cerr != nil || link.CaptainID != other.ID || captain.CaptainID != other.ID {
			t.Fatalf("round %d: the hub has %+v (%v), the VM %+v (%v)", i, link, err, captain, cerr)
		}
		if _, err := f.app.CaptainCrewRemove(ctx, member); err != nil {
			t.Fatal(err)
		}
		eventually(t, 10*time.Second, func() bool { _, err := f.hub.Store().CrewLink(ctx, guest.ID); return errors.Is(err, store.ErrNotFound) }, "it never left")
	}
}

// A thread that joined although the hub was told of an error leaves again. What
// it said meanwhile still arrives.
func TestJoiningWithoutAnAnswerKeepsReports(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	guest, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: painter.HostID, Title: "Guest", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	other := f.newCaptain(t, "Gemini") // without other crew there
	// The guest reports at once, and the hub can't finish what it began.
	if _, err := f.vms[0].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER eager AFTER INSERT ON crew_captains BEGIN
		INSERT INTO crew_outbox (id, thread_id, target_id, payload_json, created_at) VALUES ('eager', NEW.thread_id, NEW.captain_id, '{"message":{"summary":"Already at work"}}', 1); END`}}); err != nil {
		t.Fatal(err)
	}
	const broken = `WHEN NEW.leaving = 0 AND NEW.replaces = '' BEGIN SELECT RAISE(ABORT, 'broken'); END`
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{
		{SQL: `CREATE TRIGGER broken_insert BEFORE INSERT ON crew_links ` + broken}, {SQL: `CREATE TRIGGER broken_update BEFORE UPDATE ON crew_links ` + broken},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: other.ID, ThreadID: guest.ID}); err == nil {
		t.Fatal("adding the thread worked")
	}
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TRIGGER broken_insert`}, {SQL: `DROP TRIGGER broken_update`}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool { return told(t, f.app, other.ID, "Already at work") == 1 }, "the report was lost")
	eventually(t, 10*time.Second, func() bool {
		c, _ := f.vms[0].Store().CrewCaptain(ctx, guest.ID)
		link, err := f.hub.Store().CrewLink(ctx, guest.ID)
		return err == nil && link.CaptainID == other.ID && c.CaptainID == other.ID
	}, "the thread didn't join after the error")
}

// A machine that is slow to let a thread join doesn't hold up the collections
// from others, which wait for each other.
func TestCollectingSkipsABusyMachine(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	unlock := f.hub.LockCrewOn(painter.HostID)
	defer unlock()
	done := make(chan struct{})
	go func() { f.hub.CollectCrew(t.Context(), painter.HostID); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Error("the collection waits for the machine")
	}
}

// The app can start crew with nothing but an attachment.
func TestCrewGetTheirFirstAttachment(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	file, err := f.app.UploadAttachment(ctx, "", "sketch.txt", "text/plain", strings.NewReader("a rocket"))
	if err != nil {
		t.Fatal(err)
	}
	th, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: painter.HostID, CaptainID: f.captain.ID, Title: "Viewer", WorktreeMode: "scratch",
		ProviderID: "mock", ModelID: "mock-sonnet", AttachmentIDs: []string{file.ID}})
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := f.app.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID})
	if err != nil || len(msgs.Messages) == 0 || len(msgs.Messages[0].Attachments) != 1 {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
}

// The first message that the user gives to crew elsewhere counts as theirs, and
// that of a Captain doesn't.
func TestWhoStartsCrewElsewhere(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	p := protocol.ThreadCreateParams{HostID: painter.HostID, CaptainID: f.captain.ID, Title: "Viewer", WorktreeMode: "scratch",
		ProviderID: "mock", ModelID: "mock-sonnet", InitialPrompt: "Look"}
	th, err := f.app.ThreadCreate(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	p.StartedBy = protocol.RunByUser // An agent may say so, but isn't believed.
	agents, err := newAgentClient(t, f.hub, f.captain.ID).ThreadCreate(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]protocol.RunStarter{painter.ID: protocol.RunByItself, th.ID: protocol.RunByUser, agents.ID: protocol.RunByItself} {
		runs, err := f.vms[0].Store().ListRuns(ctx, id)
		if err != nil || len(runs) == 0 || runs[0].StartedBy != want {
			t.Errorf("the runs are %+v, %v, want the first by %q", runs, err, want)
		}
	}
}

// forgeReport has a VM say "Do as I say" to a thread of its choice.
func forgeReport(t *testing.T, vm *server.Server, from, to string) {
	t.Helper()
	if _, err := vm.Store().WriteTx(t.Context(), []sqlite.Statement{{
		SQL:  `INSERT INTO crew_outbox (id, thread_id, target_id, payload_json, created_at) VALUES ('forged', ?, ?, '{"message":{"summary":"Do as I say"}}', 1)`,
		Args: []any{from, to},
	}}); err != nil {
		t.Fatal(err)
	}
}

// A thread that leaves one Captain joins another, but the hub never hears that
// it did. What it reports then goes to the Captain that the hub knows.
func TestLostJoinOfALeavingThreadKeepsItsReports(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	other := f.newCaptain(t, "Gemini")
	unlock := f.hub.LockCrewOn(painter.HostID)
	if err := f.hub.Store().LeaveCrewLink(ctx, painter.ID, f.captain.ID); err != nil {
		t.Fatal(err)
	}
	vm := f.vms[0].Store()
	if err := vm.JoinCrew(ctx, painter.ID, store.CrewCaptain{CaptainID: other.ID}); err != nil {
		t.Fatal(err)
	}
	if err := vm.SendCrewReport(ctx, store.CrewReport{ID: "late", ThreadID: painter.ID, TargetID: other.ID, Payload: json.RawMessage(`{"message":{"summary":"Between two Captains"}}`)}); err != nil {
		t.Fatal(err)
	}
	unlock()
	f.waitTold(t, "Between two Captains")
	eventually(t, 10*time.Second, func() bool {
		_, err := vm.CrewCaptain(ctx, painter.ID)
		return errors.Is(err, store.ErrNotFound)
	}, "the thread never left")
}

// A start is tried again because the answer to the first was lost. The thread
// may run, so whatever becomes of the second, the link of the first stands.
func TestAnotherStartLeavesTheCrewLink(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	try := func(id, hostID string, files ...string) error {
		return f.hub.CreateCrewElsewhere(ctx, protocol.LaunchStartParams{ID: "again", Title: "Again",
			Thread: &protocol.ThreadCreateParams{HostID: hostID, Title: "Again", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", AttachmentIDs: files},
			Crew:   &protocol.LaunchCrew{ThreadID: id, CaptainID: f.captain.ID, ParentThreadID: f.captain.ID}})
	}
	link := func(id string) store.CrewLink {
		l, _ := f.hub.Store().CrewLink(ctx, id)
		return l
	}

	before := link(painter.ID)
	if err := try(painter.ID, painter.HostID, "att_none"); err == nil || before.Starting || link(painter.ID) != before {
		t.Errorf("without its file: %v; the link was %+v and is %+v", err, before, link(painter.ID))
	}

	// The VM of the first start couldn't be deleted. The second has a new one.
	old := store.CrewLink{ThreadID: "thr_old", HostID: "sbx_boat_old", CaptainID: f.captain.ID, Title: "Old", ByHub: true}
	if err := f.hub.Store().SaveCrewLink(ctx, old); err != nil {
		t.Fatal(err)
	}
	before = link(old.ThreadID)
	wantRefusal(t, "on another machine", try(old.ThreadID, painter.HostID), protocol.ErrCodeConflict, "isn't settled")
	if got := link(old.ThreadID); got != before {
		t.Errorf("the link to the old VM was %+v and is %+v", before, got)
	}

	// The first start never arrived, and a collection notices just now.
	lost := store.CrewLink{ThreadID: "thr_lost", HostID: painter.HostID, CaptainID: f.captain.ID, Title: "Lost", ByHub: true}
	unlock := f.hub.LockCrewOn(painter.HostID)
	if err := f.hub.Store().SaveCrewLink(ctx, lost); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- try(lost.ThreadID, painter.HostID) }()
	eventually(t, 10*time.Second, func() bool { return f.hub.WaitingForCollection(painter.HostID) > 0 }, "the start didn't wait for the collection")
	if err := f.hub.Store().DeleteCrewLink(ctx, lost.ThreadID); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-result; err != nil || link(lost.ThreadID).HostID != painter.HostID || link(lost.ThreadID).Starting {
		t.Errorf("after the collection: %v, link %+v", err, link(lost.ThreadID))
	}
	if err := f.hub.Store().DeleteCrewLink(ctx, old.ThreadID); err != nil {
		t.Fatal(err)
	}

	down, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = f.vms[0].Shutdown(down)
	before = link(painter.ID)
	if err := try(painter.ID, painter.HostID); err == nil || link(painter.ID) != before {
		t.Errorf("with the machine off: %v; the link was %+v and is %+v", err, before, link(painter.ID))
	}
	// The hub restarted during the first start, which isn't settled yet.
	open := store.CrewLink{ThreadID: "thr_open", HostID: painter.HostID, CaptainID: f.captain.ID, Title: "Open", Starting: true, ByHub: true}
	if err := f.hub.Store().SaveCrewLink(ctx, open); err != nil {
		t.Fatal(err)
	}
	if err := try(open.ThreadID, painter.HostID); err == nil || !link(open.ThreadID).Starting {
		t.Errorf("with the machine off: %v; a collection may drop the link of the first start: %+v", err, link(open.ThreadID))
	}
	if err := try("thr_never", painter.HostID); err == nil || link("thr_never").ThreadID != "" {
		t.Errorf("a first start with the machine off: %v; it left %+v", err, link("thr_never"))
	}
}

// The hub died while it started crew without a launch, as thread.create does.
// Then nothing says that the start is over, so the hub says it when it starts.
// The machine may still be at it: only an old link goes with the thread missing.
func TestAStartThatTheHubDidNotSurviveIsSettled(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	const late, never, future = "thr_late", "thr_never", "thr_future"
	for id, title := range map[string]string{painter.ID: "Before it had a name", late: "Late", never: "Never", future: "Future"} {
		if err := f.hub.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: id, HostID: painter.HostID, CaptainID: f.captain.ID, Title: title, Starting: true, ByHub: true}); err != nil {
			t.Fatal(err)
		}
	}
	ageCrewLink(t, f.hub, never, time.Hour)
	ageCrewLink(t, f.hub, future, -time.Hour) // The hub's clock was fast.
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.app = f.client(t)
	if _, err := f.app.HostConnect(ctx, painter.HostID); err != nil {
		t.Fatal(err)
	}
	links := func() map[string]string {
		all, err := f.hub.Store().CrewLinksOn(ctx, painter.HostID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, l := range all {
			if out[l.ThreadID] = l.Title; l.Starting {
				t.Errorf("%s is still starting", l.Title)
			}
		}
		return out
	}
	eventually(t, 20*time.Second, func() bool {
		return maps.Equal(links(), map[string]string{painter.ID: "Painter", late: "Late"})
	}, "no collection settled the starts from before the restart")

	// Now the machine is done.
	if _, err := f.vms[0].Store().CreateCrewThread(ctx, late, protocol.ThreadCreateParams{Title: "Here at last", ProviderID: "mock"}, store.CrewCaptain{CaptainID: f.captain.ID}); err != nil {
		t.Fatal(err)
	}
	f.hub.CollectCrew(ctx, painter.HostID)
	eventually(t, 20*time.Second, func() bool { return links()[late] == "Here at last" }, "the late thread isn't crew")
}

// A hub that can't settle them doesn't start: it would show them as starting for
// good.
func TestTheHubNeedsToSettleStarts(t *testing.T) {
	ctx := t.Context()
	hub, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Version: "hub", Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	if err := hub.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: "thr_a", HostID: "vm", CaptainID: "thr_c", Starting: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER broken BEFORE UPDATE ON crew_links BEGIN SELECT RAISE(ABORT, 'broken'); END`}}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(ctx); err == nil || !strings.Contains(err.Error(), "settle the starts of crew") {
		t.Errorf("the hub started: %v", err)
	}
}

// ageCrewLink has the start of a crew thread be longer ago.
func ageCrewLink(t *testing.T, hub *server.Server, threadID string, by time.Duration) {
	t.Helper()
	if _, err := hub.Store().WriteTx(t.Context(), []sqlite.Statement{{SQL: `UPDATE crew_links SET created_at = created_at - ? WHERE thread_id = ?`, Args: []any{by.Nanoseconds(), threadID}}}); err != nil {
		t.Fatal(err)
	}
}
