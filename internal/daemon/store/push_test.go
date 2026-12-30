package store

import (
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

func TestAnAnswerEndsOnlyItsOwnPush(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RegisterPushPhone(ctx, PushPhone{PushPhone: protocol.PushPhone{ID: "phone", System: "android"}, Token: "address"}, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	for _, id := range []string{"r1", "r2", ""} { // "" is the end of a run
		if err := s.AddPush(ctx, PushEvent{Key: "event " + id, ThreadID: "th", RequestID: id, At: now}, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ command, request, next string }{
		{"one", "", "event r1"},
		{"two", "r1", "event r2"},
		{"two", "r2", "event r2"}, // The command ID is taken, so nothing was answered.
		{"three", "r2", "event "},
	} {
		if err := s.AddWaitingMessage(ctx, WaitingMessage{HostID: "vm", Params: protocol.MessageSendParams{ThreadID: "th", CommandID: c.command},
			Answer: &WaitingAnswer{RequestResolveParams: protocol.RequestResolveParams{ID: c.request, ThreadID: "th"}}}); err != nil {
			t.Fatal(err)
		}
		if p, _, err := s.NextPush(ctx, now); err != nil || p.Key != c.next {
			t.Errorf("after %s for %q: %q is next, %v; want %q", c.command, c.request, p.Key, err, c.next)
		}
	}
}

// Notifications name the thread unless the user turns that off. Hubs that saved
// any preference before have the old "pushThreadTitles": false, which nobody chose.
func TestPushTitlesShowByDefault(t *testing.T) {
	s := openTestStore(t)
	for _, c := range []struct {
		stored string
		hide   bool
	}{{"", false}, {`{"pushThreadTitles":false}`, false}, {`{"pushHideThreadTitles":true}`, true}} {
		if c.stored != "" {
			if _, err := s.WriteTx(t.Context(), []sqlite.Statement{{SQL: `INSERT OR REPLACE INTO settings (key, value_json, updated_at) VALUES (?, ?, 0)`, Args: []any{settingKeyPreferences, c.stored}}}); err != nil {
				t.Fatal(err)
			}
		}
		if p, err := s.GetPreferences(t.Context()); err != nil || p.PushHideTitles != c.hide {
			t.Errorf("%q: %v, %v", c.stored, p.PushHideTitles, err)
		}
	}
}
