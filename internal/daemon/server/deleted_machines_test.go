package server_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// sandboxHub is a real hub with one sandbox, whose novad is a second real daemon.
type sandboxHub struct {
	t       *testing.T
	ctx     context.Context
	dir     string
	creds   *sandbox.SecretStore
	peer    *server.Server
	adapter *mockSandboxAdapter
	hub     *server.Server
	cli     *client.Client
	hostID  string
	sbID    string
}

// vanish deletes a sandbox behind Nova's back.
func (a *mockSandboxAdapter) vanish(id string) {
	a.mu.Lock()
	delete(a.sandboxes, id)
	a.mu.Unlock()
}

func newSandboxHub(t *testing.T, providerID protocol.SandboxProviderID, ephemeral bool, adapters ...provider.ProviderAdapter) *sandboxHub {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	h := &sandboxHub{t: t, ctx: ctx, dir: t.TempDir(), peer: startTestSandbox(t, adapters...)}
	h.adapter = newMockSandboxAdapter(t, providerID, h.peer)
	h.creds = sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: h.dir, DisableKeychain: true, DisableEnv: true})
	if providerID == protocol.SandboxProviderBoat {
		seedMockBoatOAuth(t, h.creds, "boat_deleted_machines")
	} else if err := h.creds.Set(providerID, map[string]string{sandbox.CredAPIKey: "key_1234"}); err != nil {
		t.Fatal(err)
	}
	h.start()
	created, err := h.cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: providerID, Name: "blue-box", Ephemeral: ephemeral})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v %v", created, err)
	}
	h.hostID, h.sbID = created.Host.ID, created.Sandbox.ID
	return h
}

func (h *sandboxHub) start() {
	h.t.Helper()
	hub, err := server.New(server.Config{
		DataDir: h.dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes: sandbox.NewRegistry(h.creds, h.adapter), SkipSandboxBootstrap: true,
		SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := hub.Start(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	h.hub, h.cli = hub, newConnectedClient(h.t, hub, hub.Tokens().Full, protocol.ScopeFull)
}

func (h *sandboxHub) restart() {
	h.t.Helper()
	_ = h.cli.Close()
	if err := h.hub.Shutdown(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	h.start()
}

// thread makes a thread on the sandbox with n messages the hub has not seen.
func (h *sandboxHub) thread(title string, n int, change ...func(*protocol.ThreadCreateParams)) protocol.Thread {
	h.t.Helper()
	p := protocol.ThreadCreateParams{HostID: h.hostID, Title: title, WorktreeMode: "scratch"}
	for _, c := range change {
		c(&p)
	}
	th, err := h.cli.ThreadCreate(h.ctx, p)
	if err != nil {
		h.t.Fatalf("ThreadCreate %s: %v", title, err)
	}
	h.say(th.ID, 0, n)
	return *th
}

// say stores the messages from..to of a thread on the sandbox.
func (h *sandboxHub) say(threadID string, from, to int) {
	h.t.Helper()
	for i := from; i < to; i++ {
		if _, err := h.peer.Store().CreateMessage(h.ctx, protocol.Message{
			ThreadID: threadID, Role: protocol.RoleUser, Text: fmt.Sprintf("message %d", i), Status: "complete",
		}); err != nil {
			h.t.Fatal(err)
		}
	}
}

// delete calls thread.delete or sandbox.delete the way any client can. It uses
// plain parameters so that the same tests also run on a hub without them.
func (h *sandboxHub) delete(method, id string, confirm ...string) error {
	params := map[string]any{"id": id}
	if method == protocol.MethodSandboxDelete {
		params = map[string]any{"providerId": h.adapter.providerID, "sandboxId": id, "hostId": h.hostID}
	}
	for _, c := range confirm {
		params[c] = true
	}
	return h.cli.Call(h.ctx, method, params, nil)
}

// Agree only to the sandbox losses in a refusal, as the app does.
func agreedThreadDelete(t *testing.T, id string, err error) protocol.ThreadDeleteParams {
	t.Helper()
	ask := protocol.SandboxDeletesToConfirm(err)
	if len(ask) != 1 {
		t.Fatalf("expected one sandbox question, got %v", err)
	}
	return protocol.ThreadDeleteParams{ID: id, Agreed: []string{ask[0].AgreeID()}}
}

func (h *sandboxHub) deleteAsAsked(id string) error {
	h.t.Helper()
	p := agreedThreadDelete(h.t, id, h.delete(protocol.MethodThreadDelete, id))
	_, err := h.cli.ThreadDeleteWith(h.ctx, p)
	return err
}

// wantKept checks that a thread is listed and that all n messages are readable.
func (h *sandboxHub) wantKept(id string, n int) {
	h.t.Helper()
	list, err := h.cli.ThreadList(h.ctx, protocol.ThreadListParams{IncludeArchived: true})
	if err != nil {
		h.t.Fatal(err)
	}
	listed := false
	for _, th := range list.Threads {
		if th.ID == id {
			listed = true
			if th.HostID != h.hostID || th.Status == protocol.ThreadStatusWorking {
				h.t.Errorf("listed thread = host %q, status %q", th.HostID, th.Status)
			}
		}
	}
	if !listed {
		h.t.Errorf("thread %s is no longer in the list", id)
	}
	if th, err := h.cli.ThreadGet(h.ctx, id); err != nil || th.HostID != h.hostID {
		h.t.Errorf("thread.get = %+v, %v", th, err)
	}
	var texts []string
	for before := ""; ; {
		res, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: id, Limit: 150, BeforeID: before})
		if err != nil {
			h.t.Fatalf("message.list of a thread on a deleted machine: %v", err)
		}
		page := make([]string, 0, len(res.Messages))
		for _, m := range res.Messages {
			page = append(page, m.Text)
		}
		texts = append(page, texts...)
		if !res.HasMore || len(res.Messages) == 0 {
			break
		}
		before = res.Messages[0].ID
	}
	if len(texts) != n {
		h.t.Fatalf("%d messages kept, want %d", len(texts), n)
	}
	for i, text := range texts {
		if text != fmt.Sprintf("message %d", i) {
			h.t.Fatalf("message %d is %q", i, text)
		}
	}
}

func (h *sandboxHub) wantGone(id string) {
	h.t.Helper()
	if th, err := h.cli.ThreadGet(h.ctx, id); err == nil {
		h.t.Errorf("thread %q can still be opened after it was deleted", th.Title)
	}
	list, err := h.cli.ThreadList(h.ctx, protocol.ThreadListParams{IncludeArchived: true, IncludeSubagent: true})
	if err != nil {
		h.t.Fatal(err)
	}
	for _, th := range list.Threads {
		if th.ID == id {
			h.t.Errorf("thread %q is still listed after it was deleted", th.Title)
		}
	}
}

func (h *sandboxHub) wantRefused(err error, words ...string) {
	h.t.Helper()
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeConflict {
		h.t.Fatalf("err = %v, want a request to confirm", err)
	}
	for _, w := range words {
		if !strings.Contains(rpcErr.Message, w) {
			h.t.Errorf("%q does not mention %q", rpcErr.Message, w)
		}
	}
	if n := h.adapter.deleteCalls.Load(); n != 0 {
		h.t.Fatalf("the sandbox was deleted %d times without a confirmation", n)
	}
}

func TestDeleteSandboxKeepsItsChats(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	long := h.thread("Long", 3)
	other := h.thread("Other", 2)
	if _, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: long.ID}); err != nil {
		t.Fatal(err)
	}
	// More than one page arrives after the hub last looked.
	h.say(long.ID, 3, 450)

	h.wantRefused(h.delete(protocol.MethodSandboxDelete, h.sbID), "blue-box", "uncommitted and unpushed work", "2 chats stay")
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err != nil {
		t.Fatal(err)
	}
	h.wantKept(long.ID, 450)
	h.wantKept(other.ID, 2)

	_, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: long.ID, Text: "hello?"})
	if err == nil || !strings.Contains(err.Error(), "blue-box") || !strings.Contains(err.Error(), "was deleted") || !strings.Contains(err.Error(), "not sent") {
		t.Errorf("message.send = %v, want it to say that the machine was deleted", err)
	}

	h.restart()
	h.wantKept(long.ID, 450)

	// A thread that the user deletes is really deleted.
	if err := h.delete(protocol.MethodThreadDelete, other.ID); err != nil {
		t.Fatal(err)
	}
	h.wantGone(other.ID)
	h.wantKept(long.ID, 450)
}

