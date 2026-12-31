package thread

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const submitTestPlaceholder = "Ask anything, / for commands, @ for context"

// composerSubmitFixture renders a bare composer over a state whose two
// providers differ only in image support, recording what it sends.
func composerSubmitFixture(t *testing.T) (*state.AppState, *composerState, *ui.Tester, *[]string) {
	t.Helper()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	provider := func(id, name string, images bool) protocol.ProviderInfo {
		return protocol.ProviderInfo{
			ID: id, Name: name, Available: true, Authenticated: true, DefaultModel: "m-" + id,
			Capabilities: protocol.ProviderCapabilities{Images: images},
			Models:       []protocol.ModelInfo{{ID: "m-" + id, ProviderID: id, Name: "M " + id, Enabled: true, SupportsEffort: true}},
		}
	}
	st.SetProviders([]protocol.ProviderInfo{provider("vision", "Vision", true), provider("textonly", "TextOnly", false)})
	cs := newComposerState()
	cs.ProviderID.Set("vision")
	var sent []string
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{
			KeyPrefix: "t",
			IsHome:    true,
			OnSubmit:  func(text string) { sent = append(sent, text) },
		})
	}, 900, 500)
	t.Cleanup(tt.Close)
	return st, cs, tt, &sent
}

func typeDraft(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	if err := tt.Click(submitTestPlaceholder); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type(text)
}

func draftValue(tt *ui.Tester) string {
	info, _ := tt.AccessNamed(submitTestPlaceholder)
	return info.Value
}

func hasToast(st *state.AppState, sub string) bool {
	for _, toast := range st.Toasts {
		if strings.Contains(toast.Title+" "+toast.Body, sub) {
			return true
		}
	}
	return false
}

func TestComposerEnterWithPendingUploadsWaitsForThem(t *testing.T) {
	for _, tc := range []struct {
		name string
		mods ui.Modifiers
	}{
		{"enter", 0},
		{"cmd_enter", ui.Cmd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, cs, tt, sent := composerSubmitFixture(t)
			typeDraft(t, tt, "hello there")
			cs.uploads.Peek().Pending.Set(1)

			tt.Key(tc.mods, ui.KeyEnter)
			if len(*sent) != 0 {
				t.Fatalf("nothing may send while uploads are pending, sent %q", *sent)
			}
			if got := draftValue(tt); got != "hello there" {
				t.Fatalf("draft lost on blocked send: %q", got)
			}
			tt.Frame()
			if !tt.HasText("Sends when the upload is done") {
				t.Fatalf("it doesn't say that it waits: %q", tt.Texts())
			}

			cs.uploadDone(st, cs.uploads.Peek(), true)
			cs.uploadDone(st, cs.uploads.Peek(), true) // nothing is left to send
			tt.Frame()
			if len(*sent) != 1 || (*sent)[0] != "hello there" {
				t.Fatalf("expected one send once uploads finished, sent %q", *sent)
			}
			if got := draftValue(tt); got != "" {
				t.Fatalf("draft should clear after send, got %q", got)
			}
		})
	}
}

func TestComposerSendBlocksImagesForProviderWithoutImages(t *testing.T) {
	st, cs, tt, sent := composerSubmitFixture(t)
	cs.Attachments.Set([]composerAttachment{
		{ID: "a1", Filename: "shot.png", MimeType: "image/png"},
		{ID: "a2", Filename: "notes.txt", MimeType: "text/plain"},
	})
	typeDraft(t, tt, "look")
	// Attached under an image-capable provider, then switched away.
	cs.ProviderID.Set("textonly")
	tt.Frame()

	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 0 {
		t.Fatalf("images must not go to a provider without image support, sent %q", *sent)
	}
	if got := draftValue(tt); got != "look" || len(cs.Attachments.Peek()) != 2 {
		t.Fatalf("blocked send must keep draft and attachments: draft=%q attachments=%d", got, len(cs.Attachments.Peek()))
	}
	if !hasToast(st, "TextOnly doesn't support image attachments") {
		t.Fatalf("expected unsupported-image toast, got %+v", st.Toasts)
	}

	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	if len(*sent) != 0 {
		t.Fatalf("Send button must be blocked too, sent %q", *sent)
	}

	// Switching back to the image-capable provider allows the send.
	cs.ProviderID.Set("vision")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 1 || (*sent)[0] != "look" {
		t.Fatalf("expected send after switching back, sent %q", *sent)
	}
}

