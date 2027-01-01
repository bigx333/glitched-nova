package server_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// boatWithLogins shows each sandbox only to the login that made it, and to
// everyone once shared. The token of a login is its name.
type boatWithLogins struct {
	*mockSandboxAdapter
	t       *testing.T
	shared  atomic.Value // the access that other logins have, "" for none
	offline atomic.Bool
	unshare atomic.Bool            // during the next start
	asked   atomic.Pointer[func()] // runs once, when next asked about a sandbox
	listed  atomic.Pointer[func()] // the same, when the next list is on its way back
	changed atomic.Pointer[func()] // the same, once the next start or stop is done
}

const boatMaker = "ann"

func (b *boatWithLogins) access(creds map[string]string) string {
	if sandbox.BoatBearerToken(creds) == boatMaker {
		return "owner"
	}
	return b.shared.Load().(string)
}

func (b *boatWithLogins) Login(_ context.Context, creds map[string]string) (string, string, error) {
	if b.offline.Load() {
		return "", "", errors.New("boat.dev is away")
	}
	who := sandbox.BoatBearerToken(creds)
	return "id-" + who, who, nil
}

func (b *boatWithLogins) List(ctx context.Context, creds map[string]string) ([]protocol.SandboxInstance, error) {
	if b.access(creds) == "" {
		return nil, nil
	}
	items, err := b.mockSandboxAdapter.List(ctx, creds)
	for i := range items {
		items[i].ProviderMeta = map[string]string{"access": b.access(creds)}
	}
	if f := b.listed.Swap(nil); f != nil {
		(*f)()
	}
	return items, err
}

func (b *boatWithLogins) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if f := b.asked.Swap(nil); f != nil {
		(*f)()
	}
	if b.access(creds) == "" {
		return protocol.SandboxInstance{}, sandbox.ErrSandboxNotFound
	}
	inst, err := b.mockSandboxAdapter.Get(ctx, creds, id)
	inst.ProviderMeta = map[string]string{"access": b.access(creds)}
	return inst, err
}

// touch fails the test when work on a sandbox arrives from a login that may not.
func (b *boatWithLogins) touch(what string, creds map[string]string) {
	if a := b.access(creds); a != "owner" && a != "use" {
		b.t.Errorf("%s was asked for with the login %s", what, sandbox.BoatBearerToken(creds))
	}
}

func (b *boatWithLogins) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	b.touch("start", creds)
	inst, err := b.mockSandboxAdapter.Start(ctx, creds, id)
	if f := b.changed.Swap(nil); f != nil {
		(*f)()
	}
	return inst, err
}

func (b *boatWithLogins) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	b.touch("stop", creds)
	inst, err := b.mockSandboxAdapter.Stop(ctx, creds, id)
	if f := b.changed.Swap(nil); f != nil {
		(*f)()
	}
	return inst, err
}

func (b *boatWithLogins) KeepAlive(_ context.Context, creds map[string]string, _ string, _ int) error {
	b.touch("renewal", creds)
	return nil
}

// StartWithTTL says that there is no such sandbox when ann stops sharing it halfway.
func (b *boatWithLogins) StartWithTTL(ctx context.Context, creds map[string]string, id string, _ int) (protocol.SandboxInstance, bool, error) {
	if b.unshare.Load() {
		b.shared.Store("")
		return protocol.SandboxInstance{}, false, sandbox.ErrSandboxNotFound
	}
	inst, err := b.Start(ctx, creds, id)
	return inst, true, err
}

// Delete answers other logins that there is no such sandbox, shared or not.
func (b *boatWithLogins) Delete(ctx context.Context, creds map[string]string, id string) error {
	b.touch("delete", creds)
	if b.access(creds) != "owner" {
		return sandbox.ErrSandboxNotFound
	}
	return b.mockSandboxAdapter.Delete(ctx, creds, id)
}

type loginHub struct {
	*sandboxHub
	boat *boatWithLogins
	reg  *sandbox.Registry
}

func newLoginHub(t *testing.T) *loginHub {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	h := &loginHub{sandboxHub: &sandboxHub{t: t, ctx: ctx, dir: t.TempDir(), peer: startTestSandbox(t)}}
	h.adapter = newMockSandboxAdapter(t, protocol.SandboxProviderBoat, h.peer)
	h.boat = &boatWithLogins{mockSandboxAdapter: h.adapter, t: t}
	h.boat.shared.Store("")
	h.creds = sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: h.dir, DisableKeychain: true, DisableEnv: true})
	h.signIn(boatMaker)
	h.reg = sandbox.NewRegistry(h.creds, h.boat)
	hub, err := server.New(server.Config{
		DataDir: h.dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes: h.reg, SkipSandboxBootstrap: true, SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	h.hub, h.cli = hub, newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	created, err := h.cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "blue-box"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v %v", created, err)
	}
	h.hostID, h.sbID = created.Host.ID, created.Sandbox.ID
	return h
}

func (h *loginHub) signIn(who string) {
	h.t.Helper()
	seedMockBoatOAuth(h.t, h.creds, who)
}

// look has the hub compare its sandboxes with boat.dev in every way it does.
func (h *loginHub) look() {
	h.t.Helper()
	h.hub.ReapIdleSandboxesOnceForTest(h.ctx, time.Now())
	if _, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat, Refresh: true}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *loginHub) state() string {
	h.t.Helper()
	sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID)
	if err != nil {
		h.t.Fatal(err)
	}
	return sb.State
}

func (h *loginHub) lifecycle() map[string]error {
	p := protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID}
	_, stopErr := h.cli.SandboxStop(h.ctx, p)
	_, startErr := h.cli.SandboxStart(h.ctx, p)
	return map[string]error{
		"stop":   stopErr,
		"start":  startErr,
		"renew":  h.reg.KeepAlive(h.ctx, protocol.SandboxProviderBoat, h.sbID, 60),
		"delete": h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"),
	}
}

func (h *loginHub) wantOtherLogin(words string) {
	h.t.Helper()
	for what, err := range h.lifecycle() {
		if err == nil || !strings.Contains(err.Error(), words) {
			h.t.Errorf("%s = %v, want it to say %q", what, err, words)
		}
	}
	if h.adapter.deleteCalls.Load() != 0 {
		h.t.Error("the sandbox was deleted")
	}
}

