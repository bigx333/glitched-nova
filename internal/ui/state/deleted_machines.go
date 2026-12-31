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

const machineDeletedLabel = "Machine deleted"

// IsDeleted reports whether the machine no longer exists.
func (b MachineStatus) IsDeleted() bool { return b.Label == machineDeletedLabel }

// SetHosts takes a host list from the hub.
func (s *AppState) SetHosts(res protocol.HostListResult) {
	s.Hosts, s.DeletedMachines = res.Hosts, res.Deleted
	s.leaveDisabled()
}

// DeletedMachine returns the deleted machine that had hostID.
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
	if _, known := s.DeletedMachine(hostID); !known {
		h, _ := s.HostByID(hostID)
		provider, _ := s.hostSandboxProvider(hostID, h)
		s.DeletedMachines = append(s.DeletedMachines, protocol.DeletedMachine{HostID: hostID, Name: name, ProviderID: provider, DeletedAt: time.Now()})
	}
	s.RemoveHost(hostID)
	s.Touch(DomainThreads)
}

func deletedMachineStatus(m protocol.DeletedMachine) MachineStatus {
	return MachineStatus{
		Label:      machineDeletedLabel,
		Detail:     fmt.Sprintf("%q was deleted or removed from Nova. This chat is kept for reading.", m.Name),
		Tone:       theme.ToneDanger,
		DeferReads: true,
	}
}

// RunCall runs work off the UI thread and then done on it.
type RunCall func(timeout time.Duration, work func(ctx context.Context) error, done func(err error))

// DeleteThread deletes a thread. If its sandbox or the work of subagents would
// go with it, the hub refuses, and the user is asked first. done isn't called when they decline.
func (s *AppState) DeleteThread(run RunCall, id string, done func(err error)) {
	s.DeleteThreadAsAgreed(run, protocol.ThreadDeleteParams{ID: id}, done)
}

// DeleteThreadAsAgreed is DeleteThread with what ConfirmDeleteThreads was told.
func (s *AppState) DeleteThreadAsAgreed(run RunCall, p protocol.ThreadDeleteParams, done func(err error)) {
	hub, run := s.OnHub(run)
	s.deleteThread(hub, run, p, nil, done)
}

// deleteThread asks again if a sandbox or work goes too. still, if set, says whether
// the thread is to be deleted when the user has answered.
func (s *AppState) deleteThread(hub Backend, run RunCall, p protocol.ThreadDeleteParams, still func() bool, done func(err error)) {
	run(SandboxDeleteTimeout, func(ctx context.Context) error {
		err := hub.DeleteThread(ctx, p)
		if errors.Is(err, ErrBackendUnavailable) {
			err = hub.Call(ctx, protocol.MethodThreadDelete, p, nil)
		}
		return err
	}, func(err error) {
		again := func(how protocol.ThreadDeleteParams) {
			if still != nil && !still() {
				return
			}
			how.ID = p.ID
			s.deleteThread(hub, run, how, still, done)
		}
		if sandboxes, losses := protocol.SandboxDeletesToConfirm(err), protocol.WorkLossesToConfirm(err); len(sandboxes)+len(losses) > 0 {
			s.ConfirmLosses("", "", "this thread", sandboxes, losses, p, again)
			return
		}
		done(err)
	})
}

// ConfirmSandboxDeletes asks whether the sandboxes that would go with what
// may go too, or be removed from Nova if it can't delete them. do gets what the
// user has agreed to, without the ID of a thread.
func (s *AppState) ConfirmSandboxDeletes(what string, ask []protocol.SandboxDeletePreview, do func(how protocol.ThreadDeleteParams)) {
	s.ConfirmLosses("", "", what, ask, nil, protocol.ThreadDeleteParams{}, do)
}