// hugePNGHeader returns a valid PNG signature and IHDR claiming the given
// dimensions, with no image data: a few dozen bytes standing in for a small,
// highly compressible file that would decode to gigabytes.
func hugePNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte("\x89PNG\r\n\x1a\n"))
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6 // 8-bit RGBA
	chunk := append([]byte("IHDR"), ihdr...)
	binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	buf.Write(chunk)
	binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return buf.Bytes()
}

func TestAttachmentThumbnailSkipsHugeDimensions(t *testing.T) {
	huge := hugePNGHeader(30000, 30000)
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(huge)); err != nil || cfg.Width != 30000 {
		t.Fatalf("test header must parse as a 30000px PNG: %+v %v", cfg, err)
	}
	if b := attachmentThumbnail("image/png", huge); b != nil {
		t.Fatal("an image over the pixel budget must not be decoded for a thumbnail")
	}

	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var small bytes.Buffer
	if err := png.Encode(&small, img); err != nil {
		t.Fatal(err)
	}
	if b := attachmentThumbnail("image/png", small.Bytes()); b == nil {
		t.Fatal("a small image must still get a thumbnail")
	}

	// The budget applies to decodable images too, not only bad headers.
	prev := attachmentThumbMaxPixels
	defer func() { attachmentThumbMaxPixels = prev }()
	attachmentThumbMaxPixels = 15
	if b := attachmentThumbnail("image/png", small.Bytes()); b != nil {
		t.Fatal("a 16-pixel image over a 15-pixel budget must not be decoded")
	}
}

func TestComposerBuiltinCommandRunsWithBlockedImages(t *testing.T) {
	st, cs, tt, sent := composerSubmitFixture(t)
	cs.Attachments.Set([]composerAttachment{{ID: "a1", Filename: "shot.png", MimeType: "image/png"}})
	cs.ProviderID.Set("textonly")
	tt.Frame()
	typeDraft(t, tt, "/clear")

	tt.Key(0, ui.KeyEnter)
	if got := draftValue(tt); got != "" {
		t.Fatalf("/clear must run despite the blocked image, draft=%q", got)
	}
	if hasToast(st, "Remove images to send") {
		t.Fatalf("a built-in command sends nothing and must not be blocked, toasts=%+v", st.Toasts)
	}
	if len(*sent) != 0 || len(cs.Attachments.Peek()) != 1 {
		t.Fatalf("/clear must not send or drop attachments: sent=%q attachments=%d", *sent, len(cs.Attachments.Peek()))
	}

	// A skill command submits a prompt, so the image block still applies.
	st.Skills = []protocol.Skill{{Name: "review-pr", Enabled: true, Content: "Review it."}}
	typeDraft(t, tt, "/review-pr now")
	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 0 || !hasToast(st, "Remove images to send") {
		t.Fatalf("skill command with a blocked image must not send: sent=%q toasts=%+v", *sent, st.Toasts)
	}
	if got := draftValue(tt); got != "/review-pr now" {
		t.Fatalf("blocked skill command must keep its draft, got %q", got)
	}
}