func (h *sandboxHub) startWork(id string) {
	h.t.Helper()
	if err := h.peer.Store().UpdateThreadRuntimeState(h.ctx, id, protocol.ThreadStatusWorking, "run_"+id, false); err != nil {
		h.t.Fatal(err)
	}
}

func TestDeleteLastWorkingChat(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	last := h.thread("Last", 1)
	h.startWork(last.ID)
	err := h.delete(protocol.MethodThreadDelete, last.ID)
	h.wantRefused(err, "1 chat is still working and will be stopped")
	if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || ask[0].WorkingThreads != 1 || ask[0].KeptThreads != 0 {
		t.Fatalf("preview = %+v", ask)
	}
	h.wantRefused(h.delete(protocol.MethodThreadDelete, last.ID, "deleteSandbox", "allowHistoryLoss"), "still working")
}

func TestDeleteLastChatWhenWorkStartsAfterPreview(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	last := h.thread("Last", 1)
	err := h.delete(protocol.MethodThreadDelete, last.ID)
	h.wantRefused(err, "blue-box")
	yes := protocol.ThreadDeleteParams{ID: last.ID}
	yes.AgreeTo(protocol.SandboxDeletesToConfirm(err)[0])
	h.startWork(last.ID)
	_, err = h.cli.ThreadDeleteWith(h.ctx, yes)
	h.wantRefused(err, "1 chat is still working and will be stopped")
	if _, err := h.peer.Store().GetThread(h.ctx, last.ID); err != nil {
		t.Fatal("the chat was taken off the sandbox before confirmation", err)
	}
	yes.AgreeTo(protocol.SandboxDeletesToConfirm(err)[0])
	if _, err := h.cli.ThreadDeleteWith(h.ctx, yes); err != nil {
		t.Fatal(err)
	}
}