func TestSandboxesOfAnotherBoatLoginStay(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 2)
	h.signIn("bob")
	h.look()
	h.wantOtherLogin("sign in as ann")
	h.look()
	if got := h.state(); got != sandbox.StateRunning {
		t.Fatalf("state = %q after another login signed in", got)
	}
	h.wantKept(th.ID, 2)

	h.signIn(boatMaker)
	h.look()
	p := protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID}
	if _, err := h.cli.SandboxStop(h.ctx, p); err != nil {
		t.Error(err)
	}
	if _, err := h.cli.SandboxStart(h.ctx, p); err != nil {
		t.Error(err)
	}
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"); err != nil {
		t.Error(err)
	}
	if n := h.adapter.deleteCalls.Load(); n != 1 {
		t.Errorf("deleted %d times", n)
	}
	if account, _, err := h.hub.Store().SandboxLogin(h.ctx, h.sbID); account != "" || err != nil {
		t.Errorf("the login of a deleted sandbox is still on record: %q, %v", account, err)
	}
}

func TestNotFoundCountsOnlyForTheMakersLogin(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	h.adapter.vanish(h.sbID)
	h.signIn("bob")
	h.look()
	if got := h.state(); got != sandbox.StateRunning {
		t.Fatalf("state = %q, but bob can't know", got)
	}
	h.signIn("ann-with-a-new-token")
	h.boat.offline.Store(true)
	h.look()
	if got := h.state(); got != sandbox.StateRunning {
		t.Fatalf("state = %q, but nobody knows who is signed in", got)
	}
	h.boat.offline.Store(false)
	h.signIn(boatMaker)
	h.look()
	if got := h.state(); got != sandbox.StateDeleted {
		t.Fatalf("state = %q, want deleted", got)
	}
}

func TestOldSandboxesGetTheLoginThatSeesThem(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	login := func() string {
		t.Helper()
		account, _, err := h.hub.Store().SandboxLogin(h.ctx, h.sbID)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	if got := login(); got != "id-ann" {
		t.Fatalf("a new sandbox has the login %q", got)
	}
	if err := h.hub.Store().DeleteSetting(h.ctx, "sandbox.login."+h.sbID); err != nil {
		t.Fatal(err)
	}
	h.signIn("bob")
	h.look()
	h.wantOtherLogin("Sign in with the one that made it")
	if got := h.state(); got != sandbox.StateRunning || login() != "" {
		t.Fatalf("state %q, login %q after a login that can't see it", got, login())
	}
	for _, access := range []string{"view", "use"} {
		h.boat.shared.Store(access)
		h.look()
		if got := login(); got != "" {
			t.Fatalf("login = %q, of one that ann lets %s it", got, access)
		}
	}
	h.signIn(boatMaker)
	h.hub.ReapIdleSandboxesOnceForTest(h.ctx, time.Now())
	if got := login(); got != "id-ann" {
		t.Fatalf("login = %q, want ann's", got)
	}
}

func TestSharedBoatSandboxesWorkForOtherLogins(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	h.signIn("bob")
	h.boat.shared.Store("view")
	h.look()
	h.wantOtherLogin("sign in as ann")

	h.boat.shared.Store("use")
	h.look()
	for what, err := range h.lifecycle() {
		if (what == "delete") != (err != nil) {
			t.Errorf("%s = %v", what, err)
		}
	}
	if account, _, _ := h.hub.Store().SandboxLogin(h.ctx, h.sbID); account != "id-ann" {
		t.Errorf("login = %q, want ann's", account)
	}
	if err := h.hub.Store().DeleteSetting(h.ctx, "sandbox.login."+h.sbID); err != nil {
		t.Fatal(err)
	}
	h.lifecycle() // The answers to these don't say whose it is.
	if account, _, _ := h.hub.Store().SandboxLogin(h.ctx, h.sbID); account != "" {
		t.Errorf("login = %q, of one that only uses it", account)
	}
	if err := h.hub.Store().SetSandboxLogin(h.ctx, h.sbID, "id-ann", "ann"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.hub.Store().GetHost(h.ctx, h.hostID); err != nil {
		t.Errorf("the sandbox is gone from Nova: %v", err)
	}
	if _, err := h.cli.SandboxStop(h.ctx, protocol.SandboxActionParams{SandboxID: h.sbID}); err != nil {
		t.Fatal(err)
	}
	h.boat.unshare.Store(true)
	if _, err := h.cli.HostConnect(h.ctx, h.hostID); err == nil || !strings.Contains(err.Error(), "sign in as ann") {
		t.Errorf("waking a sandbox that is no longer shared = %v", err)
	}
	if got := h.state(); got != sandbox.StateStopped {
		t.Errorf("state = %q, want stopped", got)
	}
	// A login on record that isn't the maker's gives way to the maker's.
	if err := h.hub.Store().SetSandboxLogin(h.ctx, h.sbID, "id-bob", "bob"); err != nil {
		t.Fatal(err)
	}
	h.signIn(boatMaker)
	if _, err := h.reg.Get(h.ctx, protocol.SandboxProviderBoat, h.sbID); err != nil {
		t.Fatal(err)
	}
	if account, _, _ := h.hub.Store().SandboxLogin(h.ctx, h.sbID); account != "id-ann" {
		t.Errorf("login = %q, want ann's again", account)
	}
}

// remove takes the sandbox out of Nova as the app does.
func (h *loginHub) remove() error {
	return h.cli.Call(h.ctx, protocol.MethodHostRemove, protocol.HostRemoveParams{ID: h.hostID, KeepChats: true}, nil)
}

func (h *loginHub) preview() protocol.SandboxDeletePreview {
	h.t.Helper()
	p, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID, HostID: h.hostID})
	if err != nil {
		h.t.Fatal(err)
	}
	return *p
}

func (h *loginHub) wantRemoved() {
	h.t.Helper()
	if _, err := h.hub.Store().GetHost(h.ctx, h.hostID); err == nil {
		h.t.Error("the machine is still in Nova")
	}
	if _, err := h.hub.Store().GetSandbox(h.ctx, h.sbID); err == nil {
		h.t.Error("the sandbox is still in Nova")
	}
	if n := h.adapter.deleteCalls.Load(); n != 0 {
		h.t.Errorf("the provider was asked to delete it %d times", n)
	}
}

