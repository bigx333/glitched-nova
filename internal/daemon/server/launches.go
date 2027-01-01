package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	// A first launch may pull an image or build a base snapshot.
	sandboxLaunchTimeout = 15 * time.Minute
	launchTimeout        = 5 * time.Minute

	// Finished launches stay listed so that a client that was away can swap
	// its placeholder for the thread.
	keepDoneLaunch   = 24 * time.Hour
	keepFailedLaunch = 7 * 24 * time.Hour
	// Dismissed launches are remembered so that a late launch.start for one
	// does not start it again.
	keepDismissedLaunch = time.Hour
)

// launchManager runs launches and keeps their records. Every change is stored
// and pushed to all clients under mu, so both happen in Rev order.
type launchManager struct {
	s     *Server
	mu    sync.Mutex
	items map[string]*launchItem
	// waking are crew VMs that agents wake with a message, and how many do.
	waking map[string]int
}

type launchItem struct {
	store.LaunchRecord
	cancel context.CancelFunc // set until its work ends
	hostID string             // sandbox made for it, likewise
	block  *sandboxBlock      // of hostID, likewise
	until  time.Time          // when the block ends even if this launch hangs
}

func newLaunchManager(s *Server) *launchManager {
	return &launchManager{s: s, items: make(map[string]*launchItem), waking: make(map[string]int)}
}

// load reads the stored launches at startup. Whatever was running then was
// cut off with the previous process.
func (m *launchManager) load() {
	recs, err := m.s.store.ListLaunches(context.Background())
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, rec := range recs {
		it := &launchItem{LaunchRecord: rec}
		m.items[rec.Launch.ID] = it
		if len(rec.Launch.Attachments) == 0 { // as in the records of older hubs
			if m.listFiles(it); len(it.Launch.Attachments) > 0 {
				it.Launch.Rev++ // for the apps that have it without them
				_ = m.s.store.SaveLaunch(context.Background(), it.LaunchRecord)
			}
		}
		if rec.Launch.Status == protocol.LaunchRunning {
			it.Launch.Fail("The hub restarted during setup. Retry to start again.", now)
			it.Launch.Rev++
			_ = m.s.store.SaveLaunch(context.Background(), it.LaunchRecord)
			if rec.Params.Crew != nil {
				m.cleanUpCrewLocked(it)
			}
		}
	}
	m.pruneLocked(now)
}

func (m *launchManager) pruneLocked(now time.Time) {
	for id, it := range m.items {
		age := now.Sub(it.Launch.UpdatedAt)
		if (it.Launch.Status == protocol.LaunchDone && age > keepDoneLaunch) ||
			(it.Launch.Status == protocol.LaunchFailed && age > keepFailedLaunch) ||
			(it.Launch.Status == protocol.LaunchDismissed && age > keepDismissedLaunch && (it.Params.Crew == nil || !it.Params.Crew.Stopped || age > keepFailedLaunch)) {
			delete(m.items, id)
			_ = m.s.store.DeleteLaunch(context.Background(), id)
		}
	}
}

// saveLocked stores it and pushes it to clients.
func (m *launchManager) saveLocked(it *launchItem) {
	it.Launch.Rev++
	_ = m.s.store.SaveLaunch(context.Background(), it.LaunchRecord)
	m.publishLocked(it.Launch)
}

// acceptLocked runs a new launch. Accepting it promises to remember it, so
// nothing changes when it cannot be stored.
func (m *launchManager) acceptLocked(p protocol.LaunchStartParams, rev int64) (protocol.Launch, error) {
	it := &launchItem{LaunchRecord: store.LaunchRecord{Launch: protocol.NewLaunch(p, time.Now().UTC()), Params: p}}
	it.Launch.Rev = rev
	m.listFiles(it)
	if p.Crew != nil {
		if err := m.checkCrewLimitLocked(m.s.bgCtx, p.Thread.HostID); err != nil {
			return protocol.Launch{}, err
		}
	}
	if err := m.s.store.SaveLaunch(context.Background(), it.LaunchRecord); err != nil {
		return protocol.Launch{}, err
	}
	m.items[p.ID] = it
	m.publishLocked(it.Launch)
	m.runLocked(it)
	return copyLaunch(it.Launch), nil
}

// listFiles has the record say which files came with the first message, so that
// a client that didn't start the launch can show them and give them back. It
// leaves out where they are on the hub, which in a draft is a path on the
// client's computer.
func (m *launchManager) listFiles(it *launchItem) {
	if t := it.Params.Thread; t != nil {
		it.Launch.Attachments = m.s.attachmentsOf(context.Background(), t.AttachmentIDs)
		for i := range it.Launch.Attachments {
			it.Launch.Attachments[i].LocalPath = ""
		}
	}
}

