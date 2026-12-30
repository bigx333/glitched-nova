package server_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// raceFixture has a VM, the second one, that a Captain could go to, and crew too.
type raceFixture struct {
	*vmCaptainFixture
	hostID string
	plain  *protocol.Thread // on that VM

	plainAgent *client.Client

	kirksCopy string // what his VM calls the project
}

func makeCaptainThere(ctx context.Context, agent *client.Client, projectID string) error {
	_, err := agent.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: projectID, Title: "Spock", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
	return err
}

func makeCaptainThreadThere(ctx context.Context, agent *client.Client, projectID string) error {
	_, err := agent.ThreadCreate(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, ProjectID: projectID, Title: "Spock", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
	return err
}

func newRaceFixture(t *testing.T) *raceFixture {
	t.Helper()
	f := &raceFixture{vmCaptainFixture: newVMCaptainFixture(t, 2)}
	box, err := f.app.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "bridge"})
	if err != nil || box.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", box, err)
	}
	f.hostID = box.Host.ID
	project, err := f.app.ProjectCreate(t.Context(), protocol.ProjectCreateParams{HostID: f.hostID, Name: "app", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	f.plain = f.crewFixture.plain(t, f.hostID, project.ID)
	f.plainAgent = newAgentClient(t, f.vms[1], f.plain.ID)
	f.kirksCopy = f.copyOf(t, f.kirk.HostID).CopyID
	return f
}

// link records crew on the VM. As it is still starting, the hub doesn't mind that
// the VM has no such thread.
func (f *raceFixture) link(t *testing.T, title string) {
	t.Helper()
	if err := f.hub.Store().SaveCrewLink(t.Context(), store.CrewLink{ThreadID: "thr_" + title, HostID: f.hostID, CaptainID: f.captain.ID, Title: title, Starting: true, ByHub: true}); err != nil {
		t.Fatal(err)
	}
}

// crewWait returns once n starts of crew wait to be placed on the VM. None of them
// may be on record.
func (f *raceFixture) crewWait(t *testing.T, n int) {
	t.Helper()
	eventually(t, 20*time.Second, func() bool { return f.hub.WaitingForPlacement(f.hostID) == n }, "the crew didn't wait to be placed")
	if links, err := f.hub.Store().CrewLinksOn(t.Context(), f.hostID); err != nil || len(links) != 0 {
		t.Fatalf("crew were placed without the lock: %+v, %v", links, err)
	}
}

// ways are how a Captain gets to the VM.
func (f *raceFixture) ways() map[string]func(context.Context) error {
	return map[string]func(context.Context) error{
		"create": func(ctx context.Context) error {
			_, err := f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: f.hostID, ProjectID: f.plain.ProjectID, Title: "Spock", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
			return err
		},
		"promote": func(ctx context.Context) error {
			_, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: f.plain.ID, HostID: f.hostID})
			return err
		},
		"move": func(ctx context.Context) error {
			_, err := f.app.ThreadMoveHost(ctx, protocol.ThreadMoveHostParams{ThreadID: f.kirk.ID, TargetHostID: f.hostID, WorktreeMode: "scratch", ForceStop: true})
			return err
		},
		"create by an agent": func(ctx context.Context) error {
			_, err := f.agent.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: f.kirksCopy, Title: "Spock", WorktreeMode: "checkout"})
			return err
		},
		// The hub has no record of this agent's thread.
		"create by a plain thread": func(ctx context.Context) error {
			return makeCaptainThere(ctx, f.plainAgent, f.plain.ProjectID)
		},
		"thread.create by a plain thread": func(ctx context.Context) error {
			return makeCaptainThreadThere(ctx, f.plainAgent, f.plain.ProjectID)
		},
	}
}

func inBackground(f func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f() }()
	return done
}

// waits fails if what doesn't wait for the lock.
func waits(t *testing.T, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("%s didn't wait: %v", what, err)
	case <-time.After(300 * time.Millisecond):
	}
}

func finishes(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatalf("%s never ended", what)
		return nil
	}
}

// Crew that are being placed on a VM keep a Captain off it.
func TestCaptainWaitsForCrewBeingPlaced(t *testing.T) {
	for _, way := range []string{"create", "promote", "move", "create by an agent", "create by a plain thread", "thread.create by a plain thread"} {
		t.Run(way, func(t *testing.T) {
			f := newRaceFixture(t)
			if way == "create by an agent" {
				f.hostID = f.kirk.HostID // Agents make them on their own VM.
			}
			unlock := sync.OnceFunc(f.hub.LockPlacement(f.hostID))
			defer unlock()
			done := inBackground(func() error { return f.ways()[way](t.Context()) })
			waits(t, way, done)
			// Other machines aren't held up.
			f.start(t, crewParams("Elsewhere"))
			f.link(t, "Painter")
			unlock()
			wantRefusal(t, way, finishes(t, way, done), protocol.ErrCodeForbidden, `the crew thread "Painter" runs there`)
		})
	}
}