func TestComposerSkillCommandClearsSentAttachments(t *testing.T) {
	st, cs, tt, sent := composerSubmitFixture(t)
	st.Skills = []protocol.Skill{{Name: "review-pr", Enabled: true, Content: "Review it."}}
	cs.Attachments.Set([]composerAttachment{{ID: "a1", Filename: "shot.png", MimeType: "image/png"}})
	typeDraft(t, tt, "/review-pr now")

	tt.Key(0, ui.KeyEnter)
	if len(*sent) != 1 || !strings.Contains((*sent)[0], "Review it.") {
		t.Fatalf("expected the expanded skill prompt sent, got %q", *sent)
	}
	if len(cs.Attachments.Peek()) != 0 {
		t.Fatalf("attachments sent with the skill prompt must clear, got %d", len(cs.Attachments.Peek()))
	}
	if got := draftValue(tt); got != "" {
		t.Fatalf("draft should clear after the skill prompt is sent, got %q", got)
	}
}

type sendBackend struct {
	state.BaseBackend
	err error
}

func (b sendBackend) SendMessage(context.Context, protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	return protocol.MessageSendResult{}, b.err
}

func TestMessageTheHubDoesNotTakeComesBack(t *testing.T) {
	for _, err := range []error{protocol.NewRPCError(protocol.ErrCodeInternal, "disk full", false), context.DeadlineExceeded, state.ErrBackendUnavailable} {
		st := state.NewAppState(sendBackend{err: err})
		st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
		files := []composerAttachment{{ID: "a1", Filename: "notes.txt"}}
		sendThreadMessage(st, newComposerState(), "th", "written with care", files, false, "")
		back := st.UnsentMessages["th"]
		if len(back) != 1 || back[0].Text != "written with care" || len(back[0].Attachments) != 1 || len(st.ActiveMessages["th"]) != 0 {
			t.Errorf("%v: got back %+v, and the chat shows %+v", err, back, st.ActiveMessages["th"])
		}
		th, _ := st.FindThread("th")
		retryFailedThread(st, newComposerState(), th, "th")
		if len(st.UnsentMessages["th"]) != 1 {
			t.Errorf("%v: Retry's own words went to the composer: %+v", err, st.UnsentMessages["th"])
		}
	}
}

func TestRetryFailedThreadLeavesComposerAttachments(t *testing.T) {
	st := state.NewAppState(sendBackend{})
	tid := "th-retry"
	st.UpsertThread(protocol.Thread{ID: tid, Status: protocol.ThreadStatusError})
	cs := newComposerState()
	cs.Attachments.Set([]composerAttachment{{ID: "a1", Filename: "shot.png", MimeType: "image/png"}})

	th, _ := st.FindThread(tid)
	retryFailedThread(st, cs, th, tid)

	msgs := st.ActiveMessages[tid]
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0].Text, "Retry starting") {
		t.Fatalf("expected the retry prompt sent, got %+v", msgs)
	}
	if len(msgs[0].Attachments) != 0 {
		t.Fatalf("the retry prompt must not carry the composer's attachments, got %+v", msgs[0].Attachments)
	}
	if len(cs.Attachments.Peek()) != 1 {
		t.Fatalf("the user's staged attachments must stay in the composer, got %d", len(cs.Attachments.Peek()))
	}
}

