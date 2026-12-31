package mobile

import (
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
)

// messageSheet shows what can be done with a message, which holding it opens.
type messageSheet struct {
	open *ui.Signal[bool]
	page *ui.Signal[*messagePage]
}

type messagePage struct {
	thread, key string
	kind        messagePageKind
	msg         protocol.Message    // as it was when the page opened
	draft       *state.MessageDraft // while it is edited
}

type messagePageKind int

const (
	messageMenu messagePageKind = iota
	messageEdit
	messageText
)

// selectText is of the phone alone: on the desktop, the mouse does it.
const selectText chat.Action = "Select text"

var messageIcons = map[chat.Action]string{
	chat.Copy: "doc.on.doc", selectText: "doc.text", chat.AddToChat: "text.quote",
	chat.Edit: "square.and.pencil", chat.Retry: "arrow.clockwise", chat.Fork: "arrow.triangle.branch",
	chat.PreviousVersion: "chevron.left", chat.NextVersion: "chevron.right",
}

func phoneActions(st *state.AppState, threadID string, m protocol.Message) []chat.Action {
	actions := chat.Actions(st, threadID, m)
	if i := slices.Index(actions, chat.Copy); i >= 0 {
		actions = slices.Insert(actions, i+1, selectText)
	}
	return actions
}

func (sh *messageSheet) leaveHub() {
	sh.open.Set(false)
}

func (s *Shell) openMessage(st *state.AppState, threadID, key string) {
	m, ok := findMessageByKey(st, threadID, key)
	if !ok || len(phoneActions(st, threadID, m)) == 0 {
		return
	}
	s.message.page.Set(&messagePage{thread: threadID, key: key, msg: m})
	s.message.open.Set(true)
}

// messageNow returns the message of a page if it still offers action. If not,
// the sheet closes and says that nothing was done.
func (s *Shell) messageNow(st *state.AppState, pg *messagePage, action chat.Action) (protocol.Message, bool) {
	m, ok := findMessageByKey(st, pg.thread, pg.key)
	if !ok || !slices.Contains(phoneActions(st, pg.thread, m), action) {
		s.message.open.Set(false)
		st.PushToast(state.ToastInfo, "The message has changed", "Nothing was done.")
		return m, false
	}
	return m, true
}

// act does what the user chose, by the message as it is now.
func (s *Shell) act(st *state.AppState, pg *messagePage, action chat.Action) {
	sh, run := s.message, phoneRunCall(st)
	m, ok := s.messageNow(st, pg, action)
	if !ok {
		return
	}
	switch action {
	case chat.Edit:
		sh.page.Set(&messagePage{thread: pg.thread, key: pg.key, kind: messageEdit, msg: m, draft: chat.BeginEdit(st, pg.thread, m)})
		return
	case selectText:
		sh.page.Set(&messagePage{thread: pg.thread, key: pg.key, kind: messageText, msg: m})
		return
	}
	sh.open.Set(false)
	version, _ := chat.Version(m)
	switch action {
	case chat.Copy:
		s.clipboard(m.Text)
		st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
	case chat.AddToChat:
		s.addToChat(st, pg.thread, m.Text)
	case chat.Retry:
		chat.RetryMessage(st, run, pg.thread, m.ID)
	case chat.Fork:
		chat.ForkThread(st, run, pg.thread, m.ID, func(id string) { s.openThread(st, id) }, s.stays(st))
	case chat.PreviousVersion:
		chat.SwitchVersion(st, run, pg.thread, m.ID, version-1)
	case chat.NextVersion:
		chat.SwitchVersion(st, run, pg.thread, m.ID, version+1)
	}
}

func renderMessageSheet(st *state.AppState, s *Shell) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	sh := s.message
	Sheet(s, sh.open, SheetSpec{
		DetentsFunc: func() []float32 {
			pg := sh.page.Get()
			if pg == nil || pg.kind == messageText {
				return []float32{0.9}
			}
			height := 20 + HitMin + 16 + sheetScrollBottom
			if pg.kind == messageEdit {
				height += 200
			} else {
				height += RowHeight * float32(len(phoneActions(st, pg.thread, pg.msg)))
			}
			return []float32{min((height+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Label: "Message",
	}, func() {
		ui.DynamicOn(sh.page.Get, func(pg *messagePage) {
			switch {
			case pg == nil:
			case pg.kind == messageEdit:
				renderMessageEdit(st, s, pg)
			case pg.kind == messageText:
				messageHeader("Select text", func() {
					Button("mobile-message-done", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Done"}).OnClick(func() { sh.open.Set(false) })
				})
				messageBody(func() {
					s.markdownView(func(o *markdown.Options) {
						markdown.View(func() string { return pg.msg.Text }, o).Style(style.Width(style.Fill))
					})
				})
			default:
				ui.Watch(func() bool {
					st.Track(state.DomainThreads)
					st.TrackThreadMessages(pg.thread)
					m, ok := findMessageByKey(st, pg.thread, pg.key)
					return ok && len(phoneActions(st, pg.thread, m)) == 0
				}, func(none, _ bool) {
					if none { // The agent writes on in it.
						sh.open.Set(false)
					}
				})
				messageHeader("Message", nil)
				messageBody(func() {
					offered := false
					retry := func() bool {
						st.Track(state.DomainThreads) // A turn can end or start meanwhile.
						st.TrackThreadMessages(pg.thread)
						if _, ok := findMessageByKey(st, pg.thread, pg.key); ok { // A tap says if it is gone.
							offered = slices.Contains(phoneActions(st, pg.thread, pg.msg), chat.Retry)
						}
						return offered
					}
					ui.DynamicOn(retry, func(bool) {
						Group(func() {
							for _, a := range phoneActions(st, pg.thread, pg.msg) {
								GroupRow("mobile-message-"+string(a), GroupRowSpec{
									Leading: func() { IconTile(messageIcons[a], nil) }, Title: string(a), Chevron: a == chat.Edit || a == selectText,
								}).OnClick(func() {
									mygo.Haptics.Selection()
									s.act(st, pg, a)
								})
							}
						})
					})
				})
			}
		})
	})
}

func messageHeader(title string, buttons func()) {
	ui.Row().Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		Label(SheetTitle, title, style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
		if buttons != nil {
			buttons()
		}
	})
}

func messageBody(content func()) {
	ui.ScrollView().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
		sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(content)
	})
}

func renderMessageEdit(st *state.AppState, s *Shell, pg *messagePage) {
	sh := s.message
	// The buttons are up here, so that the keyboard leaves room for the text.
	messageHeader(string(chat.Edit), func() {
		Button("mobile-message-cancel", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Cancel"}).OnClick(func() {
			sh.open.Set(false)
			chat.CancelEdit(pg.draft)
		})
		type saveState struct{ can, saving bool }
		ui.DynamicOn(func() saveState { return saveState{chat.CanSave(pg.draft), pg.draft.Saving.Get()} }, func(now saveState) {
			Button("mobile-message-save", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: chat.SaveEdit, Loading: now.saving, Disabled: !now.can}).OnClick(func() {
				if m, ok := s.messageNow(st, pg, chat.Edit); ok {
					sh.open.Set(false)
					chat.SaveDraft(st, phoneRunCall(st), pg.thread, m.ID)
				}
			})
		})
	})
	messageBody(func() {
		textBox("mobile-message-text", pg.draft.Text, "", "Message", 3, 8).AutoFocus().OnChange(func() { pg.draft.Edited = true })
	})
}
