package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

const closeMethod = "sandbox.closeForDelete"

func TestSandboxClosedThroughRestartAndTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	cfg := server.Config{DataDir: dir, Registry: provider.NewRegistry(provider.NewMockAdapter()), SandboxGitHub: captaintest.InSandbox(t)}
	start := func() *server.Server {
		box, err := server.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := box.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = box.Shutdown(context.Background()) })
		return box
	}
	box := start()
	cli := newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
	p := protocol.ThreadCreateParams{Title: "Keep", WorktreeMode: "scratch"}
	th, err := cli.ThreadCreate(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	call := func(action, token string) error {
		return cli.Call(ctx, closeMethod, map[string]string{"action": action, "token": token}, nil)
	}
	if err := call("close", "one"); err != nil {
		t.Fatal(err)
	}
	closed := func() {
		if _, err := cli.ThreadGet(ctx, th.ID); err != nil {
			t.Fatalf("final read: %v", err)
		}
		for _, method := range []string{protocol.MethodThreadCreate, protocol.MethodTerminalWrite, protocol.MethodMessageSend, "future.write"} {
			if err := cli.Call(ctx, method, p, nil); err == nil || !strings.Contains(err.Error(), "closed for deletion") {
				t.Fatalf("%s: %v", method, err)
			}
		}
	}
	closed()
	if err := call("open", "stale"); err == nil {
		t.Fatal("an earlier caller reopened the sandbox")
	}
	if err := call("submit", "one"); err != nil {
		t.Fatal(err)
	}
	_ = cli.Close()
	if err := box.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "closed.json")
	raw, err := os.ReadFile(path)
	var marker struct {
		Token     string
		Until     time.Time
		Submitted bool
	}
	if err != nil || json.Unmarshal(raw, &marker) != nil || marker.Token != "one" || !marker.Submitted || time.Until(marker.Until) < 29*time.Minute {
		t.Fatalf("closure on disk: %s, %v", raw, err)
	}
	marker.Until = time.Now().Add(2 * time.Second)
	raw, _ = json.Marshal(marker)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	box = start()
	cli = newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
	closed()
	eventually(t, 10*time.Second, func() bool { _, err := cli.ThreadCreate(ctx, p); return err == nil }, "did not reopen after the deadline")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("marker after reopening: %v", err)
	}
	if err := call("submit", "one"); err == nil {
		t.Fatal("accepted an expired token")
	}
}

// The daemon must stop the process and settle the turn even if the hub
// disconnects while waiting for the provider. A refusal restarts the work.
func TestSandboxDeleteDisconnectDuringProviderCall(t *testing.T) {
	t.Parallel()
	mock := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false, mock)
	peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	th := h.thread("Queue", 0, func(p *protocol.ThreadCreateParams) { p.ProviderID = provider.MockDriverID; p.ModelID = "mock-sonnet" })
	sent, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "first"})
	if err != nil || sent.Run == nil {
		t.Fatalf("send: %+v %v", sent, err)
	}
	eventually(t, 8*time.Second, func() bool { return len(mock.Sessions()) > 0 && len(mock.Sessions()[0].SentTurns()) > 0 }, "turn did not start")
	q, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "next", Delivery: "queue"})
	if err != nil || q.Queued == nil {
		t.Fatalf("queue: %+v %v", q, err)
	}
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || ask.WorkingThreads != 1 {
		t.Fatalf("preview: %+v %v", ask, err)
	}
	if run, err := h.peer.Store().GetRun(h.ctx, sent.Run.ID); err != nil || run.CompletedAt != nil {
		t.Fatal("the preview stopped the turn")
	}
	check := func() {
		_ = h.hub.Hosts().ConnectedPeerClient(h.hostID).Close()
		if run, err := h.peer.Store().GetRun(h.ctx, sent.Run.ID); err != nil || run.CompletedAt == nil {
			t.Errorf("run still live at deletion: %+v %v", run, err)
		}
		if queue, err := h.peer.Store().ListQueuedMessages(h.ctx, th.ID); err != nil || len(queue) != 1 {
			t.Errorf("queue at deletion: %+v %v", queue, err)
		}
		if err := peer.Call(h.ctx, protocol.MethodThreadStop, protocol.ThreadStopParams{ThreadID: th.ID}, nil); err == nil || !strings.Contains(err.Error(), "closed for deletion") {
			t.Errorf("disconnect reopened the sandbox: %v", err)
		}
	}
	h.adapter.onDelete.Store(&check)
	h.adapter.failDelete.Store(true)
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}); err == nil || !strings.Contains(err.Error(), "provider unavailable") {
		t.Fatalf("expected provider failure: %v", err)
	}
	eventually(t, 15*time.Second, func() bool { return len(mock.Sessions()) > 1 && len(mock.Sessions()[1].SentTurns()) > 0 }, "agent did not resume after provider refusal")
}

