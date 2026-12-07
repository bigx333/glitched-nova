package thread

import "time"

// SetSentThumbRetryAfter overrides the failed-preview retry delay for a test.
func SetSentThumbRetryAfter(d time.Duration) (restore func()) {
	prev := sentThumbRetryAfter
	sentThumbRetryAfter = d
	sentThumbsRev.Set(sentThumbsRev.Peek() + 1)
	return func() {
		sentThumbRetryAfter = prev
		sentThumbsRev.Set(sentThumbsRev.Peek() + 1)
	}
}

// SetNowForTest pins the clock the limit banner and thread usage read.
func SetNowForTest(now time.Time) (restore func()) {
	prev := nowFn
	nowFn = func() time.Time { return now }
	nowTick.Set(nowTick.Peek() + 1)
	return func() {
		nowFn = prev
		nowTick.Set(nowTick.Peek() + 1)
	}
}
