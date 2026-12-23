package accountpool

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestPastThresholdAccountsServeUntilRefused(t *testing.T) {
	for _, mode := range []protocol.PoolRoutingMode{protocol.PoolRoutingSequential, protocol.PoolRoutingLoadBalance} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFixture(t, echoAccount, nil)
			f.setRoutingMode(mode)
			accounts := f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second")
			fill := func(i int, util float64, status string) {
				f.setQuota(accounts[i].ID, func(q *protocol.PoolQuota) {
					q.SevenDayUtilization, q.SevenDayStatus, q.SevenDayResetAt = f64(util), status, i64(f.now.Load()+86400_000)
				})
			}
			send := func(session, want string) {
				t.Helper()
				if got := f.sendTurn(protocol.PoolProviderClaude, session, ""); got != want {
					t.Fatalf("%s served by %s, want %s", session, got, want)
				}
			}
			send("pinned", "sk-first")

			fill(0, 0.99, "allowed_warning")
			send("pinned", "sk-first")
			send("new", "sk-second")

			// Only fable is refused, so the pin must survive the detour.
			fable := func(q *protocol.PoolFamilyQuota) {
				f.setQuota(accounts[0].ID, func(pq *protocol.PoolQuota) { pq.FamilyWeekly.Set(protocol.PoolFamilyFable, q) })
			}
			fable(&protocol.PoolFamilyQuota{Utilization: f64(1), Status: "rejected"})
			send("pinned", "sk-second")
			if got := f.sendOK(protocol.PoolProviderClaude, claudeTurn("claude-sonnet-5", "pinned", ""), nil); got != "sk-first" {
				t.Fatalf("other families served by %s, want the pinned sk-first", got)
			}
			fable(nil)

			fill(1, 1, "allowed")
			send("another", map[protocol.PoolRoutingMode]string{
				protocol.PoolRoutingSequential: "sk-second", protocol.PoolRoutingLoadBalance: "sk-first",
			}[mode])

			fill(0, 1, "rejected")
			send("pinned", "sk-second")
			st, err := f.svc.Status(f.ctx)
			if err != nil || st.Accounts[0].Status != protocol.PoolStatusExhausted || st.Accounts[1].Status != protocol.PoolStatusReady {
				t.Fatalf("statuses = %v %v, %v", st.Accounts[0].Status, st.Accounts[1].Status, err)
			}
		})
	}
}

func TestRejectedEarlyRefreshKeepsWorkingToken(t *testing.T) {
	var refreshes atomic.Int32
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request, key string) {
		if r.URL.Path == "/oauth/token" {
			refreshes.Add(1)
			writeJSON(w, 400, nil, map[string]string{"error": "invalid_grant"})
			return
		}
		writeJSON(w, 200, nil, map[string]string{"account": key})
	}, nil)
	a := f.addOAuth(protocol.PoolProviderClaude, "oauth")
	f.now.Add(24*60*60*1000 - 60_000)

	for range 2 {
		if got := f.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil); got != "oauth" {
			t.Fatalf("served by %q", got)
		}
	}
	if q := f.svc.hub.quota(f.ctx, a.ID); q.Error != "" || refreshes.Load() != 1 {
		t.Fatalf("error = %q after %d refreshes; want a working account and one refresh", q.Error, refreshes.Load())
	}

	f.now.Add(61_000)
	resp := f.post(protocol.PoolProviderClaude, claudeBody("s"), nil)
	resp.Body.Close()
	if q := f.svc.hub.quota(f.ctx, a.ID); q.Error == "" || resp.StatusCode == http.StatusOK || refreshes.Load() != 1 {
		t.Fatalf("expired: status=%d error=%q refreshes=%d", resp.StatusCode, q.Error, refreshes.Load())
	}
	if _, err := f.svc.EnableAccount(f.ctx, a.ID); err != nil || refreshes.Load() != 2 {
		t.Fatalf("enabling must try the refresh token again: refreshes=%d err=%v", refreshes.Load(), err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestUnreachableProviderStopsFailoverAndBacksOff(t *testing.T) {
	var dials atomic.Int32
	var down atomic.Bool
	f := newFixture(t, echoAccount, func(o *ServiceOptions) {
		next := o.Client.Transport
		o.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if down.Load() {
				dials.Add(1)
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")}
			}
			return next.RoundTrip(r)
		})}
	})
	f.addAccounts(protocol.PoolProviderClaude, "sk-first", "sk-second", "sk-third")
	expect := func(retryAfter string, wantDials int32) {
		t.Helper()
		resp := f.post(protocol.PoolProviderClaude, claudeBody("s"), nil)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("Retry-After") != retryAfter || dials.Load() != wantDials {
			t.Fatalf("status=%d retry-after=%q dials=%d; want 502 %q %d", resp.StatusCode, resp.Header.Get("Retry-After"), dials.Load(), retryAfter, wantDials)
		}
	}
	down.Store(true)
	expect("2", 1)
	expect("2", 1)
	f.now.Add(2000)
	expect("4", 2)
	f.now.Add(4000)
	down.Store(false)
	f.sendOK(protocol.PoolProviderClaude, claudeBody("s"), nil)
	down.Store(true)
	expect("2", 3)
}

func TestUsageChecksRunOneAtATime(t *testing.T) {
	var running, peak, total atomic.Int32
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		peak.Store(max(peak.Load(), running.Add(1)))
		time.Sleep(10 * time.Millisecond)
		running.Add(-1)
		total.Add(1)
		_, _ = io.WriteString(w, "{}")
	}))
	defer usage.Close()
	f := newFixture(t, echoAccount, func(o *ServiceOptions) { o.ClaudeUsageURL = usage.URL })
	for _, token := range []string{"a", "b", "c"} {
		f.addOAuth(protocol.PoolProviderClaude, token)
	}
	peak.Store(0)
	total.Store(0)
	f.svc.hub.refreshUsage(f.ctx, "", true)
	if peak.Load() != 1 || total.Load() != 3 {
		t.Fatalf("peak = %d, checks = %d; want 1 and 3", peak.Load(), total.Load())
	}
}