func TestRemoveOldSandboxThatBoatNoLongerHas(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 3)
	if h.preview().OnlyRemove { // This also copies the chat.
		t.Fatal("ann can delete her own sandbox")
	}
	project, err := h.cli.ProjectCreate(h.ctx, protocol.ProjectCreateParams{HostID: h.hostID, Name: "Repo", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	captain, err := h.cli.CaptainCreate(h.ctx, protocol.CaptainCreateParams{HostID: h.hostID, ProjectID: project.ID, Title: "Atlas"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.hub.Store().DeleteSetting(h.ctx, "sandbox.login."+h.sbID); err != nil {
		t.Fatal(err)
	}
	h.adapter.vanish(h.sbID)
	if err := h.remove(); err == nil || !strings.Contains(err.Error(), "Atlas") {
		t.Fatalf("removing a machine that a Captain runs on = %v", err)
	}
	_ = h.peer.Shutdown(h.ctx)
	if _, err := h.cli.HostDisconnect(h.ctx, h.hostID); err != nil {
		t.Fatal(err)
	}
	if p := h.preview(); !p.OnlyRemove || p.MadeWith != "" || p.KeptThreads != 2 {
		t.Fatalf("preview = %+v", p)
	}
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	h.wantRemoved()
	h.wantKept(th.ID, 3)
	if _, err := h.cli.ThreadGet(h.ctx, captain.ID); err != nil {
		t.Errorf("the Captain's chat is gone: %v", err)
	}
}

func TestRemovedSandboxOfAnotherLoginStaysAway(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 2)
	if err := h.remove(); err == nil {
		t.Fatal("removed a sandbox that ann can delete")
	}
	h.signIn("bob")
	h.boat.offline.Store(true)
	if err := h.remove(); err == nil {
		t.Fatal("removed a sandbox while nobody knows who is signed in")
	}
	h.boat.offline.Store(false)
	if p := h.preview(); !p.OnlyRemove || p.MadeWith != "ann" {
		t.Fatalf("preview = %+v", p)
	}
	h.say(th.ID, 2, 5) // The hub hasn't seen these when the user confirms.
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	h.wantRemoved()
	h.wantKept(th.ID, 5)

	h.signIn(boatMaker)
	h.look()
	h.wantRemoved()
	h.wantKept(th.ID, 5)
}

func TestRemovalKeepsWhatTheMachineLacks(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	shorter, deleted := h.thread("Shorter", 3), h.thread("Deleted", 2)
	if p := h.preview(); p.KeptThreads != 2 { // This also copies the chats.
		t.Fatalf("preview = %+v", p)
	}
	if _, err := h.peer.Store().WriteTx(h.ctx, []sqlite.Statement{{SQL: `DELETE FROM messages WHERE thread_id = ? AND text = 'message 1'`, Args: []any{shorter.ID}}}); err != nil {
		t.Fatal(err)
	}
	if err := h.peer.Store().DeleteThread(h.ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	h.signIn("bob")
	if p := h.preview(); !p.OnlyRemove || p.Copy != protocol.SandboxCopyCurrent || p.KeptThreads != 2 {
		t.Fatalf("preview = %+v", p)
	}
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	h.wantRemoved()
	h.wantKept(shorter.ID, 3)
	h.wantKept(deleted.ID, 2)
}

func TestSandboxGoneForItsMakerIsOnlyRemoved(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 2)
	h.preview()
	h.adapter.vanish(h.sbID)
	if p := h.preview(); !p.OnlyRemove || p.Copy != protocol.SandboxCopyGone || p.KeptThreads != 1 {
		t.Fatalf("preview = %+v", p)
	}
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	h.wantRemoved()
	h.wantKept(th.ID, 2)
}

func TestRemovalSeesACaptainThatStartsMeanwhile(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	project, err := h.cli.ProjectCreate(h.ctx, protocol.ProjectCreateParams{HostID: h.hostID, Name: "Repo", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	h.signIn("bob")
	started := false
	start := func() {
		_, err := h.cli.CaptainCreate(h.ctx, protocol.CaptainCreateParams{HostID: h.hostID, ProjectID: project.ID, Title: "Atlas"})
		if started = err == nil; err != nil {
			t.Errorf("CaptainCreate: %v", err)
		}
	}
	h.boat.asked.Store(&start) // The first check for Captains is over by then.
	if err := h.remove(); !started || err == nil || !strings.Contains(err.Error(), "Atlas") {
		t.Fatalf("started = %v, remove = %v", started, err)
	}
	if _, err := h.hub.Store().GetHost(h.ctx, h.hostID); err != nil {
		t.Error(err)
	}
}

func TestSandboxThatComesBackIsCopiedAgain(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 2)
	h.preview()
	h.signIn("bob")
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.HostForgetDeleted(h.ctx, h.hostID); err != nil {
		t.Fatal(err)
	}
	h.signIn(boatMaker)
	h.look()
	if err := h.hub.Store().UpsertRemoteThreadReplicaMeta(h.ctx, h.hostID, th); err != nil {
		t.Fatal(err)
	}
	if kept, err := h.hub.Store().ListRemoteThreadReplicas(h.ctx, h.hostID); err != nil || len(kept) != 1 {
		t.Fatalf("copies = %+v, %v", kept, err)
	}
}

func TestSandboxThatVanishesWhileItIsDeleted(t *testing.T) {
	t.Parallel()
	for _, during := range []string{"preview", "delete"} {
		t.Run(during, func(t *testing.T) {
			t.Parallel()
			h := newLoginHub(t)
			th := h.thread("Chat", 2)
			h.preview()
			_ = h.peer.Shutdown(h.ctx)
			if during == "preview" {
				// The checks before the copy still see it.
				third := func() { h.adapter.vanish(h.sbID) }
				second := func() { h.boat.asked.Store(&third) }
				first := func() { h.boat.asked.Store(&second) }
				h.boat.asked.Store(&first)
				if p := h.preview(); !p.OnlyRemove || p.Copy != protocol.SandboxCopyGone || p.KeptThreads != 1 {
					t.Fatalf("preview = %+v", p)
				}
				if err := h.remove(); err != nil {
					t.Fatal(err)
				}
			} else {
				h.adapter.vanish(h.sbID)
				if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"); err != nil {
					t.Fatal(err)
				}
			}
			h.wantRemoved()
			h.wantKept(th.ID, 2)
		})
	}
}

func TestPreviewDropsNothing(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 3)
	h.preview()
	if _, err := h.peer.Store().WriteTx(h.ctx, []sqlite.Statement{{SQL: `DELETE FROM messages WHERE thread_id = ? AND text = 'message 1'`, Args: []any{th.ID}}}); err != nil {
		t.Fatal(err)
	}
	if p := h.preview(); p.OnlyRemove {
		t.Fatalf("preview = %+v", p)
	}
	h.adapter.vanish(h.sbID)
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	h.wantKept(th.ID, 3)
}

// Each of these has read the sandbox, or heard of it, before it is deleted, and
// writes what it knows after that.
func TestDeletedSandboxStaysGone(t *testing.T) {
	t.Parallel()
	refresh := func(h *loginHub) {
		if _, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat, Refresh: true}); err != nil {
			h.t.Error(err)
		}
	}
	target := func(h *loginHub) protocol.SandboxActionParams {
		return protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID, HostID: h.hostID}
	}
	for name, act := range map[string]func(h *loginHub, during func()){
		"refresh": func(h *loginHub, during func()) { h.boat.listed.Store(&during); refresh(h) },
		"preview": func(h *loginHub, during func()) {
			h.boat.asked.Store(&during)
			_, _ = h.cli.SandboxDeletePreview(h.ctx, target(h))
		},
		"start": func(h *loginHub, during func()) {
			h.boat.changed.Store(&during)
			if _, err := h.cli.SandboxStart(h.ctx, target(h)); err == nil {
				h.t.Error("started a deleted sandbox")
			}
		},
		"stop": func(h *loginHub, during func()) {
			h.boat.changed.Store(&during)
			_, _ = h.cli.SandboxStop(h.ctx, target(h))
		},
		"idle check": func(h *loginHub, during func()) {
			_ = h.peer.Shutdown(h.ctx)
			h.boat.asked.Store(&during)
			h.hub.ReapIdleSandboxesOnceForTest(h.ctx, time.Now())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newLoginHub(t)
			deleted := false
			act(h, func() {
				deleted = true
				if name == "start" || name == "stop" || name == "idle check" {
					// These hold the lifecycle lock. Simulate deletion outside
					// Nova, as a delete by the hub now waits for them.
					h.adapter.vanish(h.sbID)
					if err := h.hub.Store().DeleteSandbox(h.ctx, protocol.Host{ID: h.hostID, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID}}); err != nil {
						t.Error(err)
					}
				} else if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"); err != nil {
					t.Error(err)
				}
			})
			if !deleted {
				t.Fatal("it wasn't deleted meanwhile")
			}
			if sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID); err == nil {
				t.Errorf("the sandbox is back: %+v", sb)
			}
			if host, err := h.hub.Store().GetHost(h.ctx, h.hostID); err == nil {
				t.Errorf("its host is back: %+v", host)
			}
			if list, err := h.cli.HostList(h.ctx, protocol.HostListParams{}); err != nil || len(list.Deleted) != 0 {
				t.Errorf("it had no chats, but is kept as deleted: %+v, %v", list.Deleted, err)
			}
		})
	}
}

