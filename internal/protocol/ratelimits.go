package protocol

import (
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

// Rejected reports whether the provider refuses requests against this window.
func (w RateLimitWindow) Rejected() bool {
	if strings.EqualFold(w.Status, RateLimitStatusRejected) {
		return true
	}
	return w.UsedPercent != nil && *w.UsedPercent >= 100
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

// ProviderRateLimits is the latest known subscription usage for one provider
// account on one host. UpdatedAt is when the hub last received data; nil
// means none has been seen. Stale marks values restored from disk that no
// turn or probe has confirmed since the hub started.
type ProviderRateLimits struct {
	ProviderID string            `json:"providerId"`
	HostID     string            `json:"hostId,omitempty"`
	PlanLabel  string            `json:"planLabel,omitempty"`
	Windows    []RateLimitWindow `json:"windows,omitempty"`
	UpdatedAt  *time.Time        `json:"updatedAt,omitempty"`
	Stale      bool              `json:"stale,omitempty"`
	// Unavailable explains why the last probe returned no usage (for example
	// an API-key account without subscription limits). Empty when the last
	// probe succeeded or none ran.
	Unavailable string     `json:"unavailable,omitempty"`
	ProbedAt    *time.Time `json:"probedAt,omitempty"`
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

// RejectedWindow returns the account-wide or scoped window that currently
// refuses requests and whose reset (if known) is after now.
func (r ProviderRateLimits) RejectedWindow(now time.Time) (RateLimitWindow, bool) {
	if r.Stale {
		return RateLimitWindow{}, false
	}
	var best RateLimitWindow
	found := false
	for _, w := range r.Windows {
		if !w.Rejected() {
			continue
		}
		if w.ResetsAt != nil && !w.ResetsAt.After(now) {
			continue
		}
		// Prefer the window that resets last: every exhausted window must
		// reset before requests go through.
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
}