// copyLaunch returns l with steps of its own, for use outside the lock.
func copyLaunch(l protocol.Launch) protocol.Launch {
	l.Steps = slices.Clone(l.Steps)
	return l
}

func (m *launchManager) publishLocked(l protocol.Launch) {
	l = copyLaunch(l)
	m.s.engine.PublishRealtime(protocol.RealtimeEvent{
		Type:  protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{Kind: protocol.DeltaLaunch, Timestamp: time.Now().UTC(), Launch: &l},
	})
	if l.Status != protocol.LaunchRunning {
		// Unlike the delta, a hint is replayed to clients that missed it.
		m.s.engine.EmitHint(context.Background(), protocol.TableLaunches, protocol.HintUpdate, l.ID, protocol.HintScopes{})
	}
}

func (m *launchManager) list() []protocol.Launch {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(time.Now().UTC())
	out := make([]protocol.Launch, 0, len(m.items))
	for _, it := range m.items {
		if it.Launch.Status != protocol.LaunchDismissed {
			out = append(out, copyLaunch(it.Launch))
		}
	}
	slices.SortFunc(out, func(a, b protocol.Launch) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

// start begins the launch p, or returns the one that already has its ID.
func (m *launchManager) start(p protocol.LaunchStartParams) (protocol.Launch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[p.ID]; ok {
		return copyLaunch(it.Launch), nil
	}
	return m.acceptLocked(p, 1)
}

func (m *launchManager) retry(id string) (protocol.Launch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		return protocol.Launch{}, protocol.NewRPCError(protocol.ErrCodeNotFound, "this launch no longer exists", false)
	}
	if it.Launch.Status != protocol.LaunchFailed {
		return copyLaunch(it.Launch), nil
	}
	return m.acceptLocked(it.Params, it.Launch.Rev+1)
}

// dismiss hides a launch, stopping it if it is still running. One whose start
// has not arrived yet is kept from starting.
func (m *launchManager) dismiss(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		it = &launchItem{}
		it.Launch.ID = id
		m.items[id] = it
	}
	m.dismissLocked(it, false)
}

// dismissLocked dismisses a launch. With none, no earlier start has made the thread.
func (m *launchManager) dismissLocked(it *launchItem, none bool) {
	// Only what this start makes is unwanted. An earlier one may be in use.
	if c := it.Params.Crew; c != nil && (none || it.Launch.Status == protocol.LaunchRunning && !m.s.mayBeMade(it.crewThread())) {
		stopped := *c
		stopped.Stopped = true
		it.Params.Crew = &stopped
	}
	if it.cancel != nil {
		it.cancel()
	}
	it.Launch.Status, it.Launch.UpdatedAt = protocol.LaunchDismissed, time.Now().UTC()
	m.saveLocked(it)
}

// claimHost notes that the sandbox hostID is made for the launch id.
func (m *launchManager) claimHost(id, hostID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[id]; ok && it.cancel != nil {
		it.hostID, it.block = hostID, m.s.sandboxGate.block(hostID, id, it.until)
		if it.Params.Crew != nil {
			it.Launch.MadeHostID = hostID
			m.saveLocked(it)
		}
	}
}

// startCrew is start for a crew thread. It returns the ID the thread will have,
// which is that of the first request with this launch ID.
func (m *launchManager) startCrew(p protocol.LaunchStartParams) (string, error) {
	if _, err := m.start(p); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[p.ID]; ok && it.Params.Crew != nil && it.Params.Crew.CaptainID == p.Crew.CaptainID && it.Params.Crew.ParentThreadID == p.Crew.ParentThreadID {
		return it.Params.Crew.ThreadID, nil
	}
	return "", refuse(protocol.ErrCodeConflict, "launch %q isn't one of a crew thread of yours", p.ID)
}

// crewThread returns what is known of a crew thread that is still being started
// or whose start failed. Once it runs, its machine has the thread itself.
func (m *launchManager) crewThread(threadID string) (protocol.Thread, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it := m.crewLocked(threadID); it != nil {
		return it.crewThread(), true
	}
	return protocol.Thread{}, false
}

func (m *launchManager) crewLocked(threadID string) *launchItem {
	for _, it := range m.items {
		if c := it.Params.Crew; c != nil && c.ThreadID == threadID && threadID != "" &&
			(it.Launch.Status == protocol.LaunchRunning || it.Launch.Status == protocol.LaunchFailed) {
			return it
		}
	}
	return nil
}

