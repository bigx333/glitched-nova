package server_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// remoteAttachmentEnv is a hub with one remote host, whose agent is agent.
type remoteAttachmentEnv struct {
	hub, peer *server.Server
	cli       *client.Client // of the hub, as the desktop app connects
	agent     *provider.MockAdapter
	hostID    string
}

func newRemoteAttachmentEnv(t *testing.T, scripts ...provider.MockTurnScript) *remoteAttachmentEnv {
	t.Helper()
	e := &remoteAttachmentEnv{agent: provider.NewMockAdapter(scripts...)}
	e.peer = startTestServer(t, e.agent)
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: t.TempDir(), DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "boat_attachments")
	hub, err := server.New(server.Config{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes:       sandbox.NewRegistry(creds, newMockSandboxAdapter(t, protocol.SandboxProviderBoat, e.peer)),
		NovadBinaryPath: stubNovadBinary(t), SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	e.hub, e.cli = hub, newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	created, err := e.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "vm"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v %v", created, err)
	}
	e.hostID = created.Host.ID
	return e
}

func (e *remoteAttachmentEnv) createThread(t *testing.T, prompt string, attIDs ...string) *protocol.Thread {
	t.Helper()
	th, err := e.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{
		HostID: e.hostID, WorktreeMode: "scratch", Title: "Remote", ProviderID: "mock", ModelID: "mock-sonnet",
		InitialPrompt: prompt, AttachmentIDs: attIDs,
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	return th
}

// testPNG is a synthetic screenshot, different for each shade.
func testPNG(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for i := range 64 {
		img.Set(i%8, i/8, color.RGBA{shade, 90, 200, 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func upload(t *testing.T, cli *client.Client, threadID, name, mimeType string, data []byte) *protocol.Attachment {
	t.Helper()
	att, err := cli.UploadAttachment(t.Context(), threadID, name, mimeType, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("UploadAttachment %s: %v", name, err)
	}
	return att
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// agentInputs are the attachments of every turn and steer the agent took.
func (e *remoteAttachmentEnv) agentInputs() [][]provider.TurnAttachment {
	var out [][]provider.TurnAttachment
	for _, s := range e.agent.Sessions() {
		for _, turn := range s.SentTurns() {
			out = append(out, turn.Attachments)
		}
		for _, steer := range s.RecordedSteers() {
			out = append(out, steer.Attachments)
		}
	}
	return out
}

// checkAgentGot checks that the agent's input n holds files readable on its
// own machine, with the names and bytes of the ones uploaded to the hub.
func (e *remoteAttachmentEnv) checkAgentGot(t *testing.T, n int, names []string, want [][]byte) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("agent input %d", n), func() bool { return len(e.agentInputs()) > n })
	got := e.agentInputs()[n]
	if len(got) != len(want) {
		t.Errorf("the agent got %d attachments, want %d", len(got), len(want))
		return
	}
	for i, a := range got {
		data, err := os.ReadFile(a.Path)
		if err != nil || !bytes.Equal(data, want[i]) || a.Filename != names[i] {
			t.Errorf("agent attachment %d = %q at %q (%v), want %q with the uploaded bytes", i, a.Filename, a.Path, err, names[i])
		}
	}
}

// checkShown checks that the hub's copy of the message has the attachments
// and that the hub itself serves their bytes, as the app loads previews.
func (e *remoteAttachmentEnv) checkShown(t *testing.T, msg protocol.Message, want [][]byte) {
	t.Helper()
	if len(msg.Attachments) != len(want) {
		t.Errorf("message %q has %d attachments, want %d", msg.Text, len(msg.Attachments), len(want))
		return
	}
	for i, a := range msg.Attachments {
		rc, _, err := e.cli.DownloadAttachment(t.Context(), a.ID)
		if err != nil {
			t.Errorf("the hub does not serve %s: %v", a.Filename, err)
			continue
		}
		data, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !bytes.Equal(data, want[i]) {
			t.Errorf("the hub serves other bytes for %s", a.Filename)
		}
	}
}

func (e *remoteAttachmentEnv) userMessages(t *testing.T, threadID string) []protocol.Message {
	t.Helper()
	res, err := e.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: threadID, Limit: 50})
	if err != nil {
		t.Fatalf("MessageList: %v", err)
	}
	return slices.DeleteFunc(res.Messages, func(m protocol.Message) bool { return m.Role != protocol.RoleUser })
}

// The app uploads to its hub, so a message for a thread on another host has to
// bring its attachments along: that host knows nothing of the hub's IDs.
func TestRemoteMessageKeepsAttachments(t *testing.T) {
	t.Parallel()
	e := newRemoteAttachmentEnv(t)
	one, two := testPNG(t, 10), testPNG(t, 200)

	th := e.createThread(t, "first", upload(t, e.cli, "", "a.png", "image/png", one).ID)
	e.checkAgentGot(t, 0, []string{"a.png"}, [][]byte{one})
	e.checkShown(t, e.userMessages(t, th.ID)[0], [][]byte{one})
	waitUntil(t, "the first turn to end", func() bool { return e.peer.Engine().ActiveRunCount() == 0 })

	// A follow-up of images only, several of them.
	ids := []string{
		upload(t, e.cli, th.ID, "a.png", "image/png", one).ID,
		upload(t, e.cli, th.ID, "b.png", "image/png", two).ID,
	}
	if _, err := e.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, AttachmentIDs: ids}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}
	e.checkAgentGot(t, 1, []string{"a.png", "b.png"}, [][]byte{one, two})
	e.checkShown(t, e.userMessages(t, th.ID)[1], [][]byte{one, two})
}

