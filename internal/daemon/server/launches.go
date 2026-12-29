package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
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
}

type launchItem struct {
	store.LaunchRecord
	cancel context.CancelFunc // set until its work ends
	hostID string             // sandbox made for it, likewise
}

func newLaunchManager(s *Server) *launchManager {
	return &launchManager{s: s, items: make(map[string]*launchItem)}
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
		if rec.Launch.Status == protocol.LaunchRunning {
			it.Launch.Fail("The hub restarted during setup. Retry to start again.", now)
			it.Launch.Rev++
			_ = m.s.store.SaveLaunch(context.Background(), it.LaunchRecord)
		}
	}
	m.pruneLocked(now)
}

func (m *launchManager) pruneLocked(now time.Time) {
	for id, it := range m.items {
		age := now.Sub(it.Launch.UpdatedAt)
		if (it.Launch.Status == protocol.LaunchDone && age > keepDoneLaunch) ||
			(it.Launch.Status == protocol.LaunchFailed && age > keepFailedLaunch) ||
			(it.Launch.Status == protocol.LaunchDismissed && age > keepDismissedLaunch) {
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
	if err := m.s.store.SaveLaunch(context.Background(), it.LaunchRecord); err != nil {
		return protocol.Launch{}, err
	}
	m.items[p.ID] = it
	m.publishLocked(it.Launch)
	m.runLocked(it)
	return copyLaunch(it.Launch), nil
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
		it.hostID = hostID
	}
}

// settingUp reports whether hostID is the sandbox of an unfinished launch,
// which deletes it when it fails.
func (m *launchManager) settingUp(hostID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if hostID != "" && it.hostID == hostID {
			return true
		}
	}
	return false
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

func (m *launchManager) runLocked(it *launchItem) {
	timeout := launchTimeout
	if _, ok := protocol.ParseCloudProviderHostID(it.Launch.HostID); ok {
		timeout = sandboxLaunchTimeout
	}
	ctx, cancel := context.WithTimeout(m.s.bgCtx, timeout)
	it.cancel = cancel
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
	it.cancel, it.hostID = nil, ""
	if it.Launch.Status != protocol.LaunchRunning {
		return // dismissed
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
}

func (s *Server) handleLaunchRPC(req protocol.Request) (any, error) {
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

	var (
		project  protocol.Project
		cloneURL string
	)
	if projectID != "" {
		if err := s.callLocal(ctx, protocol.MethodProjectGet, protocol.IDParams{ID: projectID}, &project); err != nil {
			return protocol.Thread{}, err
		}
		cloneURL = protocol.ProjectCloneURL(project)
	}
	if p.Captain != nil && cloneURL == "" {
		return protocol.Thread{}, errors.New("selected project has no Git remote URL to clone into the sandbox")
	}

	var sb protocol.SandboxCreateResult
	if err := s.callLocal(ctx, protocol.MethodSandboxCreate, protocol.SandboxCreateParams{
		ProviderID: provider,
		Name:       launchSandboxName(provider, p.Title),
		RepoURL:    cloneURL,
		Ephemeral:  true,
		LaunchID:   p.ID,
	}, &sb); err != nil {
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
		_ = s.destroyFailedSetup(cleanCtx, host) // Listed with the error.
	}
	return th, err
}

func (s *Server) launchInSandbox(ctx context.Context, p protocol.LaunchStartParams, hostID string, project protocol.Project, cloneURL, branch string) (protocol.Thread, error) {
	if hostID == "" {
		return protocol.Thread{}, errors.New("the sandbox has no host to connect to")
	}
	s.emitSetupProgress(p.ID, protocol.LaunchStepSandbox, "", "Sandbox ready", "done", "")

	var clone protocol.ProjectCloneResult
	var cloneErr error
	if cloneURL != "" {
		req := protocol.ProjectCloneParams{
			HostID: hostID, RemoteURL: cloneURL, Branch: branch, LaunchID: p.ID,
			CreateProject: &protocol.ProjectCreateParams{Name: project.Name, DefaultBranch: branch},
		}
		cloneErr = s.callLocal(ctx, protocol.MethodProjectClone, req, &clone)
		if cloneErr != nil && branch != "" && isMissingRemoteBranch(cloneErr) {
			// The branch may exist only on the hub. Use the remote's default.
			req.Branch, req.CreateProject.DefaultBranch, branch = "", "", ""
			cloneErr = s.callLocal(ctx, protocol.MethodProjectClone, req, &clone)
		}
	}
	if err := ctx.Err(); err != nil {
		return protocol.Thread{}, err
	}

	if p.Captain != nil {
		if cloneErr != nil {
			return protocol.Thread{}, cloneErr
		}
		c := p.Captain
		c.HostID, c.ProjectID, c.WorktreeMode, c.WorktreePath = hostID, clone.Project.ID, "checkout", ""
		c.Branch = firstString(branch, clone.Project.DefaultBranch)
		return s.createLaunchThread(ctx, p)
	}
	t := p.Thread
	t.HostID, t.WorktreePath = hostID, ""
	if clone.Project != nil {
		t.ProjectID, t.WorktreeMode = clone.Project.ID, "checkout"
		t.BaseBranch = firstString(branch, clone.Project.DefaultBranch)
	} else {
		if t.ProjectID != "" {
			detail := "No Git remote, continuing in an empty workspace"
			if cloneErr != nil {
				detail = "Clone failed, continuing in an empty workspace: " + mapRPCError(cloneErr).Message
			}
			s.emitSetupProgress(p.ID, protocol.LaunchStepClone, "", detail, "done", "")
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
	if p.Captain != nil {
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
	create.RepoURL = firstString(create.RepoURL, res.Checkout.RemoteURL, git.RedactURL(git.NormalizeCloneURL(clone.RemoteURL)))
	create.DefaultBranch = firstString(create.DefaultBranch, res.Checkout.DefaultBranch, res.Checkout.Branch)
	res.Project = &protocol.Project{}
	if err := s.callLocal(ctx, protocol.MethodProjectCreate, create, res.Project); err != nil {
		return nil, fmt.Errorf("register cloned project: %w", err)
	}
	return res, nil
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
		protocol.MethodProjectSetupUpdate,
		protocol.MethodWorktreeEnsure,
		protocol.MethodWorktreeArchive,
		protocol.MethodThreadCreate,
		protocol.MethodThreadUpdate,
		protocol.MethodThreadStop,
		protocol.MethodThreadCompact,
		protocol.MethodThreadMoveHost,
		protocol.MethodCaptainCreate,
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
		protocol.MethodGitPush,
		protocol.MethodGitRevert,
		protocol.MethodProviderUpdateCLI:
		return true
	}
	return false
}
