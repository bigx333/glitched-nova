package server_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// raceFixture has a VM, the second one, that a Captain could go to, and crew too.
type raceFixture struct {
	*vmCaptainFixture
	hostID string
	plain  *protocol.Thread // on that VM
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
			_, err := f.agent.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: f.kirk.ProjectID, Title: "Spock", WorktreeMode: "checkout"})
			return err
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
	for _, way := range []string{"create", "promote", "move", "create by an agent"} {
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
	for _, way := range []string{"create", "promote", "move"} {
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
