package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	sessionWindowMins = 5 * 60
	weekWindowMins    = 7 * 24 * 60
	monthWindowMins   = 30 * 24 * 60

	// rateLimitProbeTimeout bounds one get_usage / account/rateLimits/read
	// round trip on a live session.
	rateLimitProbeTimeout = 10 * time.Second
	// turnEndProbeMinInterval throttles the probe each adapter sends over its
	// own session when a turn ends, so Captain/crew bursts don't hammer it.
	turnEndProbeMinInterval = 30 * time.Second
)

// RateLimitUpdate is a partial rate-limit observation for one provider.
// Windows merge by ID: fields a window leaves nil keep their earlier value.
// Replace drops windows the update does not list (a full probe snapshot).
type RateLimitUpdate struct {
	ProviderID string
	// AccountKey identifies the account Windows belong to; empty is unknown.
	AccountKey  string
	PlanLabel   string
	Windows     []protocol.RateLimitWindow
	Replace     bool
	Probe       bool
	Unavailable string
}

// RateLimitReporter is implemented by adapters that observe subscription
// usage on their live streams.
type RateLimitReporter interface {
	SetRateLimitStore(store *RateLimitStore)
}

// RateLimitProber is implemented by adapters that can ask their CLI for the
// current subscription usage. A live session is used when one is open; spawn
// allows starting a short-lived CLI process when none is.
type RateLimitProber interface {
	ProbeRateLimits(ctx context.Context, spawn bool) error
}

// RateLimitStore keeps the latest subscription usage per provider, notifies
// listeners when it changes, and persists it so the UI can show a "last seen"
// time after a hub restart.
type RateLimitStore struct {
	mu        sync.Mutex
	byID      map[string]protocol.ProviderRateLimits
	listeners []func(protocol.ProviderRateLimits)
	path      string
	now       func() time.Time
	// pooled looks up the account that served a pooled session.
	pooled func(providerID, sessionID string) string
	// rejectedAt is when each provider last reported a rejected window.
	rejectedAt map[string]time.Time
	// seq orders snapshots; outMu serializes persisting and publishing them
	// so an older snapshot never lands after a newer one.
	seq          uint64
	outMu        sync.Mutex
	persistedSeq uint64
	publishedSeq map[string]uint64
}

// NewRateLimitStore returns an empty store.
func NewRateLimitStore() *RateLimitStore {
	return &RateLimitStore{
		byID:         make(map[string]protocol.ProviderRateLimits),
		now:          time.Now,
		rejectedAt:   make(map[string]time.Time),
		publishedSeq: make(map[string]uint64),
	}
}

// SetPath configures the JSON file the store persists to.
func (s *RateLimitStore) SetPath(path string) {
	s.mu.Lock()
	s.path = strings.TrimSpace(path)
	s.mu.Unlock()
}

// SetPooledAccounts sets how to look up the account that last served a
// session through the account pool.
func (s *RateLimitStore) SetPooledAccounts(fn func(providerID, sessionID string) string) {
	s.mu.Lock()
	s.pooled = fn
	s.mu.Unlock()
}

func (s *RateLimitStore) pooledAccount(providerID, sessionID string) string {
	if s == nil || sessionID == "" {
		return ""
	}
	s.mu.Lock()
	fn := s.pooled
	s.mu.Unlock()
	if fn == nil {
		return ""
	}
	return fn(providerID, sessionID)
}

// Load restores persisted values, marking them stale until confirmed.
func (s *RateLimitStore) Load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var saved []protocol.ProviderRateLimits
	if json.Unmarshal(raw, &saved) != nil {
		return
	}
	for _, rl := range saved {
		id := strings.TrimSpace(rl.ProviderID)
		if id == "" {
			continue
		}
		if _, ok := s.byID[id]; ok {
			continue
		}
		rl.Stale = true
		s.byID[id] = rl
	}
}

