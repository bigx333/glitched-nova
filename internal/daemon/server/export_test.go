package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// SetSandboxWaitPollIntervalForTest overrides sandboxWaitPollInterval for tests
// and returns a restore function.
func SetSandboxWaitPollIntervalForTest(d time.Duration) func() {
	orig := sandboxWaitPollInterval
	sandboxWaitPollInterval = d
	return func() {
		sandboxWaitPollInterval = orig
	}
}

// SetHungNovadPatienceForTest changes how long the user's start waits for a novad
// that doesn't answer, and how long between two questions.
func SetHungNovadPatienceForTest(patience, pause time.Duration) func() {
	oldPatience, oldPause := hungNovadPatience, hungNovadPause
	hungNovadPatience, hungNovadPause = patience, pause
	return func() { hungNovadPatience, hungNovadPause = oldPatience, oldPause }
}

// RecordOldCopiesForTest records the old copies in a list that a machine sent.
func (s *Server) RecordOldCopiesForTest(ctx context.Context, hostID string, there []protocol.Project) {
	s.recordOldCopies(ctx, hostID, there)
}

// AcknowledgeSubagentForTest sends a receipt after the peer has gone to sleep.
func (s *Server) AcknowledgeSubagentForTest(ctx context.Context, hostID, parentID, id string, at time.Time) error {
	return s.callSubagentPeer(ctx, hostID, peerSubagentRequest{ID: id, ParentID: parentID, Acknowledge: &at}, nil)
}

// ReapIdleSandboxesOnceForTest renews Boat machines and then runs a single idle
// sandbox reap pass, both at the given timestamp.
func (s *Server) ReapIdleSandboxesOnceForTest(ctx context.Context, now time.Time) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.renewBoats(ctx, now)
	s.reapIdleSandboxesOnce(ctx, now)
}

// SandboxIdleSince has a sandbox idle for d.
func (s *Server) SandboxIdleSince(hostID string, d time.Duration) {
	s.sandboxActivityMu.Lock()
	defer s.sandboxActivityMu.Unlock()
	s.sandboxLastActivity[hostID] = time.Now().Add(-d)
	delete(s.sandboxLastBusy, hostID)
}

// RenewBoatsForTest runs one pass of renewing Boat machines.
func (s *Server) RenewBoatsForTest(ctx context.Context, now time.Time) { s.renewBoats(ctx, now) }

// MeetSandboxesForTest runs one round of connecting to sandboxes that work.
func (s *Server) MeetSandboxesForTest(ctx context.Context) { s.meetSandboxes(ctx, time.Now()) }

// FindOldNovadsForTest runs one round of looking for setups that failed.
func (s *Server) FindOldNovadsForTest(ctx context.Context) { s.findOldNovads(ctx, time.Now()) }

// RestartDeadNovadsForTest runs one round of looking for machines without novad.
func (s *Server) RestartDeadNovadsForTest(ctx context.Context, clock func() time.Time) {
	s.restartDeadNovads(ctx, clock)
}

// AtStepForTest has f run when a message has got its machine "repaired",
// "prepared" or "connected", or found it "unreached".
func (s *Server) AtStepForTest(f func(step string)) { s.atStepForTest = f }

// HoldRepairForTest keeps the hub from starting any dead novad until release.
func (s *Server) HoldRepairForTest() (release func()) {
	s.novadRepair <- struct{}{}
	return func() { <-s.novadRepair }
}

// PrepareMessageHostForTest gets a machine ready for a message.
func (s *Server) PrepareMessageHostForTest(ctx context.Context, hostID string) error {
	_, err := s.prepareMessageHost(ctx, hostID)
	return err
}

// DeliverOnceForTest is one attempt to deliver a message that waits.
func (s *Server) DeliverOnceForTest(ctx context.Context, hostID string, p protocol.MessageSendParams) error {
	awake, err := s.wakeForWaiting(ctx, hostID, true)
	if err != nil {
		return err
	}
	return s.sendWaiting(awake, &store.WaitingMessage{HostID: hostID, Params: p})
}

// TryLockDeleteForTest takes what a delete of the sandbox holds, if it is free.
func (s *Server) TryLockDeleteForTest(sandboxID string) (unlock func(), ok bool) {
	return s.sandboxDeleteLocks.TryLock(sandboxID)
}

func (s *Server) WaitingForDelete(sandboxID string) int {
	return s.sandboxDeleteLocks.Waiting(sandboxID)
}

