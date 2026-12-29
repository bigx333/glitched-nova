//go:build !android && !ios

package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// When a hub misses events of one of its hosts, the app reloads.
func TestAppReloadsWhenItsHubMissedEvents(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	hub, vm := startMockDaemon(t), startMockDaemon(t)
	cli := dialDaemon(t, hub, strings.TrimPrefix(hub.URL(), "http://"))
	host, err := cli.HostAdd(ctx, protocol.HostAddParams{
		Name: "VM", Transport: protocol.HostTransportDirect,
		HTTPURL: vm.URL(), WSURL: vm.WSURL(), Token: vm.Tokens().Full,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}

	mgr, st, ui := newSessionManager(t, t.TempDir())
	if _, err := mgr.AddAndConnectHub(ctx, state.HubConnectParams{Name: "Hub", Address: hub.URL(), Token: hub.Tokens().Full, Activate: true}); err != nil {
		t.Fatal(err)
	}
	has := func(name string) func() bool {
		return func() bool {
			return slices.ContainsFunc(st.Tags, func(x protocol.Tag) bool { return x.Name == name })
		}
	}
	if _, err := cli.TagCreate(ctx, protocol.TagCreateParams{Name: "seen"}); err != nil {
		t.Fatal(err)
	}
	ui.eventually(t, "a tag made while connected", has("seen"))

	// The store alone sends no event, so this change is one the app missed.
	if _, err := hub.Store().CreateTag(ctx, protocol.TagCreateParams{Name: "missed"}); err != nil {
		t.Fatal(err)
	}
	ui.eventually(t, "the tag made without an event", func() bool {
		// More than the hub can keep up with. It doesn't pass launches on, so
		// the app itself never falls behind.
		for range 5000 {
			vm.Engine().Hub().PublishHint(protocol.HintEvent{Table: protocol.TableLaunches})
		}
		return has("missed")()
	})
}
