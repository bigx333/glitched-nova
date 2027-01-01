package state

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// RollbackTimeout is long: the machine compares and copies files.
const RollbackTimeout = 5 * time.Minute

// rollbackUndos knows which threads have a rollback that can be undone.
type rollbackUndos struct {
	found   map[string]*protocol.RollbackUndo
	reading map[string]bool // true if it has to be read again after that
	busy    map[string]bool // threads whose rollback or undo is on its way
	epoch   uint64          // the hub they are of
}

func (s *AppState) undos() *rollbackUndos {
	if u := &s.rollbacks; u.found == nil || u.epoch != s.HubEpoch() {
		*u = rollbackUndos{map[string]*protocol.RollbackUndo{}, map[string]bool{}, map[string]bool{}, s.HubEpoch()}
	}
	return &s.rollbacks
}

// RollbackUndo returns the last rollback of a thread, nil if it can't be undone.
func (s *AppState) RollbackUndo(threadID string) *protocol.RollbackUndo {
	_ = s.Track(DomainThreads)
	return s.undos().found[threadID]
}

func (s *AppState) setRollbackUndo(threadID string, undo *protocol.RollbackUndo) {
	u := s.undos()
	if was := u.found[threadID]; was == nil && undo == nil || was != nil && undo != nil && was.ID == undo.ID {
		return
	}
	u.found[threadID] = undo
	s.Touch(DomainThreads)
}

// ReadRollbackUndo asks whether the last rollback of a thread can be undone. It
// doesn't wake a machine for that.
func (s *AppState) ReadRollbackUndo(threadID string) {
	host := s.threadHostID(threadID)
	if s.Backend == nil || threadID == "" || IsPendingLaunchID(threadID) || s.MachineAsleep(host) {
		return
	}
	u := s.undos()
	if _, ok := u.reading[threadID]; ok {
		u.reading[threadID] = true
		return
	}
	u.reading[threadID] = false
	hub, run := s.OnHub(s.RunBackend)
	var res protocol.ThreadRollbackStateResult
	run(RollbackTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadRollbackState, protocol.IDParams{ID: threadID}, &res)
	}, func(err error) {
		again := u.reading[threadID]
		delete(u.reading, threadID)
		if err != nil {
			res.Undo = nil // Also from an older Nova.
		}
		s.setRollbackUndo(threadID, res.Undo)
		if again {
			s.ReadRollbackUndo(threadID)
		}
	})
}

// ReadRollbackUndos asks again about the rollbacks that are offered to be
// undone, in one folder, or in all for "": later work can have changed the files.
func (s *AppState) ReadRollbackUndos(folder string) {
	for id, undo := range s.undos().found {
		if undo == nil {
			continue
		}
		if th, ok := s.KnownThread(id); folder == "" || !ok || th.WorktreePath == "" || th.WorktreePath == folder {
			s.ReadRollbackUndo(id)
		}
	}
}

// RollbackThread shows what changes in the folder of a thread if it goes back
// to a checkpoint, the latest one without an ID, and does it if the user agrees.
func (s *AppState) RollbackThread(threadID, checkpointID string, onRolledBack func()) {
	s.askToRollBack(rollbackAsk{threadID: threadID, checkpointID: strings.TrimSpace(checkpointID), onRolledBack: onRolledBack})
}

// RollbackForEdit asks whether the files of a thread go back to before the turn of
// a message whose edited text is to be sent, and calls send with that rollback, or
// with nil if the files stay. If there is nothing to go back to, it doesn't ask.
// changed is for when it asks again, as the files weren't those of the question.
func (s *AppState) RollbackForEdit(threadID, messageID string, changed bool, send func(*protocol.ThreadRollbackParams)) {
	a := rollbackAsk{threadID: threadID, messageID: messageID, send: send}
	if changed {
		a.note = rollbackChanged
	}
	s.askToRollBack(a)
}

const rollbackChanged = "The files changed after you were asked, so nothing was rolled back yet."

// rollbackAsk is a question about a rollback, or with messageID about sending the
// edit of that message with or without one.
type rollbackAsk struct {
	threadID, checkpointID, note string
	onRolledBack                 func()

	messageID string
	send      func(*protocol.ThreadRollbackParams)
}