// WaitForAccountsForTest is what a run does before its session starts.
func (s *Server) WaitForAccountsForTest(ctx context.Context, adapter provider.ProviderAdapter) error {
	return poolRouter{s}.WaitForAccounts(ctx, adapter, "thread-1")
}

// SetHubAccountsWaitForTest changes how long a sandbox's first run waits.
func SetHubAccountsWaitForTest(d time.Duration) func() {
	orig := hubAccountsWait
	hubAccountsWait = d
	return func() { hubAccountsWait = orig }
}

// NoteSetupFailedForTest is what the hub does after a setup that failed.
func (s *Server) NoteSetupFailedForTest(ctx context.Context, hostID string) {
	s.noteSetupFailed(ctx, hostID)
}

// SetBeforeIdleStopForTest registers a hook invoked right after the reaper's
// idle snapshot and immediately before sleepSandboxHostIfIdle acquires the host lock.
func (s *Server) SetBeforeIdleStopForTest(fn func(hostID string)) {
	s.sandboxActivityMu.Lock()
	s.beforeIdleStopForTest = fn
	s.sandboxActivityMu.Unlock()
}

// CollectCrew asks a machine for news of its crew, as the hub does every second.
func (s *Server) CollectCrew(ctx context.Context, hostID string) { s.collectCrew(ctx, hostID) }

// CollectCrewBatch runs one collection with the test's context. The caller
// holds LockCrewOn so the periodic collector cannot take the next batch.
func (s *Server) CollectCrewBatch(ctx context.Context, hostID string) (int, int, error) {
	return s.collectCrewBatch(ctx, hostID)
}

// SettleCrewOn does what the hub does with the answer of a machine that has these
// reports and no crew. An older Nova doesn't say which threads have more.
func (s *Server) SettleCrewOn(ctx context.Context, hostID string, reports []store.CrewReport, waiting []string) error {
	before, err := s.crewLinksByThread(ctx, hostID)
	if err == nil {
		_, err = s.syncCrewLinks(ctx, hostID, crewCollectResponse{Reports: reports, Waiting: waiting}, before)
	}
	return err
}

// TellSender tells the agent that sent m why it isn't delivered.
func (s *Server) TellSender(ctx context.Context, m store.WaitingMessage, reason string) error {
	return s.tellSender(ctx, m, reason)
}

// ClaimThread asks the hub for the crew of threadID, as a machine that lies
// about which thread asks.
func (s *Server) ClaimThread(ctx context.Context, threadID string) error {
	raw, _ := json.Marshal(protocol.IDParams{ID: threadID})
	_, err := s.callHub(ctx, hubCall{Method: protocol.MethodCaptainCrewList, Params: raw, ThreadID: threadID, Mode: protocol.PermissionFullAccess,
		Captain: &store.CaptainCard{Thread: protocol.Thread{ID: threadID, Kind: protocol.ThreadKindCaptain, PermissionMode: protocol.PermissionFullAccess}}})
	return err
}

// LockPlacement stands in for a Captain or crew that is being placed on a machine.
func (s *Server) LockPlacement(hostID string) (unlock func()) { return s.placements.locks.Lock(hostID) }

// WaitingForPlacement returns how many wait for that lock.
func (s *Server) WaitingForPlacement(hostID string) int { return s.placements.locks.Waiting(hostID) }

// CaptainStartsOn reports whether a Captain is being made on a machine.
func (s *Server) CaptainStartsOn(hostID string) bool { return s.placements.arriving(hostID, false) }

// AnyLeft reports whether threads keep a sandbox in use without those leaving.
var AnyLeft = anyLeft

// CollectLastNews collects all from a machine, as before its deletion.
func (s *Server) CollectLastNews(ctx context.Context, hostID string) error {
	return s.collectLastNews(ctx, hostID)
}

// TellCrewToLeave corrects a machine that still has a thread as crew.
func (s *Server) TellCrewToLeave(ctx context.Context, hostID string, l store.CrewLink) {
	s.tellCrewToLeave(ctx, hostID, l)
}

// OpenConns counts the connections of clients.
func (s *Server) OpenConns() int {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return len(s.conns)
}

// LockCrewOn holds up collections from a machine, as a joining thread does.
func (s *Server) LockCrewOn(hostID string) (unlock func()) {
	return s.subagentPeerLocks.Lock("crew:" + hostID)
}

// SandboxIsFresh reports whether a sandbox still counts as used by its launch only.
func (s *Server) SandboxIsFresh(hostID string) bool {
	_, fresh := s.freshSandboxes.Load(hostID)
	return fresh
}