// changeAfterCopy holds the deletion until the sandbox has changed.
func (h *sandboxHub) changeAfterCopy(method string, params any, change func()) error {
	h.t.Helper()
	unlock, ok := h.hub.TryLockDeleteForTest(h.sbID)
	if !ok {
		h.t.Fatal("delete lock already taken")
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	deleted := make(chan error, 1)
	go func() { deleted <- h.cli.Call(h.ctx, method, params, nil) }()
	eventually(h.t, 10*time.Second, func() bool { return h.hub.WaitingForDelete(h.sbID) > 0 }, "delete didn't reach the lock")
	change()
	unlock()
	return <-deleted
}

// host.remove goes through the same check as sandbox.delete, even when the
// second chat starts after the copy, while the deletion waits for its lock.
func TestDeleteSandboxRechecksAfterWaiting(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	one, two := h.thread("One", 1), h.thread("Two", 1)
	h.startWork(one.ID)
	preview, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || preview.WorkingThreads != 1 {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	p := protocol.HostRemoveParams{ID: h.hostID, DeleteSandbox: true, Agreed: preview.AgreeID()}
	err = h.changeAfterCopy(protocol.MethodHostRemove, p, func() { h.startWork(two.ID) })
	h.wantRefused(err, "2 chats are still working and will be stopped")
	peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	for _, th := range []protocol.Thread{one, two} {
		if _, err := peer.ThreadGet(h.ctx, th.ID); err != nil {
			t.Fatalf("lost chat %q on refusal: %v", th.ID, err)
		}
	}
	if _, err := peer.ThreadCreate(h.ctx, protocol.ThreadCreateParams{Title: "Reopened", WorktreeMode: "scratch"}); err != nil {
		t.Fatalf("sandbox stayed closed after refusal: %v", err)
	}
	p.Agreed = protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	if _, err := h.cli.HostRemove(h.ctx, p); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteHoldsLifecycleUntilProviderReturns(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	check := func() {
		if !h.hub.LifecycleLocked(h.sbID) || !h.hub.SandboxIsBlocked(h.hostID) {
			t.Error("the hub could start work during the provider delete")
		}
	}
	h.adapter.onDelete.Store(&check)
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err != nil {
		t.Fatal(err)
	}
	if h.adapter.deleteCalls.Load() != 1 {
		t.Fatal("the provider did not receive the delete")
	}
	if h.hub.LifecycleLocked(h.sbID) || h.hub.SandboxIsBlocked(h.hostID) {
		t.Error("the delete left the sandbox locked")
	}
}

// The provider may have woken the machine without telling the hub.
func TestDeleteWokenSandboxNeedsAnAnswerAboutUnknownWork(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Chat", 1)
	box := protocol.SandboxActionParams{HostID: h.hostID}
	if _, err := h.cli.SandboxStop(h.ctx, box); err != nil {
		t.Fatal(err)
	}
	preview, err := h.cli.SandboxDeletePreview(h.ctx, box)
	if err != nil || preview.Copy != protocol.SandboxCopyAsleep || preview.WorkingUnknown {
		t.Fatalf("asleep: %+v, %v", preview, err)
	}
	p := protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: preview.AgreeID()}
	err = h.changeAfterCopy(protocol.MethodSandboxDelete, p, func() {
		if _, err := h.adapter.Start(h.ctx, nil, h.sbID); err != nil {
			t.Fatal(err)
		}
		h.startWork(th.ID)
	})
	h.wantRefused(err, "can't tell", "still working")
	ask := protocol.SandboxDeletesToConfirm(err)
	if len(ask) != 1 || !ask[0].WorkingUnknown {
		t.Fatalf("after wake: %+v", ask)
	}
	p.Agreed = ask[0].AgreeID()
	if _, err := h.cli.SandboxDelete(h.ctx, p); err == nil || !strings.Contains(err.Error(), "Stop the sandbox first") || h.adapter.deleteCalls.Load() != 0 {
		t.Fatalf("deleted a newly awake machine without closing it: %v", err)
	}
	if _, err := h.adapter.Stop(h.ctx, nil, h.sbID); err != nil {
		t.Fatal(err)
	}
	p.Agreed = preview.AgreeID()
	if _, err := h.cli.SandboxDelete(h.ctx, p); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteWhenProviderStateBecomesUnknown(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Chat", 1)
	h.startWork(th.ID)
	preview, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || preview.WorkingThreads != 1 {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	p := protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: preview.AgreeID()}
	err = h.changeAfterCopy(protocol.MethodSandboxDelete, p, func() { h.adapter.failGet.Store(true) })
	h.wantRefused(err, "can't tell", "still working")
	ask := protocol.SandboxDeletesToConfirm(err)
	if len(ask) != 1 || !ask[0].WorkingUnknown {
		t.Fatalf("unknown state: %+v", ask)
	}
	p.Agreed = ask[0].AgreeID()
	if _, err := h.cli.SandboxDelete(h.ctx, p); err != nil {
		t.Fatal(err)
	}
}

// Hold an admitted call immediately before the peer sees it. The hub must
// wait for it before counting work, without removing even the first crew chat.
func TestDeleteWaitsForAdmittedWorkBeforeRemovingAnyChat(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	old := h.thread("Old", 1)
	if _, err := h.peer.Store().SetThreadArchived(h.ctx, old.ID, true); err != nil {
		t.Fatal(err)
	}
	last := h.thread("Last", 1)
	crew, err := h.peer.Store().CreateThread(h.ctx, protocol.ThreadCreateParams{CaptainID: last.ID, Title: "Crew", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	ask := protocol.SandboxDeletesToConfirm(h.delete(protocol.MethodThreadDelete, last.ID))
	if len(ask) != 1 {
		t.Fatalf("preview = %+v", ask)
	}
	ready, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	sent := make(chan error, 1)
	go func() {
		_, err := h.hub.Hosts().ProxyRPC(h.ctx, h.hostID, protocol.MethodThreadCreate, hosts.AtSend(func(context.Context) (any, error) {
			close(ready)
			<-release
			return protocol.ThreadCreateParams{Title: "Admitted", WorktreeMode: "scratch"}, nil
		}))
		sent <- err
	}()
	select {
	case <-ready:
	case err := <-sent:
		t.Fatalf("call did not reach the connection: %v", err)
	}
	deleted := make(chan error, 1)
	go func() {
		_, err := h.cli.ThreadDeleteWith(h.ctx, protocol.ThreadDeleteParams{ID: last.ID, Agreed: []string{ask[0].AgreeID()}})
		deleted <- err
	}()
	eventually(t, 5*time.Second, func() bool {
		return h.hub.SandboxIsBlocked(h.hostID) || len(deleted) != 0
	}, "the hub did not close the sandbox")
	select {
	case err := <-deleted:
		t.Fatalf("deletion passed an admitted call: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	for _, id := range []string{crew.ID, last.ID} {
		if _, err := h.peer.Store().GetThread(h.ctx, id); err != nil {
			t.Fatalf("removed %s before checking: %v", id, err)
		}
	}
	if _, err := h.hub.Hosts().ProxyRPC(h.ctx, h.hostID, protocol.MethodThreadCreate, protocol.ThreadCreateParams{Title: "Too late"}); err == nil {
		t.Fatal("a new call got in during the drain")
	}
	h.startWork(old.ID)
	resume()
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	h.wantRefused(<-deleted, "1 chat is still working and will be stopped")
	for _, id := range []string{crew.ID, last.ID} {
		if _, err := h.peer.Store().GetThread(h.ctx, id); err != nil {
			t.Fatalf("refusal removed %s: %v", id, err)
		}
	}
	if h.hub.SandboxIsBlocked(h.hostID) {
		t.Error("refusal left the sandbox closed")
	}
}

func TestDeleteTreatsAnUnfinishedCallAsUnknown(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	h.thread("Chat", 1)
	before, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil {
		t.Fatal(err)
	}
	ready, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	done := make(chan error, 1)
	go func() {
		_, err := h.hub.Hosts().ProxyRPC(h.ctx, h.hostID, protocol.MethodThreadCreate, hosts.AtSend(func(context.Context) (any, error) {
			close(ready)
			<-release
			return nil, errors.New("cancelled before send")
		}))
		done <- err
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("never admitted: %v", err)
	}
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	p := protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: before.AgreeID()}
	_, err = h.cli.SandboxDelete(ctx, p)
	h.wantRefused(err, "can't tell", "still working")
	if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || !ask[0].WorkingUnknown || ask[0].CoveredBy(p.Agreed) {
		t.Fatalf("missing unknown confirmation: %+v", ask)
	}
	if h.hub.SandboxIsBlocked(h.hostID) {
		t.Fatal("the sandbox is still closed")
	}
	resume()
	<-done
	if _, err := h.cli.SandboxDelete(ctx, p); err != nil {
		t.Fatalf("a failed call was still counted: %v", err)
	}
}

func TestDeleteOnlyStopsTheWorkThatWasNamed(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	one, two := h.thread("First", 1), h.thread("Second", 1)
	h.startWork(one.ID)
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || ask.WorkingThreads != 1 {
		t.Fatalf("preview = %+v, %v", ask, err)
	}
	if err := h.peer.Store().UpdateThreadRuntimeState(h.ctx, one.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatal(err)
	}
	h.startWork(two.ID)
	p := protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}
	_, err = h.cli.SandboxDelete(h.ctx, p)
	h.wantRefused(err, "1 chat is still working")
	p.Agreed = protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	if err := h.peer.Store().UpdateThreadRuntimeState(h.ctx, two.ID, protocol.ThreadStatusWorking, "another-run", false); err != nil {
		t.Fatal(err)
	}
	_, err = h.cli.SandboxDelete(h.ctx, p)
	h.wantRefused(err, "1 chat is still working")
}

func (h *sandboxHub) reply(id string) protocol.Message {
	h.t.Helper()
	m, err := h.peer.Store().CreateMessage(h.ctx, protocol.Message{
		ThreadID: id, RunID: "run_" + id, Role: protocol.RoleAssistant, Text: "Once", Status: "streaming",
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

func (h *sandboxHub) extendReply(m protocol.Message) {
	h.t.Helper()
	m.Text += " upon a time"
	if _, err := h.peer.Store().UpdateMessage(h.ctx, m); err != nil {
		h.t.Fatal(err)
	}
}

func TestDeleteOnlyLosesTheMessagesThatWereNamed(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	one, two := h.thread("First", 1), h.thread("Second", 1)
	cannotCopy := func(id string) {
		t.Helper()
		if err := h.hub.Store().UpsertRemoteThreadHistoryCache(h.ctx, h.hostID, protocol.MessageListParams{ThreadID: id}, protocol.MessageListResult{HighSeq: 1 << 40}); err != nil {
			t.Fatal(err)
		}
	}
	cannotCopy(one.ID)
	h.startWork(one.ID)
	m := h.reply(one.ID)
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || ask.UncopiedThreads != 1 {
		t.Fatalf("preview = %+v, %v", ask, err)
	}
	p := protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}
	// This chat stays. Even the same run's next words must be copied or
	// confirmed before the sandbox goes.
	err = h.changeAfterCopy(protocol.MethodSandboxDelete, p, func() { h.extendReply(m) })
	h.wantRefused(err, "lost")
	p.Agreed = protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	h.say(one.ID, 1, 2)
	_, err = h.cli.SandboxDelete(h.ctx, p)
	h.wantRefused(err, "lost")
	p.Agreed = protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	cannotCopy(two.ID)
	h.say(two.ID, 1, 2)
	_, err = h.cli.SandboxDelete(h.ctx, p)
	h.wantRefused(err, "2 chats", "lost")
	p.Agreed = protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	if _, err := h.cli.SandboxDelete(h.ctx, p); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteLastChatDoesNotCoverANewerMessage(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	last := h.thread("Last", 1)
	p := agreedThreadDelete(t, last.ID, h.delete(protocol.MethodThreadDelete, last.ID))
	err := h.changeAfterCopy(protocol.MethodThreadDelete, p, func() { h.say(last.ID, 1, 2) })
	h.wantRefused(err, "Nothing was deleted")
	if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || ask[0].CoveredBy(p.Agreed[0]) {
		t.Fatalf("expected a new question for the new message, got %+v", ask)
	}
	if _, err := h.peer.Store().GetThread(h.ctx, last.ID); err != nil {
		t.Fatalf("the last chat is gone: %v", err)
	}
}

func TestDeleteLastChatWhileItsReplyGrows(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"stream", "first reply", "finished", "more output", "new user message", "new run"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
			last := h.thread("Last", 1)
			h.startWork(last.ID)
			var m protocol.Message
			if change != "first reply" {
				m = h.reply(last.ID)
			}
			p := agreedThreadDelete(t, last.ID, h.delete(protocol.MethodThreadDelete, last.ID))
			err := h.changeAfterCopy(protocol.MethodThreadDelete, p, func() {
				switch change {
				case "first reply":
					h.reply(last.ID)
				case "more output", "new user message":
					if change == "new user message" {
						h.say(last.ID, 1, 2)
					}
					for range 9 { // The user message is on the preceding page.
						h.reply(last.ID)
					}
				case "new run":
					if err := h.peer.Store().UpdateThreadRuntimeState(h.ctx, last.ID, protocol.ThreadStatusWorking, "other", false); err != nil {
						t.Fatal(err)
					}
				default:
					if change == "finished" {
						m.Status = "complete"
						if err := h.peer.Store().UpdateThreadRuntimeState(h.ctx, last.ID, protocol.ThreadStatusIdle, "", false); err != nil {
							t.Fatal(err)
						}
					}
					h.extendReply(m)
				}
			})
			switch change {
			case "new user message", "new run":
				h.wantRefused(err)
				if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || ask[0].CoveredBy(p.Agreed[0]) {
					t.Fatalf("expected a fresh question, got %v", err)
				}
			default:
				if err != nil || h.adapter.deleteCalls.Load() != 1 {
					t.Fatalf("the approved run only continued its reply: %v", err)
				}
			}
		})
	}
}

func TestDeleteLastChatStillCoveredWhenWorkFinishes(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	last := h.thread("Last", 1)
	h.startWork(last.ID)
	p := agreedThreadDelete(t, last.ID, h.delete(protocol.MethodThreadDelete, last.ID))
	if err := h.peer.Store().UpdateThreadRuntimeState(h.ctx, last.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.ThreadDeleteWith(h.ctx, p); err != nil {
		t.Fatalf("the work finished without any new messages: %v", err)
	}
}

func TestDeleteChecksForFinishedChatsAfterCopy(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Chat", 1)
	preview, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || preview.Copy != protocol.SandboxCopyCurrent {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	p := protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: preview.AgreeID()}
	var newChat protocol.Thread
	err = h.changeAfterCopy(protocol.MethodSandboxDelete, p, func() {
		h.say(th.ID, 1, 2)
		newChat = h.thread("New", 1)
	})
	if err != nil {
		t.Fatalf("the changed chats could be copied without losing anything: %v", err)
	}
	h.wantKept(th.ID, 2)
	h.wantKept(newChat.ID, 1)
}

func TestOldAppGetsAnUpdateErrorOnItsSecondTry(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	last := h.thread("Last", 1)
	h.startWork(last.ID)
	for _, call := range []struct{ method, id, flag string }{
		{protocol.MethodSandboxDelete, h.sbID, "confirm"},
		{protocol.MethodThreadDelete, last.ID, "deleteSandbox"},
	} {
		first := h.delete(call.method, call.id)
		if len(protocol.SandboxDeletesToConfirm(first)) != 1 {
			t.Fatalf("%s: expected a question, got %v", call.method, first)
		}
		second := h.delete(call.method, call.id, call.flag, "allowHistoryLoss")
		h.wantRefused(second, "still working", "Update", "app")
		if len(protocol.SandboxDeletesToConfirm(second)) != 0 {
			t.Errorf("%s asked the old app again", call.method)
		}
	}
	_, err := h.cli.ThreadDeleteWith(h.ctx, protocol.ThreadDeleteParams{ID: last.ID, Agreed: []string{"sandbox-delete:" + h.sbID}})
	h.wantRefused(err, "still working", "Update", "app")
	if len(protocol.SandboxDeletesToConfirm(err)) != 0 {
		t.Error("the old per-sandbox answer would repeat the question")
	}
}

func TestDeleteLastThreadAsksAndKeepsTheOthers(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	old := h.thread("Old", 4)
	if _, err := h.cli.ThreadArchive(h.ctx, protocol.ThreadToggleParams{ID: old.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	last := h.thread("Last", 2)

	err := h.delete(protocol.MethodThreadDelete, last.ID)
	h.wantRefused(err, "blue-box", "files", "uncommitted and unpushed work", "issues", "memories", "automations", "Drive")
	if _, err := h.cli.ThreadGet(h.ctx, last.ID); err != nil {
		t.Fatalf("a refused delete removed the thread: %v", err)
	}

	if _, err := h.cli.ThreadDeleteWith(h.ctx, agreedThreadDelete(t, last.ID, err)); err != nil {
		t.Fatal(err)
	}
	if n := h.adapter.deleteCalls.Load(); n != 1 {
		t.Fatalf("sandbox deleted %d times", n)
	}
	h.wantGone(last.ID)
	h.wantKept(old.ID, 4)

	// A read that was under way during the delete may end only now.
	stale := protocol.MessageListResult{Messages: []protocol.Message{{ID: "stale", Text: "stale"}}}
	for _, th := range []protocol.Thread{last, old} {
		if err := h.hub.Store().UpsertRemoteThreadReplicaMeta(h.ctx, h.hostID, th); err != nil {
			t.Fatal(err)
		}
		if err := h.hub.Store().UpsertRemoteThreadHistoryCache(h.ctx, h.hostID, protocol.MessageListParams{ThreadID: th.ID}, stale); err != nil {
			t.Fatal(err)
		}
	}
	h.wantGone(last.ID)
	h.wantKept(old.ID, 4)
}

// A thread that is still on the sandbox would come back with the next list.
func TestFailedThreadDeleteIsReported(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	one, _ := h.thread("One", 1), h.thread("Two", 1)
	if _, err := h.cli.ThreadList(h.ctx, protocol.ThreadListParams{}); err != nil {
		t.Fatal(err)
	}
	_ = h.peer.Shutdown(h.ctx)
	if err := h.delete(protocol.MethodThreadDelete, one.ID); err == nil {
		t.Fatal("a thread that is still on the sandbox was reported deleted")
	}
}

func TestDeleteCaptainDeletesItsCrewAndKeepsTheOthers(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	old := h.thread("Old", 4)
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
	// Crew from before they had to run elsewhere.
	crew, err := h.peer.Store().CreateThread(h.ctx, protocol.ThreadCreateParams{CaptainID: captain.ID, Title: "Crew", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	h.say(crew.ID, 0, 2)

	h.wantRefused(h.delete(protocol.MethodThreadDelete, captain.ID), "blue-box")
	if err := h.deleteAsAsked(captain.ID); err != nil {
		t.Fatal(err)
	}
	h.wantGone(captain.ID)
	h.wantGone(crew.ID)
	h.wantKept(old.ID, 4)
}

func TestProviderDeletedSandboxKeepsItsChats(t *testing.T) {
	t.Parallel()
	for _, providerID := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker} {
		t.Run(string(providerID), func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, providerID, false)
			th := h.thread("Chat", 5)
			if _, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: th.ID}); err != nil {
				t.Fatal(err)
			}
			h.adapter.vanish(h.sbID)
			_ = h.peer.Shutdown(h.ctx)
			// Without a call to the provider, nobody can know.
			if _, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{Refresh: true}); err != nil {
				t.Fatal(err)
			}
			h.wantKept(th.ID, 5)
			h.restart()
			h.wantKept(th.ID, 5)
		})
	}
}

// A sandbox that becomes empty on its own still has the user's files.
func TestThreadDeletedOnTheSandboxLeavesIt(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	th := h.thread("Only", 1)
	events, err := h.cli.SubscribeEvents(h.ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = events.Cancel() }()
	deadline := time.Now().Add(10 * time.Second)
	for h.hub.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	if _, err := peer.ThreadDelete(h.ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	for {
		var ev protocol.RealtimeEvent
		if ok, err := events.NextContext(h.ctx, &ev); !ok {
			t.Fatalf("no event for the deleted thread: %v", err)
		}
		if ev.Hint != nil && ev.Hint.Op == protocol.HintDelete && ev.Hint.EntityID == th.ID {
			break
		}
	}
	if _, err := h.cli.HostGet(h.ctx, protocol.HostGetParams{ID: h.hostID}); err != nil {
		t.Errorf("the sandbox was removed: %v", err)
	}
	if n := h.adapter.deleteCalls.Load(); n != 0 {
		t.Errorf("the sandbox was deleted %d times", n)
	}
}

func TestDeleteUnreachableSandboxSaysWhatMayBeLost(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Chat", 5)
	if _, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	_ = h.peer.Shutdown(h.ctx)

	err := h.delete(protocol.MethodSandboxDelete, h.sbID)
	h.wantRefused(err, "could not", "lost", "allowHistoryLoss", "still working", "stopped")
	ask := protocol.SandboxDeletesToConfirm(err)[0]
	if !ask.WorkingUnknown || ask.WorkingThreads != 0 {
		t.Fatalf("preview = %+v", ask)
	}
	err = h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss")
	h.wantRefused(err, "can't tell", "lost", "Update the app")
	if len(protocol.SandboxDeletesToConfirm(err)) != 0 {
		t.Fatal("the old app was asked again")
	}
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}); err == nil || h.adapter.deleteCalls.Load() != 0 {
		t.Fatalf("deleted a running sandbox without a close: %v", err)
	}
	if _, err := h.adapter.Stop(h.ctx, nil, h.sbID); err != nil {
		t.Fatal(err)
	}
	preview, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || preview.WorkingUnknown {
		t.Fatalf("stopped: %+v, %v", preview, err)
	}
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: preview.AgreeID()}); err != nil {
		t.Fatal(err)
	}
	h.wantKept(th.ID, 5)
}