func TestRemoteQueuedAndSteeredMessagesKeepAttachments(t *testing.T) {
	t.Parallel()
	e := newRemoteAttachmentEnv(t, provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true})
	img := testPNG(t, 60)
	th := e.createThread(t, "long job")
	waitUntil(t, "the agent to start", func() bool { return len(e.agentInputs()) == 1 })

	steer := upload(t, e.cli, th.ID, "steer.png", "image/png", img)
	if _, err := e.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "steer", Delivery: "auto", AttachmentIDs: []string{steer.ID}}); err != nil {
		t.Fatalf("steer: %v", err)
	}
	e.checkAgentGot(t, 1, []string{"steer.png"}, [][]byte{img})
	e.checkShown(t, e.userMessages(t, th.ID)[1], [][]byte{img})

	queued := upload(t, e.cli, th.ID, "queued.png", "image/png", img)
	res, err := e.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "later", Delivery: "queue", AttachmentIDs: []string{queued.ID}})
	if err != nil || res.Queued == nil {
		t.Fatalf("queue: %+v %v", res, err)
	}
	e.checkShown(t, protocol.Message{Text: "queued", Attachments: res.Queued.Attachments}, [][]byte{img})
}

// With a turn running, a message of only an image reaches the agent too:
// steered into the turn, or queued and sent once it ends.
func TestRemoteImageOnlyMessageDuringATurn(t *testing.T) {
	t.Parallel()
	for _, delivery := range []string{"auto", "queue"} {
		t.Run(delivery, func(t *testing.T) {
			t.Parallel()
			e := newRemoteAttachmentEnv(t, provider.MockTurnScript{TextChunks: []string{"a", "b", "c", "d"}, StepDelay: 400 * time.Millisecond})
			img := testPNG(t, 90)
			th := e.createThread(t, "long job")
			waitUntil(t, "the agent to start", func() bool { return len(e.agentInputs()) == 1 })
			att := upload(t, e.cli, th.ID, "only.png", "image/png", img)
			res, err := e.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Delivery: delivery, AttachmentIDs: []string{att.ID}})
			if err != nil || (res.Queued != nil) != (delivery == "queue") {
				t.Fatalf("send: %+v %v", res, err)
			}
			e.checkAgentGot(t, 1, []string{"only.png"}, [][]byte{img})
			waitUntil(t, "the message", func() bool { return len(e.userMessages(t, th.ID)) == 2 })
			e.checkShown(t, e.userMessages(t, th.ID)[1], [][]byte{img})
		})
	}
}

