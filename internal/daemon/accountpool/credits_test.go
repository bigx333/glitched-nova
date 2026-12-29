package accountpool

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/protocol"
)

// codexLimits is an upstream whose accounts are full, spend credits or refuse.
type codexLimits struct {
	mu      sync.Mutex
	full    map[string]bool
	credits map[string]bool
}

func (c *codexLimits) set(m map[string]bool, key string, v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m[key] = v
}

func (c *codexLimits) serve(w http.ResponseWriter, _ *http.Request, key string) {
	c.mu.Lock()
	full, credits := c.full[key], c.credits[key]
	c.mu.Unlock()
	h := http.Header{}
	h.Set("x-codex-primary-used-percent", map[bool]string{true: "100", false: "40"}[full])
	h.Set("x-codex-primary-window-minutes", "300")
	h.Set("x-codex-primary-reset-at", strconv.FormatInt(startMS/1000+9000, 10))
	h.Set("x-codex-credits-has-credits", strconv.FormatBool(credits))
	if full && !credits {
		writeJSON(w, 429, h, map[string]any{"error": map[string]any{"type": "usage_limit_reached", "message": "The usage limit has been reached"}})
		return
	}
	writeJSON(w, 200, h, map[string]string{"account": key})
}

func newCodexLimits() *codexLimits {
	return &codexLimits{full: map[string]bool{}, credits: map[string]bool{}}
}

func TestCodexSpendsCreditsAtTheLimit(t *testing.T) {
	for _, mode := range []protocol.PoolRoutingMode{protocol.PoolRoutingSequential, protocol.PoolRoutingWeeklyReset, protocol.PoolRoutingLoadBalance} {
		t.Run(string(mode), func(t *testing.T) {
			up := newCodexLimits()
			f := newFixture(t, up.serve, nil)
			f.setRoutingMode(mode)
			f.addAccounts(protocol.PoolProviderCodex, "sk-first")
			send := func(want string) {
				t.Helper()
				if got := f.sendTurn(protocol.PoolProviderCodex, "thread", ""); got != want {
					t.Fatalf("served by %s, want %s", got, want)
				}
			}
			up.set(up.full, "sk-first", true)
			up.set(up.credits, "sk-first", true)
			send("sk-first")
			send("sk-first")

			// An account within its limits goes first, even for a conversation
			// that was on the other one.
			f.addAccounts(protocol.PoolProviderCodex, "sk-second")
			send("sk-second")
			send("sk-second")

			// Once it refuses, credits are used again.
			up.set(up.full, "sk-second", true)
			send("sk-first")
			before := len(f.gotAttempts())
			send("sk-first")
			if got := f.gotAttempts()[before:]; !slices.Equal(got, []string{"sk-first"}) {
				t.Fatalf("attempts = %v, the refusing account must be left alone", got)
			}
		})
	}
}

// Codex waits out a long Retry-After without a word, unless the error is its
// own usage limit error with the reset time.
func TestCodexLimitErrorEndsTheTurn(t *testing.T) {
	up := newCodexLimits()
	f := newFixture(t, up.serve, nil)
	f.addAccounts(protocol.PoolProviderCodex, "sk-first")
	up.set(up.full, "sk-first", true)
	for range 2 {
		resp := f.post(protocol.PoolProviderCodex, "{}", map[string]string{"thread-id": "thread"})
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var body struct {
			Error struct {
				Type     string `json:"type"`
				ResetsAt int64  `json:"resets_at"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &body)
		if resp.StatusCode != 429 || body.Error.Type != "usage_limit_reached" || body.Error.ResetsAt != startMS/1000+9000 {
			t.Fatalf("status = %d, body = %s", resp.StatusCode, raw)
		}
		for name, want := range map[string]string{
			"x-codex-primary-used-percent": "100", "x-codex-primary-window-minutes": "300",
			"x-codex-primary-reset-at": strconv.FormatInt(startMS/1000+9000, 10), "x-codex-rate-limit-reached-type": "rate_limit_reached",
		} {
			if got := resp.Header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
	}
	if got := f.gotAttempts(); len(got) != 1 {
		t.Fatalf("attempts = %v, a refusal must be remembered", got)
	}
}

// The first 429 already has to end the turn: without usage headers, and when
// it asks for a long wait instead of naming the limit.
func TestCodexLongWaitEndsTheTurn(t *testing.T) {
	for _, tc := range []struct{ name, body, retryAfter string }{
		{"limit named in the body only", `{"error":{"type":"usage_limit_reached","resets_in_seconds":9000}}`, ""},
		{"long Retry-After", `{"error":{"type":"rate_limit_error"}}`, "9000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var limited atomic.Bool
			f := newFixture(t, func(w http.ResponseWriter, _ *http.Request, key string) {
				if !limited.Load() {
					writeJSON(w, 200, nil, map[string]string{"account": key})
					return
				}
				h := http.Header{}
				if tc.retryAfter != "" {
					h.Set("Retry-After", tc.retryAfter)
				}
				writeJSON(w, 429, h, json.RawMessage(tc.body))
			}, nil)
			f.addAccounts(protocol.PoolProviderCodex, "sk-first")
			f.sendTurn(protocol.PoolProviderCodex, "pinned", "")
			limited.Store(true)
			for _, thread := range []string{"pinned", "pinned", "new"} {
				resp := f.post(protocol.PoolProviderCodex, "{}", map[string]string{"thread-id": thread})
				raw, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if want := `"resets_at":` + strconv.FormatInt(startMS/1000+9000, 10); resp.StatusCode != 429 ||
					!strings.Contains(string(raw), `"usage_limit_reached"`) || !strings.Contains(string(raw), want) {
					t.Fatalf("%s: status = %d, body = %s", thread, resp.StatusCode, raw)
				}
			}
			if got := f.gotAttempts(); len(got) != 2 {
				t.Fatalf("attempts = %v, a refusal must be remembered", got)
			}
		})
	}
}

// An account that was refused before serves again once usage shows credits.
func TestCodexCreditsFreeARefusedAccount(t *testing.T) {
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"credits":{"has_credits":true},"rate_limit":{"allowed":false,"primary_window":{"used_percent":100,"limit_window_seconds":18000,"reset_after_seconds":9000}}}`)
	}))
	defer usage.Close()
	f := newFixture(t, newCodexLimits().serve, func(o *ServiceOptions) { o.CodexUsageURL = usage.URL })
	a := f.addAccounts(protocol.PoolProviderCodex, "sk-first")[0]
	f.now.Add(exhaustedUsageIntervalMS)
	f.setQuota(a.ID, func(q *protocol.PoolQuota) {
		q.LimitWindows = []protocol.PoolLimitWindow{{Slot: protocol.PoolSlotPrimary, PoolFamilyQuota: protocol.PoolFamilyQuota{
			Utilization: f64(1), ResetAt: i64(f.now.Load() + 9_000_000), Status: "rejected",
		}}}
	})
	if got := f.sendTurn(protocol.PoolProviderCodex, "thread", ""); got != "sk-first" {
		t.Fatalf("served by %s", got)
	}
}