func TestProviderFailureKeepsTheSandboxKnown(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Chat", 5)
	h.adapter.failDelete.Store(true)
	for _, call := range []func() error{
		func() error { return h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm") },
		func() error {
			_, err := h.cli.HostRemove(h.ctx, protocol.HostRemoveParams{ID: h.hostID, DeleteSandbox: true, Confirm: true})
			return err
		},
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "provider unavailable") {
			t.Fatalf("err = %v, want the provider's", err)
		}
		if _, err := h.cli.HostGet(h.ctx, protocol.HostGetParams{ID: h.hostID}); err != nil {
			t.Fatalf("Nova forgot a sandbox that still exists: %v", err)
		}
	}
	h.wantKept(th.ID, 5)
	h.adapter.failDelete.Store(false)
	if _, err := h.cli.HostRemove(h.ctx, protocol.HostRemoveParams{ID: h.hostID, DeleteSandbox: true, Confirm: true}); err != nil {
		t.Fatal(err)
	}
	h.wantKept(th.ID, 5)
}

func TestRemovingASandboxAsksBeforeItsCopiesGo(t *testing.T) {
	t.Parallel()
	remove := func(h *sandboxHub, allow bool) error {
		_, err := h.cli.HostRemove(h.ctx, protocol.HostRemoveParams{ID: h.hostID, AllowHistoryLoss: allow})
		return err
	}
	wantCopies := func(h *sandboxHub, want int) {
		h.t.Helper()
		if n, err := h.hub.Store().CountRemoteThreadReplicas(h.ctx, h.hostID); err != nil || n != want {
			h.t.Fatalf("%d copies, %v; want %d", n, err, want)
		}
	}
	t.Run("with chats", func(t *testing.T) {
		t.Parallel()
		h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
		one := h.thread("One", 2)
		two := h.thread("Two", 1)
		for _, id := range []string{one.ID, two.ID} { // The hub has their messages before it lists them.
			if _, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: id}); err != nil {
				t.Fatal(err)
			}
		}
		h.restart()
		h.wantRefused(remove(h, false), "blue-box", "not removed", "copies of 2 chats (subagents included)", "originals stay on the sandbox", "allowHistoryLoss", "deleteSandbox")
		wantCopies(h, 2)
		h.wantKept(one.ID, 2) // Nothing has changed.
		if err := remove(h, true); err != nil {
			t.Fatal(err)
		}
		wantCopies(h, 0)
	})
	t.Run("without chats", func(t *testing.T) {
		t.Parallel()
		if err := remove(newSandboxHub(t, protocol.SandboxProviderBoat, false), false); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("already gone", func(t *testing.T) {
		t.Parallel()
		h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
		th := h.thread("Chat", 2)
		if _, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: th.ID}); err != nil {
			t.Fatal(err)
		}
		h.adapter.vanish(h.sbID)
		if err := remove(h, true); err != nil { // Even then: these are the last copies.
			t.Fatal(err)
		}
		h.wantKept(th.ID, 2)
	})
}