func (s *AppState) askToRollBack(a rollbackAsk) {
	threadID, checkpointID := a.threadID, a.checkpointID
	if threadID == "" || !s.beginRollback(threadID) {
		return
	}
	hub, run := s.OnHub(s.RunBackend)
	host := s.threadHostID(threadID)
	machine := s.SandboxStatus(host)
	if machine.IsDeleted() {
		s.endRollback(threadID)
		s.PushToast(ToastWarning, machine.Label, machine.Detail)
		return
	}
	asleep := machine.DeferReads
	h, _ := s.HostByID(host)
	provider, _ := s.hostSandboxProvider(host, h)
	boat := provider == protocol.SandboxProviderBoat
	offerWake := func() {
		s.AskHere("Machine is sleeping", "Wake this machine to see which files would change. You can cancel after the preview.", "Wake", false, func() {
			if s.threadHostID(threadID) == host {
				s.wakeMachine(host, func() { s.askToRollBack(a) })
			}
		})
	}
	if asleep && !boat {
		s.endRollback(threadID)
		offerWake()
		return
	}
	var connected protocol.Host
	var p protocol.ThreadRollbackPreview
	run(s.MessageTimeout(threadID, RollbackTimeout), func(ctx context.Context) error {
		wake := func() error {
			return hub.Call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: host}, &connected)
		}
		if asleep {
			if err := wake(); err != nil {
				return err
			}
		}
		ask := func() error {
			return hub.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: threadID, CheckpointID: checkpointID, BeforeMessageID: a.messageID}, &p)
		}
		err := ask()
		if boat && err != nil && !asleep && strings.Contains(err.Error(), "machine is asleep") {
			if err = wake(); err == nil {
				err = ask()
			}
		}
		return err
	}, func(err error) {
		s.endRollback(threadID)
		if connected.ID != "" {
			s.UpsertHost(connected)
		}
		// The machine may have stopped since the last host update.
		if !boat && host != "" && err != nil && strings.Contains(err.Error(), "machine is asleep") {
			offerWake()
			return
		}
		if a.messageID != "" {
			s.askBeforeEdit(a, p, err)
			return
		}
		switch {
		case protocol.UnknownMethod(err):
			s.PushToast(ToastWarning, "Nothing was rolled back", "The Nova on that machine can't show first what a rollback changes. Update it there.")
			return
		case err != nil:
			s.PushToast(ToastError, "Rollback failed", rpcMessage(err))
			return
		case p.CheckpointID == "":
			s.PushToast(ToastInfo, "No checkpoints available", "No turn checkpoints exist for this thread yet.")
			return
		case len(p.Files) == 0:
			s.PushToast(ToastInfo, "Nothing to roll back", "The files are as they were at that checkpoint.")
			return
		}
		to := "the latest checkpoint"
		if checkpointID != "" {
			to = "checkpoint " + checkpointID
		}
		m := RollbackQuestion(p, to)
		if a.note != "" {
			m.Body = a.note + "\n\n" + m.Body
		}
		m.OnConfirm = s.ifSameHub(func() { s.rollBack(a, p) })
		s.Modal = m
		s.Touch(DomainModal)
	})
}

// ifSameHub does what the user is asked about, unless it is another hub by then.
func (s *AppState) ifSameHub(do func()) func() {
	epoch := s.HubEpoch()
	return func() {
		if s.HubEpoch() != epoch {
			s.PushToast(ToastWarning, "Nothing was done", "You switched to another hub since you were asked.")
			return
		}
		do()
	}
}

