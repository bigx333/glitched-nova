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

func createTestImageAttachment(t *testing.T, st *store.Store, threadID string) protocol.Attachment {
	t.Helper()
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, 0o600); err != nil {
		t.Fatalf("write image: %v", err)
	}
	att, err := st.CreateAttachment(context.Background(), protocol.Attachment{
		ThreadID:  threadID,
		Filename:  "shot.png",
		MimeType:  "image/png",
		LocalPath: path,
	})
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}
	return att
}

// startLongMockTurn starts a turn that runs until stopped, so follow-up sends
// hit the busy-thread delivery path.
func startLongMockTurn(t *testing.T, caps *protocol.ProviderCapabilities) (*Engine, *store.Store, *provider.MockAdapter, protocol.Thread) {
	t.Helper()
	ctx := context.Background()
	st := openTestStore(t)
	adapter := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks:       []string{"working..."},
		WaitUntilStopped: true,
	})
	if caps != nil {
		adapter.SetCapabilities(*caps)
	}
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(adapter),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Steer attachments", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-start", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not become active")
	return eng, st, adapter, th
}

func TestSteerDeliversAttachmentsToProvider(t *testing.T) {
	ctx := context.Background()
	eng, st, adapter, th := startLongMockTurn(t, nil)
	att := createTestImageAttachment(t, st, th.ID)

	res, err := eng.SendMessage(ctx, "cmd-steer", protocol.MessageSendParams{
		ThreadID:      th.ID,
		Text:          "Look at this",
		AttachmentIDs: []string{att.ID},
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if res.Message == nil || res.Queued != nil {
		t.Fatalf("expected auto delivery to steer, got %+v", res)
	}

	var got provider.RoutedSteer
	waitUntil(t, 2*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			for _, steer := range s.RecordedSteers() {
				if steer.Text == "Look at this" {
					got = steer
					return true
				}
			}
		}
		return false
	}, "steer did not reach the mock session")
	if len(got.Attachments) != 1 || got.Attachments[0].ID != att.ID || got.Attachments[0].Path != att.LocalPath || got.Attachments[0].MimeType != "image/png" {
		t.Fatalf("steer attachments = %+v, want %s at %s", got.Attachments, att.ID, att.LocalPath)
	}
}

func TestSteerWithAttachmentsQueuesWhenProviderCannotSteerThem(t *testing.T) {
	for _, delivery := range []string{"auto", "steer"} {
		t.Run(delivery, func(t *testing.T) {
			ctx := context.Background()
			caps := provider.NewMockAdapter().Capabilities()
			caps.SteerAttachments = false
			eng, st, adapter, th := startLongMockTurn(t, &caps)
			att := createTestImageAttachment(t, st, th.ID)

			res, err := eng.SendMessage(ctx, "cmd-img", protocol.MessageSendParams{
				ThreadID:      th.ID,
				Text:          "Look at this",
				AttachmentIDs: []string{att.ID},
				Delivery:      delivery,
			})
			if err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			if res.Queued == nil || len(res.Queued.Attachments) != 1 || res.Queued.Attachments[0].ID != att.ID {
				t.Fatalf("expected message queued with its attachment, got %+v", res)
			}
			queued, err := st.ListQueuedMessages(ctx, th.ID)
			if err != nil || len(queued) != 1 || len(queued[0].Attachments) != 1 {
				t.Fatalf("ListQueuedMessages = (%+v, %v), want 1 item with 1 attachment", queued, err)
			}

			// Text-only messages still steer on the same provider.
			if res, err := eng.SendMessage(ctx, "cmd-text", protocol.MessageSendParams{ThreadID: th.ID, Text: "Text only", Delivery: delivery}); err != nil || res.Message == nil {
				t.Fatalf("text-only send = (%+v, %v), want steered", res, err)
			}
			waitUntil(t, 2*time.Second, func() bool {
				steers := adapter.Sessions()[0].RecordedSteers()
				return len(steers) == 1 && steers[0].Text == "Text only"
			}, "text-only message was not steered")
		})
	}
}

func TestEngine_SteerLedgerDrainKeepsAttachments(t *testing.T) {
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

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Steer Crash Attachments", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	att := createTestImageAttachment(t, st, th.ID)
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start long task"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return eng.hasActiveRun(th.ID) }, "first run did not become active")

	if _, err := eng.SteerMessage(ctx, "cmd-steer-1", protocol.MessageSendParams{
		ThreadID:      th.ID,
		Text:          "Use this screenshot",
		AttachmentIDs: []string{att.ID},
	}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 20})
		if err != nil {
			return false
		}
		for _, m := range list.Messages {
			if m.Role == protocol.RoleAssistant && m.Status == "complete" && strings.Contains(m.Text, "Recovered from steer: Use this screenshot [attachment:shot.png]") {
				return true
			}
		}
		return false
	}, "drained steer was not re-dispatched with its attachment")
	if got := countUserMessages(t, eng, th.ID, "Use this screenshot"); got != 1 {
		t.Fatalf("re-dispatched steer duplicated its user message: %d copies", got)
	}
}