func TestForgetDeletedMachine(t *testing.T) {
	t.Parallel()
	for _, byProvider := range []bool{false, true} {
		t.Run(fmt.Sprintf("byProvider=%v", byProvider), func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
			th := h.thread("Chat", 3)
			if _, err := h.cli.HostForgetDeleted(h.ctx, h.hostID); err == nil {
				t.Fatal("a machine that exists was forgotten")
			}
			if byProvider {
				if _, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: th.ID}); err != nil {
					t.Fatal(err)
				}
				h.adapter.vanish(h.sbID)
				if _, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{Refresh: true}); err != nil {
					t.Fatal(err)
				}
			} else if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err != nil {
				t.Fatal(err)
			}
			hosts, err := h.cli.HostList(h.ctx, protocol.HostListParams{})
			if err != nil || len(hosts.Deleted) != 1 || hosts.Deleted[0].Name != "blue-box" || hosts.Deleted[0].Threads != 1 {
				t.Fatalf("host.list = %+v, %v", hosts, err)
			}

			if _, err := h.cli.HostForgetDeleted(h.ctx, h.hostID); err != nil {
				t.Fatal(err)
			}
			h.wantGone(th.ID)
			if left, err := h.hub.Store().ListRemoteThreadReplicas(h.ctx, h.hostID); err != nil || len(left) != 0 {
				t.Errorf("kept threads = %+v, %v", left, err)
			}
			hosts, err = h.cli.HostList(h.ctx, protocol.HostListParams{})
			if err != nil || len(hosts.Deleted) != 0 {
				t.Errorf("host.list = %+v, %v", hosts, err)
			}
			for _, host := range hosts.Hosts {
				if host.ID == h.hostID {
					t.Error("the host record is still there")
				}
			}
		})
	}
}