// An app that got no answer sends a message again under the same command ID.
// The thread has it once, on the hub or on another host.
func TestMessageSentAgainArrivesOnce(t *testing.T) {
	t.Parallel()
	e := newRemoteAttachmentEnv(t, provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true})
	th := e.createThread(t, "long job")
	waitUntil(t, "the agent to start", func() bool { return len(e.agentInputs()) == 1 })
	img := upload(t, e.cli, th.ID, "a.png", "image/png", testPNG(t, 60))
	for _, p := range []protocol.MessageSendParams{
		{CommandID: "steered", ThreadID: th.ID, Text: "steer", Delivery: "auto", AttachmentIDs: []string{img.ID}},
		{CommandID: "queued", ThreadID: th.ID, Text: "later", Delivery: "queue"},
	} {
		first, err := e.cli.MessageSend(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		again, err := e.cli.MessageSend(t.Context(), p)
		if err != nil {
			t.Fatalf("%s again: %v", p.CommandID, err)
		}
		if first.Message != nil && (again.Message == nil || again.Message.ID != first.Message.ID) {
			t.Errorf("%s again: %+v, first %+v", p.CommandID, again.Message, first.Message)
		}
	}
	queue, err := e.cli.MessageQueueList(t.Context(), th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msgs := e.userMessages(t, th.ID); len(msgs) != 2 || len(queue.Items) != 1 || len(e.agentInputs()) != 2 {
		t.Errorf("the thread has %d messages and %d queued, the agent got %d", len(msgs), len(queue.Items), len(e.agentInputs()))
	}
}

// An image that can't get to the thread's host fails the send. The agent
// never gets the message without it.
func TestRemoteSendFailsWhenAnImageCannotBeCopied(t *testing.T) {
	t.Parallel()
	e := newRemoteAttachmentEnv(t)
	th := e.createThread(t, "")
	send := func(id string) error {
		_, err := e.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "look", AttachmentIDs: []string{id}})
		return err
	}
	if err := send("att_unknown"); err == nil {
		t.Error("an attachment nobody has was dropped without an error")
	}

	att := upload(t, e.cli, th.ID, "a.png", "image/png", testPNG(t, 5))
	blobs := filepath.Join(e.peer.Store().DataDir(), "blobs")
	if err := os.RemoveAll(blobs); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blobs, nil, 0o600); err != nil { // the host can't store files
		t.Fatal(err)
	}
	if err := send(att.ID); err == nil {
		t.Error("the send succeeded without its image")
	}
	if _, err := e.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: e.hostID, WorktreeMode: "scratch", Title: "New", InitialPrompt: "look", AttachmentIDs: []string{att.ID}}); err == nil {
		t.Error("a new thread started without its image")
	}
	if msgs, inputs := e.userMessages(t, th.ID), e.agentInputs(); len(msgs) != 0 || len(inputs) != 0 {
		t.Errorf("the host took the message without its image: %+v, agent %+v", msgs, inputs)
	}

	// The upload is still on the hub, so sending again works once it can.
	if err := os.Remove(blobs); err != nil {
		t.Fatal(err)
	}
	if err := send(att.ID); err != nil {
		t.Fatalf("sending again: %v", err)
	}
	e.checkAgentGot(t, 0, []string{"a.png"}, [][]byte{testPNG(t, 5)})
}