// A sandbox can be listed while Nova still sets it up, and go when that fails.
func TestFailedSandboxStaysGoneAfterAnOlderList(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	made, err := h.boat.Create(h.ctx, map[string]string{}, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "green-box"})
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() error {
		_, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat, Refresh: true})
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.hub.Store().GetSandbox(h.ctx, made.ID)
		return err
	}
	cleanUp := func() {
		_ = h.hub.Store().DeleteSandbox(h.ctx, protocol.Host{ID: "sbx_boat_" + made.ID, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: made.ID}})
	}
	h.boat.listed.Store(&cleanUp)
	if err := refresh(); err == nil {
		t.Error("the sandbox is back")
	}
	if err := refresh(); err != nil {
		t.Errorf("a later list doesn't bring a sandbox that exists: %v", err)
	}
}

// Two requests delete the same sandbox. The one that comes last finds nothing,
// and must not list it again as one that could not be deleted.
func TestSecondDeleteDoesNotBringASandboxBack(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	h.preview()
	_ = h.peer.Shutdown(h.ctx) // So that the copy asks whether it still exists.
	if _, err := h.boat.mockSandboxAdapter.Stop(h.ctx, nil, h.sbID); err != nil {
		t.Fatal(err)
	}
	agreed := h.preview().AgreeID()
	remove := func() error {
		_, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: agreed})
		return err
	}
	done := false
	other := func() {
		done = true
		if err := remove(); err != nil {
			t.Error(err)
		}
	}
	h.boat.asked.Store(&other)
	_ = remove()
	if !done {
		t.Fatal("the other request didn't run meanwhile")
	}
	if sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID); err == nil {
		t.Errorf("the sandbox is back: %+v", sb)
	}
	if host, err := h.hub.Store().GetHost(h.ctx, h.hostID); err == nil {
		t.Errorf("its host is back: %+v", host)
	}
}

// The provider's news that a sandbox is gone can come while, or after, it is
// deleted here. One without chats leaves nothing behind, whichever is first.
func TestLateNewsKeepsNoRemovedMachine(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	st := h.hub.Store()
	for i := range 60 {
		id := fmt.Sprintf("late%d", i)
		host, err := st.UpsertHost(h.ctx, protocol.Host{ID: "host_" + id, Name: id, Kind: protocol.HostKindSandbox,
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: id}})
		if err != nil {
			t.Fatal(err)
		}
		var news sync.WaitGroup
		if i > 0 { // The first time, the news is late for sure.
			news.Go(func() { h.hub.NoteSandboxGone(h.ctx, host) })
		}
		if err := h.hub.DropSandbox(h.ctx, host); err != nil {
			t.Fatal(err)
		}
		news.Wait()
		if i == 0 {
			h.hub.NoteSandboxGone(h.ctx, host)
		}
		left, err := st.ListDeletedMachines(h.ctx)
		if err != nil || len(left) != 0 || h.hub.DeletedName(host.ID) != "" {
			t.Fatalf("round %d: the removed machine is back: %+v, known %q, %v", i, left, h.hub.DeletedName(host.ID), err)
		}
	}
}