// Check the retained sandbox and its error before allowing a retry.
func checkFailedDeletion(t *testing.T, cli *client.Client, adapter *mockSandboxAdapter, sandboxID string) {
	t.Helper()
	ctx := context.Background()
	res, err := cli.SandboxList(ctx, protocol.SandboxListParams{})
	if err != nil {
		t.Fatal(err)
	}
	hostID := ""
	for _, sb := range res.Sandboxes {
		if sb.ID == sandboxID {
			hostID = sb.HostID
			if !strings.Contains(sb.LastError, "provider unavailable") {
				t.Errorf("error of the sandbox = %q, want the provider's", sb.LastError)
			}
		}
	}
	if hostID == "" {
		t.Fatalf("sandbox %s still exists but is not listed: %+v", sandboxID, res.Sandboxes)
	}
	if _, err := cli.HostGet(ctx, protocol.HostGetParams{ID: hostID}); err != nil {
		t.Errorf("host of the sandbox: %v", err)
	}
	adapter.failDelete.Store(false)
}

func wantListed(t *testing.T, cli *client.Client, adapter *mockSandboxAdapter, sandboxID string) {
	t.Helper()
	checkFailedDeletion(t, cli, adapter, sandboxID)
	ctx := context.Background()
	preview, err := cli.SandboxDeletePreview(ctx, protocol.SandboxActionParams{ProviderID: adapter.providerID, SandboxID: sandboxID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.SandboxDelete(ctx, protocol.SandboxDeleteParams{ProviderID: adapter.providerID, SandboxID: sandboxID, Agreed: preview.AgreeID()}); err != nil {
		t.Fatalf("second try: %v", err)
	}
	if left, _ := adapter.List(ctx, nil); slices.ContainsFunc(left, func(sb protocol.SandboxInstance) bool { return sb.ID == sandboxID }) {
		t.Error("the second try did not delete it")
	}
}

func TestFailedDeleteWithTheLastThreadKeepsTheSandboxListed(t *testing.T) {
	t.Parallel()
	for _, captain := range []bool{false, true} {
		t.Run(fmt.Sprintf("captain=%v", captain), func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, !captain)
			old := h.thread("Old", 2)
			if _, err := h.cli.ThreadArchive(h.ctx, protocol.ThreadToggleParams{ID: old.ID, Value: true}); err != nil {
				t.Fatal(err)
			}
			var last string
			if captain {
				project, err := h.cli.ProjectCreate(h.ctx, protocol.ProjectCreateParams{HostID: h.hostID, Name: "Repo", RootPath: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				c, err := h.cli.CaptainCreate(h.ctx, protocol.CaptainCreateParams{HostID: h.hostID, ProjectID: project.ID, Title: "Atlas"})
				if err != nil {
					t.Fatal(err)
				}
				last = c.ID
			} else {
				last = h.thread("Last", 1).ID
			}
			h.adapter.failDelete.Store(true)
			if err := h.deleteAsAsked(last); err == nil || !strings.Contains(err.Error(), "provider unavailable") {
				t.Errorf("err = %v, want the provider's", err)
			}
			h.wantKept(old.ID, 2)
			checkFailedDeletion(t, h.cli, h.adapter, h.sbID)
			// A refusal leaves even the last chat (or Captain) in place.
			// Retry the same deletion so that the Captain is included.
			if _, err := h.peer.Store().GetThread(h.ctx, last); err != nil {
				t.Fatalf("lost the last chat: %v", err)
			}
			if err := h.deleteAsAsked(last); err != nil {
				t.Fatalf("second try: %v", err)
			}
			if h.adapter.deleteCalls.Load() != 1 {
				t.Error("the second try did not delete it")
			}
			h.wantKept(old.ID, 2)
		})
	}
}

func TestCancelledForkDeletesTheSandboxThatWasBooting(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	made, err := f.client(t).SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "source"})
	if err != nil {
		t.Fatal(err)
	}
	// The mock forks a sandbox in its source's state, so boot must wait.
	if _, err := f.adapter.Stop(t.Context(), nil, made.Sandbox.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = sandbox.WithProgress(ctx, func(step, _, _, phase string) {
		if step == "wait_running" && phase == "running" {
			cancel()
		}
	})
	err = f.hub.ForkForTest(ctx, protocol.SandboxForkParams{ProviderID: made.Sandbox.ProviderID, SandboxID: made.Sandbox.ID})
	if ctx.Err() == nil || err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("expected a cancelled boot, got %v", err)
	}
	if !slices.Equal(f.adapter.deletedIDs, []string{"sbx-2"}) {
		t.Fatalf("deleted %v, want only the new fork", f.adapter.deletedIDs)
	}
}

// Setups that fail delete their new sandbox themselves. When that fails too,
// it must not go on running unseen.
func TestFailedSetupKeepsAnUndeletedSandboxListed(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	cli := f.client(t)
	proj := f.project(t, cli)
	ctx := context.Background()

	moved := f.remote + ".moved"
	if err := os.Rename(f.remote, moved); err != nil {
		t.Fatal(err)
	}
	f.adapter.failDelete.Store(true)
	startLaunch(t, cli, protocol.LaunchStartParams{ID: "pending-1", Title: "Captain", Captain: &protocol.CaptainCreateParams{
		HostID: "cloud:boat", ProjectID: proj.ID, Branch: "main", WorktreeMode: "worktree", ProviderID: "mock", ModelID: "mock-sonnet",
	}})
	waitLaunch(t, cli, "pending-1", protocol.LaunchFailed)
	wantListed(t, cli, f.adapter.mockSandboxAdapter, "sbx-1")

	made, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "source"})
	if err != nil {
		t.Fatal(err)
	}
	// No novad can be reached in the next ones. Stop the machine at
	// the provider before retrying a deletion without a close.
	stopAndRetry := func(id string) {
		t.Helper()
		if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: made.Sandbox.ProviderID, SandboxID: id}); err != nil {
			t.Fatal(err)
		}
		wantListed(t, cli, f.adapter.mockSandboxAdapter, id)
	}
	f.adapter.mu.Lock()
	f.adapter.targetServer = nil
	f.adapter.mu.Unlock()

	f.adapter.failDelete.Store(true)
	if _, err := cli.SandboxFork(ctx, protocol.SandboxForkParams{ProviderID: made.Sandbox.ProviderID, SandboxID: made.Sandbox.ID}); err == nil {
		t.Fatal("the fork did not fail")
	}
	stopAndRetry("sbx-3")

	f.adapter.failDelete.Store(true)
	if _, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "eph", Ephemeral: true}); err == nil {
		t.Fatal("the setup did not fail")
	}
	stopAndRetry("sbx-4")
}