// OnChange registers fn to receive each provider's snapshot after it changes.
func (s *RateLimitStore) OnChange(fn func(protocol.ProviderRateLimits)) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.listeners = append(s.listeners, fn)
	s.mu.Unlock()
}

// Get returns the latest snapshot for providerID.
func (s *RateLimitStore) Get(providerID string) (protocol.ProviderRateLimits, bool) {
	return s.GetAsOf(providerID, s.now())
}

// GetAsOf returns providerID's limits as they were at a time in the past, with
// the windows that have reset since.
func (s *RateLimitStore) GetAsOf(providerID string, at time.Time) (protocol.ProviderRateLimits, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rl, ok := s.byID[providerID]
	return expireWindows(cloneRateLimits(rl), at), ok
}

// LastRejectedAt is when providerID last reported a rejected window (zero if
// never since the hub started).
func (s *RateLimitStore) LastRejectedAt(providerID string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rejectedAt[providerID]
}

// expireWindows clears the usage and status of windows whose reset has
// passed: they describe a period that is over, so no old percentage or
// rejection is served as current until a newer update arrives.
func expireWindows(rl protocol.ProviderRateLimits, now time.Time) protocol.ProviderRateLimits {
	for i, w := range rl.Windows {
		if w.ResetsAt != nil && !w.ResetsAt.After(now) {
			rl.Windows[i].UsedPercent = nil
			rl.Windows[i].Status = ""
		}
	}
	return rl
}

// Snapshot returns all known providers sorted by ID.
func (s *RateLimitStore) Snapshot() []protocol.ProviderRateLimits {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]protocol.ProviderRateLimits, 0, len(s.byID))
	now := s.now()
	for _, rl := range s.byID {
		out = append(out, expireWindows(cloneRateLimits(rl), now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProviderID < out[j].ProviderID })
	return out
}

