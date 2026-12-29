package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// SandboxDeleteTimeout covers copying the chats of a sandbox and then
// deleting it at its provider.
const SandboxDeleteTimeout = 3 * time.Minute

const (
	machineDeletedLabel = "Machine deleted"
	machineRemovedLabel = "Machine removed"
)

// IsDeleted reports whether the machine no longer exists.
func (b BoatStatus) IsDeleted() bool { return b.Label == machineDeletedLabel }

// SetHosts takes a host list from the hub.
func (s *AppState) SetHosts(res protocol.HostListResult) {
	s.Hosts, s.DeletedMachines = res.Hosts, res.Deleted
}

// MachineGone reports whether the machine that had hostID no longer exists.
func (s *AppState) MachineGone(hostID string) bool {
	m, known := s.DeletedMachine(hostID)
	return known && !m.Removed
}

// DeletedMachine returns the machine that had hostID if only its chats are left:
// it was deleted, or removed from Nova.
func (s *AppState) DeletedMachine(hostID string) (protocol.DeletedMachine, bool) {
	hostID = strings.TrimSpace(hostID)
	if s == nil || hostID == "" {
		return protocol.DeletedMachine{}, false
	}
	i := slices.IndexFunc(s.DeletedMachines, func(m protocol.DeletedMachine) bool { return m.HostID == hostID })
	if i < 0 {
		return protocol.DeletedMachine{}, false
	}
	return s.DeletedMachines[i], true
}

// MachineDeleted takes a sandbox that the hub has just deleted out of the
// window. Its chats stay, marked as such until the hub's own list arrives.
// Call it before RemoveSandbox, which can hold the only record of the provider.
func (s *AppState) MachineDeleted(hostID, name string) {
	if hostID == "" {
		return
	}
	if !s.MachineGone(hostID) {
		s.DeletedMachines = slices.DeleteFunc(s.DeletedMachines, func(m protocol.DeletedMachine) bool { return m.HostID == hostID })
		h, _ := s.HostByID(hostID)
		provider, _ := s.hostSandboxProvider(hostID, h)
		s.DeletedMachines = append(s.DeletedMachines, protocol.DeletedMachine{HostID: hostID, Name: name, ProviderID: provider, DeletedAt: time.Now()})
	}
	s.RemoveHost(hostID)
	s.Touch(DomainThreads)
}

func deletedMachineStatus(m protocol.DeletedMachine) BoatStatus {
	if m.Removed {
		return BoatStatus{
			Label:      machineRemovedLabel,
			Detail:     fmt.Sprintf("%q was removed from Nova. This chat is kept for reading. Add the machine again to continue it.", m.Name),
			Tone:       theme.ToneNeutral,
			DeferReads: true,
		}
	}
	return BoatStatus{
		Label:      machineDeletedLabel,
		Detail:     fmt.Sprintf("%q no longer exists. This chat is kept for reading.", m.Name),
		Tone:       theme.ToneDanger,
		DeferReads: true,
	}
}

// RunCall runs work off the UI thread and then done on it.
type RunCall func(timeout time.Duration, work func(ctx context.Context) error, done func(err error))

// DeleteThread deletes a thread. If its sandbox would go with it, the hub
// refuses, and the user is asked first. done isn't called when they decline.
func (s *AppState) DeleteThread(run RunCall, id string, done func(err error)) {
	s.deleteThread(run, protocol.ThreadDeleteParams{ID: id}, done)
}

func (s *AppState) deleteThread(run RunCall, p protocol.ThreadDeleteParams, done func(err error)) {
	run(SandboxDeleteTimeout, func(ctx context.Context) error {
		err := s.Backend.DeleteThread(ctx, p)
		if errors.Is(err, ErrBackendUnavailable) {
			err = s.Backend.Call(ctx, protocol.MethodThreadDelete, p, nil)
		}
		return err
	}, func(err error) {
		if ask := protocol.SandboxDeletesToConfirm(err); len(ask) > 0 {
			s.ConfirmSandboxDeletes("this thread", ask, func(allowLoss bool) {
				s.deleteThread(run, protocol.ThreadDeleteParams{ID: p.ID, DeleteSandbox: true, AllowHistoryLoss: allowLoss}, done)
			})
			return
		}
		done(err)
	})
}