// Late news is about the machine it was asked for, not about another one that
// has the sandbox by now. Of two about the same machine, the first counts.
func TestNewsIsAboutOneMachine(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	host, err := h.hub.Store().GetHost(h.ctx, h.hostID)
	if err != nil {
		t.Fatal(err)
	}
	before := host
	before.ID = "earlier"
	h.hub.NoteSandboxGone(h.ctx, before)
	if now, err := h.hub.Store().GetHost(h.ctx, h.hostID); err != nil || now.Sandbox.SandboxState != host.Sandbox.SandboxState || now.Status != host.Status {
		t.Fatalf("the host that has the sandbox changed: %+v, %v", now, err)
	}
	if got := h.state(); got != sandbox.StateRunning || h.hub.DeletedName("earlier")+h.hub.DeletedName(h.hostID) != "" {
		t.Fatalf("its sandbox is %q, deleted: %q, %q", got, h.hub.DeletedName("earlier"), h.hub.DeletedName(h.hostID))
	}

	replaced := host
	replaced.Sandbox = &protocol.HostSandboxMeta{ProviderID: host.Sandbox.ProviderID, SandboxID: "earlier", CachedThreads: []protocol.Thread{{ID: "old", Title: "Old"}}}
	h.hub.NoteSandboxGone(h.ctx, replaced)
	if copies, err := h.hub.Store().ListRemoteThreadReplicas(h.ctx, h.hostID); err != nil || len(copies) != 0 {
		t.Errorf("the host has chats of the one before it: %+v, %v", copies, err)
	}

	h.hub.NoteSandboxGone(h.ctx, host)
	host.Name = "second"
	h.hub.NoteSandboxGone(h.ctx, host)
	if got := h.hub.DeletedName(h.hostID); got != "blue-box" {
		t.Errorf("deleted machine = %q", got)
	}
	if got := h.state(); got != sandbox.StateDeleted {
		t.Errorf("state = %q", got)
	}

	if err := h.hub.Store().UpsertRemoteThreadReplicaMeta(h.ctx, h.hostID, protocol.Thread{ID: "late"}); err != nil {
		t.Fatal(err)
	}
	if kept, err := h.hub.Store().ListRemoteThreadReplicas(h.ctx, h.hostID); err != nil || len(kept) != 0 {
		t.Errorf("a late copy was kept: %+v, %v", kept, err)
	}

	// An interruption after the chats are gone leaves the machine to forget.
	if err := h.hub.Store().DeleteKeptChats(h.ctx, h.hub.Deleted(h.hostID)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.HostForgetDeleted(h.ctx, h.hostID); err != nil || h.hub.DeletedName(h.hostID) != "" {
		t.Errorf("forget again: %v, still deleted: %q", err, h.hub.DeletedName(h.hostID))
	}
}

// Of two requests to forget a machine, the second finds it back, with a chat.
func TestSecondForgetLeavesWhatIsNew(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 2)
	h.preview()
	h.signIn("bob")
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	asked := h.hub.Deleted(h.hostID)
	if _, err := h.cli.HostForgetDeleted(h.ctx, h.hostID); err != nil || asked.HostID == "" {
		t.Fatalf("forget %+v: %v", asked, err)
	}
	h.signIn(boatMaker)
	h.look()
	if err := h.hub.Store().UpsertRemoteThreadReplicaMeta(h.ctx, h.hostID, th); err != nil {
		t.Fatal(err)
	}
	if err := h.hub.ForgetKept(h.ctx, asked); err != nil {
		t.Error(err)
	}
	if copies, err := h.hub.Store().ListRemoteThreadReplicas(h.ctx, h.hostID); err != nil || len(copies) != 1 {
		t.Errorf("copies = %+v, %v", copies, err)
	}
	if got := h.state(); got != sandbox.StateRunning {
		t.Errorf("state = %q", got)
	}
}

// The cleanup of a machine without chats was asked before the next one of the
// same host was deleted, whose chats stay.
func TestCleanupLeavesTheChatsOfTheNextMachine(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 2)
	h.preview()
	h.signIn("bob")
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	h.hub.DropEmptyDeletedMachine(h.ctx, h.hostID)
	if copies, err := h.hub.Store().ListRemoteThreadReplicas(h.ctx, h.hostID); err != nil || len(copies) != 1 || copies[0].ID != th.ID {
		t.Errorf("copies = %+v, %v", copies, err)
	}
	if h.hub.Deleted(h.hostID).HostID == "" {
		t.Error("the machine isn't listed any more")
	}
}

// A fork of a sandbox has the same threads. Forgetting the sandbox leaves what
// the hub has of the fork.
func TestForgetLeavesTheThreadsOfAFork(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 2)
	h.preview()
	h.signIn("bob")
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	st := h.hub.Store()
	fork, err := st.UpsertHost(h.ctx, protocol.Host{ID: "fork", Name: "fork", Kind: protocol.HostKindMachine})
	if err != nil {
		t.Fatal(err)
	}
	h.moveRecord(th.ID, fork.ID)
	if err := st.UpsertRemoteThreadReplicaMeta(h.ctx, fork.ID, th); err != nil {
		t.Fatal(err)
	}
	h.hub.RememberRemoteThread(th.ID, fork.ID)
	if err := st.AddWaitingMessage(h.ctx, store.WaitingMessage{HostID: fork.ID, Params: protocol.MessageSendParams{ThreadID: th.ID, Text: "hi", CommandID: "waits"}, Shown: protocol.QueuedMessage{ID: "waits", ThreadID: th.ID}}); err != nil {
		t.Fatal(err)
	}
	told := h.threadHints(th.ID)
	if err := h.hub.ForgetThreadOf(h.ctx, h.hostID, th.ID); err != nil {
		t.Fatal(err)
	}
	h.reportDeleted(h.hostID, th.ID)
	told("update "+fork.ID, "update "+fork.ID)
	if copies, err := st.ListRemoteThreadReplicas(h.ctx, fork.ID); err != nil || len(copies) != 1 {
		t.Errorf("copies = %+v, %v", copies, err)
	}
	if got := h.hub.RemoteThreadHost(th.ID); got != fork.ID {
		t.Errorf("the thread is on %q", got)
	}
	if left, err := st.WaitingMessages(h.ctx, th.ID); err != nil || len(left) != 1 {
		t.Errorf("waiting = %+v, %v", left, err)
	}
}

// moveRecord has another machine take over a thread. A mere claim doesn't.
func (h *loginHub) moveRecord(threadID, hostID string) {
	h.t.Helper()
	if _, err := h.hub.Store().WriteTx(h.ctx, []sqlite.Statement{{SQL: `UPDATE remote_threads_replica SET host_id = ? WHERE thread_id = ?`, Args: []any{hostID, threadID}}}); err != nil {
		h.t.Fatal(err)
	}
}

// threadHints listens to what the clients are told of a thread. The function it
// returns compares that, and checks that a delete of another one is told as such.
func (h *loginHub) threadHints(id string) func(want ...string) {
	h.t.Helper()
	events, err := h.cli.SubscribeEvents(h.ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = events.Cancel() })
	// The next RPC on this connection waits for the stream's high-water mark.
	if _, err := h.cli.DaemonInfo(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	return func(want ...string) {
		h.t.Helper()
		if err := h.hub.ForgetThreadOf(h.ctx, h.hostID, "only-here"); err != nil {
			h.t.Fatal(err)
		}
		var told []string
		for {
			var ev protocol.RealtimeEvent
			if ok, err := events.NextContext(h.ctx, &ev); !ok {
				h.t.Fatalf("told %q, then %v", told, err)
			}
			if ev.Hint == nil || ev.Hint.Table != protocol.TableThreads {
				continue
			}
			if ev.Hint.EntityID == "only-here" && ev.Hint.Op == protocol.HintDelete {
				break
			}
			if ev.Hint.EntityID == id {
				told = append(told, string(ev.Hint.Op)+" "+ev.Hint.Scopes.HostID)
			}
		}
		if !slices.Equal(told, want) {
			h.t.Errorf("the clients were told %q, want %q", told, want)
		}
	}
}