func TestSandboxDeleteTimeoutWhileRunning(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped=%t", stopped), func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
			h.thread("Keep", 1)
			h.adapter.deleteTimeout.Store(true)
			if stopped {
				stop := func() {
					if _, err := h.adapter.Stop(h.ctx, nil, h.sbID); err != nil {
						t.Error(err)
					}
				}
				h.adapter.onDelete.Store(&stop)
			}
			if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err == nil {
				t.Fatal("expected a lost reply")
			}
			peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
			if _, err := peer.ThreadCreate(h.ctx, protocol.ThreadCreateParams{Title: "Late", WorktreeMode: "scratch"}); err == nil || !strings.Contains(err.Error(), "closed for deletion") {
				t.Fatalf("reopened after a timeout: %v", err)
			}
			h.adapter.vanish(h.sbID)
			eventually(t, 12*time.Second, func() bool {
				_, err := h.hub.Store().GetHost(h.ctx, h.hostID)
				return err != nil
			}, "stopped checking the result of DELETE")
		})
	}
}

func TestSandboxDeleteUnknownOutcomeAcrossHubRestart(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
	old := h.thread("Keep", 1)
	if _, err := h.cli.ThreadArchive(h.ctx, protocol.ThreadToggleParams{ID: old.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	last := h.thread("Remove", 1)
	h.adapter.deleteTimeout.Store(true)
	fail := func() { h.adapter.failGet.Store(true) }
	h.adapter.onDelete.Store(&fail)
	if err := h.deleteAsAsked(last.ID); err == nil {
		t.Fatal("expected a lost reply")
	}
	h.restart()
	peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	if err := peer.Call(h.ctx, protocol.MethodThreadStop, protocol.ThreadStopParams{ThreadID: last.ID}, nil); err == nil || !strings.Contains(err.Error(), "closed for deletion") {
		t.Fatalf("reopened without a provider answer: %v", err)
	}
	h.adapter.vanish(h.sbID)
	h.adapter.failGet.Store(false)
	eventually(t, 12*time.Second, func() bool { _, err := h.hub.Store().GetHost(h.ctx, h.hostID); return err != nil }, "the provider finished but the hub kept its host")
	h.wantGone(last.ID)
	h.wantKept(old.ID, 1)
}

func TestSandboxCloseEndsStalledUpload(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprintf("shutdown=%t", shutdown), func(t *testing.T) {
			t.Parallel()
			box := startTestSandbox(t)
			cli := newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
			conn, err := net.DialTimeout("tcp", box.Addr(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			// A 100 Continue proves the handler has already begun its body read.
			fmt.Fprintf(conn, "POST /api/attachments HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: multipart/form-data; boundary=test\r\nContent-Length: 1000\r\nExpect: 100-continue\r\n\r\n", box.Addr(), box.Tokens().Full)
			if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || !strings.Contains(line, "100 Continue") {
				t.Fatalf("upload: %s %v", line, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				if shutdown {
					done <- box.Shutdown(ctx)
					return
				}
				done <- cli.Call(ctx, closeMethod, map[string]string{"action": "close", "token": "upload"}, nil)
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				_ = conn.Close()
				<-done
				t.Fatal("the stalled body held up shutdown")
			}
			if !shutdown {
				if err := cli.Call(ctx, closeMethod, map[string]string{"action": "open", "token": "upload"}, nil); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// The close waits for work on the store, not for a client that stopped reading.
func TestSandboxCloseEndsStalledDownload(t *testing.T) {
	t.Parallel()
	box := startTestSandbox(t)
	cli := newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "large.bin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(make([]byte, 24<<20)) // More than the buffers of a connection take.
	_ = form.Close()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, box.URL()+"/api/attachments", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+box.Tokens().Full)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var saved protocol.Attachment
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil || saved.ID == "" {
		t.Fatalf("upload: %d %v", resp.StatusCode, err)
	}
	conn, err := net.DialTimeout("tcp", box.Addr(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /api/attachments/%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", saved.ID, box.Addr(), box.Tokens().Full)
	if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || !strings.Contains(line, "200 OK") {
		t.Fatalf("download: %s %v", line, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, action := range []string{"close", "open"} {
		if err := cli.Call(ctx, closeMethod, map[string]string{"action": action, "token": "download"}, nil); err != nil {
			t.Fatalf("%s during a stalled download: %v", action, err)
		}
	}
}

// The time limit is the sandbox's. The hub keeps what it is to remove until the
// provider answers, however long that takes.
func TestSubmittedDeleteOutlastsItsLimit(t *testing.T) {
	// Once the sandbox is open again, the user may go on in the chat. They didn't
	// agree to lose that.
	for _, then := range []string{"gone", "still there", "used again, then gone"} {
		t.Run(then, func(t *testing.T) {
			gone, used := then != "still there", strings.HasPrefix(then, "used")
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, true)
			last := h.thread("Remove", 1)
			h.adapter.deleteTimeout.Store(true)
			fail := func() { h.adapter.failGet.Store(true) }
			h.adapter.onDelete.Store(&fail)
			if err := h.deleteAsAsked(last.ID); err == nil {
				t.Fatal("expected a lost reply")
			}
			_ = h.cli.Close()
			if err := h.hub.Shutdown(h.ctx); err != nil {
				t.Fatal(err)
			}
			records := func() []string {
				files, err := filepath.Glob(filepath.Join(h.dir, "pending-deletes", "*.json"))
				if err != nil {
					t.Fatal(err)
				}
				return files
			}
			files := records()
			if len(files) != 1 {
				t.Fatalf("records: %v", files)
			}
			var record map[string]any
			raw, err := os.ReadFile(files[0])
			if err != nil || json.Unmarshal(raw, &record) != nil {
				t.Fatalf("record: %s %v", raw, err)
			}
			record["Until"] = time.Now().Add(-time.Hour)
			raw, _ = json.Marshal(record)
			if err := os.WriteFile(files[0], raw, 0600); err != nil {
				t.Fatal(err)
			}
			h.start() // The provider still can't be reached.
			time.Sleep(time.Second)
			if len(records()) != 1 {
				t.Fatal("the hub forgot a deletion that it had sent")
			}
			if used {
				reopened := time.Now()
				peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
				if err := peer.Call(h.ctx, closeMethod, map[string]any{"action": "open", "token": record["Token"]}, nil); err != nil {
					t.Fatal(err)
				}
				eventually(t, 10*time.Second, func() bool {
					_, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: last.ID, Text: "One more thing"})
					return err == nil
				}, "the chat can't be used again")
				eventually(t, 10*time.Second, func() bool {
					list, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: last.ID})
					return err == nil && len(list.Messages) >= 3
				}, "no reply")
				eventually(t, 10*time.Second, func() bool {
					th, err := h.cli.ThreadGet(h.ctx, last.ID)
					return err == nil && th.LastMessageAt != nil && th.LastMessageAt.After(reopened)
				}, "the hub doesn't learn of the new message")
			}
			if gone {
				h.adapter.vanish(h.sbID)
			}
			h.adapter.failGet.Store(false)
			h.restart()
			eventually(t, 12*time.Second, func() bool { return len(records()) == 0 }, "the record stays after the provider's answer")
			if used {
				list, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: last.ID})
				if err != nil || !slices.ContainsFunc(list.Messages, func(m protocol.Message) bool { return m.Text == "One more thing" }) {
					t.Errorf("the new work is lost: %+v, %v", list, err)
				}
			} else if gone {
				h.wantGone(last.ID)
			} else if _, err := h.hub.Store().GetHost(h.ctx, h.hostID); err != nil {
				t.Errorf("forgot a machine that is still there: %v", err)
			}
		})
	}
}

// A late edit can be behind the last message, so neither the thread time
// nor the end of its newest page necessarily changes.
func TestSandboxDeleteRefreshesAnEarlierStreamingReply(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Earlier", 1)
	m := h.reply(th.ID)
	h.say(th.ID, 1, 2)
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil {
		t.Fatal(err)
	}
	p := protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}
	if err = h.changeAfterCopy(protocol.MethodSandboxDelete, p, func() { h.extendReply(m) }); err != nil {
		t.Fatal(err)
	}
	page, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: th.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range page.Messages {
		if msg.ID == m.ID && msg.Text == "Once upon a time" {
			return
		}
	}
	t.Fatal("the copy lacks the end of the reply")
}