func (s *AppState) askBeforeEdit(a rollbackAsk, p protocol.ThreadRollbackPreview, err error) {
	var m *ModalState
	switch {
	case protocol.UnknownMethod(err), err == nil && (p.CheckpointAt == nil || len(p.Files) == 0):
		a.send(nil) // An older Nova can't say, or there is nothing to restore.
		return
	case err != nil:
		why := rpcMessage(err)
		if rpcErr := (*protocol.RPCError)(nil); !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodePrecondition {
			why = "Nova can't tell which files changed since this message: " + why
		}
		m = &ModalState{Kind: "confirm", Title: "Send without restoring files?", ConfirmLabel: "Send",
			Body:      why + "\n\nIf you send it, the files stay as they are now.",
			OnConfirm: s.ifSameHub(func() { a.send(nil) })}
	default:
		m = RollbackQuestion(p, "the last checkpoint before this message, from "+p.CheckpointAt.Local().Format("Jan 2, 15:04"))
		m.Title = "Restore " + count(len(p.Files), "file") + " too?"
		m.ConfirmLabel = strings.Replace(m.ConfirmLabel, "Roll back", "Restore and send", 1)
		m.Body = "Your edited message replaces the old one and what came after it. You can keep the files as they are, or restore them too.\n\n" +
			strings.Replace(m.Body, "The files in", "If you restore them, the files in", 1)
		back := p.Agreed(a.threadID)
		m.OnConfirm = s.ifSameHub(func() { a.send(&back) })
		m.AltLabel, m.OnAlt = "Keep files and send", s.ifSameHub(func() { a.send(nil) })
	}
	if a.note != "" {
		m.Body = a.note + "\n\n" + m.Body
	}
	s.Modal = m
	s.Touch(DomainModal)
}

// RollbackQuestion names what a rollback changes.
func RollbackQuestion(p protocol.ThreadRollbackPreview, to string) *ModalState {
	const most = 8
	m := &ModalState{Kind: "confirm", Title: "Roll back " + count(len(p.Files), "file") + "?", ConfirmLabel: "Roll back", Danger: true}
	var b strings.Builder
	fmt.Fprintf(&b, "The files in this thread's folder go back to %s:\n", to)
	edited := 0
	for i, f := range p.Files {
		if f.Uncommitted {
			edited++
		}
		if i >= most && len(p.Files) > most+1 {
			continue
		}
		what := "changes"
		switch f.Action {
		case protocol.RollbackDeletes:
			what = "is deleted"
		case protocol.RollbackRestores:
			what = "comes back"
		case protocol.RollbackUnstages:
			what = "stays, but what is staged of it changes"
		}
		if f.Uncommitted {
			what += ", has uncommitted edits"
		}
		fmt.Fprintf(&b, "\n• %s: %s", f.Path, what)
	}
	if rest := len(p.Files) - most; rest > 1 {
		fmt.Fprintf(&b, "\n• and %d more", rest)
	}
	b.WriteString("\n")
	if edited > 0 {
		fmt.Fprintf(&b, "\nUncommitted edits in %s go too, also your own.", count(edited, "file"))
	}
	if p.Commits > 0 {
		them := "them"
		if p.Commits == 1 {
			them = "it"
		}
		fmt.Fprintf(&b, "\nGit keeps the %s made since, but the files won't have %s.", count(p.Commits, "commit"), them)
	}
	if p.Running {
		b.WriteString("\nThe run that is going stops.")
	}
	if p.CopyBytes > p.CopyLimit {
		fmt.Fprintf(&b, "\n\nYou can't undo this. The files have %s, and Nova only keeps a copy of up to %s.", byteCount(p.CopyBytes), byteCount(p.CopyLimit))
		m.ConfirmLabel = "Roll back without undo"
	} else {
		b.WriteString("\n\nYou can undo this until one of these files changes again.")
	}
	m.Body = b.String()
	return m
}

func (s *AppState) rollBack(a rollbackAsk, p protocol.ThreadRollbackPreview) {
	threadID, onRolledBack := a.threadID, a.onRolledBack
	if !s.beginRollback(threadID) {
		return
	}
	hub, run := s.OnHub(s.RunBackend)
	var res protocol.ThreadRollbackResult
	run(s.MessageTimeout(threadID, RollbackTimeout), func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadRollback, p.Agreed(threadID), &res)
	}, func(err error) {
		s.endRollback(threadID)
		var rpcErr *protocol.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeConflict {
			a.note = rollbackChanged
			s.askToRollBack(a)
			return
		}
		if answerLost(err) {
			s.rollbackUnknown(err, "Rollback failed", "the files were rolled back", func() { s.checkRollback(a, p) })
			return
		}
		if err != nil {
			s.PushToast(ToastError, "Rollback failed", rpcMessage(err))
			s.ReadRollbackUndo(threadID)
			return
		}
		s.rolledBack(threadID, len(p.Files), res.Undo, onRolledBack)
	})
}