// A Captain that its VM is still making keeps crew off it, also crew that were
// let through before.
func TestCrewStayOffAVMWhereACaptainStarts(t *testing.T) {
	for _, way := range []string{"create", "promote", "move", "create by a plain thread", "thread.create by a plain thread"} {
		t.Run(way, func(t *testing.T) {
			f := newRaceFixture(t)
			ctx := t.Context()
			crew := func(title string) protocol.CrewStartParams {
				p := crewParams(title)
				p.HostID, p.WorktreeMode = f.hostID, "scratch"
				return p
			}
			// These have passed the first check, and wait to be placed.
			unlock := sync.OnceFunc(f.hub.LockPlacement(f.hostID))
			defer unlock()
			if _, err := f.crewFixture.agent(t, f.captain.ID).CaptainCrewStart(ctx, crew("Early")); err != nil {
				t.Fatal(err)
			}
			f.crewWait(t, 1)
			// As when an agent on the VM makes a Captain there.
			if err := f.hub.Store().SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: f.hostID, AskedAt: time.Now(), CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: "thr_asked", Title: "Asked", Kind: protocol.ThreadKindCaptain}}}); err != nil {
				t.Fatal(err)
			}
			unlock()
			if l := waitLaunch(t, f.app, "crew_Early", protocol.LaunchFailed); !strings.Contains(l.Error, `the Captain "Asked" is there`) {
				t.Errorf("crew that were let through before: %q", l.Error)
			}
			if err := f.hub.Store().DeleteRemoteCaptain(ctx, "thr_asked"); err != nil {
				t.Fatal(err)
			}

			// The VM can't write, so it makes no Captain until free is closed.
			busy, free := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(free) })
			defer release() // Or the VM never shuts down.
			wrote := inBackground(func() error {
				return f.vms[1].Store().WithWriteLock(context.Background(), func(*sqlite.DB) error { close(busy); <-free; return nil })
			})
			<-busy
			made := inBackground(func() error { return f.ways()[way](ctx) })
			eventually(t, 10*time.Second, func() bool { return f.hub.CaptainStartsOn(f.hostID) }, "the Captain was never placed")
			_, err := f.crewFixture.agent(t, f.captain.ID).CaptainCrewStart(ctx, crew("Late"))
			wantRefusal(t, "crew while the VM makes the Captain", err, protocol.ErrCodeForbidden, "a Captain starts there")
			release()
			if err := finishes(t, way, made); err != nil {
				t.Fatal(err)
			}
			_ = finishes(t, "the VM's write", wrote)
			if f.hub.CaptainStartsOn(f.hostID) {
				t.Error("the Captain runs, but still counts as starting")
			}
			_, err = f.crewFixture.agent(t, f.captain.ID).CaptainCrewStart(ctx, crew("After"))
			wantRefusal(t, "crew beside the Captain", err, protocol.ErrCodeForbidden, "because the Captain")
		})
	}
}

// Of two Captains that start crew at once on a VM that has none, one gets it.
func TestCrewOfTwoCaptainsAtOnceOnAnEmptyVM(t *testing.T) {
	f := newRaceFixture(t)
	ctx := t.Context()
	unlock := sync.OnceFunc(f.hub.LockPlacement(f.hostID))
	defer unlock()
	titles := []string{"Ours", "Theirs"}
	for i, captain := range []*protocol.Thread{f.captain, f.crewFixture.newCaptain(t, "Gemini")} {
		p := crewParams(titles[i])
		p.HostID, p.WorktreeMode = f.hostID, "scratch"
		if _, err := f.crewFixture.agent(t, captain.ID).CaptainCrewStart(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	f.crewWait(t, 2)
	unlock()
	var started, refused int
	eventually(t, 20*time.Second, func() bool {
		var res protocol.LaunchListResult
		if err := f.app.Call(ctx, protocol.MethodLaunchList, nil, &res); err != nil {
			t.Fatal(err)
		}
		started, refused = 0, 0
		for _, l := range res.Launches {
			switch {
			case l.ID != "crew_Ours" && l.ID != "crew_Theirs":
			case l.Status == protocol.LaunchDone:
				started++
			case l.Status == protocol.LaunchFailed && strings.Contains(l.Error, "Crew of another Captain"):
				refused++
			}
		}
		return started+refused == 2
	}, "the two starts never ended")
	if started != 1 || refused != 1 {
		t.Errorf("%d started, %d refused", started, refused)
	}
}

// A thread that joins a crew keeps Captains off its VM, also before the VM has
// answered.
func TestCaptainStaysOffAVMWhereAThreadJoinsACrew(t *testing.T) {
	f := newRaceFixture(t)
	ctx := t.Context()
	busy, free := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(free) })
	defer release()
	wrote := inBackground(func() error {
		return f.vms[1].Store().WithWriteLock(context.Background(), func(*sqlite.DB) error { close(busy); <-free; return nil })
	})
	<-busy
	joined := inBackground(func() error {
		_, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: f.plain.ID})
		return err
	})
	eventually(t, 10*time.Second, func() bool {
		links, err := f.hub.Store().AllCrewLinks(ctx)
		return err == nil && slices.ContainsFunc(links, func(l store.CrewLink) bool { return l.ThreadID == f.plain.ID })
	}, "the thread never began to join")
	for _, way := range []string{"create", "promote"} { // It promotes the thread that joins.
		wantRefusal(t, way, finishes(t, way, inBackground(func() error { return f.ways()[way](ctx) })), protocol.ErrCodeForbidden, "a crew thread starts there")
	}
	release()
	if err := finishes(t, "joining", joined); err != nil {
		t.Fatal(err)
	}
	_ = finishes(t, "the VM's write", wrote)
}