// Apply merges u and notifies listeners when anything visible changed.
func (s *RateLimitStore) Apply(u RateLimitUpdate) bool {
	if s == nil || strings.TrimSpace(u.ProviderID) == "" {
		return false
	}
	s.mu.Lock()
	now := s.now().UTC()
	prev, had := s.byID[u.ProviderID]
	next := mergeRateLimits(prev, u, now)
	changed := !had || !rateLimitsEquivalent(prev, next)
	if !changed {
		// Keep the values last pushed so sub-threshold drift accumulates
		// against them instead of creeping by unseen; only the timestamps
		// advance.
		kept := cloneRateLimits(prev)
		kept.UpdatedAt, kept.ProbedAt = next.UpdatedAt, next.ProbedAt
		next = kept
	}
	for _, w := range u.Windows {
		if w.Rejected() {
			s.rejectedAt[u.ProviderID] = now
			break
		}
	}
	s.byID[u.ProviderID] = next
	s.seq++
	seq := s.seq
	listeners := append([]func(protocol.ProviderRateLimits){}, s.listeners...)
	path := s.path
	var persist []protocol.ProviderRateLimits
	if changed && path != "" {
		persist = make([]protocol.ProviderRateLimits, 0, len(s.byID))
		for _, rl := range s.byID {
			persist = append(persist, rl)
		}
	}
	s.mu.Unlock()

	if !changed {
		return false
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	// A concurrent Apply with a newer snapshot already went out: its file
	// holds everything this one would write, and its push supersedes this.
	if persist != nil && seq > s.persistedSeq {
		s.persistedSeq = seq
		sort.Slice(persist, func(i, j int) bool { return persist[i].ProviderID < persist[j].ProviderID })
		_ = writeRateLimitsAtomic(path, persist)
	}
	if seq <= s.publishedSeq[u.ProviderID] {
		return true
	}
	s.publishedSeq[u.ProviderID] = seq
	for _, fn := range listeners {
		fn(cloneRateLimits(next))
	}
	return true
}

func mergeRateLimits(prev protocol.ProviderRateLimits, u RateLimitUpdate, now time.Time) protocol.ProviderRateLimits {
	next := cloneRateLimits(prev)
	next.ProviderID = u.ProviderID
	if plan := strings.TrimSpace(u.PlanLabel); plan != "" {
		next.PlanLabel = plan
	}
	if u.Probe {
		t := now
		next.ProbedAt = &t
		next.Unavailable = strings.TrimSpace(u.Unavailable)
	} else if len(u.Windows) > 0 {
		// Live usage proves the account reports limits after all.
		next.Unavailable = ""
	}
	if u.Probe && u.Unavailable != "" && len(u.Windows) == 0 {
		// Keep last good windows after a failed probe; the UI shows them with
		// their last-seen time.
		return next
	}
	if len(u.Windows) == 0 && !u.Replace {
		return next
	}

	if u.AccountKey != next.AccountKey {
		// Windows of another account, or an unknown one, say nothing about
		// this one.
		next.Windows = nil
		next.PlanLabel = strings.TrimSpace(u.PlanLabel)
	}
	next.AccountKey = u.AccountKey

	byID := make(map[string]int, len(next.Windows))
	for i, w := range next.Windows {
		byID[w.ID] = i
	}
	var merged []protocol.RateLimitWindow
	if !u.Replace {
		merged = next.Windows
	}
	for _, w := range u.Windows {
		if w.ID == "" {
			continue
		}
		if i, ok := byID[w.ID]; ok {
			old := next.Windows[i]
			w = mergeWindow(old, w, u.Replace, now)
			if !u.Replace {
				merged[i] = w
				continue
			}
		}
		merged = append(merged, w)
	}
	next.Windows = merged
	sortWindows(next.Windows)
	t := now
	next.UpdatedAt = &t
	next.Stale = false
	return next
}

// mergeWindow fills fields w lacks from old. A missing status inherits a
// rejection only while it can still hold: the reset has not passed and the
// usage is at 100% (or, for a partial stream update, unknown). A full probe
// (replace) never inherits one on unknown usage, so a probe showing 3%
// clears a rejection left over from before the reset.
func mergeWindow(old, w protocol.RateLimitWindow, replace bool, now time.Time) protocol.RateLimitWindow {
	if w.Kind == "" {
		w.Kind = old.Kind
	}
	if w.Label == "" {
		w.Label = old.Label
	}
	if w.Scope == "" {
		w.Scope = old.Scope
	}
	if w.UsedPercent == nil {
		w.UsedPercent = old.UsedPercent
	}
	if w.ResetsAt == nil {
		w.ResetsAt = old.ResetsAt
	}
	if w.WindowDurationMins == 0 {
		w.WindowDurationMins = old.WindowDurationMins
	}
	if w.Status == "" && old.Status != "" && (!old.Rejected() || rejectionHolds(w, replace, now)) {
		w.Status = old.Status
	}
	return w
}

func rejectionHolds(w protocol.RateLimitWindow, replace bool, now time.Time) bool {
	if w.ResetsAt != nil && !w.ResetsAt.After(now) {
		return false
	}
	if w.UsedPercent == nil {
		return !replace
	}
	return *w.UsedPercent >= 100
}

func windowRank(w protocol.RateLimitWindow) int {
	rank := map[protocol.RateLimitWindowKind]int{
		protocol.RateLimitSession: 0,
		protocol.RateLimitWeekly:  1,
		protocol.RateLimitMonthly: 2,
	}[w.Kind]
	if w.Kind == protocol.RateLimitOther || w.Kind == "" {
		rank = 3
	}
	rank *= 2
	if w.Scope != "" {
		rank++
	}
	return rank
}

func sortWindows(ws []protocol.RateLimitWindow) {
	sort.SliceStable(ws, func(i, j int) bool {
		ri, rj := windowRank(ws[i]), windowRank(ws[j])
		if ri != rj {
			return ri < rj
		}
		return ws[i].ID < ws[j].ID
	})
}

func rateLimitsEquivalent(a, b protocol.ProviderRateLimits) bool {
	if a.AccountKey != b.AccountKey || a.PlanLabel != b.PlanLabel || a.Stale != b.Stale || a.Unavailable != b.Unavailable || len(a.Windows) != len(b.Windows) {
		return false
	}
	if (a.UpdatedAt == nil) != (b.UpdatedAt == nil) {
		return false
	}
	for i := range a.Windows {
		x, y := a.Windows[i], b.Windows[i]
		if x.ID != y.ID || x.Kind != y.Kind || x.Label != y.Label || x.Scope != y.Scope ||
			x.Status != y.Status || x.WindowDurationMins != y.WindowDurationMins {
			return false
		}
		if !floatPtrEqual(x.UsedPercent, y.UsedPercent) || !timePtrEqual(x.ResetsAt, y.ResetsAt) {
			return false
		}
	}
	return true
}

func floatPtrEqual(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return math.Abs(*a-*b) < 0.05
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	// Providers jitter reset times by a second or two between frames.
	d := a.Sub(*b)
	return d > -5*time.Second && d < 5*time.Second
}

func cloneRateLimits(rl protocol.ProviderRateLimits) protocol.ProviderRateLimits {
	if rl.Windows != nil {
		rl.Windows = append([]protocol.RateLimitWindow(nil), rl.Windows...)
	}
	return rl
}

func writeRateLimitsAtomic(path string, v []protocol.ProviderRateLimits) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".rate-limits-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

// --- shared parse helpers ---

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Max(0, math.Min(100, v))
}

