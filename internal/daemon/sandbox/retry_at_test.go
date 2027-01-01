package sandbox

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestRefusalSaysWhenToTryAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status     int
		code       string
		retryAfter string
		want       time.Duration // 0 for none
	}{
		{http.StatusTooManyRequests, "rate_limited", "4980", 4980 * time.Second},
		{http.StatusTooManyRequests, "rate_limited", "", time.Minute},
		{http.StatusTooManyRequests, "rate_limited", "soon", time.Minute},
		{http.StatusTooManyRequests, "rate_limited", "99999999999", maxRetryAfter * time.Second},
		{http.StatusTooManyRequests, "limit_reached", "1", 30 * time.Second},
		{http.StatusTooManyRequests, "trial_compute_limit_reached", "60", 0},
		{http.StatusPaymentRequired, "billing_required", "60", 0},
		{http.StatusBadGateway, "bad_gateway", "", 0},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.retryAfter != "" {
				w.Header().Set("Retry-After", tc.retryAfter)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"error":"` + tc.code + `","message":"Too many starts"}`))
		}))
		before := time.Now()
		_, _, err := doJSONRequest(t.Context(), srv.Client(), protocol.SandboxProviderBoat, http.MethodPost, srv.URL, nil, nil, nil)
		srv.Close()
		e, ok := err.(*APIError)
		if !ok {
			t.Fatalf("%d: %T %v", tc.status, err, err)
		}
		if tc.want == 0 {
			if !e.RetryAt.IsZero() {
				t.Errorf("%d: try again at %v", tc.status, e.RetryAt)
			}
			continue
		}
		if got := e.RetryAt.Sub(before); got < tc.want || got > tc.want+10*time.Second {
			t.Errorf("%d %q: try again in %v, want %v", tc.status, tc.retryAfter, got, tc.want)
		}
		want := "allows no more starts until " + protocol.UTCMinute(e.RetryAt)
		if tc.code != tooManyStarts {
			want = "limit is reached: Too many starts"
		}
		if text, retry := e.Explain(); !retry || !strings.Contains(text, want) {
			t.Errorf("%q: %q %v", tc.retryAfter, text, retry)
		}
	}
}