// SandboxIsBlocked looks at the block without being work itself.
func (s *Server) SandboxIsBlocked(hostID string) bool {
	s.sandboxGate.mu.Lock()
	defer s.sandboxGate.mu.Unlock()
	return s.sandboxGate.blockedLocked(hostID, "") != nil
}

// BlockSandbox keeps new work off a sandbox, as the launch that sets it up does.
func (s *Server) BlockSandbox(hostID, launchID string) (end func()) {
	return s.sandboxGate.block(hostID, launchID, time.Now().Add(time.Minute)).end
}

// SetSandboxCleanupLimit returns a function that restores the old limit.
func SetSandboxCleanupLimit(d time.Duration) (restore func()) {
	old := sandboxCleanupLimit
	sandboxCleanupLimit = d
	return func() { sandboxCleanupLimit = old }
}

// SandboxLaunchTimeout is how long the launch of a sandbox may take.
const SandboxLaunchTimeout = sandboxLaunchTimeout

// CleanUpAfterFailedCaptain is what the hub does when the first Captain of a new
// sandbox could not start.
func (s *Server) CleanUpAfterFailedCaptain(hostID, captainID string) {
	s.maybeTeardownEmptyEphemeralSandbox(hostID, captainID)
}

// TakeOffSandbox deletes threads on a sandbox that is about to be deleted.
var TakeOffSandbox = takeOffSandbox

// CheckCaptains looks for Captains that are gone from their machines, as the
// hub does now and then.
func (s *Server) CheckCaptains(ctx context.Context) { s.checkCaptains(ctx) }

// RememberThread caches where a thread is, as a machine's own list may claim.
func (s *Server) RememberThread(th protocol.Thread, hostID string) {
	s.rememberRemoteThreadInfo(th, hostID)
}

// MakeCaptain has create make a Captain on another machine, whatever ID that answers.
func (s *Server) MakeCaptain(ctx context.Context, hostID string, create func(id string) (string, error)) error {
	return s.makeCaptain(ctx, hostID, "Captain", protocol.PermissionFullAccess, create)
}

func (s *Server) RememberRemoteThread(threadID, hostID string) {
	s.rememberRemoteThread(threadID, hostID)
}

// RememberRoute caches a host that knows the way to a thread.
func (s *Server) RememberRoute(threadID, hostID string) {
	s.remoteIndexMu.Lock()
	defer s.remoteIndexMu.Unlock()
	s.threadRoutes[threadID] = hostID
}

// PublishRemoteHint relays a hint of another machine to the clients.
func (s *Server) PublishRemoteHint(h protocol.HintEvent) {
	s.publishRemoteRealtime(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &h})
}

func (s *Server) ThreadGone(ctx context.Context, h protocol.HintEvent) protocol.HintEvent {
	return s.threadGone(ctx, h)
}

func (s *Server) SaveVisualCopy(ctx context.Context, hostID string, a protocol.VisualArtifact, data []byte) error {
	return s.saveVisualCopy(ctx, hostID, a, data, a.ContentType)
}

// RemoteThreadHost is the machine that calls about a thread go to.
func (s *Server) RemoteThreadHost(threadID string) string {
	s.remoteIndexMu.RLock()
	defer s.remoteIndexMu.RUnlock()
	return s.remoteThreads[threadID]
}

func (s *Server) DropEmptyDeletedMachine(ctx context.Context, hostID string) {
	s.dropEmptyDeletedMachine(ctx, hostID)
}

// ForgetThreadOf removes what the hub has of a thread on a machine.
func (s *Server) ForgetThreadOf(ctx context.Context, hostID, id string) error {
	return s.forgetThreadOf(ctx, hostID, id)
}

func (s *Server) NoCaptainOn(ctx context.Context, hostID, captainID string) error {
	return s.noCaptainOn(ctx, hostID, captainID)
}

// TryLockDelivery holds off the next delivery pass if none is running.
func (s *Server) TryLockDelivery(hostID string) (unlock func(), ok bool) {
	return s.subagentPeerLocks.TryLock("deliver:" + hostID)
}

// DeliverWaiting has what waits for a machine tried now.
func (s *Server) DeliverWaiting(hostID string) { s.deliverWaiting(hostID) }

// SetWaitingPauses sets the pauses between the tries to deliver what waits for
// a machine. It must come before the first message.
func (s *Server) SetWaitingPauses(pauses ...time.Duration) {
	s.waiting.pauses = append([]time.Duration{}, pauses...)
}

// MachineOnline is what a new connection to a machine does.
func (s *Server) MachineOnline(hostID string) { _ = s.retryWaiting(s.bgCtx, hostID, "") }