func (it *launchItem) crewThread() protocol.Thread {
	c, t, l := it.Params.Crew, it.Params.Thread, it.Launch
	th := protocol.Thread{
		ID: c.ThreadID, Kind: t.Kind, Title: it.Params.Title, CaptainID: c.CaptainID, ParentThreadID: c.ParentThreadID,
		ProviderID: t.ProviderID, ModelID: t.ModelID, Effort: t.Effort, PermissionMode: t.PermissionMode, Branch: t.BaseBranch,
		Status: protocol.ThreadStatus("starting"), CreatedAt: l.StartedAt, UpdatedAt: l.UpdatedAt,
	}
	if l.Status == protocol.LaunchFailed {
		th.Status, th.LastError = protocol.ThreadStatusError, "Starting the thread failed: "+l.Error
	}
	provider, isNew := protocol.ParseCloudProviderHostID(l.HostID) // It may have moved on from t.HostID.
	if !isNew {
		th.HostID = t.HostID
	} else if l.Status == protocol.LaunchRunning {
		th.CrewPlace = &protocol.CrewPlace{VM: true, New: true, Machine: protocol.SandboxProviderShortName(provider)}
	} else {
		th.CrewPlace = &protocol.CrewPlace{Machine: "nowhere, its VM was removed"}
	}
	return th
}

// crewOf returns the crew threads of a Captain that don't run yet.
func (m *launchManager) crewOf(captainID string) []protocol.Thread {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []protocol.Thread
	for _, it := range m.items {
		if c := it.Params.Crew; c != nil && c.CaptainID == captainID && m.crewLocked(c.ThreadID) == it {
			out = append(out, it.crewThread())
		}
	}
	slices.SortFunc(out, func(a, b protocol.Thread) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// dismissCrew stops the start of a crew thread, or forgets a failed one. It
// reports false when the thread isn't being started.
func (m *launchManager) dismissCrew(threadID string, none bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.crewLocked(threadID)
	if it == nil {
		return false
	}
	m.dismissLocked(it, none)
	return true
}

// stoppedCrew reports whether the start of a crew thread was stopped. A thread
// that turns up all the same, once its machine is back, is archived.
func (m *launchManager) stoppedCrew(threadID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if c := it.Params.Crew; c != nil && c.Stopped && c.ThreadID == threadID {
			return true
		}
	}
	return false
}

// stopSettled notes that the thread of a stopped start was archived, which is done
// once: the user may bring it back.
func (m *launchManager) stopSettled(threadID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if c := it.Params.Crew; c != nil && c.Stopped && c.ThreadID == threadID {
			settled := *c
			settled.Stopped = false
			it.Params.Crew = &settled
			m.saveLocked(it)
		}
	}
}

func (m *launchManager) dismissCrewOf(captainID string) {
	for _, th := range m.crewOf(captainID) {
		m.dismissCrew(th.ID, false)
	}
}

// wake holds a place under the limit on crew VMs for hostID, if it sleeps, until
// done is called.
func (m *launchManager) wake(ctx context.Context, hostID string) (done func(), err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.s.wakesCrewVM(ctx, hostID) {
		return func() {}, nil
	}
	if err := m.checkCrewLimitLocked(ctx, hostID); err != nil {
		return nil, err
	}
	m.waking[hostID]++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.waking[hostID]--; m.waking[hostID] <= 0 {
			delete(m.waking, hostID)
		}
	}, nil
}

// checkCrewLimitLocked applies the limit on crew VMs to a start on hostID. Only
// one that adds a running VM can be refused.
func (m *launchManager) checkCrewLimitLocked(ctx context.Context, hostID string) error {
	if _, isNew := protocol.ParseCloudProviderHostID(hostID); hostID != "" && !isNew && !m.s.wakesCrewVM(ctx, hostID) {
		return nil
	}
	var settingUp []string
	counted := map[string]bool{}
	for _, it := range m.items {
		c := it.Params.Crew
		if c == nil || it.cancel == nil {
			continue
		}
		_, isNew := protocol.ParseCloudProviderHostID(it.Params.Thread.HostID)
		host := it.hostID
		if !isNew {
			host = it.Params.Thread.HostID
			if counted[host] || !m.s.wakesCrewVM(ctx, host) {
				continue
			}
		}
		if host != "" {
			counted[host] = true
		}
		settingUp = append(settingUp, fmt.Sprintf("%s (%s, starting)", it.Params.Title, c.ThreadID))
	}
	for host := range m.waking {
		if !counted[host] {
			counted[host] = true
			settingUp = append(settingUp, m.s.machineName(ctx, host)+" (waking)")
		}
	}
	if counted[hostID] {
		return nil // It has its place already.
	}
	return m.s.checkCrewLimit(ctx, settingUp, counted)
}