func (s *AppState) rolledBack(threadID string, files int, undo *protocol.RollbackUndo, onRolledBack func()) {
	s.setRollbackUndo(threadID, undo)
	body := count(files, "file") + " went back to the checkpoint."
	if undo != nil {
		s.PushToastAction(ToastSuccess, "Rolled back", body, "Undo", func() { s.UndoRollback(threadID, undo.ID, onRolledBack) })
	} else {
		s.PushToast(ToastSuccess, "Rolled back", body)
	}
	if onRolledBack != nil {
		onRolledBack()
	}
}

// rollbackUnknown says that the connection was lost, and has check find out what
// became of a rollback or its undo once it is back.
func (s *AppState) rollbackUnknown(err error, failed, done string, check func()) {
	said, now := false, false
	kind, title, body := s.GitProblem(err, "rollback", failed, func() {
		if now = true; said {
			check()
		}
	})
	if kind == ToastWarning {
		body = "The connection was lost, so Nova can't tell yet whether " + done + ". It checks once the connection is back."
	}
	s.PushToast(kind, title, body)
	if said = true; now {
		check()
	}
}

// whenReached runs read for the machine of a thread, or once that can answer.
func (s *AppState) whenReached(threadID string, read func()) {
	if host := s.threadHostID(threadID); s.hubAway() || s.MachineAsleep(host) {
		s.gitReads = append(s.gitReads, gitRead{host, read})
		return
	}
	read()
}

// checkRollback finds out what became of the rollback p that the user agreed to. It
// only reads: the files may have changed since.
func (s *AppState) checkRollback(a rollbackAsk, p protocol.ThreadRollbackPreview) {
	s.whenReached(a.threadID, func() {
		hub, run := s.OnHub(s.RunBackend)
		seq := s.ThreadStreamSeq(a.threadID)
		var now protocol.ThreadRollbackPreview
		var left protocol.ThreadRollbackStateResult
		run(RollbackTimeout, func(ctx context.Context) error {
			// First what waits for a rollback that is still going.
			if err := hub.Call(ctx, protocol.MethodThreadRollbackState, protocol.IDParams{ID: a.threadID}, &left); err != nil {
				return err
			}
			return hub.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: a.threadID, CheckpointID: p.CheckpointID}, &now)
		}, func(err error) {
			if s.checkAgain(err, a.threadID, seq, func() { s.checkRollback(a, p) }) {
				return
			}
			switch {
			case err != nil:
				s.PushToast(ToastWarning, "Check the files", "Nova couldn't find out whether they were rolled back: "+rpcMessage(err))
			case len(now.Files) == 0:
				s.rolledBack(a.threadID, len(p.Files), left.Undo, a.onRolledBack)
				return
			case now.State == p.State:
				s.PushToast(ToastWarning, "Not rolled back", "The files are still as they were before.")
			default:
				s.PushToast(ToastWarning, "Check the files", "Some have changed since the connection was lost, so Nova can't tell whether they were rolled back.")
			}
			s.setRollbackUndo(a.threadID, left.Undo)
		})
	})
}

// checkAgain has a check whose answer was lost too run once more when the hub or the
// machine is back, and reports whether it does.
func (s *AppState) checkAgain(err error, threadID string, seq uint64, check func()) bool {
	host := s.threadHostID(threadID)
	away := false // The hub has several errors for a machine that it can't reach.
	if rpc, ok := errors.AsType[*protocol.RPCError](err); ok && s.IsRemoteHost(host) {
		away = slices.Contains([]protocol.ErrorCode{protocol.ErrCodeUnavailable, protocol.ErrCodeTimeout, protocol.ErrCodeInternal}, rpc.Code)
	}
	if err == nil || !away && !answerLost(err) && !errors.Is(err, ErrBackendUnavailable) {
		return false
	}
	if s.ThreadStreamSeq(threadID) != seq && !s.hubAway() {
		check() // It came back during the read.
	} else {
		s.gitReads = append(s.gitReads, gitRead{host, check})
	}
	return true
}