// WithoutURLSecrets is for the log, WhyNotReached for the user.
var (
	WithoutURLSecrets = client.WithoutURLSecrets
	WhyNotReached     = whyNotReached
)

// CallHubAs passes an agent's call on to the hub without the checks here.
func (s *Server) CallHubAs(ctx context.Context, captain protocol.Thread, method string, params any) error {
	raw, _ := json.Marshal(params)
	_, err := s.callHub(ctx, hubCall{Method: method, Params: raw, ThreadID: captain.ID, Mode: protocol.PermissionFullAccess, Captain: &store.CaptainCard{Thread: captain}})
	return err
}

// SendToCrewWith has this VM ask the hub to send crew a message with an
// attachment, whether or not it has the file or says which one it is.
func (s *Server) SendToCrewWith(ctx context.Context, captain protocol.Thread, threadID, attachmentID string, files ...protocol.Attachment) error {
	raw, _ := json.Marshal(protocol.MessageSendParams{ThreadID: threadID, Text: "Never", AttachmentIDs: []string{attachmentID}})
	_, err := s.callHub(ctx, hubCall{Method: protocol.MethodMessageSend, Params: raw, ThreadID: captain.ID, Mode: protocol.PermissionFullAccess,
		Captain: &store.CaptainCard{Thread: captain}, Files: files})
	return err
}

// AskForCaptain asks the hub for a Captain on record, for an agent whose thread is
// own. placed is the ID of a captainAsk; an older novad has none.
func (s *Server) AskForCaptain(ctx context.Context, own protocol.Thread, placed string) error {
	raw, err := json.Marshal(protocol.CaptainCreateParams{Title: "Spock"})
	if err != nil {
		return err
	}
	_, err = s.callHub(ctx, hubCall{Method: protocol.MethodCaptainCreate, Params: raw, ThreadID: own.ID, Mode: protocol.PermissionSupervised, Captain: &store.CaptainCard{Thread: own}, Placed: placed})
	return err
}

// ForgetCaptainPath makes this an older hub, which sandboxes that connect from now
// on can't ask whether an agent may make a Captain.
func (s *Server) ForgetCaptainPath() {
	s.pool.SetRelayHandler(hubRPCPrefix, func(w http.ResponseWriter, r *http.Request, hostID string) {
		if r.URL.Path == hubCaptainPath {
			http.NotFound(w, r)
			return
		}
		s.serveHubRPC(w, r, hostID)
	})
}

// DisownSandboxes answers sandboxes that connect from now on as a hub that doesn't
// manage them.
func (s *Server) DisownSandboxes() {
	s.pool.SetRelayHandler(hubRPCPrefix, func(w http.ResponseWriter, _ *http.Request, _ string) {
		http.Error(w, "not a managed sandbox", http.StatusForbidden)
	})
}

// NoteSandboxGone records that the provider of a sandbox no longer has it.
func (s *Server) NoteSandboxGone(ctx context.Context, h protocol.Host) { s.noteSandboxGone(ctx, h) }

// DropSandbox removes a sandbox after its provider deleted it.
func (s *Server) DropSandbox(ctx context.Context, h protocol.Host) error {
	return s.dropSandboxKeepingChats(ctx, h, true)
}

// DeletedName is the name of the deleted machine that calls to hostID are
// refused for, or "".
func (s *Server) DeletedName(hostID string) string { return s.Deleted(hostID).Name }

func (s *Server) Deleted(hostID string) protocol.DeletedMachine {
	m, _ := s.deletedMachine(hostID)
	return m
}

// ForgetKept is a request to forget m that waited for another one.
func (s *Server) ForgetKept(ctx context.Context, m protocol.DeletedMachine) error {
	return s.whileKept(m, func() error { return s.forgetKept(ctx, m) })
}

// ForkForTest lets the test cancel the request as soon as boot starts.
func (s *Server) ForkForTest(ctx context.Context, p protocol.SandboxForkParams) error {
	raw, _ := json.Marshal(p)
	_, err := s.handleSandboxRPC(ctx, protocol.Request{Method: protocol.MethodSandboxFork, Params: raw})
	return err
}

// CleanUpLate deletes a sandbox whose setup failed, as a cleanup does that hung
// until its block ran out or, if inTime, until just before.
func (s *Server) CleanUpLate(ctx context.Context, h protocol.Host, inTime bool) error {
	block := s.sandboxGate.block(h.ID, "", time.Now().Add(time.Minute))
	defer block.end()
	if !inTime {
		block.end()
	}
	return s.destroyFailedSetup(ctx, h, block)
}

