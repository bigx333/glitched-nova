package thread_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A message for a thread on another host comes back from the hub with new
// attachment IDs once the turn starts. Its images stay where they are, with no
// reload that would show them late.
func TestSentImagesStayWhenTheTurnStarts(t *testing.T) {
	const tid = "th-img-1"
	st, _, tt, dir := imageComposerFixture(t, true)
	db := &downloadBackend{} // every download fails
	db.uploadAtt.SHA256 = "5e17a11ced"
	st.Backend = db
	shot, _ := writeTestPNG(t, dir, "turn-start.png")
	dropOnComposer(t, tt, shot)
	tt.Frame()
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("send: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	before, ok := tt.Find("Image turn-start.png")
	if !ok {
		t.Fatalf("no image after sending; texts=%q", tt.Texts())
	}

	sent := st.ActiveMessages[tid][0]
	saved := sent
	saved.ID = "m-saved"
	saved.Attachments = []protocol.Attachment{{
		ID: "att-on-the-other-host", Filename: "turn-start.png", MimeType: "image/png",
		SHA256: "5e17a11ced", LocalPath: filepath.Join("/other/host/blobs", "5e17a11ced"),
	}}
	reply := protocol.Message{ID: "m-reply", ThreadID: tid, Role: protocol.RoleAssistant, Status: "streaming", Text: "Looking", CreatedAt: sent.CreatedAt.Add(time.Second)}
	for _, status := range []string{"", "streaming", "complete"} {
		list := protocol.MessageListResult{Messages: []protocol.Message{saved}}
		if status != "" {
			reply.Status = status
			list.Messages = append(list.Messages, reply)
		}
		st.ApplyMessageList(tid, list)
		tt.Frame()
		after, ok := tt.Find("Image turn-start.png")
		if !ok {
			t.Fatalf("the image went away (reply %q); texts=%q", status, tt.Texts())
		}
		if after.W != before.W || after.H != before.H {
			t.Fatalf("the image changed size: %+v, then %+v", before, after)
		}
	}
	if len(db.downloads) != 0 {
		t.Fatalf("the image was loaded again: %v", db.downloads)
	}
}

// After a restart previews load again: the message keeps their place.
func TestSentImageKeepsItsPlaceWhileLoading(t *testing.T) {
	st, _, tt, _ := imageComposerFixture(t, true)
	db := &blockingDownloadBackend{data: testPNG(t), started: make(chan string, 4), release: make(chan struct{})}
	st.Backend = db
	st.ActiveHub.Kind = "remote"
	setSentUserMessage(st, "th-img-1", protocol.Attachment{ID: "att-place", Filename: "a-rather-long-screenshot-name.png", MimeType: "image/png"})
	st.AttachWindow(&mygo.Window{})
	tt.Frame()
	<-db.started
	loading, ok := tt.Find("Open a-rather-long-screenshot-name.png")
	if !ok {
		t.Fatalf("nothing holds the image's place; texts=%q", tt.Texts())
	}
	st.AttachWindow(nil) // the load applies inline
	close(db.release)
	waitTexts(t, tt, "the image", func() bool { _, ok := tt.Find("Image a-rather-long-screenshot-name.png"); return ok })
	if loaded, _ := tt.Find("Open a-rather-long-screenshot-name.png"); loaded != loading {
		t.Fatalf("the message moved as its image loaded: %+v, then %+v", loading, loaded)
	}
}

// A new thread shows the images of its first message from the start, before
// the hub's copy of that message arrives.
func TestNewThreadShowsFirstMessageAttachments(t *testing.T) {
	for _, prompt := range []string{"look", ""} {
		st := state.NewAppState(&mockUploadBackend{})
		att := protocol.Attachment{ID: "att-1", Filename: "a.png", MimeType: "image/png"}
		id := st.StartLaunch(protocol.LaunchStartParams{Thread: &protocol.ThreadCreateParams{InitialPrompt: prompt, AttachmentIDs: []string{att.ID}}}, att)
		if msgs := st.ActiveMessages[st.LaunchedThread(id)]; len(msgs) != 1 || len(msgs[0].Attachments) != 1 || msgs[0].Attachments[0].ID != att.ID {
			t.Errorf("prompt %q: the new thread shows %+v", prompt, msgs)
		}
	}
}

type refusingBackend struct {
	mockUploadBackend
	sent []protocol.MessageSendParams
}

func (b *refusingBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.sent = append(b.sent, p)
	return protocol.MessageSendResult{}, protocol.NewRPCError(protocol.ErrCodeInternal, "copy attachment to the thread's host: disk full", false)
}

// When an image can't be copied to the thread's host, the user is told and
// can send text and image again, whether or not a turn runs.
func TestFailedSendGivesTextAndImageBack(t *testing.T) {
	for _, status := range []protocol.ThreadStatus{protocol.ThreadStatusIdle, protocol.ThreadStatusWorking} {
		for _, text := range []string{"look", ""} {
			t.Run(string(status)+"/"+text, func(t *testing.T) {
				st, _, tt, dir := imageComposerFixture(t, true)
				b := &refusingBackend{}
				st.Backend = b
				shot, _ := writeTestPNG(t, dir, "keep.png")
				dropOnComposer(t, tt, shot)
				tt.Frame()
				st.SetThreadStatus("th-img-1", status)
				tt.Frame()
				placeholder := "Ask anything, / for commands, @ for context"
				if status == protocol.ThreadStatusWorking {
					placeholder = "Queue a follow-up message... (/ for commands, @ for context)"
				}
				if err := tt.Click(placeholder); err != nil {
					t.Fatal(err)
				}
				if text != "" {
					tt.Type(text)
				}
				tt.Key(0, ui.KeyEnter)
				waitTexts(t, tt, "the image in the unsent message", func() bool {
					_, ok := tt.Find("Open keep.png")
					return ok && len(b.sent) == 1
				})
				if len(b.sent[0].AttachmentIDs) != 1 || b.sent[0].Text != text {
					t.Fatalf("sent %+v", b.sent)
				}
				if draft, _ := tt.AccessNamed(placeholder); draft.Value != "" {
					t.Errorf("the composer has %q back", draft.Value)
				}
				if len(st.ActiveMessages["th-img-1"]) != 0 || len(st.QueuedMessages["th-img-1"]) != 0 {
					t.Error("the chat still shows the message that failed")
				}
				if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Kind != state.ToastError {
					t.Errorf("no error shown: %+v", st.Toasts)
				}
				if err := tt.Click("Send again"); err != nil {
					t.Fatal(err)
				}
				waitTexts(t, tt, "the second send", func() bool { return len(b.sent) == 2 })
				if first, again := b.sent[0], b.sent[1]; again.CommandID != first.CommandID || again.Text != text || !slices.Equal(again.AttachmentIDs, first.AttachmentIDs) {
					t.Errorf("sent again as %+v, first as %+v", again, first)
				}
			})
		}
	}
}
