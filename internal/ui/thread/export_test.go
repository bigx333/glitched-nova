package thread

import "time"

// SetSentThumbRetryAfter overrides the failed-preview retry delay for a test.
func SetSentThumbRetryAfter(d time.Duration) (restore func()) {
	prev := sentThumbRetryAfter
	sentThumbRetryAfter = d
	return func() { sentThumbRetryAfter = prev }
}

// SetNowForTest pins the clock the limit banner and thread usage read.
func SetNowForTest(now time.Time) (restore func()) {
	prev := nowFn
	nowFn = func() time.Time { return now }
	return func() { nowFn = prev }
}
