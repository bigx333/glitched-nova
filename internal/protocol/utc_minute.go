package protocol

import (
	"regexp"
	"time"
)

const utcMinute = "2006-01-02T15:04Z"

var utcMinutes = regexp.MustCompile(`\b\d{4}-\d\d-\d\dT\d\d:\d\dZ`)

// UTCMinute is a time within a text of the hub, which doesn't know the time zone of
// its reader. It is the next full minute, so that it has come by then.
func UTCMinute(t time.Time) string {
	return t.UTC().Add(time.Minute - time.Nanosecond).Truncate(time.Minute).Format(utcMinute)
}

// ShowMinutes has show write each UTCMinute in text.
func ShowMinutes(text string, show func(time.Time) string) string {
	return utcMinutes.ReplaceAllStringFunc(text, func(s string) string {
		if t, err := time.Parse(utcMinute, s); err == nil {
			return show(t)
		}
		return s
	})
}