// A sandbox made for a launch goes when its first Captain can't start, but not
// once anything else was done there.
func TestUsedSandboxIsNoLongerFresh(t *testing.T) {
	t.Parallel()
	for name, use := range map[string]func(h *sandboxHub, dir string) error{
		"file": func(h *sandboxHub, dir string) error {
			return h.cli.Call(h.ctx, protocol.MethodFSWrite, protocol.FSWriteParams{HostID: h.hostID, RootPath: dir, RelPath: "a.txt", Content: "work"}, nil)
		},
		"terminal": func(h *sandboxHub, dir string) error {
			return h.cli.Call(h.ctx, protocol.MethodTerminalCreate, protocol.TerminalCreateParams{HostID: h.hostID, Cwd: dir}, nil)
		},
		"command": func(h *sandboxHub, _ string) error {
			return h.cli.Call(h.ctx, protocol.MethodSandboxExec, protocol.SandboxExecParams{ProviderID: h.adapter.providerID, SandboxID: h.sbID, Command: "make"}, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
			dir := t.TempDir()
			if _, err := h.cli.ProjectCreate(h.ctx, protocol.ProjectCreateParams{HostID: h.hostID, Name: "Repo", RootPath: dir}); err != nil {
				t.Fatal(err)
			}
			if !h.hub.SandboxIsFresh(h.hostID) {
				t.Fatal("its own setup counted as use")
			}
			_ = use(h, dir) // Even a failed call may have done something.
			if h.hub.SandboxIsFresh(h.hostID) {
				t.Error("a failed Captain would still delete this sandbox")
			}
		})
	}
}

// The store ignores a page that is older than what it has. The copy made before
// a delete must then not pass for complete.
func TestCopyReportsPagesItCouldNotStore(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Chat", 3)
	if err := h.hub.Store().UpsertRemoteThreadHistoryCache(h.ctx, h.hostID, protocol.MessageListParams{ThreadID: th.ID},
		protocol.MessageListResult{HighSeq: 1 << 40}); err != nil {
		t.Fatal(err)
	}
	h.wantRefused(h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"), "kept changing", "lost")
}

// A chat that starts on a new sandbox while the hub cleans up after its first
// Captain is not part of the failed setup.
func TestCleanupLeavesASandboxWithANewChat(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	// The hub knows of it, but the list that it got from the sandbox is older.
	th := protocol.Thread{ID: "new-chat", Title: "New"}
	if err := h.hub.Store().UpsertRemoteThreadReplicaMeta(h.ctx, h.hostID, th); err != nil {
		t.Fatal(err)
	}
	h.hub.CleanUpAfterFailedCaptain(h.hostID, "captain")
	if n := h.adapter.deleteCalls.Load(); n != 0 {
		t.Fatalf("the sandbox was deleted %d times", n)
	}
	if left, err := h.hub.Store().ListRemoteThreadReplicas(h.ctx, h.hostID); err != nil || len(left) != 1 {
		t.Errorf("threads of the sandbox = %+v, %v", left, err)
	}

	if err := h.hub.Store().DeleteRemoteThreadHistoryCache(h.ctx, h.hostID, th.ID); err != nil {
		t.Fatal(err)
	}
	h.hub.CleanUpAfterFailedCaptain(h.hostID, "captain")
	if n := h.adapter.deleteCalls.Load(); n != 1 {
		t.Errorf("an empty sandbox was deleted %d times, want 1", n)
	}
}

func TestDeleteErrorOutlivesStateChanges(t *testing.T) {
	t.Parallel()
	for _, providerID := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker} {
		t.Run(string(providerID), func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, providerID, false)
			h.adapter.failDelete.Store(true)
			if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err == nil {
				t.Fatal("the delete did not fail")
			}
			// It goes to sleep on its own, and the hub hears of it.
			if _, err := h.adapter.Stop(h.ctx, nil, h.sbID); err != nil {
				t.Fatal(err)
			}
			res, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{Refresh: true})
			if err != nil || len(res.Sandboxes) != 1 || res.Sandboxes[0].State != sandbox.StateStopped {
				t.Fatalf("sandbox.list = %+v, %v", res, err)
			}
			wantListed(t, h.cli, h.adapter, h.sbID)
		})
	}
}

// The provider reports a sandbox as running although Nova could not set it up.
func TestRefreshKeepsTheErrorOfAFailedSetup(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	sb, err := h.hub.Store().GetSandbox(h.ctx, h.sbID)
	if err != nil {
		t.Fatal(err)
	}
	sb.LastError = "novad did not start"
	if _, err := h.hub.Store().UpsertSandbox(h.ctx, sb); err != nil {
		t.Fatal(err)
	}
	res, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{Refresh: true})
	if err != nil || len(res.Sandboxes) != 1 || res.Sandboxes[0].LastError != "novad did not start" {
		t.Fatalf("sandbox.list = %+v, %v", res, err)
	}
}

func TestDeletingAKeptChatRemovesItsVisuals(t *testing.T) {
	t.Parallel()
	for _, forget := range []bool{false, true} {
		t.Run(fmt.Sprintf("wholeMachine=%v", forget), func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
			th := h.thread("Chat", 1)
			copied := waitVisualCopy(t, h.ctx, h.hub, publishVisual(t, h.ctx, h.peer, th.ID, "vis_kept", protocol.VisualKindImage, testImage(t)))
			if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err != nil {
				t.Fatal(err)
			}
			if list, err := h.cli.VisualList(h.ctx, protocol.VisualListParams{ThreadID: th.ID}); err != nil || len(list.Visuals) != 1 {
				t.Fatalf("visuals of the kept chat = %+v, %v", list, err)
			}
			if forget {
				if _, err := h.cli.HostForgetDeleted(h.ctx, h.hostID); err != nil {
					t.Fatal(err)
				}
			} else if err := h.delete(protocol.MethodThreadDelete, th.ID); err != nil {
				t.Fatal(err)
			}
			if left, err := h.hub.Store().ListRemoteVisuals(h.ctx, th.ID); err != nil || len(left) != 0 {
				t.Errorf("copies left = %+v, %v", left, err)
			}
			if _, err := os.Stat(copied.StoragePath); !os.IsNotExist(err) {
				t.Errorf("the file of the visual is still there: %v", err)
			}
		})
	}
}

