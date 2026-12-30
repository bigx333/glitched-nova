package state

import (
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// BoatStatus combines the VM lifecycle with Nova's connection to its daemon.
// An unavailable connection alone never means that Boat has archived the VM.
type BoatStatus struct {
	Label      string
	Detail     string
	Tone       theme.Tone
	CanWake    bool
	CanConnect bool
	DeferReads bool
}

// IsSleeping reports whether the Boat machine is archived or currently archiving.
func (b BoatStatus) IsSleeping() bool {
	return b.Label == "Sleeping" || b.Label == "Going to sleep"
}

// Icon returns the SF Symbol name representing this Boat machine state.
func (b BoatStatus) Icon() string {
	if b.IsSleeping() {
		return "moon.zzz"
	}
	return "cloud"
}

// IsBoatWaking reports whether a manual wake or reconnect request is currently
// in flight for hostID.
func (s *AppState) IsBoatWaking(hostID string) bool {
	if s == nil || hostID == "" {
		return false
	}
	return s.boatWaking[strings.TrimSpace(hostID)]
}

// SetBoatWaking records whether a manual wake or reconnect request is in flight
// for hostID so every status surface (sidebar, header, banner, footer) enters
// Waking/Connecting together and rejects duplicate clicks.
func (s *AppState) SetBoatWaking(hostID string, waking bool) {
	if s == nil {
		return
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return
	}
	if waking {
		if s.boatWaking[hostID] {
			return
		}
		if s.boatWaking == nil {
			s.boatWaking = make(map[string]bool)
		}
		s.boatWaking[hostID] = true
	} else {
		if !s.boatWaking[hostID] {
			return
		}
		delete(s.boatWaking, hostID)
	}
	s.Touch(DomainData)
}

func applyBoatWaking(status BoatStatus, waking bool) BoatStatus {
	if !waking {
		return status
	}
	if status.CanWake {
		return BoatStatus{Label: "Waking", Detail: "Waiting for the Boat machine and Nova to be ready.", Tone: theme.ToneWarning, DeferReads: true}
	}
	if status.CanConnect {
		return BoatStatus{Label: "Connecting", Detail: "Connecting to Nova on Boat.", Tone: theme.ToneWarning, DeferReads: true}
	}
	return status
}

func (s *AppState) BoatHostStatus(hostID string) BoatStatus {
	if m, gone := s.DeletedMachine(hostID); gone {
		return deletedMachineStatus(m)
	}
	if s == nil || !s.IsRemoteHost(hostID) || s.IsCloudProviderHost(hostID) {
		return BoatStatus{}
	}
	waking := s.IsBoatWaking(hostID)
	h, _ := s.HostByID(hostID)
	if h != nil && h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderBoat && h.Sandbox.SandboxState != "" {
		return applyBoatWaking(boatStatus(h.Sandbox.SandboxState, h), waking)
	}
	for _, sb := range s.Sandboxes {
		if sb.ProviderID == protocol.SandboxProviderBoat && (sb.HostID == hostID || sb.ID == hostID) {
			return applyBoatWaking(boatStatus(sb.State, h), waking)
		}
	}
	if h != nil && h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderBoat {
		return applyBoatWaking(boatStatus("", h), waking)
	}
	return BoatStatus{}
}

func (s *AppState) BoatSandboxStatus(sb protocol.SandboxInstance) BoatStatus {
	if sb.ProviderID != protocol.SandboxProviderBoat {
		return BoatStatus{}
	}
	var host *protocol.Host
	if sb.HostID != "" {
		host, _ = s.HostByID(sb.HostID)
	}
	waking := s.IsBoatWaking(sb.HostID) || s.IsBoatWaking(sb.ID)
	return applyBoatWaking(boatStatus(sb.State, host), waking)
}

func boatStatus(vm string, h *protocol.Host) BoatStatus {
	var conn protocol.HostStatus
	var lastErr string
	if h != nil {
		conn, lastErr = h.Status, h.LastError
	}
	vm = strings.ToLower(strings.TrimSpace(vm))
	sleeping := vm == "stopped" || vm == "stopping" || conn == protocol.HostStatusStopped
	switch {
	case vm == "deleted":
		return BoatStatus{Label: "Deleted", Detail: "This machine was deleted on Boat.", Tone: theme.ToneDanger, DeferReads: true}
	case conn == protocol.HostStatusError && (sleeping || vm == "starting"):
		if lastErr == "" {
			lastErr = "Boat could not wake this machine. Choose Wake to try again."
		}
		return BoatStatus{Label: "Wake failed", Detail: lastErr, Tone: theme.ToneDanger, CanWake: true, DeferReads: true}
	case vm == "error":
		return BoatStatus{Label: "Error", Detail: lastErr, Tone: theme.ToneDanger, DeferReads: true}
	case conn == protocol.HostStatusError:
		return BoatStatus{Label: "Connection failed", Detail: lastErr, Tone: theme.ToneDanger, CanConnect: true, DeferReads: true}
	case (conn == protocol.HostStatusConnecting && sleeping) || vm == "starting":
		return BoatStatus{Label: "Waking", Detail: "Waiting for the Boat machine and Nova to be ready.", Tone: theme.ToneWarning, DeferReads: true}
	case vm == "stopping":
		return BoatStatus{Label: "Going to sleep", Detail: "Sending a message will wake this machine after it finishes archiving.", Tone: theme.ToneWarning, DeferReads: true}
	case sleeping:
		return BoatStatus{Label: "Sleeping", Detail: "Send a message to wake this machine, or choose Wake to reconnect.", Tone: theme.ToneNeutral, CanWake: true, DeferReads: true}
	case conn == protocol.HostStatusConnecting || conn == protocol.HostStatusProvisioning:
		return BoatStatus{Label: "Connecting", Detail: "Connecting to Nova on Boat.", Tone: theme.ToneWarning, DeferReads: true}
	case conn == protocol.HostStatusOffline && vm == "running":
		return BoatStatus{Label: "Awake", Detail: "The machine is awake. Send a message or choose Connect to reconnect Nova.", Tone: theme.ToneWarning, CanConnect: true, DeferReads: true}
	case conn == protocol.HostStatusOffline:
		return BoatStatus{Label: "Disconnected", Detail: "Nova is offline. Sending a message checks Boat and reconnects.", Tone: theme.ToneWarning, CanConnect: true, DeferReads: true}
	case conn == protocol.HostStatusOnline || vm == "running":
		return BoatStatus{Label: "Awake", Detail: "The Boat machine is running.", Tone: theme.ToneSuccess}
	default:
		return BoatStatus{Label: "Unknown", Detail: "Waiting for machine status from Boat.", Tone: theme.ToneNeutral}
	}
}

func (s *AppState) ThreadBoatStatus(threadID string) BoatStatus {
	return s.BoatHostStatus(s.threadHostID(threadID))
}

// MachineAsleep reports whether a sandbox, of any provider, is known to be
// asleep or not to answer. The hub wakes a sleeping one that isn't Boat's for
// every call that needs it, also for a mere read: don't start one for what the
// user didn't ask for.
func (s *AppState) MachineAsleep(hostID string) bool {
	if s.BoatHostStatus(hostID).DeferReads {
		return true
	}
	stopped := func(vm string) bool {
		vm = strings.ToLower(strings.TrimSpace(vm))
		return vm == "stopped" || vm == "stopping"
	}
	// The sandboxes come apart from the hosts and can be newer.
	if hostID != "" && slices.ContainsFunc(s.Sandboxes, func(sb protocol.SandboxInstance) bool {
		return (sb.HostID == hostID || sb.ID == hostID) && stopped(sb.State)
	}) {
		return true
	}
	h, ok := s.HostByID(hostID)
	if !ok || h.Kind != protocol.HostKindSandbox && h.Transport != protocol.HostTransportSandbox {
		return false
	}
	return h.Status == protocol.HostStatusStopped || h.Sandbox != nil && stopped(h.Sandbox.SandboxState)
}

// SandboxStatus returns the live lifecycle badge for any managed sandbox host
// (Boat or Docker). For Docker sandboxes, only sleep/wake transitions return a
// status and DeferReads stays false because Docker auto-wakes transparently.
func (s *AppState) SandboxStatus(hostID string) BoatStatus {
	if status := s.BoatHostStatus(hostID); status.Label != "" {
		return status
	}
	if s == nil || !s.IsRemoteHost(hostID) || s.IsCloudProviderHost(hostID) {
		return BoatStatus{}
	}
	h, ok := s.HostByID(hostID)
	if !ok || h.Sandbox == nil || h.Sandbox.ProviderID != protocol.SandboxProviderDocker {
		return BoatStatus{}
	}
	waking := s.IsBoatWaking(hostID)
	vm := strings.ToLower(strings.TrimSpace(h.Sandbox.SandboxState))
	sleeping := vm == "stopped" || vm == "stopping" || h.Status == protocol.HostStatusStopped
	startable := sleeping || vm == "starting" || vm == "error" || h.Status == protocol.HostStatusError
	switch {
	case vm == "starting" || ((waking || h.Status == protocol.HostStatusConnecting || h.Status == protocol.HostStatusProvisioning) && startable):
		return BoatStatus{Label: "Waking", Detail: "Waking Docker sandbox.", Tone: theme.ToneWarning}
	case vm == "stopping":
		return BoatStatus{Label: "Going to sleep", Detail: "Wakes automatically on message.", Tone: theme.ToneWarning}
	case sleeping:
		return BoatStatus{Label: "Sleeping", Detail: "Wakes automatically on message.", Tone: theme.ToneNeutral}
	default:
		return BoatStatus{}
	}
}

func (s *AppState) ThreadSandboxStatus(threadID string) BoatStatus {
	return s.SandboxStatus(s.threadHostID(threadID))
}

// SandboxProblem is what is wrong with a sandbox, or with its connection while
// that is up.
func (s *AppState) SandboxProblem(sb protocol.SandboxInstance) string {
	if sb.LastError == "" && sb.HostID != "" {
		if h, ok := s.HostByID(sb.HostID); ok && h.Status == protocol.HostStatusOnline {
			return h.LastError
		}
	}
	return sb.LastError
}

// SandboxInstanceStatus returns the live lifecycle status for a sandbox card in
// Machines & sandboxes (combining sandbox state with live host connection state).
func (s *AppState) SandboxInstanceStatus(sb protocol.SandboxInstance) BoatStatus {
	if sb.ProviderID == protocol.SandboxProviderBoat {
		return s.BoatSandboxStatus(sb)
	}
	if sb.ProviderID != protocol.SandboxProviderDocker {
		return BoatStatus{}
	}
	var conn protocol.HostStatus
	if s != nil && sb.HostID != "" {
		if h, ok := s.HostByID(sb.HostID); ok {
			conn = h.Status
		}
	}
	waking := s != nil && (s.IsBoatWaking(sb.HostID) || s.IsBoatWaking(sb.ID))
	vm := strings.ToLower(strings.TrimSpace(sb.State))
	sleeping := vm == "stopped" || vm == "stopping" || conn == protocol.HostStatusStopped
	startable := sleeping || vm == "starting" || vm == "error" || conn == protocol.HostStatusError
	switch {
	case vm == "starting" || ((waking || conn == protocol.HostStatusConnecting || conn == protocol.HostStatusProvisioning) && startable):
		return BoatStatus{Label: "Waking", Detail: "Waking Docker sandbox.", Tone: theme.ToneWarning}
	case vm == "stopping":
		return BoatStatus{Label: "Going to sleep", Detail: "Wakes automatically on message.", Tone: theme.ToneWarning}
	case sleeping:
		return BoatStatus{Label: "Sleeping", Detail: "Wakes automatically on message.", Tone: theme.ToneNeutral, CanWake: true}
	default:
		return BoatStatus{}
	}
}

// An archive already in progress can take two minutes before resume, boot
// and novad setup can even begin. Keep the usual deadline for other hosts.
const BoatWakeTimeout = 2*time.Minute + SandboxProvisionTimeout

func (s *AppState) MessageTimeout(threadID string, fallback time.Duration) time.Duration {
	// A machine that isn't known yet may be asleep, too.
	hostID := s.threadHostID(threadID)
	_, known := s.HostByID(hostID)
	if s.BoatHostStatus(hostID).Label != "" || s.IsRemoteHost(hostID) && !known {
		return BoatWakeTimeout
	}
	return fallback
}
