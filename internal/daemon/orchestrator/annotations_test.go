package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const annotationFilename = "browser-annotation-1" + protocol.AnnotationFileSuffix

func createTestAnnotationAttachment(t *testing.T, st *store.Store, threadID string) protocol.Attachment {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(path, []byte(`{"kind":"browser-annotation","version":1,"comment":"Make it red"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	att, err := st.CreateAttachment(context.Background(), protocol.Attachment{
		ThreadID: threadID, Filename: annotationFilename,
		MimeType: protocol.AnnotationMIME, LocalPath: path,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	return att
}

// The engine hands a steer to the provider as the user sent it: the
// provider puts the annotation into the agent's text, so the steer ledger
// keeps the plain text and the annotation file.
func TestSteerReachesTheProviderAsSent(t *testing.T) {
	ctx := context.Background()
	eng, st, adapter, th := startLongMockTurn(t, nil)
	ann := createTestAnnotationAttachment(t, st, th.ID)
	if _, err := eng.SendMessage(ctx, "cmd-steer-ann", protocol.MessageSendParams{
		ThreadID: th.ID, Text: "Look", AttachmentIDs: []string{ann.ID},
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	var got provider.RoutedSteer
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			for _, steer := range s.RecordedSteers() {
				if strings.HasPrefix(steer.Text, "Look") {
					got = steer
					return true
				}
			}
		}
		return false
	}, "steer did not reach the mock session")
	if got.Text != "Look" || len(got.Attachments) != 1 || got.Attachments[0].ID != ann.ID {
		t.Fatalf("steer = %q with %+v, want the user's text and the annotation", got.Text, got.Attachments)
	}
}

// A steer the runtime drops (Stop before the ack) is queued again with the
// user's text and its annotation, not the agent's envelope.
func TestDroppedAnnotationSteerQueuesAsSent(t *testing.T) {
	mock := provider.NewMockAdapter(longScript(func(s *provider.MockTurnScript) { s.DropSteers = true }))
	eng, th, _ := startSteerTurn(t, mock, mock)
	ann := createTestAnnotationAttachment(t, eng.store, th.ID)
	if _, err := eng.SteerMessage(context.Background(), "", protocol.MessageSendParams{
		ThreadID: th.ID, Text: "Look", AttachmentIDs: []string{ann.ID},
	}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	var queued []protocol.QueuedMessage
	waitUntil(t, 2*time.Second, func() bool {
		queued = queuedSteerRedispatches(t, eng, th.ID)
		return len(queued) == 1
	}, "dropped steer was not queued")
	q := queued[0]
	if q.Text != "Look" || len(q.Attachments) != 1 || q.Attachments[0].ID != ann.ID {
		t.Fatalf("queued = %q with %+v, want the user's text and the annotation", q.Text, q.Attachments)
	}
}

// Steers drained from a dying session go out again with the user's text
// and the annotation file.
func TestDrainedAnnotationSteerKeepsTheAnnotation(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(&crashOnSteerAdapter{steerAttachments: true}),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Drain annotation", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	ann := createTestAnnotationAttachment(t, st, th.ID)
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) }, "first run did not become active")
	if _, err := eng.SteerMessage(ctx, "cmd-steer-1", protocol.MessageSendParams{
		ThreadID: th.ID, Text: "Look", AttachmentIDs: []string{ann.ID},
	}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}
	want := "Recovered from steer: Look [attachment:" + annotationFilename + "]"
	waitUntil(t, 4*time.Second, func() bool {
		list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 20})
		if err != nil {
			return false
		}
		for _, m := range list.Messages {
			if m.Role == protocol.RoleAssistant && m.Status == "complete" && strings.HasPrefix(m.Text, "Recovered from steer:") {
				if m.Text != want {
					t.Fatalf("re-dispatched turn = %q, want %q", m.Text, want)
				}
				return true
			}
		}
		return false
	}, "drained steer was not re-dispatched")
}