// Agents on a VM where crew run make no Captain there, whatever the hub knows of
// them.
func TestAgentsMakeNoCaptainBesideCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	vm := f.vms[1].Store()
	there, err := vm.GetThread(ctx, painter.ID)
	if err != nil {
		t.Fatal(err)
	}
	thread := func(kind protocol.ThreadKind) *client.Client {
		t.Helper()
		th, err := vm.CreateThread(ctx, protocol.ThreadCreateParams{Kind: kind, Title: "Guest", ProjectID: there.ProjectID})
		if err != nil {
			t.Fatal(err)
		}
		return newAgentClient(t, f.vms[1], th.ID)
	}
	const why = `the crew thread "Painter" runs there`
	guest := thread(protocol.ThreadKindThread)
	for who, agent := range map[string]*client.Client{"crew": newAgentClient(t, f.vms[1], painter.ID), "a plain thread": guest} {
		wantRefusal(t, "captain.create by "+who, makeCaptainThere(ctx, agent, there.ProjectID), protocol.ErrCodeForbidden, why)
		wantRefusal(t, "thread.create by "+who, makeCaptainThreadThere(ctx, agent, there.ProjectID), protocol.ErrCodeForbidden, why)
	}
	if res, err := vm.ListCaptains(ctx); err != nil || len(res) != 0 {
		t.Errorf("Captains beside crew: %+v, %v", res, err)
	}
	if f.hub.CaptainStartsOn(painter.HostID) {
		t.Error("a refused Captain still keeps crew off the VM")
	}

	// An older VM only asks for a Captain, and makes one that isn't on record.
	unknown, err := vm.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Unknown", ProjectID: there.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "an older VM's question", f.vms[1].AskForCaptain(ctx, unknown, ""), protocol.ErrCodeForbidden, why)

	// An older hub can't be asked, and VMs go on as before.
	f.hub.ForgetCaptainPath()
	f.reconnect(t, painter.HostID)
	if err := makeCaptainThere(ctx, guest, there.ProjectID); err != nil {
		t.Errorf("captain.create with an older hub: %v", err)
	}
	if err := makeCaptainThreadThere(ctx, guest, there.ProjectID); err != nil {
		t.Errorf("thread.create with an older hub: %v", err)
	}
	// One that is away can be asked later.
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "captain.create without the hub", makeCaptainThere(ctx, guest, there.ProjectID), protocol.ErrCodeUnavailable, "hub can't be reached")
	wantRefusal(t, "thread.create without the hub", makeCaptainThreadThere(ctx, guest, there.ProjectID), protocol.ErrCodeUnavailable, "hub can't be reached")
}

// An older VM makes a Captain that the hub has no record of, and never says when.
// One that names a note that the hub doesn't have is no different.
func TestCrewStayOffAVMThatMayMakeACaptain(t *testing.T) {
	for what, placed := range map[string]string{"an older VM": "", "a VM with an unknown note": "made up"} {
		t.Run(what, func(t *testing.T) {
			f := newRaceFixture(t)
			ctx := t.Context()
			unknown, err := f.vms[1].Store().CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Unknown", ProjectID: f.plain.ProjectID})
			if err != nil {
				t.Fatal(err)
			}
			if err := makeCaptainThere(ctx, newAgentClient(t, f.vms[1], unknown.ID), f.plain.ProjectID); err != nil {
				t.Fatal(err)
			}
			if f.hub.CaptainStartsOn(f.hostID) {
				t.Error("a Captain that was made still counts as starting")
			}
			wantRefusal(t, "the question", f.vms[1].AskForCaptain(ctx, unknown, placed), protocol.ErrCodeForbidden, "no record of this thread")
			if !f.hub.CaptainStartsOn(f.hostID) {
				t.Error("nothing keeps crew off a VM that may make a Captain now")
			}
		})
	}
}

// A VM that the hub no longer manages makes no Captain on its own word.
func TestNoCaptainOnAVMThatTheHubDisowns(t *testing.T) {
	f := newRaceFixture(t)
	ctx := t.Context()
	f.hub.DisownSandboxes()
	f.reconnect(t, f.hostID)
	const why = "doesn't manage this machine now"
	wantRefusal(t, "captain.create", makeCaptainThere(ctx, f.plainAgent, f.plain.ProjectID), protocol.ErrCodeForbidden, why)
	wantRefusal(t, "thread.create", makeCaptainThreadThere(ctx, f.plainAgent, f.plain.ProjectID), protocol.ErrCodeForbidden, why)
}