// A card's screenshot, attached while the provider took images, doesn't
// block a send after a switch to one that doesn't: it's hidden in the card,
// so the send drops it. A photo the user attached still blocks.
func TestComposerSendDropsCardScreenshotsWithoutImageSupport(t *testing.T) {
	st, cs, _, _ := composerSubmitFixture(t)
	var sentAtts [][]composerAttachment
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		renderComposer(st, cs, composerOptions{
			KeyPrefix: "t",
			IsHome:    true,
			OnSubmit:  func(string) { sentAtts = append(sentAtts, cs.Attachments.Peek()) },
		})
	}, 900, 500)
	t.Cleanup(tt.Close)
	shot := composerAttachment{ID: "a1", Filename: "browser-annotation-1.png", MimeType: "image/png"}
	card := composerAttachment{ID: "a2", Filename: "browser-annotation-1" + protocol.AnnotationFileSuffix, MimeType: protocol.AnnotationMIME,
		Card: &annotate.Card{Comment: "Make it red", Image: "browser-annotation-1.png"}}
	photo := composerAttachment{ID: "a3", Filename: "photo.png", MimeType: "image/png"}

	cs.Attachments.Set([]composerAttachment{shot, card, photo})
	cs.ProviderID.Set("textonly")
	tt.Frame()
	typeDraft(t, tt, "fix")
	tt.Key(0, ui.KeyEnter)
	if len(sentAtts) != 0 || !hasToast(st, "Remove images to send") {
		t.Fatalf("the user's photo must still block: sent=%v toasts=%+v", sentAtts, st.Toasts)
	}

	st.Toasts = nil
	cs.Attachments.Set([]composerAttachment{shot, card})
	tt.Frame()
	// A send that waited for an upload goes unwatched, so it leaves nothing out.
	cs.uploads.Peek().Pending.Set(1)
	tt.Key(0, ui.KeyEnter)
	cs.uploadDone(st, cs.uploads.Peek(), true)
	tt.Frame()
	if len(sentAtts) != 0 || len(cs.Attachments.Peek()) != 2 || cs.Draft.Peek() == "" || !hasToast(st, "Message not sent") {
		t.Fatalf("after the wait: sent=%v draft=%q toasts=%+v", sentAtts, cs.Draft.Peek(), st.Toasts)
	}
	st.Toasts = nil
	tt.Key(0, ui.KeyEnter)
	if hasToast(st, "Remove images to send") || len(sentAtts) != 1 {
		t.Fatalf("a card's hidden screenshot blocked the send: sent=%d toasts=%+v", len(sentAtts), st.Toasts)
	}
	if got := sentAtts[0]; len(got) != 1 || got[0].ID != "a2" {
		t.Fatalf("sent attachments = %+v, want the card's JSON alone", got)
	}
	if !hasToast(st, "Screenshot not attached") {
		t.Fatalf("dropping the screenshot must say so, toasts=%+v", st.Toasts)
	}
}

func TestPlanCommandInCaptain(t *testing.T) {
	st, cs, _, _ := composerSubmitFixture(t)
	st.Backend = &pickyHub{refuse: func(int) bool { return false }}
	st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, PermissionMode: protocol.PermissionFullAccess})
	st.Preferences.DefaultPermissions = protocol.PermissionFullAccess
	opts := composerOptions{ThreadID: "cap"}
	cap, _ := st.FindThread("cap")

	if !runBuiltinSlashCommand("/plan", st, cs, opts) || cap.PermissionMode != protocol.PermissionFullAccess || !hasToast(st, "No plan mode here") {
		t.Fatalf("/plan must leave a Captain's access alone: %q, %+v", cap.PermissionMode, st.Toasts)
	}
	cap.PermissionMode = protocol.PermissionPlan
	if !runBuiltinSlashCommand("/plan", st, cs, opts) || cap.PermissionMode != protocol.PermissionSupervised {
		t.Fatalf("/plan must end a Captain's plan mode without giving it more than asking: %q", cap.PermissionMode)
	}
}

func TestHomeLaunchShowsItsAttachments(t *testing.T) {
	st := state.NewAppState(sendBackend{})
	cs := newComposerState()
	cs.Attachments.Set([]composerAttachment{{ID: "a1", Filename: "one.png", MimeType: "image/png"}, {ID: "a2", Filename: "two.png", MimeType: "image/png"}})
	launchNewThread(st, cs, "look at these")
	for id := range st.PendingLaunches {
		if msgs := st.ActiveMessages[id]; len(msgs) == 1 && len(msgs[0].Attachments) == 2 {
			return
		}
	}
	t.Fatalf("no placeholder shows both images: %+v", st.ActiveMessages)
}

type refreshingBackend struct {
	state.BaseBackend
	onSend func()
	res    protocol.MessageSendResult
}

func (b *refreshingBackend) SendMessage(context.Context, protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.onSend()
	return b.res, nil
}