// LockLifecycle stands in for a start, wake or stop of a sandbox.
func (s *Server) LockLifecycle(sandboxID string) (unlock func()) {
	return s.sandboxLifecycleLocks.Lock(sandboxID)
}

func (s *Server) LifecycleLocked(sandboxID string) bool {
	if unlock, ok := s.sandboxLifecycleLocks.TryLock(sandboxID); ok {
		unlock()
		return false
	}
	return true
}

// WaitingForLifecycle counts the calls that wait for LockLifecycle.
func (s *Server) WaitingForLifecycle(sandboxID string) int {
	return s.sandboxLifecycleLocks.Waiting(sandboxID)
}

// CreateCrewElsewhere is one try of a crew launch on a machine that is there.
func (s *Server) CreateCrewElsewhere(ctx context.Context, p protocol.LaunchStartParams) error {
	_, err := s.createCrewElsewhere(ctx, p)
	return err
}

// WaitingForCollection returns how many wait until the crew on a machine have
// been collected.
func (s *Server) WaitingForCollection(hostID string) int {
	return s.subagentPeerLocks.Waiting("crew:" + hostID)
}

// ResolveTargets finds the threads of an agent's call as if it had just come in.
// It returns the check, and the function that carries out what that let through.
func (s *Server) ResolveTargets(ctx context.Context, agentThreadID string, req protocol.Request) (check, carryOut func() error) {
	ctx, mayAct := s.resolveTargets(withAgentThread(withRPCScope(ctx, protocol.ScopeAgent), agentThreadID), req)
	check = func() (err error) {
		req, err = s.holdAgentRPC(ctx, req, mayAct)
		return err
	}
	return check, func() error {
		_, err := s.dispatchRPC(ctx, req)
		return err
	}
}

func ActsOn(method string) bool {
	_, ok := actsOn[method]
	return ok
}

// ForgetAnswer is what follows the delivery of the answer commandID.
func (s *Server) ForgetAnswer(commandID string) { s.forgetAnswer(commandID) }

// HoldCrewOn keeps a repeated start of crew on hostID, and collections there, waiting.
func (s *Server) HoldCrewOn(hostID string) (letGo func()) {
	return s.subagentPeerLocks.Lock("crew:" + hostID)
}

// ArchiveStoppedCrew is what a collection does that has the thread of a stopped start.
func (s *Server) ArchiveStoppedCrew(threadID string) { s.archiveStoppedCrew(threadID) }

// RawHubSettings is all that the hub answers this sandbox about its settings and
// models.
func (s *Server) RawHubSettings(ctx context.Context, models ...string) (string, error) {
	body, _ := json.Marshal(hubSettingsAsk{models})
	_, raw, err := s.askHub(ctx, hubCallWait, hubSettingsPath, body)
	return string(raw), err
}

// StallHubSettings has this hub never answer sandboxes that connect from now on
// about its settings.
func (s *Server) StallHubSettings() {
	s.pool.SetRelayHandler(hubRPCPrefix, func(w http.ResponseWriter, r *http.Request, hostID string) {
		if r.URL.Path == hubSettingsPath {
			<-r.Context().Done()
			return
		}
		s.serveHubRPC(w, r, hostID)
	})
}

// AgentSettings is what an agent that starts here gets of its hub's settings.
func (s *Server) AgentSettings(ctx context.Context, driverID, model string) provider.AgentSettings {
	return s.agentSettings(ctx, driverID, model)
}

// WhileNoSecretsAreSavedForTest lets a test change the file of the machines' tokens.
func (s *Server) WhileNoSecretsAreSavedForTest(change func()) {
	s.hostSecrets.mu.Lock()
	defer s.hostSecrets.mu.Unlock()
	change()
}

// ResumesAfterLimit is whether runs here go on by themselves after a usage limit.
func (s *Server) ResumesAfterLimit(ctx context.Context) bool {
	prefs, err := s.store.GetPreferences(ctx)
	return err == nil && prefs.AutoResumeAfterLimitEnabled()
}

// CopyHistoryForTest copies the chat of a thread on hostID, which cli reaches, as
// the hub does in the background.
func (s *Server) CopyHistoryForTest(ctx context.Context, hostID, threadID string, cli *client.Client) error {
	return s.fetchAndCacheRemoteThreadHistory(ctx, hostID, cli, threadID, remoteHistoryFetchOptions{})
}

// ForgetSeenRunningForTest has the hub ask the provider about its machines again.
func (s *Server) ForgetSeenRunningForTest() { s.sandboxSeenRunning.Clear() }