// reportDeleted is the news from a machine that a thread was deleted there.
func (h *loginHub) reportDeleted(hostID, id string) {
	h.hub.PublishRemoteHint(protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: id,
		Scopes: protocol.HintScopes{HostID: hostID, ThreadID: id}, Timestamp: time.Now()}) // Two that are the same count as one.
}

// The hub's own row of a subagent names the machine it was started on, also when
// a fork has it and that machine deletes it. The row and its parent stay.
func TestDeletedSubagentStaysOnTheFork(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	st := h.hub.Store()
	parent, err := st.CreateThread(h.ctx, protocol.ThreadCreateParams{Title: "Parent"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.CreateSubagentDraft(h.ctx, protocol.ThreadCreateParams{ParentThreadID: parent.ID, InitialPrompt: "work", HostID: h.hostID})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	child.Subagent.Status = protocol.SubagentStatusDone
	if _, err := st.SyncPeerSubagent(h.ctx, child, store.SubagentState{StartedAt: &now, RestState: protocol.SubagentStatusDone}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertHost(h.ctx, protocol.Host{ID: "fork", Name: "fork", Kind: protocol.HostKindMachine}); err != nil {
		t.Fatal(err)
	}
	told := h.threadHints(child.ID)
	h.reportDeleted(h.hostID, child.ID)
	h.hub.RememberRemoteThread(child.ID, "fork")
	h.reportDeleted(h.hostID, child.ID)
	told("delete "+h.hostID, "update fork")
	if got, err := st.GetThread(h.ctx, child.ID); err != nil || got.HostID != h.hostID {
		t.Errorf("the hub's own row: %+v, %v", got, err)
	}
}

// A list that was on its way when a machine deleted a thread can name that machine
// again. The copy of the fork is still found.
func TestLateListDoesNotHideTheFork(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	if _, err := h.hub.Store().UpsertHost(h.ctx, protocol.Host{ID: "fork", Name: "fork", Kind: protocol.HostKindMachine}); err != nil {
		t.Fatal(err)
	}
	th := protocol.Thread{ID: "both", Title: "Chat"}
	h.hub.RememberThread(th, h.hostID)
	copyOn := func(host string) {
		t.Helper()
		h.moveRecord(th.ID, host)
		if err := h.hub.Store().UpsertRemoteThreadReplicaMeta(h.ctx, host, th); err != nil {
			t.Fatal(err)
		}
	}
	event := protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: th.ID, Scopes: protocol.HintScopes{HostID: h.hostID}}
	copyOn("fork")
	if got := h.hub.ThreadGone(h.ctx, event); got.Op != protocol.HintUpdate || got.Scopes.HostID != "fork" {
		t.Errorf("with a copy of the fork: %+v", got)
	}
	copyOn(h.hostID)
	if got := h.hub.ThreadGone(h.ctx, event); got.Op != protocol.HintDelete || got.Scopes.HostID != h.hostID {
		t.Errorf("with only its own copy: %+v", got)
	}
}

// Forgetting a machine must not take the file that a fork is just saving. A copy
// from before paths had the machine in them is still read, and replaced.
func TestVisualCopiesHaveAFilePerMachine(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	st := h.hub.Store()
	data := []byte("<p>hi</p>")
	a := protocol.VisualArtifact{ID: "vis_a", ThreadID: "th", Kind: protocol.VisualKindHTML, Version: 1, ContentType: "text/html",
		Bytes: len(data), SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), CreatedAt: time.Now(), UpdatedAt: time.Now()}
	saved := func(host string) store.RemoteVisualRecord {
		t.Helper()
		if err := h.hub.SaveVisualCopy(h.ctx, host, a, data); err != nil {
			t.Fatal(err)
		}
		rec, err := st.GetRemoteVisual(h.ctx, a.ID)
		if err != nil || rec.HostID != host {
			t.Fatalf("copy = %+v, %v", rec, err)
		}
		if _, err := os.Stat(rec.StoragePath); err != nil {
			t.Fatal(err)
		}
		return *rec
	}
	first := saved("original")
	fork := saved("fork")
	if first.StoragePath == fork.StoragePath {
		t.Errorf("both machines save to %s", fork.StoragePath)
	}
	if again := saved("fork"); again.StoragePath != fork.StoragePath {
		t.Errorf("the same copy moved from %s to %s", fork.StoragePath, again.StoragePath)
	}

	old := fork
	old.StoragePath = filepath.Join(filepath.Dir(fork.StoragePath), fmt.Sprintf("%s.%.16s.copy", a.ID, a.SHA256))
	if err := os.Rename(fork.StoragePath, old.StoragePath); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveRemoteVisual(h.ctx, old); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(h.ctx, http.MethodGet, h.hub.URL()+"/api/visuals/"+a.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Nova-Token", h.hub.Tokens().Full)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(got), "hi") {
		t.Errorf("the old copy: %s, %q", res.Status, got)
	}
	saved("fork")
	if _, err := os.Stat(old.StoragePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old file stays: %v", err)
	}
}

// host.add accepts a sandbox, but makes only its host.
func TestSandboxWithOnlyAHostStopsAndStarts(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	p := protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID, HostID: h.hostID}
	forget := func() {
		if _, err := h.hub.Store().WriteTx(h.ctx, []sqlite.Statement{{SQL: `DELETE FROM sandbox_instances WHERE id = ?`, Args: []any{h.sbID}}}); err != nil {
			t.Fatal(err)
		}
	}
	forget()
	if _, err := h.cli.SandboxStop(h.ctx, p); err != nil {
		t.Errorf("stop: %v", err)
	}
	if got := h.state(); got != sandbox.StateStopped {
		t.Errorf("state = %q after the stop", got)
	}
	forget()
	if _, err := h.cli.HostConnect(h.ctx, h.hostID); err != nil {
		t.Errorf("wake: %v", err)
	}
	if got := h.state(); got != sandbox.StateRunning {
		t.Errorf("state = %q after the wake", got)
	}
}