func percentPtr(v float64) *float64 {
	p := clampPercent(v)
	return &p
}

func epochSecondsPtr(v *float64) *time.Time {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v <= 0 {
		return nil
	}
	sec, frac := math.Modf(*v)
	t := time.Unix(int64(sec), int64(frac*1e9)).UTC()
	return &t
}

func isoTimePtr(v *string) *time.Time {
	if v == nil {
		return nil
	}
	s := strings.TrimSpace(*v)
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			t = t.UTC()
			return &t
		}
	}
	return nil
}

func titleWord(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "_", " "))
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func windowLabel(kind protocol.RateLimitWindowKind, scope string) string {
	var base string
	switch kind {
	case protocol.RateLimitSession:
		base = "Session (5h)"
	case protocol.RateLimitWeekly:
		base = "Weekly"
	case protocol.RateLimitMonthly:
		base = "Monthly"
	default:
		base = "Other"
	}
	if scope != "" {
		return base + " · " + scope
	}
	return base
}

// --- Claude ---

// claudeRateLimitFrame is the stream-json `rate_limit_event`. All fields are
// undocumented and optional.
type claudeRateLimitFrame struct {
	Status        string `json:"status"`
	RateLimitInfo struct {
		Status         string   `json:"status"`
		RateLimitType  string   `json:"rateLimitType"`
		Utilization    *float64 `json:"utilization"`
		ResetsAt       *float64 `json:"resetsAt"`
		OverageStatus  string   `json:"overageStatus"`
		IsUsingOverage *bool    `json:"isUsingOverage"`
	} `json:"rate_limit_info"`
}

// claudeWindowSpec maps a Claude rate-limit bucket to a window.
func claudeWindowSpec(bucket string) (kind protocol.RateLimitWindowKind, scope string, mins int, ok bool) {
	bucket = strings.ToLower(strings.TrimSpace(bucket))
	switch {
	case bucket == "five_hour":
		return protocol.RateLimitSession, "", sessionWindowMins, true
	case bucket == "seven_day":
		return protocol.RateLimitWeekly, "", weekWindowMins, true
	case strings.HasPrefix(bucket, "seven_day_") && bucket != "seven_day_overage_included":
		return protocol.RateLimitWeekly, titleWord(strings.TrimPrefix(bucket, "seven_day_")), weekWindowMins, true
	case bucket == "overage":
		return protocol.RateLimitOther, "", 0, true
	}
	return "", "", 0, false
}