// Copying images to the thread's host takes a while. A message list read
// meanwhile, which can't have the message yet, doesn't take it away.
func TestMessageBeingSentSurvivesARefresh(t *testing.T) {
	b := &refreshingBackend{}
	st := state.NewAppState(b)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	files := []composerAttachment{{ID: "a1", Filename: "shot.png", MimeType: "image/png", SHA256: "5e17"}}
	saved := protocol.Message{ID: "m-saved", Role: protocol.RoleUser, Text: "look", Attachments: []protocol.Attachment{{ID: "a2", SHA256: "5e17"}}}
	b.onSend = func() {
		st.ApplyMessageList("th", protocol.MessageListResult{})
		if msgs := st.ActiveMessages["th"]; len(msgs) != 1 || len(msgs[0].Attachments) != 1 {
			t.Errorf("a refresh during the send left %+v", msgs)
		}
		st.ApplyMessageList("th", protocol.MessageListResult{Messages: []protocol.Message{saved}})
		if msgs := st.ActiveMessages["th"]; len(msgs) != 1 || msgs[0].ID != saved.ID {
			t.Errorf("the hub's copy should replace the message, got %+v", msgs)
		}
	}
	sendThreadMessage(st, newComposerState(), "th", "look", files, false, "")

	// Once answered, the hub's list is all there is.
	b.onSend = func() {}
	sendThreadMessage(st, newComposerState(), "th", "again", nil, false, "")
	st.ApplyMessageList("th", protocol.MessageListResult{Messages: []protocol.Message{saved}})
	if msgs := st.ActiveMessages["th"]; len(msgs) != 1 {
		t.Errorf("an answered send stayed next to the hub's list: %+v", msgs)
	}
}

// Two images sent one after the other, with no text: lists that have only the
// first, or that were read before the second was saved, leave the second.
func TestImageBeingSentSurvivesOtherLists(t *testing.T) {
	for _, status := range []protocol.ThreadStatus{protocol.ThreadStatusIdle, protocol.ThreadStatusWorking} {
		b := &refreshingBackend{}
		st := state.NewAppState(b)
		st.Preferences.BusyDelivery = "queue"
		st.UpsertThread(protocol.Thread{ID: "th", Status: status})
		at := time.Now()
		var list protocol.MessageListResult
		image := func(sum string) []composerAttachment {
			return []composerAttachment{{ID: sum, Filename: sum + ".png", MimeType: "image/png", SHA256: sum}}
		}
		// save has the hub store an image, and a list read just before arrive.
		save := func(sum string) {
			atts := []protocol.Attachment{{ID: "hub-" + sum, SHA256: sum}}
			stale := list
			if status == protocol.ThreadStatusWorking {
				list.Queue = append(slices.Clone(list.Queue), protocol.QueuedMessage{ID: "q-" + sum, ThreadID: "th", Attachments: atts, CreatedAt: at})
				b.res = protocol.MessageSendResult{Queued: &list.Queue[len(list.Queue)-1]}
			} else {
				list.Messages = append(slices.Clone(list.Messages), protocol.Message{ID: "m-" + sum, ThreadID: "th", Role: protocol.RoleUser, Attachments: atts, CreatedAt: at})
				b.res = protocol.MessageSendResult{Message: &list.Messages[len(list.Messages)-1]}
			}
			at = at.Add(time.Second)
			st.ApplyMessageList("th", stale)
		}
		shown := func(when string, want ...string) {
			t.Helper()
			var got []string
			for _, m := range st.ActiveMessages["th"] {
				got = append(got, m.Attachments[0].SHA256)
			}
			for _, q := range st.QueuedMessages["th"] {
				got = append(got, q.Attachments[0].SHA256)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, %s: shows %q, want %q", status, when, got, want)
			}
		}
		b.onSend = func() { save("one") }
		sendThreadMessage(st, newComposerState(), "th", "", image("one"), status == protocol.ThreadStatusWorking, "")
		shown("after the first", "one")
		b.onSend = func() {
			shown("while sending", "one", "two")
			st.ApplyMessageList("th", list)
			shown("with a list of the first", "one", "two")
			save("two")
		}
		sendThreadMessage(st, newComposerState(), "th", "", image("two"), status == protocol.ThreadStatusWorking, "")
		stale := protocol.MessageListResult{Messages: list.Messages[:min(1, len(list.Messages))], Queue: list.Queue[:min(1, len(list.Queue))]}
		st.ApplyMessageList("th", stale)
		shown("with a list read before the answer", "one", "two")
		if q := st.QueuedMessages["th"]; len(q) == 2 && q[1].ID != "q-two" {
			t.Errorf("Cancel would use the ID %s", q[1].ID)
		}
		st.ApplyMessageList("th", list)
		shown("in the end", "one", "two")
	}
}

