package thread

import "time"

// SetSentThumbRetryAfter overrides the failed-preview retry delay for a test.
func SetSentThumbRetryAfter(d time.Duration) (restore func()) {
	prev := sentThumbRetryAfter
	sentThumbRetryAfter = d
	return func() { sentThumbRetryAfter = prev }
}