func claudeWindow(bucket string, used *float64, resets *time.Time, status string) (protocol.RateLimitWindow, bool) {
	kind, scope, mins, ok := claudeWindowSpec(bucket)
	if !ok {
		return protocol.RateLimitWindow{}, false
	}
	label := windowLabel(kind, scope)
	if bucket == "overage" {
		label = "Extra usage"
	}
	return protocol.RateLimitWindow{
		ID:                 strings.ToLower(strings.TrimSpace(bucket)),
		Kind:               kind,
		Label:              label,
		Scope:              scope,
		UsedPercent:        used,
		ResetsAt:           resets,
		WindowDurationMins: mins,
		Status:             status,
	}, true
}

// parseClaudeRateLimitEvent normalizes a `rate_limit_event` frame. status is
// the lower-cased overall status (may be empty). ok is false when the frame
// carries no attributable window.
func parseClaudeRateLimitEvent(line []byte) (u RateLimitUpdate, status string, ok bool) {
	var frame claudeRateLimitFrame
	if err := json.Unmarshal(line, &frame); err != nil {
		return RateLimitUpdate{}, "", false
	}
	info := frame.RateLimitInfo
	status = strings.ToLower(strings.TrimSpace(info.Status))
	if status == "" {
		status = strings.ToLower(strings.TrimSpace(frame.Status))
	}
	u = RateLimitUpdate{ProviderID: ClaudeDriverID}
	var used *float64
	if info.Utilization != nil {
		// Stream utilization is a 0–1 fraction.
		used = percentPtr(*info.Utilization * 100)
	}
	windowStatus := status
	if windowStatus == protocol.RateLimitStatusRejected && claudeOverageCovers(info.OverageStatus, info.IsUsingOverage) {
		// The window is exhausted but extra usage pays for requests, so
		// they still go through: a warning, not a refusal.
		windowStatus = protocol.RateLimitStatusWarning
	}
	w, wok := claudeWindow(info.RateLimitType, used, epochSecondsPtr(info.ResetsAt), windowStatus)
	if !wok {
		return u, status, false
	}
	u.Windows = []protocol.RateLimitWindow{w}
	return u, status, true
}

// claudeOverageCovers reports whether extra usage (overage) is serving
// requests past an exhausted window.
func claudeOverageCovers(overageStatus string, isUsingOverage *bool) bool {
	if isUsingOverage != nil && *isUsingOverage {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(overageStatus)) {
	case protocol.RateLimitStatusAllowed, protocol.RateLimitStatusWarning:
		return true
	}
	return false
}

type claudeUsageBucket struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *string  `json:"resets_at"`
}