// visualsThrough puts a proxy in front of the sandbox, which passes downloads of
// visuals to serve first. That reports whether it has answered.
func (h *sandboxHub) visualsThrough(serve func(w http.ResponseWriter, r *http.Request) bool) {
	h.t.Helper()
	target, err := url.Parse(h.peer.URL())
	if err != nil {
		h.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/visuals/") || !serve(w, r) {
			proxy.ServeHTTP(w, r)
		}
	}))
	h.t.Cleanup(front.Close)
	addr, ws := front.URL, strings.Replace(h.peer.WSURL(), target.Host, strings.TrimPrefix(front.URL, "http://"), 1)
	if _, err := h.cli.HostUpdate(h.ctx, protocol.HostUpdateParams{ID: h.hostID, Address: &addr, HTTPURL: &addr, WSURL: &ws}); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.cli.HostDisconnect(h.ctx, h.hostID); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.cli.HostConnect(h.ctx, h.hostID); err != nil {
		h.t.Fatal(err)
	}
}

func TestSandboxDeleteWaitsForVisuals(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Chat", 1)
	started, gate := make(chan struct{}, 100), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	h.visualsThrough(func(_ http.ResponseWriter, r *http.Request) bool {
		started <- struct{}{}
		select {
		case <-gate:
		case <-r.Context().Done():
		}
		return false
	})
	t.Cleanup(release)
	vis := publishVisual(t, h.ctx, h.peer, th.ID, "vis_late", protocol.VisualKindImage, testImage(t))
	select {
	case <-started: // The hub is copying it.
	case <-h.ctx.Done():
		t.Fatal("the hub never copied the visual")
	}
	deleted := make(chan error, 1)
	go func() { deleted <- h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm") }()
	select {
	case err := <-deleted:
		t.Fatalf("the delete didn't wait for the visual: %v", err)
	case <-started: // It copies the visual itself too, and waits for that.
	}
	h.startWork(th.ID)
	release()
	h.wantRefused(<-deleted, "1 chat is still working and will be stopped")
	if err := h.peer.Store().UpdateThreadRuntimeState(h.ctx, th.ID, protocol.ThreadStatusIdle, "", false); err != nil {
		t.Fatal(err)
	}
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err != nil {
		t.Fatal(err)
	}
	if list, err := h.cli.VisualList(h.ctx, protocol.VisualListParams{ThreadID: th.ID}); err != nil || len(list.Visuals) != 1 {
		t.Fatalf("visuals of the kept chat = %+v, %v", list, err)
	}
	if data, _, err := h.cli.VisualDownload(h.ctx, vis.ID, vis.Version); err != nil || !bytes.Equal(data, testImage(t)) {
		t.Fatalf("the kept visual = %d bytes, %v", len(data), err)
	}
}

func TestSandboxDeleteSaysWhichVisualsAreLost(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th, other := h.thread("Chat", 1), h.thread("Other", 1)
	h.visualsThrough(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "vis_broken") {
			return false
		}
		http.Error(w, "busy", http.StatusInternalServerError)
		return true
	})
	publishVisual(t, h.ctx, h.peer, th.ID, "vis_broken", protocol.VisualKindImage, testImage(t))
	publishVisual(t, h.ctx, h.peer, th.ID, "vis_fine", protocol.VisualKindImage, testImage(t))
	publishVisual(t, h.ctx, h.peer, other.ID, "vis_other", protocol.VisualKindImage, testImage(t))

	err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm")
	h.wantRefused(err, "could not copy everything", "some images or other visuals of 1 of the chats could not be saved", "allowHistoryLoss")
	h.wantRefused(h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"), "Update the app")
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: protocol.SandboxDeletesToConfirm(err)[0].AgreeID()}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{th.ID: "vis_fine", other.ID: "vis_other"} {
		if list, err := h.cli.VisualList(h.ctx, protocol.VisualListParams{ThreadID: id}); err != nil || len(list.Visuals) != 1 || list.Visuals[0].ID != want {
			t.Errorf("visuals = %+v, %v; want %s", list, err, want)
		}
	}
}

// Even with consent to lose images, a provider refusal must leave the
// sandbox and both chats usable.
func TestFailedDeleteWithUnsavedVisualsReopensBothChats(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	old := h.thread("Old", 1)
	if _, err := h.cli.ThreadArchive(h.ctx, protocol.ThreadToggleParams{ID: old.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	last := h.thread("Last", 1)
	h.visualsThrough(func(w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "busy", http.StatusInternalServerError)
		return true
	})
	publishVisual(t, h.ctx, h.peer, old.ID, "vis_broken", protocol.VisualKindImage, testImage(t))
	h.adapter.failDelete.Store(true)
	if err := h.deleteAsAsked(last.ID); err == nil || !strings.Contains(err.Error(), "provider unavailable") {
		t.Fatalf("expected provider refusal: %v", err)
	}
	peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	for _, id := range []string{old.ID, last.ID} {
		if _, err := peer.ThreadGet(h.ctx, id); err != nil {
			t.Fatalf("lost thread %s on refusal: %v", id, err)
		}
	}
	if _, err := peer.ThreadArchive(h.ctx, protocol.ThreadToggleParams{ID: old.ID, Value: false}); err != nil {
		t.Fatalf("refused a change after reopening: %v", err)
	}
}

// stallConn is a connection whose writes wait while the other side does not read.
type stallConn struct {
	net.Conn
	stalled *atomic.Bool
	resume  chan struct{}
}

func (c stallConn) Write(b []byte) (int, error) {
	if c.stalled.Load() {
		<-c.resume
	}
	return c.Conn.Write(b)
}

func TestSandboxThatStopsReadingDoesNotHoldUpItsDelete(t *testing.T) {
	t.Parallel()
	peer := startTestServer(t)
	var stalled atomic.Bool
	resume := make(chan struct{})
	cli, err := client.New(client.Options{
		StaticConfig: &protocol.BootstrapConfig{
			HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: peer.Tokens().Full,
			Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion,
		},
		HTTPClient: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := new(net.Dialer).DialContext(ctx, network, addr)
			return stallConn{conn, &stalled, resume}, err
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	th, err := cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "Last", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}

	stalled.Store(true)
	returned := make(chan struct{})
	go func() {
		server.TakeOffSandbox(t.Context(), cli, []string{th.ID}, nil, 50*time.Millisecond)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		t.Error("still waiting for a sandbox that has stopped reading")
	}

	// The connection serves other callers, so it must survive.
	stalled.Store(false)
	close(resume)
	if _, err := cli.ThreadList(t.Context(), protocol.ThreadListParams{}); err != nil {
		t.Errorf("the shared connection was cut: %v", err)
	}
	if state := cli.State(); state != client.StateConnected {
		t.Errorf("connection state = %s", state)
	}
}

func TestLateNewsOfADeletedSandboxChangesNothing(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
	host, err := h.hub.Store().GetHost(h.ctx, h.hostID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"); err != nil {
		t.Fatal(err)
	}
	h.hub.NoteSandboxGone(h.ctx, host)
	list, err := h.cli.HostList(h.ctx, protocol.HostListParams{IncludeDisabled: true})
	if err != nil || len(list.Hosts) != 1 || len(list.Deleted) != 0 {
		t.Errorf("host.list = %+v, %v", list, err)
	}
}