// ConfirmSandboxDeletes asks whether the sandboxes that would go with what
// may go too. do learns whether the user has accepted that messages are lost.
func (s *AppState) ConfirmSandboxDeletes(what string, ask []protocol.SandboxDeletePreview, do func(allowLoss bool)) {
	title, label := fmt.Sprintf("Also delete the sandbox %q?", ask[0].Name), "Delete Sandbox Too"
	body := fmt.Sprintf("Nothing else is active on it, so it is deleted with %s. %s", what, ask[0].Consequences())
	allowLoss := ask[0].MayLoseMessages()
	if len(ask) > 1 {
		title, label = fmt.Sprintf("Also delete %d sandboxes?", len(ask)), "Delete Sandboxes Too"
		parts := []string{fmt.Sprintf("Nothing else is active on them, so they are deleted with %s.", what)}
		for _, p := range ask {
			parts = append(parts, p.Name+": "+strings.ReplaceAll(p.Consequences(), "\n\n", " "))
			allowLoss = allowLoss || p.MayLoseMessages()
		}
		body = strings.Join(parts, "\n\n")
	}
	s.Confirm(title, body, label, func() { do(allowLoss) })
}

// DeleteSandbox has the hub copy the chats of a sandbox, says what deleting it
// destroys, and deletes it if the user agrees.
func (s *AppState) DeleteSandbox(run RunCall, sb protocol.SandboxInstance, name string, done func(err error)) {
	target := protocol.SandboxActionParams{ProviderID: sb.ProviderID, SandboxID: sb.ID, HostID: sb.HostID}
	var preview protocol.SandboxDeletePreview
	run(SandboxDeleteTimeout, func(ctx context.Context) error {
		return s.Backend.Call(ctx, protocol.MethodSandboxDeletePreview, target, &preview)
	}, func(err error) {
		var rpcErr *protocol.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
			// An older hub, which does not keep the chats either.
			s.confirmSandboxDelete(run, target, name, "This can't be undone. Everything on the sandbox is lost: files, uncommitted and unpushed work, its chats, and any issues, memories, automations and Drive files kept there.", false, done)
			return
		}
		if err != nil {
			done(err)
			return
		}
		s.confirmSandboxDelete(run, target, name, preview.Consequences(), preview.MayLoseMessages(), done)
	})
}

func (s *AppState) confirmSandboxDelete(run RunCall, target protocol.SandboxActionParams, name, body string, allowLoss bool, done func(err error)) {
	s.Confirm(fmt.Sprintf("Delete the sandbox %q?", name), body, "Delete", func() {
		run(SandboxDeleteTimeout, func(ctx context.Context) error {
			return s.Backend.Call(ctx, protocol.MethodSandboxDelete, protocol.SandboxDeleteParams{
				ProviderID: target.ProviderID, SandboxID: target.SandboxID, HostID: target.HostID, Confirm: true, AllowHistoryLoss: allowLoss,
			}, nil)
		}, func(err error) {
			if ask := protocol.SandboxDeletesToConfirm(err); len(ask) > 0 {
				// It went to sleep or offline after the user was asked.
				s.confirmSandboxDelete(run, target, name, ask[0].Consequences(), true, done)
				return
			}
			done(err)
		})
	})
}

// ForgetDeletedMachine takes what is kept from a deleted or removed machine out
// of the window.
func (s *AppState) ForgetDeletedMachine(hostID string) {
	var ids []string
	for _, list := range [][]protocol.Thread{s.Threads, s.Captains, s.Subagents} {
		for _, th := range list {
			if th.HostID == hostID {
				ids = append(ids, th.ID)
			}
		}
	}
	for _, id := range ids {
		s.RemoveThread(id)
	}
	gone := s.MachineGone(hostID)
	s.DeletedMachines = slices.DeleteFunc(s.DeletedMachines, func(m protocol.DeletedMachine) bool { return m.HostID == hostID })
	if gone {
		s.RemoveHost(hostID)
	}
	s.Touch(DomainData, DomainThreads)
}
