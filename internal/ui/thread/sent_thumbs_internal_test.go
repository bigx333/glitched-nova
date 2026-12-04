package thread

import (
	"testing"
	"time"
)

func TestSentThumbRetryBackoffDoubles(t *testing.T) {
	failedAt := time.Unix(1000, 0)
	for failures, wait := range map[int]time.Duration{1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 4: 4 * time.Minute} {
		e := sentThumb{failures: failures, failedAt: failedAt}
		if e.retryDue(failedAt.Add(wait - time.Second)) {
			t.Errorf("failures=%d: retry due before %v", failures, wait)
		}
		if !e.retryDue(failedAt.Add(wait)) {
			t.Errorf("failures=%d: retry not due at %v", failures, wait)
		}
	}
	if (sentThumb{failures: sentThumbMaxAttempts, failedAt: failedAt}).retryDue(failedAt.Add(24 * time.Hour)) {
		t.Error("retry due after the attempt cap")
	}
	if (sentThumb{failures: 1, failedAt: failedAt, permanent: true}).retryDue(failedAt.Add(24 * time.Hour)) {
		t.Error("retry due after a permanent failure")
	}
}
