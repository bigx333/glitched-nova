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
		retryAfter string
		want       time.Duration // 0 for none
	}{
		{http.StatusTooManyRequests, "4980", 4980 * time.Second},
		{http.StatusTooManyRequests, "", time.Minute},
		{http.StatusTooManyRequests, "soon", time.Minute},
		{http.StatusTooManyRequests, "99999999999", maxRetryAfter * time.Second},
		{http.StatusPaymentRequired, "60", 0},
		{http.StatusBadGateway, "", 0},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.retryAfter != "" {
				w.Header().Set("Retry-After", tc.retryAfter)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"error":"rate_limited","message":"Too many starts"}`))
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
		if text, retry := e.Explain(); !retry || !strings.Contains(text, "allows no more starts until "+protocol.UTCMinute(e.RetryAt)) {
			t.Errorf("%q: %q %v", tc.retryAfter, text, retry)
		}
	}
}