// checkUndo finds out what became of the undo of a rollback.
func (s *AppState) checkUndo(threadID, undoID string, onUndone func()) {
	s.whenReached(threadID, func() {
		hub, run := s.OnHub(s.RunBackend)
		seq := s.ThreadStreamSeq(threadID)
		var left protocol.ThreadRollbackStateResult
		run(RollbackTimeout, func(ctx context.Context) error {
			return hub.Call(ctx, protocol.MethodThreadRollbackState, protocol.IDParams{ID: threadID}, &left)
		}, func(err error) {
			if s.checkAgain(err, threadID, seq, func() { s.checkUndo(threadID, undoID, onUndone) }) {
				return
			}
			s.setRollbackUndo(threadID, left.Undo)
			switch {
			case err != nil:
				s.PushToast(ToastWarning, "Check the files", "Nova couldn't find out whether the rollback was undone: "+rpcMessage(err))
			case left.Undo != nil && left.Undo.ID == undoID:
				s.PushToast(ToastWarning, "Nothing was undone", "The files are still rolled back. You can undo it again.")
			default:
				s.PushToast(ToastWarning, "Check the files", "The rollback was probably undone: Nova doesn't offer to undo it any more.")
				if onUndone != nil {
					onUndone()
				}
			}
		})
	})
}

// UndoRollback puts back what a rollback changed.
func (s *AppState) UndoRollback(threadID, undoID string, onUndone func()) {
	if !s.beginRollback(threadID) {
		return
	}
	hub, run := s.OnHub(s.RunBackend)
	run(s.MessageTimeout(threadID, RollbackTimeout), func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadRollbackUndo, protocol.ThreadRollbackUndoParams{ThreadID: threadID, UndoID: undoID}, nil)
	}, func(err error) {
		s.endRollback(threadID)
		if answerLost(err) {
			s.rollbackUnknown(err, "Nothing was undone", "the rollback was undone", func() { s.checkUndo(threadID, undoID, onUndone) })
			return
		}
		s.ReadRollbackUndo(threadID) // There may be an earlier one.
		if err != nil {
			s.PushToast(ToastError, "Nothing was undone", rpcMessage(err))
			return
		}
		s.PushToast(ToastSuccess, "Rollback undone", "The files are as they were before it.")
		if onUndone != nil {
			onUndone()
		}
	})
}

// RollingBack reports whether a rollback of the thread, or its undo, is on its way.
func (s *AppState) RollingBack(threadID string) bool {
	_ = s.Track(DomainThreads)
	return s.undos().busy[threadID]
}

func (s *AppState) beginRollback(threadID string) bool {
	u := s.undos()
	if u.busy[threadID] {
		return false
	}
	u.busy[threadID] = true
	s.Touch(DomainThreads)
	return true
}

func (s *AppState) endRollback(threadID string) {
	delete(s.undos().busy, threadID)
	s.Touch(DomainThreads)
}

// gitChanged reads again whether rollbacks can be undone, after git or an agent
// changed something in a folder.
func (s *AppState) gitChanged(threadID string, gc protocol.GitChangeDelta) {
	if strings.HasPrefix(gc.Cause, "rollback") && !s.undos().busy[threadID] {
		s.ReadRollbackUndo(threadID) // Perhaps from another app.
	}
	s.ReadRollbackUndos(gc.WorktreePath)
}

func rpcMessage(err error) string {
	if answerLost(err) {
		return "The connection was lost. Try again once it is back."
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		return cmp.Or(rpcErr.Message, err.Error())
	}
	return err.Error()
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func byteCount(n int64) string {
	units := []string{"bytes", "KB", "MB", "GB"}
	size := float64(n)
	for len(units) > 1 && size >= 1024 {
		size, units = size/1024, slices.Delete(units, 0, 1)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", size), ".0") + " " + units[0]
}