// cleanUpCrewLocked deals with a crew launch that the previous process of the
// hub didn't finish: the Captain is told. Its VM stays, because nothing has kept
// others off it since.
func (m *launchManager) cleanUpCrewLocked(it *launchItem) {
	m.s.tellCaptainOfFailedStart(it.Launch, it.Params)
	hostID := it.Launch.MadeHostID
	m.s.goCleanup(func() {
		ctx, cancel := context.WithTimeout(m.s.bgCtx, time.Minute)
		defer cancel()
		host, err := m.s.store.GetHost(ctx, hostID)
		if err != nil || host.Sandbox == nil {
			return
		}
		// The user may be deleting it, and it must not be listed again after that.
		defer m.s.sandboxDeleteLocks.Lock(host.Sandbox.SandboxID)()
		if host, err = m.s.store.GetHost(ctx, hostID); err == nil && host.Sandbox != nil {
			m.s.noteDeleteFailed(ctx, host, errSetupInterrupted)
		}
	})
}

// blockOf returns the block of the sandbox that the launch id makes.
func (m *launchManager) blockOf(id string) *sandboxBlock {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[id]; ok {
		return it.block
	}
	return nil
}

// setStep records progress of the launch id. It reports whether the hub runs
// a launch with that ID; late progress of an ended one is dropped.
func (m *launchManager) setStep(id, key, label, detail, phase, errMsg string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok {
		return false
	}
	if it.Launch.Status != protocol.LaunchRunning || strings.TrimSpace(key) == "" {
		return true
	}
	status := protocol.LaunchStepRunning
	switch phase {
	case "done":
		status = protocol.LaunchStepDone
	case "error":
		status = protocol.LaunchStepError
	}
	it.Launch.SetStep(key, label, detail, status, errMsg, time.Now().UTC())
	m.saveLocked(it)
	return true
}

// movedTo notes that another provider than planned makes the sandbox of the launch id.
// Its params stay, so a retry begins with the first one again.
func (m *launchManager) movedTo(id string, to protocol.SandboxProviderID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[id]
	if !ok || it.Launch.Status != protocol.LaunchRunning {
		return
	}
	it.Launch.HostID = protocol.CloudProviderHostPrefix + string(to)
	it.Launch.SetStep(protocol.LaunchStepSandbox, "Setting up "+protocol.SandboxProviderShortName(to)+" sandbox", "", protocol.LaunchStepRunning, "", time.Now().UTC())
	m.saveLocked(it)
}

func (m *launchManager) runLocked(it *launchItem) {
	timeout := launchTimeout
	if _, ok := protocol.ParseCloudProviderHostID(it.Launch.HostID); ok {
		timeout = sandboxLaunchTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithValue(m.s.bgCtx, launchContextKey{}, it.Launch.ID), timeout)
	it.cancel, it.until = cancel, time.Now().Add(timeout+sandboxCleanupLimit)
	params := it.Params
	m.s.goCleanup(func() {
		defer cancel()
		th, err := m.s.runLaunch(ctx, params)
		m.finish(it, th, err, ctx.Err())
	})
}

func (m *launchManager) finish(it *launchItem, th protocol.Thread, err, ctxErr error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it.block.end()
	it.cancel, it.hostID, it.block = nil, "", nil
	if it.Launch.Status != protocol.LaunchRunning { // dismissed
		if c := it.Params.Crew; c != nil && c.Stopped {
			if _, err := m.s.store.CrewLink(context.Background(), c.ThreadID); err == nil {
				m.s.archiveStoppedCrew(c.ThreadID)
			}
		}
		return
	}
	now := time.Now().UTC()
	switch {
	case err == nil:
		it.Launch.SetStep(protocol.LaunchStepThread, "", "", protocol.LaunchStepDone, "", now)
		it.Launch.Status, it.Launch.Thread = protocol.LaunchDone, &th
	case m.s.shutting.Load():
		it.Launch.Fail("The hub restarted during setup. Retry to start again.", now)
	case errors.Is(ctxErr, context.DeadlineExceeded):
		it.Launch.Fail("Setup took too long: "+mapRPCError(err).Message, now)
	default:
		it.Launch.Fail(mapRPCError(err).Message, now)
	}
	m.saveLocked(it)
	if it.Launch.Status == protocol.LaunchFailed && it.Params.Crew != nil {
		m.s.tellCaptainOfFailedStart(it.Launch, it.Params)
	}
}

