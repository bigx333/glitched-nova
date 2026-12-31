package hosts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func swaps(was, is string) idSwaps {
	return idSwaps{{[]byte(`"` + was + `"`), []byte(`"` + is + `"`)}}
}

func TestSwapChangesOnlyIDs(t *testing.T) {
	ids := swaps("proj_copy", "proj_of_the_hub")
	for msg, want := range map[string]string{
		`{"projectId":"proj_copy","id":"proj_copy"}`:                   `{"projectId":"proj_of_the_hub","id":"proj_of_the_hub"}`,
		`{"projects":{"proj_copy":{"name":"proj_copy"}}}`:              `{"projects":{"proj_of_the_hub":{"name":"proj_copy"}}}`,
		`{"scopeId":"proj_copy","entityId":"proj_copy","x":1}`:         `{"scopeId":"proj_of_the_hub","entityId":"proj_of_the_hub","x":1}`,
		`{"projectId":"proj_copy2","targetProjectId":"proj_copy"}`:     `{"projectId":"proj_copy2","targetProjectId":"proj_of_the_hub"}`,
		`{"text":"proj_copy","content":"proj_copy","l":["proj_copy"]}`: `{"text":"proj_copy","content":"proj_copy","l":["proj_copy"]}`,
		// Another ID or key that ends in a quote and an ID or a field's name.
		`{"id":"Move \"proj_copy"}`:              `{"id":"Move \"proj_copy"}`,
		`{"answers":{"Move \"proj_copy":"x"}}`:   `{"answers":{"Move \"proj_copy":"x"}}`,
		`{"answers":{"Which \"id":"proj_copy"}}`: `{"answers":{"Which \"id":"proj_copy"}}`,
	} {
		if got := string(ids.swap([]byte(msg))); got != want {
			t.Errorf("%s\nbecame %s", msg, got)
		}
	}
	// JSON in a text, as in a file or the output of a tool.
	for _, text := range []string{"proj_copy", `{"projectId":"proj_copy"}`, `"id":"proj_copy"`, `{"proj_copy":1}`, `\"id\":\"proj_copy\"`} {
		msg, err := json.Marshal(protocol.Message{ID: "m", Text: text})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids.swap(msg); !bytes.Equal(got, msg) {
			t.Errorf("the text %q became %s", text, got)
		}
	}
}

// A long chat: 4 MB in 2,000 messages, and one event of a stream.
func BenchmarkSwap(b *testing.B) {
	const id = "proj_848b17a1-69c0-4f75-83cb-e786dcc6202f"
	var chat struct {
		Thread   protocol.Thread
		Messages []protocol.Message
	}
	chat.Thread.ProjectID = id
	for i := range 2000 {
		chat.Messages = append(chat.Messages, protocol.Message{ID: fmt.Sprint(i), Text: strings.Repeat(`He said "proj_ is the id". `, 75)})
	}
	event, _ := json.Marshal(protocol.RealtimeEvent{Hint: &protocol.HintEvent{Table: "threads", Scopes: protocol.HintScopes{ProjectID: id}}})
	long, _ := json.Marshal(chat)
	for name, msg := range map[string][]byte{"chat": long, "event": event} {
		for what, ids := range map[string]idSwaps{"no copy": nil, "copy": swaps(id, "proj_00000000-0000-0000-0000-000000000000")} {
			b.Run(name+", "+what, func(b *testing.B) {
				b.SetBytes(int64(len(msg)))
				for b.Loop() {
					ids.swap(msg)
				}
			})
		}
		b.Run(name+", decode", func(b *testing.B) {
			b.SetBytes(int64(len(msg)))
			for b.Loop() {
				var v any
				_ = json.Unmarshal(msg, &v)
			}
		})
	}
}

// Of copies that are recorded at the same time, the connection knows all.
func TestCopiesRecordedAtOnce(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, store.Options{DataDir: DataDirForTest(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err := db.UpsertHost(ctx, protocol.Host{ID: "vm", Name: "vm", Kind: protocol.HostKindSandbox, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{cfg: Config{Store: db}}
	ids, err := m.readProjectIDs(ctx, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	const each = 8
	for round := range 15 {
		var wg sync.WaitGroup
		for i := range each {
			wg.Go(func() {
				p, err := db.CreateProject(ctx, protocol.ProjectCreateParams{Name: "app", RootPath: fmt.Sprintf("/%d/%d", round, i)})
				if err == nil {
					err = db.LinkProjectCopy(ctx, store.ProjectCopy{HostID: h.ID, CopyID: "copy of " + p.ID, ProjectID: p.ID})
				}
				if err == nil {
					err = m.ProjectCopiesChanged(ctx, h.ID)
				}
				if err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if got, want := len(ids.now.Load().in), (round+1)*each; got != want {
			t.Fatalf("the connection knows %d of %d copies", got, want)
		}
	}
}