// sandboxQuestion asks about sandboxes. how has the earlier yeses and the one to this.
func sandboxQuestion(what string, ask []protocol.SandboxDeletePreview, before protocol.ThreadDeleteParams) (title, body, label string, how protocol.ThreadDeleteParams) {
	how.ID, how.Agreed = before.ID, before.Agreed
	// Don't also send deleteSandbox: a hub that ignores Agreed would take
	// that for permission to delete any sandbox, however many chats work.
	deleting := false
	for _, p := range ask {
		how.AgreeTo(p)
		if p.OnlyRemove {
			how.RemoveSandboxes = append(how.RemoveSandboxes, p.SandboxID)
		} else {
			deleting = true
		}
	}
	remove, also := len(how.RemoveSandboxes) > 0, ""
	fate := "deleted"
	title, label = fmt.Sprintf("Also delete the sandbox %q?", ask[0].Name), "Delete Sandbox Too"
	if remove {
		also = " The chats that go are deleted on the machine too, if Nova can reach it."
		title, label, fate = fmt.Sprintf("Also remove %q from Nova?", ask[0].Name), "Remove from Nova Too", "removed from Nova"
	}
	body = fmt.Sprintf("The sandbox will be %s with %s.%s %s", fate, what, also, ask[0].Consequences())
	if len(ask) > 1 {
		title, label = fmt.Sprintf("Also delete %d sandboxes?", len(ask)), "Delete Sandboxes Too"
		if remove && deleting {
			title, label, fate = fmt.Sprintf("Also delete or remove %d sandboxes?", len(ask)), "Delete or Remove Too", "deleted, or removed from Nova,"
		} else if remove {
			title, label = fmt.Sprintf("Also remove %d sandboxes from Nova?", len(ask)), "Remove from Nova Too"
		}
		parts := []string{fmt.Sprintf("These sandboxes will be %s with %s.%s", fate, what, also)}
		for _, p := range ask {
			parts = append(parts, p.Name+": "+strings.ReplaceAll(p.Consequences(), "\n\n", " "))
		}
		body = strings.Join(parts, "\n\n")
	}
	return title, body, label, how
}

// DeleteSandbox has the hub copy the chats of a sandbox, says what deleting it
// destroys, and deletes it if the user agrees. One that is gone, or that another
// login of its provider made, can only be removed from Nova.
func (s *AppState) DeleteSandbox(run RunCall, sb protocol.SandboxInstance, name string, done func(err error)) {
	hub, run := s.OnHub(run)
	target := protocol.SandboxActionParams{ProviderID: sb.ProviderID, SandboxID: sb.ID, HostID: sb.HostID}
	var preview protocol.SandboxDeletePreview
	finish := func(toast string) func(error) {
		return func(err error) {
			if err == nil {
				s.PushToast(ToastInfo, toast, name)
			}
			done(err)
		}
	}
	run(SandboxDeleteTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodSandboxDeletePreview, target, &preview)
	}, func(err error) {
		var rpcErr *protocol.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
			// An older hub, which does not keep the chats either.
			s.confirmSandboxDelete(hub, run, target, name, "This can't be undone. Everything on the sandbox is lost: files, uncommitted and unpushed work, its chats, and any issues, memories, automations and Drive files kept there. Any chats still working will be stopped.", "", finish("Sandbox deleted"))
			return
		}
		if err != nil {
			done(err)
			return
		}
		if preview.OnlyRemove {
			s.Confirm(fmt.Sprintf("Remove %q from Nova?", name), preview.RemovalConsequences(), "Remove from Nova", func() {
				run(SandboxDeleteTimeout, func(ctx context.Context) error {
					return hub.Call(ctx, protocol.MethodHostRemove, protocol.HostRemoveParams{ID: sb.HostID, KeepChats: true}, nil)
				}, finish("Removed from Nova"))
			})
			return
		}
		s.confirmSandboxDelete(hub, run, target, name, preview.Consequences(), preview.AgreeID(), finish("Sandbox deleted"))
	})
}

func (s *AppState) confirmSandboxDelete(hub Backend, run RunCall, target protocol.SandboxActionParams, name, body, agreed string, done func(err error)) {
	s.Confirm(fmt.Sprintf("Delete the sandbox %q?", name), body, "Delete", func() {
		run(SandboxDeleteTimeout, func(ctx context.Context) error {
			// An older hub must refuse if it doesn't understand the limit.
			return hub.Call(ctx, protocol.MethodSandboxDelete, protocol.SandboxDeleteParams{
				ProviderID: target.ProviderID, SandboxID: target.SandboxID, HostID: target.HostID, Agreed: agreed,
			}, nil)
		}, func(err error) {
			if ask := protocol.SandboxDeletesToConfirm(err); len(ask) > 0 {
				if ask[0].CoveredBy(agreed) {
					done(errors.New("update the hub to confirm how many working chats may be stopped"))
					return
				}
				s.confirmSandboxDelete(hub, run, target, name, ask[0].Consequences(), ask[0].AgreeID(), done)
				return
			}
			done(err)
		})
	})
}

// ForgetDeletedMachine takes a deleted machine and its chats out of the window.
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
	s.DeletedMachines = slices.DeleteFunc(s.DeletedMachines, func(m protocol.DeletedMachine) bool { return m.HostID == hostID })
	s.RemoveHost(hostID)
	s.Touch(DomainThreads)
}
