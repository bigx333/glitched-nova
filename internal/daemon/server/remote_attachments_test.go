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
	"slices"
	"testing"
	"time"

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
		Sandboxes:       sandbox.NewRegistry(creds, newMockSandboxAdapter(protocol.SandboxProviderBoat, e.peer)),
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
