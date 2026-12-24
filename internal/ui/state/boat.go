package state

import (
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

func (s *AppState) BoatHostStatus(hostID string) BoatStatus {
	if s == nil || !s.IsRemoteHost(hostID) || s.IsCloudProviderHost(hostID) {
		return BoatStatus{}
	}
	h, _ := s.HostByID(hostID)
	if h != nil && h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderBoat && h.Sandbox.SandboxState != "" {
		return boatStatus(h.Sandbox.SandboxState, h)
	}
	for _, sb := range s.Sandboxes {
		if sb.ProviderID == protocol.SandboxProviderBoat && (sb.HostID == hostID || sb.ID == hostID) {
			return boatStatus(sb.State, h)
		}
	}
	if h != nil && h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderBoat {
		return boatStatus("", h)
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
	return boatStatus(sb.State, host)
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
		return BoatStatus{Label: "Sleeping", Detail: "Send a message to wake this machine, or choose Wake to load the conversation first.", Tone: theme.ToneNeutral, CanWake: true, DeferReads: true}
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

// An archive already in progress can take two minutes before resume, boot
// and novad setup can even begin. Keep the usual deadline for other hosts.
const BoatWakeTimeout = 2*time.Minute + SandboxProvisionTimeout

func (s *AppState) MessageTimeout(threadID string, fallback time.Duration) time.Duration {
	if s.ThreadBoatStatus(threadID).Label != "" {
		return BoatWakeTimeout
	}
	return fallback
}

// SaveUnsentMessage keeps a failed turn on its original thread even if the
// user has navigated away or started typing while the machine was waking.
func (s *AppState) SaveUnsentMessage(threadID, text string, attachments []protocol.Attachment) {
	if s.UnsentMessages == nil {
		s.UnsentMessages = make(map[string][]protocol.QueuedMessage)
	}
	s.UnsentMessages[threadID] = append(s.UnsentMessages[threadID], protocol.QueuedMessage{
		ThreadID: threadID, Text: text, Attachments: attachments,
	})
	s.Touch(DomainMessages)
}
