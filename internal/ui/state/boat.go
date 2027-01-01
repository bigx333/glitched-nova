package state

import (
	"context"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// MachineStatus combines a sandbox's lifecycle with Nova's connection to it.
type MachineStatus struct {
	Label      string
	Detail     string
	Tone       theme.Tone
	CanWake    bool
	CanConnect bool
	DeferReads bool
}

// IsSleeping reports whether the machine is asleep or going to sleep.
func (b MachineStatus) IsSleeping() bool {
	return b.Label == "Sleeping" || b.Label == "Going to sleep"
}

// WakeLabel is the action that makes live reads possible, if there is one.
func (b MachineStatus) WakeLabel() string {
	if b.CanWake {
		return "Wake"
	}
	if b.CanConnect {
		return "Connect"
	}
	return ""
}

// Icon returns the SF Symbol name representing this machine state.
func (b MachineStatus) Icon() string {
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
	_, waking := s.machineWaking[strings.TrimSpace(hostID)]
	return waking
}

// SetBoatWaking records whether a manual wake or reconnect request is in flight
// for hostID so every status surface (sidebar, header, banner, footer) enters
// Waking/Connecting together and rejects duplicate clicks.
func (s *AppState) SetBoatWaking(hostID string, waking bool) {
	if s == nil {
		return
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" || s.IsBoatWaking(hostID) == waking {
		return
	}
	if waking {
		if s.machineWaking == nil {
			s.machineWaking = make(map[string][]func())
		}
		s.machineWaking[hostID] = nil
	} else {
		delete(s.machineWaking, hostID)
	}
	s.Touch(DomainData)
}

// FinishMachineWake resumes waiting actions only after the new machine state
// has been applied. A failed wake discards them, even if the user retries.
func (s *AppState) FinishMachineWake(hostID string, err error) {
	waiting := s.machineWaking[strings.TrimSpace(hostID)]
	s.SetBoatWaking(hostID, false)
	if err == nil {
		for _, after := range waiting {
			after()
		}
	}
}

func applyBoatWaking(status MachineStatus, id protocol.SandboxProviderID, waking bool) MachineStatus {
	if !waking {
		return status
	}
	if status.CanWake {
		return MachineStatus{Label: "Waking", Detail: "Waiting for the " + id.CloudName() + " machine and Nova to be ready.", Tone: theme.ToneWarning, DeferReads: true}
	}
	if status.CanConnect {
		return MachineStatus{Label: "Connecting", Detail: "Connecting to Nova on " + id.CloudName() + ".", Tone: theme.ToneWarning, DeferReads: true}
	}
	return status
}

func (s *AppState) BoatHostStatus(hostID string) MachineStatus {
	if m, gone := s.DeletedMachine(hostID); gone {
		return deletedMachineStatus(m)
	}
	if s == nil || !s.IsRemoteHost(hostID) || s.IsCloudProviderHost(hostID) {
		return MachineStatus{}
	}
	waking := s.IsBoatWaking(hostID)
	h, _ := s.HostByID(hostID)
	if h != nil && h.Sandbox != nil && h.Sandbox.ProviderID.IsCloudVM() && h.Sandbox.SandboxState != "" {
		return applyBoatWaking(boatStatus(h.Sandbox.ProviderID, h.Sandbox.SandboxState, h), h.Sandbox.ProviderID, waking)
	}
	for _, sb := range s.Sandboxes {
		if sb.ProviderID.IsCloudVM() && (sb.HostID == hostID || sb.ID == hostID) {
			return applyBoatWaking(boatStatus(sb.ProviderID, sb.State, h), sb.ProviderID, waking)
		}
	}
	if h != nil && h.Sandbox != nil && h.Sandbox.ProviderID.IsCloudVM() {
		return applyBoatWaking(boatStatus(h.Sandbox.ProviderID, "", h), h.Sandbox.ProviderID, waking)
	}
	return MachineStatus{}
}

func (s *AppState) BoatSandboxStatus(sb protocol.SandboxInstance) MachineStatus {
	if !sb.ProviderID.IsCloudVM() {
		return MachineStatus{}
	}
	var host *protocol.Host
	if sb.HostID != "" {
		host, _ = s.HostByID(sb.HostID)
	}
	waking := s.IsBoatWaking(sb.HostID) || s.IsBoatWaking(sb.ID)
	return applyBoatWaking(boatStatus(sb.ProviderID, sb.State, host), sb.ProviderID, waking)
}

func boatStatus(id protocol.SandboxProviderID, vm string, h *protocol.Host) MachineStatus {
	var conn protocol.HostStatus
	var lastErr string
	if h != nil {
		conn, lastErr = h.Status, LocalTimes(h.LastError)
	}
	vm = strings.ToLower(strings.TrimSpace(vm))
	sleeping := vm == "stopped" || vm == "stopping" || conn == protocol.HostStatusStopped
	switch {
	case vm == "deleted":
		return MachineStatus{Label: "Deleted", Detail: "This machine was deleted on " + id.CloudName() + ".", Tone: theme.ToneDanger, DeferReads: true}
	case conn == protocol.HostStatusError && (sleeping || vm == "starting"):
		if lastErr == "" {
			lastErr = id.CloudName() + " could not wake this machine. Choose Wake to try again."
		}
		return MachineStatus{Label: "Wake failed", Detail: lastErr, Tone: theme.ToneDanger, CanWake: true, DeferReads: true}
	case vm == "error":
		return MachineStatus{Label: "Error", Detail: lastErr, Tone: theme.ToneDanger, DeferReads: true}
	case conn == protocol.HostStatusError:
		return MachineStatus{Label: "Connection failed", Detail: lastErr, Tone: theme.ToneDanger, CanConnect: true, DeferReads: true}
	case (conn == protocol.HostStatusConnecting && sleeping) || vm == "starting":
		return MachineStatus{Label: "Waking", Detail: "Waiting for the " + id.CloudName() + " machine and Nova to be ready.", Tone: theme.ToneWarning, DeferReads: true}
	case vm == "stopping":
		return MachineStatus{Label: "Going to sleep", Detail: "Sending a message will wake this machine after it finishes archiving.", Tone: theme.ToneWarning, DeferReads: true}
	case sleeping:
		return MachineStatus{Label: "Sleeping", Detail: "Send a message to wake this machine, or choose Wake to reconnect.", Tone: theme.ToneNeutral, CanWake: true, DeferReads: true}
	case conn == protocol.HostStatusConnecting || conn == protocol.HostStatusProvisioning:
		return MachineStatus{Label: "Connecting", Detail: "Connecting to Nova on " + id.CloudName() + ".", Tone: theme.ToneWarning, DeferReads: true}
	case conn == protocol.HostStatusOffline && vm == "running":
		return MachineStatus{Label: "Awake", Detail: "The machine is awake. Send a message or choose Connect to reconnect Nova.", Tone: theme.ToneWarning, CanConnect: true, DeferReads: true}
	case conn == protocol.HostStatusOffline:
		return MachineStatus{Label: "Disconnected", Detail: "Nova is offline. Sending a message checks " + id.CloudName() + " and reconnects.", Tone: theme.ToneWarning, CanConnect: true, DeferReads: true}
	case conn == protocol.HostStatusOnline || vm == "running":
		return MachineStatus{Label: "Awake", Detail: "The " + id.CloudName() + " machine is running.", Tone: theme.ToneSuccess}
	default:
		return MachineStatus{Label: "Unknown", Detail: "Waiting for machine status from " + id.CloudName() + ".", Tone: theme.ToneNeutral}
	}
}

// MachineAsleep reports whether reads should wait for this machine.
func (s *AppState) MachineAsleep(hostID string) bool {
	return s.SandboxStatus(hostID).DeferReads
}

// SandboxStatus uses both host and sandbox updates. Either can report sleep
// before the other catches up.
func (s *AppState) SandboxStatus(hostID string) MachineStatus {
	status := s.BoatHostStatus(hostID)
	if status.DeferReads || s == nil || !s.IsRemoteHost(hostID) || s.IsCloudProviderHost(hostID) {
		return status
	}
	h, _ := s.HostByID(hostID)
	if h != nil && (h.Sandbox != nil || h.Kind == protocol.HostKindSandbox || h.Transport == protocol.HostTransportSandbox) {
		var vm string
		if h.Sandbox != nil {
			vm = h.Sandbox.SandboxState
		}
		if transition := sandboxTransition(vm, h.Status, s.IsBoatWaking(hostID)); transition.DeferReads {
			return transition
		}
	}
	for _, sb := range s.Sandboxes {
		if sb.HostID == hostID || sb.ID == hostID {
			if instance := s.SandboxInstanceStatus(sb); instance.DeferReads {
				return instance
			}
		}
	}
	return status
}

func (s *AppState) ThreadSandboxStatus(threadID string) MachineStatus {
	return s.SandboxStatus(s.threadHostID(threadID))
}

// SandboxProblem is what is wrong with a sandbox, or with its connection while
// that is up.
func (s *AppState) SandboxProblem(sb protocol.SandboxInstance) string {
	if h, ok := s.HostByID(sb.HostID); ok && sb.HostID != "" && sb.LastError == "" && h.Status == protocol.HostStatusOnline {
		return LocalTimes(h.LastError)
	}
	return LocalTimes(sb.LastError)
}

// SandboxInstanceStatus returns the live lifecycle status for a sandbox card in
// Machines & sandboxes (combining sandbox state with live host connection state).
func (s *AppState) SandboxInstanceStatus(sb protocol.SandboxInstance) MachineStatus {
	if sb.ProviderID.IsCloudVM() {
		return s.BoatSandboxStatus(sb)
	}
	var conn protocol.HostStatus
	if s != nil && sb.HostID != "" {
		if h, ok := s.HostByID(sb.HostID); ok {
			conn = h.Status
		}
	}
	waking := s != nil && (s.IsBoatWaking(sb.HostID) || s.IsBoatWaking(sb.ID))
	return sandboxTransition(sb.State, conn, waking)
}

func sandboxTransition(vm string, conn protocol.HostStatus, waking bool) MachineStatus {
	vm = strings.ToLower(strings.TrimSpace(vm))
	sleeping := vm == "stopped" || vm == "stopping" || conn == protocol.HostStatusStopped
	startable := sleeping || vm == "starting" || vm == "error" || conn == protocol.HostStatusError
	switch {
	case vm == "starting" || ((waking || conn == protocol.HostStatusConnecting || conn == protocol.HostStatusProvisioning) && startable):
		return MachineStatus{Label: "Waking", Detail: "Waiting for the machine and Nova to be ready.", Tone: theme.ToneWarning, DeferReads: true}
	case vm == "stopping":
		return MachineStatus{Label: "Going to sleep", Detail: "Sending a message will wake this machine.", Tone: theme.ToneWarning, DeferReads: true}
	case sleeping:
		return MachineStatus{Label: "Sleeping", Detail: "Send a message to wake this machine, or choose Wake to reconnect.", Tone: theme.ToneNeutral, CanWake: true, DeferReads: true}
	default:
		return MachineStatus{}
	}
}

// WakeMachine connects once for all the views of this host on the current hub.
func (s *AppState) WakeMachine(hostID string) {
	s.wakeMachine(hostID, nil)
}

func (s *AppState) wakeMachine(hostID string, after func()) {
	hostID = strings.TrimSpace(hostID)
	if s == nil || s.Backend == nil || hostID == "" {
		return
	}
	waking := s.IsBoatWaking(hostID)
	s.SetBoatWaking(hostID, true)
	if after != nil {
		s.machineWaking[hostID] = append(s.machineWaking[hostID], after)
	}
	if waking {
		return
	}
	hub, run := s.OnHub(s.RunBackend)
	var connected protocol.Host
	run(BoatWakeTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: hostID}, &connected)
	}, func(err error) {
		defer s.FinishMachineWake(hostID, err)
		if err != nil {
			s.PushToast(ToastError, "Could not connect to machine", err.Error())
			return
		}
		s.UpsertHost(connected)
		if connected.Sandbox != nil && connected.Sandbox.SandboxState == "running" {
			for _, sb := range s.Sandboxes {
				if sb.HostID == hostID || sb.ID == hostID {
					sb.State = "running"
					s.UpsertSandbox(sb)
					break
				}
			}
		}
	})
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