// The user can register another sandbox under the host ID of one whose chats
// are kept. Forgetting those chats has nothing to do with it.
func TestForgettingChatsLeavesTheNextMachineAlone(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	h.thread("Chat", 2)
	h.preview()
	h.signIn("bob")
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	next := protocol.Host{ID: h.hostID, Name: "next", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "next"}}
	store := h.hub.Store()
	if _, err := store.UpsertHost(h.ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertSandbox(h.ctx, protocol.SandboxInstance{ID: "next", ProviderID: protocol.SandboxProviderBoat, HostID: h.hostID, Name: "next"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSandboxLogin(h.ctx, "next", "id-bob", "bob"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.HostForgetDeleted(h.ctx, h.hostID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetHost(h.ctx, h.hostID); err != nil {
		t.Errorf("the next machine: %v", err)
	}
	if _, err := store.GetSandbox(h.ctx, "next"); err != nil {
		t.Errorf("its sandbox: %v", err)
	}
	if account, _, err := store.SandboxLogin(h.ctx, "next"); account != "id-bob" || err != nil {
		t.Errorf("its login = %q, %v", account, err)
	}
	if list, err := h.cli.HostList(h.ctx, protocol.HostListParams{}); err != nil || len(list.Deleted) != 0 {
		t.Errorf("still kept: %+v, %v", list.Deleted, err)
	}
}

// With two hosts of one sandbox, the host that is asked for is the one that goes.
func TestDeleteTakesTheHostThatWasNamed(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	first := h.hostID
	h.hostID = "second"
	twin := protocol.Host{ID: h.hostID, Name: "second", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID}}
	if _, err := h.hub.Store().UpsertHost(h.ctx, twin); err != nil {
		t.Fatal(err)
	}
	preview := h.preview()
	if !preview.WorkingUnknown {
		t.Fatalf("the disabled host can't report its work: %+v", preview)
	}
	// The live connection of the first host cannot stand in for the second.
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: preview.AgreeID()}); err == nil || !strings.Contains(err.Error(), "Stop the sandbox first") {
		t.Fatalf("deleted through a disabled alias: %v", err)
	}
	if _, err := h.boat.mockSandboxAdapter.Stop(h.ctx, nil, h.sbID); err != nil {
		t.Fatal(err)
	}
	preview = h.preview()
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, SandboxID: h.sbID, ProviderID: protocol.SandboxProviderBoat, Agreed: preview.AgreeID()}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.hub.Store().GetHost(h.ctx, "second"); err == nil {
		t.Error("the host that was named is still there")
	}
	if _, err := h.hub.Store().GetHost(h.ctx, first); err != nil {
		t.Errorf("the other host: %v", err)
	}
}

// newAlias adds a second host of the sandbox and makes it the one to ask for.
// It returns the first, which the sandbox's record names.
func (h *loginHub) newAlias() string {
	h.t.Helper()
	first := h.hostID
	h.hostID = "second"
	if _, err := h.hub.Store().UpsertHost(h.ctx, protocol.Host{
		ID: h.hostID, Name: "second", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportSandbox, Enabled: true,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID, SandboxState: sandbox.StateRunning},
	}); err != nil {
		h.t.Fatal(err)
	}
	return first
}

func (h *loginHub) wantRecordOn(hostID string) {
	h.t.Helper()
	sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID)
	if err != nil || sb.HostID != hostID {
		h.t.Errorf("the record is on the host %q, %v, want %q", sb.HostID, err, hostID)
	}
}

func TestDeleteOfARemovedHostTakesNoOther(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	first := h.newAlias()
	if err := h.hub.Store().DeleteHost(h.ctx, "second"); err != nil {
		t.Fatal(err)
	}
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"); err == nil || !strings.Contains(err.Error(), "another machine") {
		t.Errorf("deleting a host that is gone = %v", err)
	}
	if n := h.adapter.deleteCalls.Load(); n != 0 {
		t.Errorf("the provider was asked to delete the sandbox %d times", n)
	}
	if _, err := h.hub.Store().GetHost(h.ctx, first); err != nil {
		t.Errorf("the other host: %v", err)
	}
	h.wantRecordOn(first)
}

func TestStartAndStopKeepToTheNamedHost(t *testing.T) {
	t.Parallel()
	for what, act := range map[string]func(*loginHub, protocol.SandboxActionParams) error{
		"start": func(h *loginHub, p protocol.SandboxActionParams) error {
			_, err := h.cli.SandboxStart(h.ctx, p)
			return err
		},
		"stop": func(h *loginHub, p protocol.SandboxActionParams) error {
			_, err := h.cli.SandboxStop(h.ctx, p)
			return err
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			h := newLoginHub(t)
			h.newAlias()
			if err := act(h, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID, HostID: h.hostID}); err != nil {
				t.Fatal(err)
			}
			h.wantRecordOn("second")
		})
	}
}

// Older hubs made records without a host.
func TestRecordWithoutAHost(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	first := h.newAlias()
	if _, err := h.hub.Store().WriteTx(h.ctx, []sqlite.Statement{{SQL: `UPDATE sandbox_instances SET host_id = ''`}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first, "second"} {
		h.hostID = id
		if p := h.preview(); p.HostID != id {
			t.Errorf("asked about %q, got %q", id, p.HostID)
		}
	}
	if err := h.hub.Store().DeleteHost(h.ctx, first); err != nil {
		t.Fatal(err)
	}
	h.hostID = first // The ID that Nova itself gives the host of this sandbox.
	if p := h.preview(); p.HostID != first {
		t.Errorf("asked about the usual host, got %q", p.HostID)
	}
	h.hostID = "unknown"
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"); err == nil || h.adapter.deleteCalls.Load() != 0 {
		t.Errorf("deleted it for a host that nobody knows: %v", err)
	}
}

// Another sandbox can be registered under the ID that Nova would give the host
// of an old one.
func TestStartOfAnOldRecordLeavesTheMachineWithItsHostID(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	db := h.hub.Store()
	if _, err := db.WriteTx(h.ctx, []sqlite.Statement{{SQL: `UPDATE sandbox_instances SET host_id = '', state = 'stopped'`}}); err != nil {
		t.Fatal(err)
	}
	host, err := db.GetHost(h.ctx, h.hostID)
	if err != nil {
		t.Fatal(err)
	}
	host.HasToken, host.Sandbox.SandboxID = true, "next"
	if _, err := db.UpsertHost(h.ctx, host); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.SandboxStart(h.ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sbID, HostID: h.hostID}); err == nil || !strings.Contains(err.Error(), "another machine") {
		t.Errorf("start = %v", err)
	}
	if n := h.adapter.startCalls.Load(); n != 0 {
		t.Errorf("started %d sandboxes", n)
	}
	if got, err := db.GetHost(h.ctx, h.hostID); err != nil || got.Sandbox == nil || got.Sandbox.SandboxID != "next" {
		t.Errorf("the other machine = %+v, %v", got.Sandbox, err)
	}
}