// Trying again after some of the images were copied, or after a new thread
// failed, sends the message once, with all of them.
func TestRemoteRetryAfterAFailedCopySendsOnce(t *testing.T) {
	t.Parallel()
	one, two := testPNG(t, 20), testPNG(t, 30)
	// lose takes an uploaded file from the hub until the returned func.
	lose := func(t *testing.T, e *remoteAttachmentEnv, att *protocol.Attachment) func() {
		t.Helper()
		if err := os.Rename(att.LocalPath, att.LocalPath+".lost"); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.Rename(att.LocalPath+".lost", att.LocalPath); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(t *testing.T, e *remoteAttachmentEnv, threadID string) {
		t.Helper()
		e.checkAgentGot(t, 0, []string{"a.png", "b.png"}, [][]byte{one, two})
		waitUntil(t, "the turn to end", func() bool { return e.peer.Engine().ActiveRunCount() == 0 })
		msgs := e.userMessages(t, threadID)
		if len(msgs) != 1 || len(e.agentInputs()) != 1 {
			t.Fatalf("sent %d messages, the agent got %d, want one", len(msgs), len(e.agentInputs()))
		}
		e.checkShown(t, msgs[0], [][]byte{one, two})
	}
	threads := func(t *testing.T, e *remoteAttachmentEnv) int {
		t.Helper()
		res, err := e.peer.Store().ListThreads(t.Context(), protocol.ThreadListParams{IncludeArchived: true})
		if err != nil {
			t.Fatal(err)
		}
		return len(res.Threads)
	}

	t.Run("message", func(t *testing.T) {
		t.Parallel()
		e := newRemoteAttachmentEnv(t)
		th := e.createThread(t, "")
		a, b := upload(t, e.cli, th.ID, "a.png", "image/png", one), upload(t, e.cli, th.ID, "b.png", "image/png", two)
		p := protocol.MessageSendParams{ThreadID: th.ID, Text: "look", AttachmentIDs: []string{a.ID, b.ID}}
		restore := lose(t, e, b)
		if _, err := e.cli.MessageSend(t.Context(), p); err == nil {
			t.Fatal("the send succeeded with one of two images")
		}
		restore()
		if _, err := e.cli.MessageSend(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		check(t, e, th.ID)
	})

	t.Run("new thread", func(t *testing.T) {
		t.Parallel()
		e := newRemoteAttachmentEnv(t)
		a, b := upload(t, e.cli, "", "a.png", "image/png", one), upload(t, e.cli, "", "b.png", "image/png", two)
		restore := lose(t, e, b)
		startLaunch(t, e.cli, protocol.LaunchStartParams{ID: "l1", Thread: &protocol.ThreadCreateParams{
			HostID: e.hostID, WorktreeMode: "scratch", InitialPrompt: "look", AttachmentIDs: []string{a.ID, b.ID}}})
		waitUntil(t, "the launch to fail", func() bool { return launchByID(t, e.cli, "l1").Status == protocol.LaunchFailed })
		if n := threads(t, e); n != 0 {
			t.Fatalf("the failed launch left %d threads", n)
		}
		restore()
		var l protocol.Launch
		if err := e.cli.Call(t.Context(), protocol.MethodLaunchRetry, protocol.IDParams{ID: "l1"}, &l); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the agent", func() bool { return len(e.agentInputs()) > 0 })
		res, err := e.peer.Store().ListThreads(t.Context(), protocol.ThreadListParams{IncludeArchived: true})
		if err != nil || len(res.Threads) != 1 {
			t.Fatalf("threads: %+v %v", res, err)
		}
		check(t, e, res.Threads[0].ID)
	})

	// An image-only first message is sent after its thread is made. When only
	// that fails, the thread goes too, and a repeat of the command sends it.
	t.Run("image only", func(t *testing.T) {
		t.Parallel()
		e := newRemoteAttachmentEnv(t)
		a, b := upload(t, e.cli, "", "a.png", "image/png", one), upload(t, e.cli, "", "b.png", "image/png", two)
		db, err := sqlite.Open(t.Context(), e.peer.Store().DBPath(), sqlite.OpenOptions{BusyTimeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Execute(t.Context(), `CREATE TRIGGER no_messages BEFORE INSERT ON messages BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
			t.Fatal(err)
		}
		p := protocol.ThreadCreateParams{HostID: e.hostID, WorktreeMode: "scratch", AttachmentIDs: []string{a.ID, b.ID}}
		var th protocol.Thread
		if err := e.cli.CallWithCommandID(t.Context(), protocol.MethodThreadCreate, "cmd-1", p, &th); err == nil {
			t.Fatal("the create succeeded without its message")
		}
		if n := threads(t, e); n != 0 {
			t.Errorf("the failed create left %d threads", n)
		}
		if _, err := db.Execute(t.Context(), `DROP TRIGGER no_messages`); err != nil {
			t.Fatal(err)
		}
		for range 2 { // the second repeat is answered with the same thread
			if err := e.cli.CallWithCommandID(t.Context(), protocol.MethodThreadCreate, "cmd-1", p, &th); err != nil {
				t.Fatal(err)
			}
		}
		check(t, e, th.ID)
		if n := threads(t, e); n != 1 {
			t.Errorf("%d threads, want one", n)
		}
	})
}

// An annotated page capture is a screenshot and a JSON that names it.
func TestRemoteAnnotatedCaptureKeepsTypeAndName(t *testing.T) {
	t.Parallel()
	e := newRemoteAttachmentEnv(t)
	shot, note := testPNG(t, 120), []byte(`{"image":"browser-annotation-1.png"}`)
	names := []string{"browser-annotation-1.png", "browser-annotation-1" + protocol.AnnotationFileSuffix}
	th := e.createThread(t, "look",
		upload(t, e.cli, "", names[0], "image/png", shot).ID,
		upload(t, e.cli, "", names[1], protocol.AnnotationMIME, note).ID)
	e.checkAgentGot(t, 0, names, [][]byte{shot, note})
	msg := e.userMessages(t, th.ID)[0]
	e.checkShown(t, msg, [][]byte{shot, note})
	if len(msg.Attachments) == 2 && msg.Attachments[1].MimeType != protocol.AnnotationMIME {
		t.Errorf("the annotation became %q", msg.Attachments[1].MimeType)
	}
}

// A new thread whose first message is only an image still starts a turn.
func TestNewThreadWithOnlyAnImageStartsATurn(t *testing.T) {
	t.Parallel()
	img := testPNG(t, 33)
	t.Run("remote", func(t *testing.T) {
		t.Parallel()
		e := newRemoteAttachmentEnv(t)
		e.createThread(t, "", upload(t, e.cli, "", "only.png", "image/png", img).ID)
		e.checkAgentGot(t, 0, []string{"only.png"}, [][]byte{img})
	})
	t.Run("local", func(t *testing.T) {
		t.Parallel()
		e := &remoteAttachmentEnv{agent: provider.NewMockAdapter()}
		srv := startTestServer(t, e.agent)
		e.cli = newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
		e.createThread(t, "", upload(t, e.cli, "", "only.png", "image/png", img).ID)
		e.checkAgentGot(t, 0, []string{"only.png"}, [][]byte{img})
	})
}

// A local thread is the control: it never lost its attachments.
func TestLocalMessageKeepsAttachments(t *testing.T) {
	t.Parallel()
	e := &remoteAttachmentEnv{agent: provider.NewMockAdapter()}
	srv := startTestServer(t, e.agent)
	e.cli = newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	img := testPNG(t, 77)
	th := e.createThread(t, "first", upload(t, e.cli, "", "a.png", "image/png", img).ID)
	e.checkAgentGot(t, 0, []string{"a.png"}, [][]byte{img})
	e.checkShown(t, e.userMessages(t, th.ID)[0], [][]byte{img})
}