// A turn that ends while its follow-up's image is copied: the hub sends what
// the app shows as queued. A steer that misses its turn is queued instead.
// Either way the image is shown once, all the time.
func TestImageDeliveredAnotherWayStaysOnce(t *testing.T) {
	atts := []protocol.Attachment{{ID: "hub-one", SHA256: "one"}}
	msg := protocol.Message{ID: "m-one", ThreadID: "th", Role: protocol.RoleUser, Attachments: atts, CreatedAt: time.Now()}
	item := protocol.QueuedMessage{ID: "q-one", ThreadID: "th", Attachments: atts, CreatedAt: time.Now()}
	for _, tc := range []struct {
		delivery string
		res      protocol.MessageSendResult
		list     protocol.MessageListResult
	}{
		{"queue", protocol.MessageSendResult{Message: &msg}, protocol.MessageListResult{Messages: []protocol.Message{msg}}},
		{"steer", protocol.MessageSendResult{Queued: &item}, protocol.MessageListResult{Queue: []protocol.QueuedMessage{item}}},
	} {
		for _, listFirst := range []bool{false, true} {
			b := &refreshingBackend{res: tc.res}
			st := state.NewAppState(b)
			st.Preferences.BusyDelivery = tc.delivery
			st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusWorking, ProviderID: "p"})
			st.SetProviders([]protocol.ProviderInfo{{ID: "p", Capabilities: protocol.ProviderCapabilities{SteerInFlight: true}}})
			check := func(when string) {
				t.Helper()
				if n := len(st.ActiveMessages["th"]) + len(st.QueuedMessages["th"]); n != 1 {
					t.Errorf("%s, list first %v, %s: the image is shown %d times", tc.delivery, listFirst, when, n)
				}
			}
			b.onSend = func() {
				check("while sending")
				if listFirst {
					st.ApplyMessageList("th", tc.list)
					check("with a list that has it")
				}
			}
			sendThreadMessage(st, newComposerState(), "th", "", []composerAttachment{{ID: "one", Filename: "one.png", MimeType: "image/png", SHA256: "one"}}, true, "")
			check("once answered")
			if !listFirst {
				st.ApplyMessageList("th", protocol.MessageListResult{})
				check("with a list read before the answer")
			}
			st.ApplyMessageList("th", tc.list)
			check("in the end")
		}
	}
}

func TestAnswerAfterAHubSwitch(t *testing.T) {
	st := state.NewAppState(sendBackend{})
	st.SendingMessageAnswered("th", "msg-user-1", protocol.MessageSendResult{Message: &protocol.Message{ID: "m"}})
	if len(st.ActiveMessages["th"]) != 0 {
		t.Error("another hub's message is shown")
	}
}

func TestQueuedImageHasAName(t *testing.T) {
	if got := queuedPreview(protocol.QueuedMessage{Attachments: []protocol.Attachment{{Filename: "a.png"}, {Filename: "b.png"}}}); got != "a.png, b.png" {
		t.Errorf("queued images show %q", got)
	}
}
