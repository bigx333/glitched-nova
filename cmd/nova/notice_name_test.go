package main

import (
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A notification has the name of a thread that the app hasn't listed yet, too.
func TestNoticeNamesAnUnlistedThread(t *testing.T) {
	ctx := t.Context()
	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Version: "0.1.0-test", Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(t.Context()) })
	cli, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{HTTPURL: srv.URL(), WSURL: srv.WSURL(), Token: srv.Tokens().Full, Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	th, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Nightly deploy", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}

	b := newClientBackend(cli)
	var queue uiQueue
	b.SetDispatcher(queue.Post)
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Preferences.SystemNotifications = true
	told := ""
	b.SetNotifyFunc(func(_, title, body, _ string) { told = title + ": " + body })
	for id, want := range map[string]string{th.ID: "Nightly deploy: Failed: No connection.", "gone": "Failed: Failed: No connection."} {
		told = ""
		b.tellOfRunEnd(st, id, protocol.RunEndDelta{Status: protocol.RunStatusFailed, Error: "No connection."})
		for end := time.Now().Add(10 * time.Second); told == "" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			queue.Drain()
		}
		if told != want {
			t.Errorf("told of %q, want %q", told, want)
		}
	}
}