func (s *Server) handleLaunchRPC(ctx context.Context, req protocol.Request) (any, error) {
	if req.Method == protocol.MethodLaunchList {
		return protocol.LaunchListResult{Launches: s.launches.list()}, nil
	}
	if req.Method == protocol.MethodLaunchStart {
		p, err := decodeParams[protocol.LaunchStartParams](req.Params)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.ID) == "" || (p.Thread == nil) == (p.Captain == nil) {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "a launch needs an id and either a thread or a captain", false)
		}
		if p.Crew != nil {
			return nil, refuse(protocol.ErrCodeInvalidRequest, "crew are started with %s", protocol.MethodCaptainCrewStart)
		}
		if p.Thread != nil {
			p.Thread.StartedBy = startedBy(ctx, p.Thread.StartedBy)
		}
		return s.launches.start(p)
	}
	p, err := decodeParams[protocol.IDParams](req.Params)
	if err != nil {
		return nil, err
	}
	if req.Method == protocol.MethodLaunchRetry {
		return s.launches.retry(p.ID)
	}
	s.launches.dismiss(p.ID)
	return protocol.OKResult{OK: true}, nil
}

// callLocal runs an RPC of this hub from within it.
func (s *Server) callLocal(ctx context.Context, method string, params, out any) error {
	raw, err := protocol.MarshalParams(params)
	if err != nil {
		return err
	}
	res, err := s.dispatchRPC(ctx, protocol.Request{Method: method, Params: raw})
	if err != nil || out == nil {
		return err
	}
	data, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// runLaunch does the work of a launch and returns the thread it made. A
// sandbox made for a launch that fails is deleted again.
func (s *Server) runLaunch(ctx context.Context, p protocol.LaunchStartParams) (protocol.Thread, error) {
	var hostID, projectID, branch string
	if p.Captain != nil {
		cp := *p.Captain
		p.Captain = &cp
		hostID, projectID, branch = cp.HostID, cp.ProjectID, cp.Branch
	} else {
		tp := *p.Thread
		p.Thread = &tp
		hostID, projectID, branch = tp.HostID, tp.ProjectID, tp.BaseBranch
	}
	provider, isSandbox := protocol.ParseCloudProviderHostID(hostID)
	if !isSandbox {
		return s.createLaunchThread(ctx, p)
	}

	if p.Crew != nil { // Before a new VM is made for nothing.
		if l, err := s.store.CrewLink(ctx, p.Crew.ThreadID); err == nil {
			return protocol.Thread{}, s.unsettledStart(ctx, l)
		}
	}

	var (
		project  protocol.Project
		cloneURL string
	)
	if projectID != "" {
		var err error
		if p.Crew != nil {
			project, err = s.store.GetProject(ctx, projectID) // Not from whoever says to have it.
		} else {
			err = s.callLocal(ctx, protocol.MethodProjectGet, protocol.IDParams{ID: projectID}, &project)
		}
		if err != nil {
			return protocol.Thread{}, err
		}
		cloneURL = s.cloneAddress(ctx, project)
	}
	if p.Crew != nil && p.Crew.Project != nil && projectID == "" {
		project.Name, project.DefaultBranch, cloneURL = p.Crew.Project.Name, p.Crew.Project.DefaultBranch, p.Crew.Project.CloneURL
	}
	if branch != "" && cloneURL == "" {
		return protocol.Thread{}, branchNotPushed(branch)
	}
	if p.Captain != nil && cloneURL == "" {
		return protocol.Thread{}, errors.New("selected project has no Git remote URL to clone into the sandbox")
	}

	sb, provider, err := s.launchSandbox(ctx, &p, provider, cloneURL)
	if err != nil {
		return protocol.Thread{}, err
	}
	sbHostID := sb.Sandbox.HostID
	if sb.Host != nil && sb.Host.ID != "" {
		sbHostID = sb.Host.ID
	}
	th, err := s.launchInSandbox(ctx, p, sbHostID, project, cloneURL, branch)
	if err != nil {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		// Not sandbox.delete, which spares a sandbox with a Captain: when the
		// reply to its creation got lost, the sandbox has this launch's own.
		host := s.sandboxHost(cleanCtx, provider, sb.Sandbox.ID, sbHostID, sb.Sandbox.Name)
		_ = s.destroyFailedSetup(cleanCtx, host, s.launches.blockOf(p.ID)) // Listed with the error.
	}
	return th, err
}

// launchSandbox makes the sandbox of a launch. If the hub chooses the provider, and that
// one has no room for a new machine, the next one that is set up makes it, and the new
// thread says so. After any other failure a machine may exist, so that ends the launch.
func (s *Server) launchSandbox(ctx context.Context, p *protocol.LaunchStartParams, provider protocol.SandboxProviderID, cloneURL string) (sb protocol.SandboxCreateResult, _ protocol.SandboxProviderID, err error) {
	automatic := p.Crew != nil && p.Crew.Automatic
	if automatic { // The user may have chosen one since, as before a retry.
		var now protocol.SandboxProviderID
		if now, automatic, err = s.crewSandboxProvider(ctx); err != nil {
			return sb, provider, err
		}
		if now != "" && now != provider {
			s.launches.movedTo(p.ID, now)
			provider = now
		}
	}
	var full []protocol.SandboxProviderID
	var why []string
	for {
		err = s.callLocal(ctx, protocol.MethodSandboxCreate, protocol.SandboxCreateParams{
			ProviderID: provider,
			Name:       launchSandboxName(provider, p.Title),
			RepoURL:    protocol.WithoutLogin(cloneURL),
			Ephemeral:  true,
			LaunchID:   p.ID,
		}, &sb)
		noRoom, ok := errors.AsType[*sandbox.NoRoomError](err)
		if !ok || !automatic {
			break
		}
		full = append(full, provider)
		next, still, perr := s.crewSandboxProvider(ctx, full...)
		if perr != nil || !still || next == "" {
			break
		}
		why = append(why, protocol.SandboxProviderShortName(provider)+" "+noRoom.Why)
		crew := *p.Crew
		crew.Notice = strings.Join(why, " and ") + ", so this runs on " + protocol.SandboxProviderShortName(next) + "."
		p.Crew = &crew
		s.launches.setStep(p.ID, "create_sandbox", sandboxCreateStepLabel(provider), crew.Notice, "done", "")
		s.launches.movedTo(p.ID, next)
		provider = next
	}
	if err != nil && len(why) > 0 {
		last := mapRPCError(err)
		err = protocol.NewRPCError(last.Code, strings.Join(why, " and ")+". "+last.Message, last.Retryable)
	}
	return sb, provider, err
}

func (s *Server) launchInSandbox(ctx context.Context, p protocol.LaunchStartParams, hostID string, project protocol.Project, cloneURL, branch string) (protocol.Thread, error) {
	if hostID == "" {
		return protocol.Thread{}, errors.New("the sandbox has no host to connect to")
	}
	s.emitSetupProgress(p.ID, protocol.LaunchStepSandbox, "", "Sandbox ready", "done", "")

	var clone protocol.ProjectCloneResult
	var cloneErr error
	picked := branch != "" // The apps send none if the user didn't pick one.
	if !picked {
		branch = strings.TrimSpace(project.DefaultBranch)
	}
	if cloneURL != "" {
		req := protocol.ProjectCloneParams{
			HostID: hostID, RemoteURL: cloneURL, Branch: branch, NoTag: true, LaunchID: p.ID,
			CreateProject: &protocol.ProjectCreateParams{Name: project.Name, DefaultBranch: branch},
		}
		cloneErr = s.callLocal(ctx, protocol.MethodProjectClone, req, &clone)
		if cloneErr != nil && branch != "" && isMissingRemoteBranch(cloneErr) {
			if picked {
				return protocol.Thread{}, branchNotPushed(branch)
			}
			// The project's default may exist only on the hub. Use the remote's.
			detail := fmt.Sprintf("Branch %q isn't on the Git remote, using the remote's default", branch)
			req.Branch, req.CreateProject.DefaultBranch, branch = "", "", ""
			if cloneErr = s.callLocal(ctx, protocol.MethodProjectClone, req, &clone); cloneErr == nil {
				s.emitSetupProgress(p.ID, protocol.LaunchStepClone, "", detail, "done", "")
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return protocol.Thread{}, err
	}

	if cloneErr != nil {
		err := cloneFailure(cloneErr)
		s.emitSetupProgress(p.ID, protocol.LaunchStepClone, "", "", "error", err.Message)
		return protocol.Thread{}, err
	}
	if clone.Project != nil {
		id := project.ID
		if id == "" { // The Captain's machine has it, and maybe the hub too.
			id = s.originalOf(ctx, hostID, s.hubProjects(ctx), *clone.Project)
		}
		if s.recordCopy(ctx, hostID, id, *clone.Project) {
			clone.Project.ID = id
		}
	}

	if p.Captain != nil {
		c := p.Captain
		c.HostID, c.ProjectID, c.WorktreeMode, c.WorktreePath = hostID, clone.Project.ID, "checkout", ""
		c.Branch = firstString(branch, clone.Project.DefaultBranch)
		return s.createLaunchThread(ctx, p)
	}
	t := p.Thread
	t.HostID, t.WorktreePath = hostID, ""
	if clone.Project != nil && p.Crew != nil && t.WorktreeMode == "worktree" {
		t.ProjectID, t.BaseBranch = clone.Project.ID, firstString(branch, clone.Project.DefaultBranch)
	} else if clone.Project != nil {
		t.ProjectID, t.WorktreeMode = clone.Project.ID, "checkout"
		t.BaseBranch = firstString(branch, clone.Project.DefaultBranch)
	} else {
		if t.ProjectID != "" {
			s.emitSetupProgress(p.ID, protocol.LaunchStepClone, "", "No Git remote, continuing in an empty workspace", "done", "")
		}
		t.ProjectID, t.WorktreeMode, t.BaseBranch = "", "scratch", ""
	}
	return s.createLaunchThread(ctx, p)
}

func (s *Server) createLaunchThread(ctx context.Context, p protocol.LaunchStartParams) (protocol.Thread, error) {
	var (
		th  protocol.Thread
		err error
	)
	if p.Crew != nil {
		s.emitSetupProgress(p.ID, protocol.LaunchStepThread, "", "", "running", "")
		if th, err = s.createCrewElsewhere(ctx, p); err != nil {
			return th, err
		}
	} else if p.Captain != nil {
		p.Captain.LaunchID = p.ID
		err = s.callLocal(ctx, protocol.MethodCaptainCreate, *p.Captain, &th)
		if th.Kind == "" {
			th.Kind = protocol.ThreadKindCaptain
		}
	} else {
		p.Thread.LaunchID = p.ID
		err = s.callLocal(ctx, protocol.MethodThreadCreate, *p.Thread, &th)
	}
	if err == nil && strings.TrimSpace(th.ID) == "" {
		err = errors.New("the host returned no thread")
	}
	if err == nil && th.Title == "" {
		th.Title = p.Title
	}
	return th, err
}

// cloneAndCreateProject clones a repository and registers it as a project on
// the same host, as one operation of the hub.
func (s *Server) cloneAndCreateProject(ctx context.Context, clone protocol.ProjectCloneParams, create protocol.ProjectCreateParams) (any, error) {
	var res protocol.ProjectCloneResult
	if err := s.callLocal(ctx, protocol.MethodProjectClone, clone, &res); err != nil {
		return nil, err
	}
	if strings.TrimSpace(res.Path) == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInternal, "the clone returned no path", false)
	}
	create.HostID, create.RootPath = clone.HostID, res.Path
	create.Name = firstString(create.Name, res.Checkout.RepoFullName, filepath.Base(res.Path))
	create.RepoURL = firstString(create.RepoURL, res.Checkout.RemoteURL, protocol.WithoutLogin(git.NormalizeCloneURL(clone.RemoteURL)))
	create.DefaultBranch = firstString(create.DefaultBranch, res.Checkout.DefaultBranch, res.Checkout.Branch)
	res.Project = &protocol.Project{}
	if err := s.callLocal(ctx, protocol.MethodProjectCreate, create, res.Project); err != nil {
		return nil, fmt.Errorf("register cloned project: %w", err)
	}
	if clone.SetUp && res.Project.Setup == nil {
		res.Project.Setup = s.suggestedSetup(ctx, clone.HostID, res.Path, res.Project.ID)
	}
	return res, nil
}

// suggestedSetup saves the scripts that are suggested for a project's folder.
// It returns nil if there are none, or if that fails: the client then tries
// itself, and can say why.
func (s *Server) suggestedSetup(ctx context.Context, hostID, path, projectID string) *protocol.ProjectSetup {
	// The project is there, so this isn't lost with the time for the clone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var insp protocol.ProjectInspectDirResult
	if s.callLocal(ctx, protocol.MethodProjectInspectDir, protocol.ProjectInspectDirParams{HostID: hostID, Path: path}, &insp) != nil ||
		insp.SuggestedInstallScript == "" && insp.SuggestedRunScript == "" {
		return nil
	}
	var setup protocol.ProjectSetup
	if s.callLocal(ctx, protocol.MethodProjectSetupUpdate, protocol.ProjectSetupUpdateParams{ProjectID: projectID,
		InstallScript: insp.SuggestedInstallScript, RunScript: insp.SuggestedRunScript}, &setup) != nil {
		return nil
	}
	return &setup
}

func branchNotPushed(branch string) error {
	return refuse(protocol.ErrCodePrecondition, "Branch %q isn't on the Git remote. Push it first.", branch)
}

var (
	gitSaid = regexp.MustCompile(`(?s)^git .*?\(exit -?\d+\): (.*)`)
	// What git, ssh and the Git host say about the cause.
	cloneCause = regexp.MustCompile(`(?i)^ssh: |no space left|quota exceeded|permission denied|host key verification failed|could not resolve|repository not found|access denied`)
)

// cloneFailure says in one sentence why git could not clone, without the
// command. Errors of others, such as a lost connection, are kept whole.
func cloneFailure(err error) *protocol.RPCError {
	const says = "Git could not clone the repository: "
	rpcErr := *mapRPCError(err)
	if strings.HasPrefix(rpcErr.Message, says) {
		return &rpcErr // project.clone has said it already.
	}
	m := gitSaid.FindStringSubmatch(rpcErr.Message)
	if m == nil {
		rpcErr.Message = "The repository could not be cloned: " + rpcErr.Message
		return &rpcErr
	}
	reason := "git gave no reason"
	lines := strings.Split(m[1], "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	// Git says only this when ssh ends. Its own words stand before.
	lines = slices.DeleteFunc(lines, func(l string) bool {
		return l == "" || strings.HasPrefix(l, "Cloning into ") || strings.HasPrefix(l, "Warning: ")
	})
	if i := slices.Index(lines, "fatal: Could not read from remote repository."); i > 0 {
		lines = lines[:i]
	}
	for _, tells := range []func(string) bool{
		cloneCause.MatchString,
		func(l string) bool { return strings.HasPrefix(l, "fatal: ") || strings.HasPrefix(l, "error: ") },
		func(string) bool { return true }, // Such as "signal: killed".
	} {
		i := slices.IndexFunc(lines, tells)
		if i < 0 {
			continue
		}
		reason = lines[i]
		for _, prefix := range []string{"remote: ", "fatal: ", "error: ", "ERROR: ", "ssh: "} {
			reason = strings.TrimPrefix(reason, prefix)
		}
		reason = strings.TrimRight(reason, ".:")
		break
	}
	rpcErr.Message = says + reason + "."
	return &rpcErr
}

func isMissingRemoteBranch(err error) bool {
	msg := strings.ToLower(err.Error())
	return slices.ContainsFunc([]string{"remote branch", "not found in upstream", "couldn't find remote ref", "could not find remote branch"},
		func(part string) bool { return strings.Contains(msg, part) })
}

// launchSandboxName makes a short slug of title.
func launchSandboxName(provider protocol.SandboxProviderID, title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	slug := strings.Join(words, "-")
	if slug == "" {
		return "nova-" + string(provider)
	}
	return strings.Trim(slug[:min(len(slug), 24)], "-")
}

// outlivesConnection reports whether the hub finishes method even when the
// client that asked for it disconnects. A phone drops its connection whenever
// it sleeps, and half-done work helps nobody. A cancel frame still stops it.
func outlivesConnection(method string) bool {
	switch method {
	case protocol.MethodProjectClone,
		protocol.MethodProjectCreate,
		protocol.MethodProjectDelete,
		protocol.MethodProjectSetFolder,
		protocol.MethodProjectSetupUpdate,
		protocol.MethodProjectSetupRun,
		protocol.MethodProjectGitHubSyncStart,
		protocol.MethodProjectGitHubSyncStop,
		protocol.MethodWorktreeEnsure,
		protocol.MethodWorktreeArchive,
		protocol.MethodThreadCreate,
		protocol.MethodThreadUpdate,
		protocol.MethodThreadStop,
		protocol.MethodThreadStopBackground,
		protocol.MethodThreadCompact,
		protocol.MethodThreadMoveHost,
		protocol.MethodCaptainCreate,
		protocol.MethodCaptainCrewStart,
		protocol.MethodMessageSend,
		protocol.MethodMessageRetry,
		protocol.MethodMessageEdit,
		protocol.MethodRequestResolve,
		protocol.MethodHostConnect,
		protocol.MethodSandboxCreate,
		protocol.MethodSandboxStart,
		protocol.MethodSandboxStop,
		protocol.MethodSandboxDelete,
		protocol.MethodThreadDelete,
		protocol.MethodSandboxFork,
		protocol.MethodSandboxSnapshotCreate,
		protocol.MethodSandboxSnapshotDelete,
		protocol.MethodGitCommit,
		protocol.MethodGitCommitFiles,
		protocol.MethodGitPush,
		protocol.MethodGitRevert,
		protocol.MethodProviderUpdateCLI:
		return true
	}
	return false
}