// parseClaudeUsageResponse normalizes the `get_usage` control_response body
// (`response.response`). get_usage utilization is already 0–100.
func parseClaudeUsageResponse(raw json.RawMessage) RateLimitUpdate {
	u := RateLimitUpdate{ProviderID: ClaudeDriverID, Probe: true, Replace: true}
	var body struct {
		SubscriptionType    string                     `json:"subscription_type"`
		RateLimitsAvailable *bool                      `json:"rate_limits_available"`
		RateLimits          map[string]json.RawMessage `json:"rate_limits"`
	}
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &body) != nil {
		u.Unavailable = "Claude returned no usage data."
		u.Replace = false
		return u
	}
	u.PlanLabel = claudePlanLabel(body.SubscriptionType)
	if body.RateLimitsAvailable != nil && !*body.RateLimitsAvailable {
		u.Unavailable = "This Claude account has no subscription usage limits."
		u.Replace = false
		return u
	}
	if len(body.RateLimits) == 0 {
		u.Unavailable = "Claude returned no usage data."
		u.Replace = false
		return u
	}
	keys := make([]string, 0, len(body.RateLimits))
	for k := range body.RateLimits {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		raw := body.RateLimits[key]
		switch key {
		case "model_scoped":
			var scoped []struct {
				DisplayName string   `json:"display_name"`
				Utilization *float64 `json:"utilization"`
				ResetsAt    *string  `json:"resets_at"`
			}
			if json.Unmarshal(raw, &scoped) != nil {
				continue
			}
			for _, e := range scoped {
				name := strings.TrimSpace(e.DisplayName)
				if name == "" || e.Utilization == nil {
					continue
				}
				id := "seven_day_" + strings.ToLower(strings.ReplaceAll(name, " ", "_"))
				u.Windows = append(u.Windows, protocol.RateLimitWindow{
					ID:                 id,
					Kind:               protocol.RateLimitWeekly,
					Label:              windowLabel(protocol.RateLimitWeekly, name),
					Scope:              name,
					UsedPercent:        percentPtr(*e.Utilization),
					ResetsAt:           isoTimePtr(e.ResetsAt),
					WindowDurationMins: weekWindowMins,
				})
			}
		case "extra_usage":
			var extra struct {
				IsEnabled    *bool    `json:"is_enabled"`
				MonthlyLimit *float64 `json:"monthly_limit"`
				UsedCredits  *float64 `json:"used_credits"`
				Utilization  *float64 `json:"utilization"`
			}
			if json.Unmarshal(raw, &extra) != nil || extra.IsEnabled == nil || !*extra.IsEnabled {
				continue
			}
			var used *float64
			switch {
			case extra.UsedCredits != nil && extra.MonthlyLimit != nil && *extra.MonthlyLimit > 0:
				used = percentPtr(*extra.UsedCredits / *extra.MonthlyLimit * 100)
			case extra.Utilization != nil:
				used = percentPtr(*extra.Utilization)
			}
			if used == nil {
				continue
			}
			u.Windows = append(u.Windows, protocol.RateLimitWindow{
				ID:          "monthly_spend",
				Kind:        protocol.RateLimitMonthly,
				Label:       "Monthly extra usage",
				UsedPercent: used,
			})
		default:
			var b claudeUsageBucket
			if json.Unmarshal(raw, &b) != nil || b.Utilization == nil {
				continue
			}
			if w, ok := claudeWindow(key, percentPtr(*b.Utilization), isoTimePtr(b.ResetsAt), ""); ok {
				u.Windows = append(u.Windows, w)
			}
		}
	}
	if len(u.Windows) == 0 {
		u.Unavailable = "Claude reported no usage windows for this account."
		u.Replace = false
	}
	sortWindows(u.Windows)
	return u
}

func claudePlanLabel(subscription string) string {
	switch s := strings.ToLower(strings.TrimSpace(subscription)); s {
	case "":
		return ""
	case "pro":
		return "Claude Pro"
	case "max":
		return "Claude Max"
	case "team":
		return "Claude Team"
	case "enterprise":
		return "Claude Enterprise"
	default:
		return "Claude " + titleWord(s)
	}
}

// --- Codex ---

type codexRateLimitWindowWire struct {
	UsedPercent        *float64 `json:"usedPercent"`
	ResetsAt           *float64 `json:"resetsAt"`
	WindowDurationMins *float64 `json:"windowDurationMins"`
}

type codexRateLimitSnapshotWire struct {
	LimitID              *string                   `json:"limitId"`
	PlanType             *string                   `json:"planType"`
	RateLimitReachedType *string                   `json:"rateLimitReachedType"`
	Primary              *codexRateLimitWindowWire `json:"primary"`
	Secondary            *codexRateLimitWindowWire `json:"secondary"`
}

func codexKindForMins(mins int) protocol.RateLimitWindowKind {
	switch {
	case mins >= monthWindowMins:
		return protocol.RateLimitMonthly
	case mins >= weekWindowMins:
		return protocol.RateLimitWeekly
	default:
		return protocol.RateLimitSession
	}
}

