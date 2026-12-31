package protocol

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RateLimitWindowKind classifies a subscription usage window by its length.
type RateLimitWindowKind string

const (
	RateLimitSession RateLimitWindowKind = "session"
	RateLimitWeekly  RateLimitWindowKind = "weekly"
	RateLimitMonthly RateLimitWindowKind = "monthly"
	RateLimitOther   RateLimitWindowKind = "other"
)

// Rate-limit window statuses. Providers may report others; treat unknown
// values as allowed.
const (
	RateLimitStatusAllowed  = "allowed"
	RateLimitStatusWarning  = "allowed_warning"
	RateLimitStatusRejected = "rejected"
)

// RateLimitWindow is one subscription usage window (Claude's 5-hour or
// weekly limit, Codex's primary or secondary window). Every field the
// provider sends is optional: a nil UsedPercent means the percentage is
// unknown, never 0%.
type RateLimitWindow struct {
	ID    string              `json:"id"`
	Kind  RateLimitWindowKind `json:"kind"`
	Label string              `json:"label"`
	// Scope names the model a model-scoped window limits (e.g. "Opus").
	// Empty means the window limits the whole account.
	Scope              string     `json:"scope,omitempty"`
	UsedPercent        *float64   `json:"usedPercent,omitempty"`
	ResetsAt           *time.Time `json:"resetsAt,omitempty"`
	WindowDurationMins int        `json:"windowDurationMins,omitempty"`
	Status             string     `json:"status,omitempty"`
}

// Rejected reports whether the provider refuses requests against this
// window. Only the reported status decides: a window at 100% can still be
// allowed (for example while extra usage is in use).
func (w RateLimitWindow) Rejected() bool {
	return strings.EqualFold(w.Status, RateLimitStatusRejected)
}

// AppliesToModel reports whether the window limits requests to modelID.
// Account-wide windows apply to every model. A model-scoped window ("Opus")
// applies when every word of its scope, other than "Claude" and version
// numbers, appears in the model ID; an unknown model matches no scoped window.
func (w RateLimitWindow) AppliesToModel(modelID string) bool {
	scope := strings.ToLower(strings.TrimSpace(w.Scope))
	if scope == "" {
		return true
	}
	model := strings.ToLower(strings.TrimSpace(modelID))
	if model == "" {
		return false
	}
	matched := false
	for _, word := range strings.FieldsFunc(scope, func(r rune) bool {
		return r == ' ' || r == '_' || r == '-' || r == '.'
	}) {
		if word == "claude" {
			continue
		}
		if _, err := strconv.Atoi(word); err == nil {
			continue
		}
		if !strings.Contains(model, word) {
			return false
		}
		matched = true
	}
	return matched
}

// ShortLabel is the compact chip label for the window ("5h", "7d").
func (w RateLimitWindow) ShortLabel() string {
	const day = 24 * 60
	switch {
	case w.WindowDurationMins > 0 && w.WindowDurationMins%day == 0:
		return strconv.Itoa(w.WindowDurationMins/day) + "d"
	case w.WindowDurationMins > 0 && w.WindowDurationMins%60 == 0:
		return strconv.Itoa(w.WindowDurationMins/60) + "h"
	}
	switch w.Kind {
	case RateLimitSession:
		return "5h"
	case RateLimitWeekly:
		return "7d"
	case RateLimitMonthly:
		return "30d"
	}
	return w.Label
}

// RateLimitWindowLabel names a window of kind, for one model if scope is set.
func RateLimitWindowLabel(kind RateLimitWindowKind, scope string) string {
	base := "Other"
	switch kind {
	case RateLimitSession:
		base = "Session (5h)"
	case RateLimitWeekly:
		base = "Weekly"
	case RateLimitMonthly:
		base = "Monthly"
	}
	if scope != "" {
		return base + " · " + scope
	}
	return base
}

// CodexRateLimitWindow is a Codex window, which only its length describes.
func CodexRateLimitWindow(id string, mins int) RateLimitWindow {
	const day = 24 * 60
	w := RateLimitWindow{ID: id, Kind: RateLimitSession, Label: "Session", WindowDurationMins: mins}
	switch {
	case mins >= 30*day:
		w.Kind, w.Label = RateLimitMonthly, "Monthly"
	case mins >= 7*day:
		w.Kind, w.Label = RateLimitWeekly, "Weekly"
	case mins > 0 && mins%60 == 0:
		w.Label = "Session (" + w.ShortLabel() + ")"
	}
	return w
}

