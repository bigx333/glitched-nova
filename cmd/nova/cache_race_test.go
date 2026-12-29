//go:build !android && !ios

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// The UI thread changes the lists it is given in place, as when a run starts.
// What is cached is what the hub said, however soon the UI does that.
func TestCachedWorkspaceIsNotTheOneTheUIChanges(t *testing.T) {
	want := client.ClientWorkspaceCache{
		Projects:         []protocol.Project{{ID: "project"}},
		Worktrees:        []protocol.Worktree{{ID: "worktree"}},
		Threads:          []protocol.Thread{{ID: "thread"}},
		Subagents:        []protocol.Thread{{ID: "subagent"}},
		Folders:          []protocol.Folder{{ID: "folder"}},
		Tags:             []protocol.Tag{{ID: "tag"}},
		Captains:         []protocol.Thread{{ID: "captain"}},
		Hosts:            []protocol.Host{{ID: "host"}},
		DeletedMachines:  []protocol.DeletedMachine{{HostID: "deleted"}},
		Sandboxes:        []protocol.SandboxInstance{{ID: "sandbox"}},
		SandboxProviders: []protocol.SandboxProviderInfo{{ID: "provider"}},
	}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var req protocol.Request
			if json.Unmarshal(data, &req) != nil {
				continue
			}
			var res any
			switch req.Method {
			case protocol.MethodProjectList:
				res = protocol.ProjectListResult{Projects: want.Projects}
			case protocol.MethodWorktreeList:
				res = protocol.WorktreeListResult{Worktrees: want.Worktrees}
			case protocol.MethodThreadList:
				var p protocol.ThreadListParams
				_ = json.Unmarshal(req.Params, &p)
				res = protocol.ThreadListResult{Threads: want.Threads}
				if p.Kind == protocol.ThreadKindSubagent {
					res = protocol.ThreadListResult{Threads: want.Subagents}
				}
			case protocol.MethodFolderList:
				res = protocol.FolderListResult{Folders: want.Folders}
			case protocol.MethodTagList:
				res = protocol.TagListResult{Tags: want.Tags}
			case protocol.MethodCaptainList:
				res = protocol.CaptainListResult{Captains: want.Captains}
			case protocol.MethodHostList:
				res = protocol.HostListResult{Hosts: want.Hosts, Deleted: want.DeletedMachines}
			case protocol.MethodSandboxList:
				res = protocol.SandboxListResult{Sandboxes: want.Sandboxes}
			case protocol.MethodSandboxProviders:
				res = protocol.SandboxProvidersResult{Providers: want.SandboxProviders}
			}
			answer := protocol.Response{ID: req.ID}
			if res == nil {
				answer.Err = protocol.NewRPCError(protocol.ErrCodeUnsupported, req.Method, false)
			} else {
				answer.OK, _ = json.Marshal(res)
			}
			raw, _ := json.Marshal(answer)
			if conn.Write(r.Context(), websocket.MessageText, append(raw, '\n')) != nil {
				return
			}
		}
	}))
	t.Cleanup(hub.Close)

	for name, load := range map[string]func(context.Context, *clientBackend, *state.AppState) error{
		"when connecting": func(ctx context.Context, b *clientBackend, st *state.AppState) error {
			return b.Hydrate(ctx, st)
		},
		"after changes": func(ctx context.Context, b *clientBackend, st *state.AppState) error {
			r := newCDCRefresher(ctx, b, st)
			defer r.stop()
			// Projects come with the worktrees, and hosts with the sandboxes.
			for _, table := range []string{
				protocol.TableWorktrees, protocol.TableThreads, protocol.TableFolders, protocol.TableTags, protocol.TableSandboxes,
			} {
				if err := r.refreshTable(protocol.HintEvent{Table: table, Op: protocol.HintUpdate}); err != nil {
					return err
				}
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cli, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{
				HTTPURL: hub.URL, WSURL: "ws" + strings.TrimPrefix(hub.URL, "http"), Token: "t", ProtocolVersion: protocol.ProtocolVersion,
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cli.Close() }()
			if err := cli.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			b := newClientBackend(cli)
			b.SetClientCachePath(filepath.Join(t.TempDir(), client.ClientCacheFileName))
			b.SetActiveHubKey("hub")
			defer b.CloseClientCache()
			st := state.NewAppState(b)
			st.Sound.SetMuted(true)
			ui := &lockedUI{}
			b.SetDispatcher(func(fn func()) {
				ui.run(func() {
					fn()
					clear(st.Projects)
					clear(st.Worktrees)
					clear(st.Threads)
					clear(st.Subagents)
					clear(st.Folders)
					clear(st.Tags)
					clear(st.Captains)
					clear(st.Hosts)
					clear(st.DeletedMachines)
					clear(st.Sandboxes)
					clear(st.SandboxProviders)
				})
			})
			if err := load(ctx, b, st); err != nil {
				t.Fatal(err)
			}
			got, ok := b.LoadCachedWorkspace("hub")
			if !ok {
				t.Fatal("nothing was cached")
			}
			got.Version, got.UpdatedAt = 0, time.Time{}
			if !reflect.DeepEqual(got, want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(want)
				t.Errorf("cached\n%s\nwant\n%s", g, w)
			}
		})
	}
}