func codexLabelForMins(mins int) string {
	switch codexKindForMins(mins) {
	case protocol.RateLimitMonthly:
		return "Monthly"
	case protocol.RateLimitWeekly:
		return "Weekly"
	}
	if mins > 0 && mins%60 == 0 {
		return "Session (" + protocol.RateLimitWindow{WindowDurationMins: mins}.ShortLabel() + ")"
	}
	return "Session"
}

// codexSnapshotUpdate normalizes a Codex RateLimitSnapshot. Model-specific
// snapshots (limitId other than "codex") are ignored so they never overwrite
// the main allowance.
func codexSnapshotUpdate(snap codexRateLimitSnapshotWire) (RateLimitUpdate, bool) {
	u := RateLimitUpdate{ProviderID: CodexDriverID}
	if snap.LimitID != nil && *snap.LimitID != "" && *snap.LimitID != "codex" {
		return u, false
	}
	plan := ""
	if snap.PlanType != nil {
		plan = strings.ToLower(strings.TrimSpace(*snap.PlanType))
	}
	u.PlanLabel = codexPlanLabel(plan)
	monthlyPlan := plan == "free" || plan == "go"
	positions := []struct {
		id       string
		w        *codexRateLimitWindowWire
		fallback int
	}{
		{"primary", snap.Primary, map[bool]int{true: monthWindowMins, false: sessionWindowMins}[monthlyPlan]},
		{"secondary", snap.Secondary, weekWindowMins},
	}
	reached := snap.RateLimitReachedType != nil && strings.TrimSpace(*snap.RateLimitReachedType) != ""
	for _, p := range positions {
		if p.w == nil {
			continue
		}
		mins := p.fallback
		if p.w.WindowDurationMins != nil && *p.w.WindowDurationMins > 0 {
			mins = int(*p.w.WindowDurationMins)
		}
		w := protocol.RateLimitWindow{
			ID:                 p.id,
			Kind:               codexKindForMins(mins),
			Label:              codexLabelForMins(mins),
			ResetsAt:           epochSecondsPtr(p.w.ResetsAt),
			WindowDurationMins: mins,
		}
		if p.w.UsedPercent != nil {
			w.UsedPercent = percentPtr(*p.w.UsedPercent)
			// 100% alone is not a refusal (credits may cover it): only
			// rateLimitReachedType below marks a window rejected.
			w.Status = protocol.RateLimitStatusAllowed
		}
		u.Windows = append(u.Windows, w)
	}
	if reached {
		// Codex names the reason but not the window: mark the fullest one.
		best := -1
		for i, w := range u.Windows {
			if w.UsedPercent != nil && (best < 0 || *w.UsedPercent > *u.Windows[best].UsedPercent) {
				best = i
			}
		}
		if best >= 0 {
			u.Windows[best].Status = protocol.RateLimitStatusRejected
		}
	}
	return u, len(u.Windows) > 0 || u.PlanLabel != ""
}

// parseCodexRateLimitsUpdated normalizes `account/rateLimits/updated` params.
func parseCodexRateLimitsUpdated(params json.RawMessage) (RateLimitUpdate, bool) {
	var p struct {
		RateLimits *codexRateLimitSnapshotWire `json:"rateLimits"`
	}
	if json.Unmarshal(params, &p) != nil || p.RateLimits == nil {
		return RateLimitUpdate{}, false
	}
	return codexSnapshotUpdate(*p.RateLimits)
}