// ProviderRateLimits is the latest known subscription usage for one provider
// account on one host. A provider has several entries on a host with several
// accounts: those of its account pool have a PoolAccountID.
//
// UpdatedAt is when the hub last received data; nil
// means none has been seen. Stale marks values restored from disk that no
// turn or probe has confirmed since the hub started.
type ProviderRateLimits struct {
	ProviderID string `json:"providerId"`
	HostID     string `json:"hostId,omitempty"`
	// AccountKey is the same for the same provider account on every host. It
	// is a hash, and empty when the account is unknown.
	AccountKey string `json:"accountKey,omitempty"`
	// PoolAccountID is set for an account of the host's account pool.
	// AccountNumber is its place there among the provider's, from 1, and
	// AccountName what the user knows it by, often an email address.
	PoolAccountID string `json:"poolAccountId,omitempty"`
	AccountNumber int    `json:"accountNumber,omitempty"`
	AccountName   string `json:"accountName,omitempty"`
	// Pooled marks usage that a session reported while the account pool
	// served it, so it isn't about the login of the host's own CLI.
	Pooled    bool              `json:"pooled,omitempty"`
	PlanLabel string            `json:"planLabel,omitempty"`
	Windows   []RateLimitWindow `json:"windows,omitempty"`
	UpdatedAt *time.Time        `json:"updatedAt,omitempty"`
	Stale     bool              `json:"stale,omitempty"`
	// Unavailable explains why the last probe returned no usage (for example
	// an API-key account without subscription limits). Empty when the last
	// probe succeeded or none ran.
	Unavailable string `json:"unavailable,omitempty"`
	// UnavailableSince is the first failure since the last successful reading.
	UnavailableSince *time.Time `json:"unavailableSince,omitempty"`
	ProbedAt         *time.Time `json:"probedAt,omitempty"`
}

// Window returns the window with id.
func (r ProviderRateLimits) Window(id string) (RateLimitWindow, bool) {
	for _, w := range r.Windows {
		if w.ID == id {
			return w, true
		}
	}
	return RateLimitWindow{}, false
}

// RateLimitRejectedNoResetTTL is how long a rejected window without a reset
// time counts as current after the update that reported it. Past it the
// window is treated as expired until a newer update confirms it.
const RateLimitRejectedNoResetTTL = 2 * time.Minute

// WindowRejected reports whether w currently refuses requests: it is
// rejected, the values are not stale, and its reset (or, without one, the
// update that reported it) has not passed.
func (r ProviderRateLimits) WindowRejected(w RateLimitWindow, now time.Time) bool {
	if r.Stale || !w.Rejected() {
		return false
	}
	if w.ResetsAt != nil {
		return w.ResetsAt.After(now)
	}
	return r.UpdatedAt != nil && now.Sub(*r.UpdatedAt) < RateLimitRejectedNoResetTTL
}

// RejectedWindow returns the window that currently refuses requests to
// modelID (see WindowRejected and RateLimitWindow.AppliesToModel). When
// several do, it returns the one that resets last.
func (r ProviderRateLimits) RejectedWindow(now time.Time, modelID string) (RateLimitWindow, bool) {
	var best RateLimitWindow
	found := false
	for _, w := range r.Windows {
		if !r.WindowRejected(w, now) || !w.AppliesToModel(modelID) {
			continue
		}
		// Every exhausted window must reset before requests go through.
		if !found || (w.ResetsAt != nil && (best.ResetsAt == nil || w.ResetsAt.After(*best.ResetsAt))) {
			best = w
			found = true
		}
	}
	return best, found
}

// ProviderRateLimitsParams requests the latest rate limits. Refresh asks the
// hub to probe providers first (best-effort, throttled).
type ProviderRateLimitsParams struct {
	HostID     string `json:"hostId,omitempty"`
	ProviderID string `json:"providerId,omitempty"`
	Refresh    bool   `json:"refresh,omitempty"`
}

// ProviderRateLimitsResult lists the latest rate limits per provider.
type ProviderRateLimitsResult struct {
	Providers []ProviderRateLimits `json:"providers"`
	// Hosts are those that answered, for which Providers is complete. A hub
	// before it could say so leaves it empty.
	Hosts []string `json:"hosts,omitempty"`
}

// usageLimitErrorRE matches provider errors for a subscription usage limit:
// "Claude AI usage limit reached", "You've hit your (session) limit",
// Codex's usageLimitExceeded / usage_limit_exceeded, "rate limit exceeded".
// Other limits (context, output tokens) do not match.
var usageLimitErrorRE = regexp.MustCompile(`(?i)\b(usage[ _-]?limit|rate[ _-]?limit|hit your (?:[a-z]+ )?limit)`)

// LimitResumeMaxWait is how far off a limit's reset may be for the hub to
// resume a thread then: a week plus a day. What is further out is not a
// session or weekly window. The UI promises no resume beyond it.
const LimitResumeMaxWait = 8 * 24 * time.Hour

// IsUsageLimitError reports whether a run error reads as a subscription
// usage or rate limit. The hub's auto-resume and the UI's "will resume"
// hint share it.
func IsUsageLimitError(msg string) bool {
	return usageLimitErrorRE.MatchString(msg)
}