// removeWith deletes a thread with every agreement that there is, but only a
// removal for the sandbox.
func (h *loginHub) removeWith(threadID, sandboxID string) error {
	_, err := h.cli.ThreadDeleteWith(h.ctx, protocol.ThreadDeleteParams{ID: threadID, DeleteSandbox: true, AllowHistoryLoss: true, RemoveSandboxes: []string{sandboxID}})
	return err
}

// The last Captain on a sandbox of another login goes only once the user knows
// that Nova can't delete the sandbox, and the sandbox leaves Nova with it (CAP-151).
func TestDeleteLastCaptainOnSandboxOfAnotherLogin(t *testing.T) {
	t.Parallel()
	for name, connected := range map[string]bool{"connected": true, "out of reach": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newLoginHub(t)
			old := h.thread("Old chat", 3)
			if _, err := h.cli.ThreadArchive(h.ctx, protocol.ThreadToggleParams{ID: old.ID, Value: true}); err != nil {
				t.Fatal(err)
			}
			project, err := h.cli.ProjectCreate(h.ctx, protocol.ProjectCreateParams{HostID: h.hostID, Name: "Repo", RootPath: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			captain, err := h.cli.CaptainCreate(h.ctx, protocol.CaptainCreateParams{HostID: h.hostID, ProjectID: project.ID, Title: "Atlas"})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.delete(protocol.MethodThreadDelete, captain.ID); err == nil { // This also copies the chats.
				t.Fatal("the sandbox went without a question")
			}
			if !connected {
				_ = h.peer.Shutdown(h.ctx)
				if _, err := h.cli.HostDisconnect(h.ctx, h.hostID); err != nil {
					t.Fatal(err)
				}
			}
			h.signIn("bob")
			err = h.delete(protocol.MethodThreadDelete, captain.ID)
			h.wantRefused(err, "Nothing was deleted", "sign in as ann first", "keeps running and may cost money")
			if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || !ask[0].OnlyRemove || ask[0].MadeWith != "ann" || ask[0].KeptThreads != 1 {
				t.Fatalf("asked about %+v", ask)
			}
			// An older app agrees to a deletion, which can't be. It must not ask again.
			err = h.delete(protocol.MethodThreadDelete, captain.ID, "deleteSandbox", "allowHistoryLoss")
			h.wantRefused(err, "Nothing was deleted", "can't delete this sandbox")
			if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 0 {
				t.Fatalf("asked again about %+v", ask)
			}
			err = h.removeWith(captain.ID, "another")
			if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || !ask[0].OnlyRemove {
				t.Fatalf("agreed to the removal of another sandbox: %v", err)
			}
			if connected {
				h.boat.shared.Store("view") // Bob sees it now, but can't delete it.
				err = h.delete(protocol.MethodThreadDelete, captain.ID)
				if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || !ask[0].OnlyRemove {
					t.Fatalf("shared to view: %v", err)
				}
				if _, err := h.peer.Store().GetThread(h.ctx, captain.ID); err != nil {
					t.Fatalf("the Captain was deleted before the user agreed: %v", err)
				}
				// Once the maker is back, Nova can delete it, and has to ask for that.
				h.boat.shared.Store("")
				h.signIn(boatMaker)
				err = h.removeWith(captain.ID, h.sbID)
				if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || ask[0].OnlyRemove {
					t.Fatalf("with the maker's login: %v", err)
				}
				// Bob signs in while a deletion that ann confirmed copies the chats.
				bob := func() { h.signIn("bob") }
				h.boat.asked.Store(&bob)
				h.wantRefused(h.delete(protocol.MethodThreadDelete, captain.ID, "deleteSandbox", "allowHistoryLoss"), "Nothing was deleted", "sign in as ann first")
				if _, err := h.peer.Store().GetThread(h.ctx, captain.ID); err != nil {
					t.Fatalf("the Captain was deleted although the sandbox can't be: %v", err)
				}
			}
			if _, err := h.cli.ThreadGet(h.ctx, captain.ID); err != nil && connected {
				t.Fatalf("the Captain is gone: %v", err)
			}

			if err := h.removeWith(captain.ID, h.sbID); err != nil {
				t.Fatal(err)
			}
			h.wantRemoved()
			h.wantGone(captain.ID)
			h.wantKept(old.ID, 3)
			if connected {
				if _, err := h.peer.Store().GetThread(h.ctx, captain.ID); err == nil {
					t.Error("the Captain still runs on the sandbox")
				}
			}
		})
	}
}

// The same holds for a thread of the hub whose subagent is the last on such a sandbox.
func TestDeleteParentOfLastSubagentOnSandboxOfAnotherLogin(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	host, err := h.hub.Store().GetHost(h.ctx, h.hostID)
	if err != nil {
		t.Fatal(err)
	}
	host.Sandbox.Ephemeral = true
	if _, err := h.hub.Store().UpsertHost(h.ctx, host); err != nil {
		t.Fatal(err)
	}
	parent, err := h.cli.ThreadCreate(h.ctx, protocol.ThreadCreateParams{Title: "Parent", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := h.hub.Store().CreateSubagentDraft(h.ctx, protocol.ThreadCreateParams{HostID: h.hostID, ParentThreadID: parent.ID, Title: "Child", InitialPrompt: "Go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.hub.Store().WriteTx(h.ctx, []sqlite.Statement{{SQL: `UPDATE subagent_states SET started_at = 1, rest_state = 'done' WHERE thread_id = ?`, Args: []any{child.ID}}}); err != nil {
		t.Fatal(err)
	}
	h.signIn("bob")
	err = h.delete(protocol.MethodThreadDelete, parent.ID)
	h.wantRefused(err, "Nothing was deleted", "sign in as ann first")
	h.wantRefused(h.delete(protocol.MethodThreadDelete, parent.ID, "deleteSandbox", "allowHistoryLoss"), "Nothing was deleted", "removeSandboxes", h.sbID)
	for _, id := range []string{parent.ID, child.ID} {
		if _, err := h.hub.Store().GetThread(h.ctx, id); err != nil {
			t.Fatalf("a thread was deleted before the user agreed: %v", err)
		}
	}
	if err := h.removeWith(parent.ID, h.sbID); err != nil {
		t.Fatal(err)
	}
	h.wantRemoved()
	h.wantGone(parent.ID)
	h.wantGone(child.ID)
}