// parseCodexRateLimitsRead normalizes the `account/rateLimits/read` result.
func parseCodexRateLimitsRead(result json.RawMessage) RateLimitUpdate {
	var r struct {
		RateLimits          *codexRateLimitSnapshotWire           `json:"rateLimits"`
		RateLimitsByLimitID map[string]codexRateLimitSnapshotWire `json:"rateLimitsByLimitId"`
	}
	fail := RateLimitUpdate{ProviderID: CodexDriverID, Probe: true, Unavailable: "Codex returned no usage data."}
	if json.Unmarshal(result, &r) != nil {
		return fail
	}
	snap := r.RateLimits
	if main, ok := r.RateLimitsByLimitID["codex"]; ok {
		snap = &main
	}
	if snap == nil {
		return fail
	}
	u, ok := codexSnapshotUpdate(*snap)
	u.Probe = true
	if !ok || len(u.Windows) == 0 {
		u.Unavailable = "Codex reported no usage windows for this account."
		return u
	}
	u.Replace = true
	return u
}

func codexPlanLabel(plan string) string {
	if plan == "" {
		return ""
	}
	return "ChatGPT " + titleWord(plan)
}

// --- live-session tracking shared by adapters ---

// rateLimitSession is a live provider session that can answer a usage probe
// over its existing stdio channel.
type rateLimitSession interface {
	comparable
	probeRateLimits(ctx context.Context) (RateLimitUpdate, error)
	idleForProbe() bool
}

// rateLimitTracker routes an adapter's observations into the store and keeps
// its live sessions so probes reuse them instead of spawning a CLI.
type rateLimitTracker[S rateLimitSession] struct {
	mu            sync.Mutex
	st            *RateLimitStore
	live          map[S]struct{}
	lastTurnProbe time.Time
}

func (t *rateLimitTracker[S]) setStore(st *RateLimitStore) {
	t.mu.Lock()
	t.st = st
	t.mu.Unlock()
}

func (t *rateLimitTracker[S]) store() *RateLimitStore {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.st
}

func (t *rateLimitTracker[S]) apply(u RateLimitUpdate) {
	if st := t.store(); st != nil {
		st.Apply(u)
	}
}

// addSession tracks s until removeSession; done is the session's exit
// signal, checked so a session that already exited is never tracked.
func (t *rateLimitTracker[S]) addSession(s S, done <-chan struct{}) {
	t.mu.Lock()
	if t.live == nil {
		t.live = make(map[S]struct{})
	}
	t.live[s] = struct{}{}
	t.mu.Unlock()
	select {
	case <-done:
		t.removeSession(s)
	default:
	}
}

func (t *rateLimitTracker[S]) removeSession(s S) {
	t.mu.Lock()
	delete(t.live, s)
	t.mu.Unlock()
}

// pick returns a live session, preferring one without an active turn.
func (t *rateLimitTracker[S]) pick() (S, bool) {
	t.mu.Lock()
	sessions := make([]S, 0, len(t.live))
	for s := range t.live {
		sessions = append(sessions, s)
	}
	t.mu.Unlock()
	var zero S
	if len(sessions) == 0 {
		return zero, false
	}
	for _, s := range sessions {
		if s.idleForProbe() {
			return s, true
		}
	}
	return sessions[0], true
}

// probeLive probes over a live session. ok is false when none is open.
func (t *rateLimitTracker[S]) probeLive(ctx context.Context) (ok bool, err error) {
	if t.store() == nil {
		return false, nil
	}
	s, found := t.pick()
	if !found {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, rateLimitProbeTimeout)
	defer cancel()
	u, err := s.probeRateLimits(ctx)
	if errors.Is(err, ErrSessionClosed) {
		t.removeSession(s)
	}
	if err != nil {
		return true, err
	}
	t.apply(u)
	return true, nil
}

// probeAfterTurn refreshes usage over s once its turn ended, at most every
// turnEndProbeMinInterval per adapter.
func (t *rateLimitTracker[S]) probeAfterTurn(s S) {
	t.mu.Lock()
	if t.st == nil || time.Since(t.lastTurnProbe) < turnEndProbeMinInterval {
		t.mu.Unlock()
		return
	}
	t.lastTurnProbe = time.Now()
	t.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), rateLimitProbeTimeout)
		defer cancel()
		if u, err := s.probeRateLimits(ctx); err == nil {
			t.apply(u)
		}
	}()
}
