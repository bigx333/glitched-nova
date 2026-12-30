package mobile

import (
	"slices"
	"strings"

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
	open  *ui.Signal[bool]
	page  *ui.Signal[*messagePage]
	edits map[[2]string]*messagePage // by thread and message
}

type messagePage struct {
	thread, key string
	kind        messagePageKind
	msg         protocol.Message   // as it was when the page opened
	text        *ui.Signal[string] // while it is edited
	edited      bool               // The user typed in text, and the hub hasn't taken what is there now.
	saving      *ui.Signal[bool]   // The hub hasn't answered the last save. Until then there is no other.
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

func phoneActions(threadID string, m protocol.Message) []chat.Action {
	actions := chat.Actions(threadID, m)
	if i := slices.Index(actions, chat.Copy); i >= 0 {
		actions = slices.Insert(actions, i+1, selectText)
	}
	return actions
}

func (sh *messageSheet) leaveHub() {
	sh.open.Set(false)
	sh.edits = nil
}

func (s *Shell) openMessage(st *state.AppState, threadID, key string) {
	m, ok := findMessageByKey(st, threadID, key)
	if !ok || len(phoneActions(threadID, m)) == 0 {
		return
	}
	s.message.page.Set(&messagePage{thread: threadID, key: key, msg: m})
	s.message.open.Set(true)
}

// messageNow returns the message of a page if it still offers action. If not,
// the sheet closes and says that nothing was done.
func (s *Shell) messageNow(st *state.AppState, pg *messagePage, action chat.Action) (protocol.Message, bool) {
	m, ok := findMessageByKey(st, pg.thread, pg.key)
	if !ok || !slices.Contains(phoneActions(pg.thread, m), action) {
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
		id := [2]string{pg.thread, pg.key}
		edit := sh.edits[id]
		if edit == nil {
			if sh.edits == nil {
				sh.edits = make(map[[2]string]*messagePage)
			}
			edit = &messagePage{thread: pg.thread, key: pg.key, kind: messageEdit, msg: m, text: ui.NewSignal(m.Text), saving: ui.NewSignal(false)}
			sh.edits[id] = edit
		}
		if !edit.edited {
			edit.text.Set(m.Text)
		}
		sh.page.Set(edit)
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
	Sheet(sh.open, SheetSpec{
		DetentsFunc: func() []float32 {
			pg := sh.page.Get()
			if pg == nil || pg.kind == messageText {
				return []float32{0.9}
			}
			height := 20 + HitMin + 16 + sheetScrollBottom
			if pg.kind == messageEdit {
				height += 200
			} else {
				height += RowHeight * float32(len(phoneActions(pg.thread, pg.msg)))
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
				messageHeader("Message", nil)
				messageBody(func() {
					Group(func() {
						for _, a := range phoneActions(pg.thread, pg.msg) {
							GroupRow("mobile-message-"+string(a), GroupRowSpec{
								Leading: func() { IconTile(messageIcons[a], nil) }, Title: string(a), Chevron: a == chat.Edit || a == selectText,
							}).OnClick(func() {
								mygo.Haptics.Selection()
								s.act(st, pg, a)
							})
						}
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

func (pg *messagePage) save(st *state.AppState, run state.RunCall, messageID string) {
	if pg.saving.Peek() {
		return
	}
	pg.saving.Set(true)
	text := pg.text.Peek()
	chat.EditMessage(st, run, pg.thread, messageID, text, func(ok bool) {
		pg.saving.Set(false)
		switch {
		case ok && pg.text.Peek() == text:
			pg.edited = false
		case !ok && !pg.edited: // Cancel dropped what came after it.
			pg.text.Set(text)
			pg.edited = true
		}
	})
}

func renderMessageEdit(st *state.AppState, s *Shell, pg *messagePage) {
	sh := s.message
	// The buttons are up here, so that the keyboard leaves room for the text.
	messageHeader(string(chat.Edit), func() {
		Button("mobile-message-cancel", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Cancel"}).OnClick(func() {
			sh.open.Set(false)
			pg.edited = false // The page stays, as it may be saving.
		})
		type saveState struct{ empty, saving bool }
		ui.DynamicOn(func() saveState { return saveState{strings.TrimSpace(pg.text.Get()) == "", pg.saving.Get()} }, func(now saveState) {
			Button("mobile-message-save", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: chat.SaveEdit, Loading: now.saving, Disabled: now.empty || now.saving}).OnClick(func() {
				if m, ok := s.messageNow(st, pg, chat.Edit); ok {
					sh.open.Set(false)
					pg.save(st, phoneRunCall(st), m.ID)
				}
			})
		})
	})
	messageBody(func() {
		textBox("mobile-message-text", pg.text, "", "Message", 3, 8).AutoFocus().OnChange(func() { pg.edited = true })
	})
}
