package accountpool

import (
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	claudeHeaderPrefix = "anthropic-ratelimit-unified-"
	weeklyWindowMin    = 10080
)

var claudeScopedHeader = regexp.MustCompile(`^anthropic-ratelimit-unified-7d_(.+)-(utilization|reset|status)$`)

func i64(v int64) *int64       { return &v }
func f64(v float64) *float64   { return &v }
func intp(v int) *int          { return &v }
func orI64(a, b *int64) *int64 { return firstNonNil(a, b) }

func firstNonNil[T any](vals ...*T) *T {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ModelFamily maps a model name onto the family whose weekly quota it draws.
func ModelFamily(model string) protocol.PoolModelFamily {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "fable"):
		return protocol.PoolFamilyFable
	case strings.Contains(m, "sonnet"):
		return protocol.PoolFamilySonnet
	case strings.Contains(m, "opus"):
		return protocol.PoolFamilyOpus
	case strings.Contains(m, "haiku"):
		return protocol.PoolFamilyHaiku
	}
	return protocol.PoolFamilyOther
}

// EpochMS treats values below 1e12 as seconds and returns milliseconds.
func EpochMS(v float64) int64 {
	if v < 1_000_000_000_000 {
		v *= 1000
	}
	return int64(math.Round(v))
}

func parseNumber(s string) *float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return nil
	}
	return &v
}

// ParseResetMS parses an epoch (seconds or ms) or a date string.
func ParseResetMS(s string) *int64 {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	if n := parseNumber(s); n != nil {
		return i64(EpochMS(*n))
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC1123, time.RFC1123Z} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return i64(t.UnixMilli())
		}
	}
	return nil
}

// RetryAfterMS parses a Retry-After value (seconds or HTTP date). A missing
// or unparsable value means one second.
func RetryAfterMS(value string, nowMS int64) int64 {
	if value == "" {
		return 1000
	}
	if n := parseNumber(value); n != nil {
		return max(0, int64(math.Ceil(*n*1000)))
	}
	if t, err := http.ParseTime(value); err == nil {
		return max(0, t.UnixMilli()-nowMS)
	}
	return 1000
}

func headerValue(h http.Header, name string) (string, bool) {
	vals, ok := h[http.CanonicalHeaderKey(name)]
	if !ok || len(vals) == 0 {
		return "", false
	}
	return vals[0], true
}

type scopedValues struct {
	utilization *float64
	resetAt     *int64
	status      string
}

func claudeScoped(h http.Header) *scopedValues {
	buckets := map[string]*scopedValues{}
	for name, vals := range h {
		m := claudeScopedHeader.FindStringSubmatch(strings.ToLower(name))
		if m == nil || len(vals) == 0 {
			continue
		}
		b := buckets[m[1]]
		if b == nil {
			b = &scopedValues{}
			buckets[m[1]] = b
		}
		switch m[2] {
		case "utilization":
			b.utilization = parseNumber(vals[0])
		case "reset":
			b.resetAt = ParseResetMS(vals[0])
		case "status":
			b.status = vals[0]
		}
	}
	if len(buckets) == 0 {
		return nil
	}
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return buckets[keys[0]]
}

// QuotaFromClaudeHeaders folds Anthropic unified rate-limit headers into prev.
func QuotaFromClaudeHeaders(prev protocol.PoolQuota, h http.Header, family protocol.PoolModelFamily, nowMS int64) protocol.PoolQuota {
	get := func(suffix string) (string, bool) { return headerValue(h, claudeHeaderPrefix+suffix) }
	num := func(suffix string) *float64 {
		v, _ := get(suffix)
		return parseNumber(v)
	}
	reset := func(suffix string) *int64 {
		v, _ := get(suffix)
		return ParseResetMS(v)
	}
	fiveU, fiveR := num("5h-utilization"), reset("5h-reset")
	fiveS, fiveSok := get("5h-status")
	sevenU, sevenR := num("7d-utilization"), reset("7d-reset")
	sevenS, sevenSok := get("7d-status")
	claim, claimOK := get("representative-claim")
	scoped := claudeScoped(h)

	q := prev
	q.LimitWindows = append([]protocol.PoolLimitWindow{}, prev.LimitWindows...)
	if scoped != nil {
		prior := prev.FamilyWeekly.Get(family)
		next := &protocol.PoolFamilyQuota{ObservedAt: nowMS, Source: protocol.PoolQuotaSourceHeader}
		next.Utilization = scoped.utilization
		next.ResetAt = scoped.resetAt
		next.Status = scoped.status
		if prior != nil {
			next.Utilization = firstNonNil(scoped.utilization, prior.Utilization)
			next.ResetAt = orI64(scoped.resetAt, prior.ResetAt)
			next.Status = orStr(scoped.status, prior.Status)
		}
		q.FamilyWeekly.Set(family, next)
	}
	q.FiveHourUtilization = firstNonNil(fiveU, prev.FiveHourUtilization)
	q.FiveHourResetAt = orI64(fiveR, prev.FiveHourResetAt)
	if fiveSok {
		q.FiveHourStatus = fiveS
	}
	q.SevenDayUtilization = firstNonNil(sevenU, prev.SevenDayUtilization)
	q.SevenDayResetAt = orI64(sevenR, prev.SevenDayResetAt)
	if sevenSok {
		q.SevenDayStatus = sevenS
	}
	if claimOK {
		q.RepresentativeClaim = claim
	}
	if fiveU != nil || fiveR != nil || fiveSok || sevenU != nil || sevenR != nil || sevenSok || claimOK || scoped != nil {
		q.ObservedAt = i64(nowMS)
	}
	return q
}

// IsClaudeQuotaRejection reports whether a 429 came from an exhausted
// unified window rather than short-term pacing.
func IsClaudeQuotaRejection(h http.Header) bool {
	for name, vals := range h {
		if len(vals) == 0 || !strings.EqualFold(vals[0], "rejected") {
			continue
		}
		n := strings.ToLower(name)
		if n == claudeHeaderPrefix+"5h-status" || n == claudeHeaderPrefix+"7d-status" || claudeScopedHeader.MatchString(n) {
			return true
		}
	}
	return false
}

type usageNumber struct{ v *float64 }

func (n *usageNumber) UnmarshalJSON(b []byte) error {
	var f float64
	if err := json.Unmarshal(b, &f); err == nil {
		n.v = &f
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		n.v = parseNumber(s)
	}
	return nil
}

type usageReset struct{ v *int64 }

func (r *usageReset) UnmarshalJSON(b []byte) error {
	var f float64
	if err := json.Unmarshal(b, &f); err == nil {
		r.v = i64(EpochMS(f))
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		r.v = ParseResetMS(s)
	}
	return nil
}

type usageBucket struct {
	Utilization    *usageNumber `json:"utilization"`
	UsedPercentage *usageNumber `json:"used_percentage"`
	UsedPercentCC  *usageNumber `json:"usedPercentage"`
	ResetsAt       *usageReset  `json:"resets_at"`
	ResetAt        *usageReset  `json:"reset_at"`
	ResetAtCC      *usageReset  `json:"resetAt"`
	Status         *string      `json:"status"`
}

type usageLimit struct {
	Kind     *string      `json:"kind"`
	Group    *string      `json:"group"`
	Percent  *usageNumber `json:"percent"`
	ResetsAt *usageReset  `json:"resets_at"`
	Status   *string      `json:"status"`
	Scope    *struct {
		Model *struct {
			DisplayName *string `json:"display_name"`
		} `json:"model"`
	} `json:"scope"`
}

type claudeUsagePayload struct {
	FiveHour       *usageBucket  `json:"five_hour"`
	SevenDay       *usageBucket  `json:"seven_day"`
	SevenDayFable  *usageBucket  `json:"seven_day_fable"`
	SevenDaySonnet *usageBucket  `json:"seven_day_sonnet"`
	SevenDayOpus   *usageBucket  `json:"seven_day_opus"`
	SevenDayHaiku  *usageBucket  `json:"seven_day_haiku"`
	Limits         *[]usageLimit `json:"limits"`
}

func numOf(ns ...*usageNumber) *float64 {
	for _, n := range ns {
		if n != nil && n.v != nil {
			return n.v
		}
	}
	return nil
}

func resetOf(rs ...*usageReset) *int64 {
	for _, r := range rs {
		if r != nil && r.v != nil {
			return r.v
		}
	}
	return nil
}

func normalizeBucket(util *float64, reset *int64, status *string, nowMS int64) *protocol.PoolFamilyQuota {
	var pct *float64
	if util != nil {
		pct = f64(*util / 100)
	}
	if pct == nil && reset == nil && status == nil {
		return nil
	}
	q := &protocol.PoolFamilyQuota{Utilization: pct, ResetAt: reset, ObservedAt: nowMS, Source: protocol.PoolQuotaSourceUsage}
	switch {
	case status != nil:
		q.Status = *status
	case pct != nil && *pct >= 1:
		q.Status = "rejected"
	case pct != nil:
		q.Status = "allowed"
	}
	return q
}

func (b *usageBucket) normalize(nowMS int64) *protocol.PoolFamilyQuota {
	if b == nil {
		return nil
	}
	return normalizeBucket(numOf(b.UsedPercentage, b.Utilization, b.UsedPercentCC), resetOf(b.ResetsAt, b.ResetAt, b.ResetAtCC), b.Status, nowMS)
}

func utilOrMinus(q *protocol.PoolFamilyQuota) float64 {
	if q == nil || q.Utilization == nil {
		return -1
	}
	return *q.Utilization
}

// QuotaFromClaudeUsage folds the OAuth usage endpoint payload into prev. It
// returns false when the payload carries no usage at all.
func QuotaFromClaudeUsage(prev protocol.PoolQuota, payload []byte, nowMS int64) (protocol.PoolQuota, bool) {
	var p claudeUsagePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return prev, false
	}
	if p.FiveHour == nil && p.SevenDay == nil && p.SevenDayFable == nil && p.SevenDaySonnet == nil &&
		p.SevenDayOpus == nil && p.SevenDayHaiku == nil && p.Limits == nil {
		return prev, false
	}
	q := prev
	if p.Limits != nil {
		q.FamilyWeekly = protocol.PoolFamilyWeekly{}
		for _, l := range *p.Limits {
			weeklyScoped := l.Kind != nil && *l.Kind == "weekly_scoped"
			var display *string
			if l.Scope != nil && l.Scope.Model != nil {
				display = l.Scope.Model.DisplayName
			}
			if !weeklyScoped && !(l.Group != nil && *l.Group == "weekly" && display != nil) {
				continue
			}
			if display == nil {
				continue
			}
			fam := ModelFamily(*display)
			cand := normalizeBucket(numOf(l.Percent), resetOf(l.ResetsAt), l.Status, nowMS)
			if cur := q.FamilyWeekly.Get(fam); cand != nil && (cur == nil || utilOrMinus(cand) > utilOrMinus(cur)) {
				q.FamilyWeekly.Set(fam, cand)
			}
		}
	}
	for fam, b := range map[protocol.PoolModelFamily]*usageBucket{
		protocol.PoolFamilyFable: p.SevenDayFable, protocol.PoolFamilySonnet: p.SevenDaySonnet,
		protocol.PoolFamilyOpus: p.SevenDayOpus, protocol.PoolFamilyHaiku: p.SevenDayHaiku,
	} {
		if n := b.normalize(nowMS); n != nil {
			q.FamilyWeekly.Set(fam, n)
		}
	}
	if five := p.FiveHour.normalize(nowMS); five != nil {
		q.FiveHourUtilization = firstNonNil(five.Utilization, prev.FiveHourUtilization)
		q.FiveHourResetAt = orI64(five.ResetAt, prev.FiveHourResetAt)
		q.FiveHourStatus = orStr(five.Status, prev.FiveHourStatus)
	}
	if seven := p.SevenDay.normalize(nowMS); seven != nil {
		q.SevenDayUtilization = firstNonNil(seven.Utilization, prev.SevenDayUtilization)
		q.SevenDayResetAt = orI64(seven.ResetAt, prev.SevenDayResetAt)
		q.SevenDayStatus = orStr(seven.Status, prev.SevenDayStatus)
	}
	q.ObservedAt = i64(nowMS)
	return q, true
}

func headerNumber(h http.Header, name string) *float64 {
	v, ok := headerValue(h, name)
	if !ok {
		return nil
	}
	return parseNumber(v)
}

func codexResetAt(h http.Header, prefix string, nowMS int64) *int64 {
	if raw := headerNumber(h, prefix+"-reset-at"); raw != nil && *raw > 0 {
		return i64(EpochMS(*raw))
	}
	if after := headerNumber(h, prefix+"-reset-after-seconds"); after != nil {
		return i64(nowMS + int64(math.Round(*after*1000)))
	}
	return nil
}

func previousWindow(q protocol.PoolQuota, slot protocol.PoolLimitWindowSlot) *protocol.PoolLimitWindow {
	for i := range q.LimitWindows {
		if q.LimitWindows[i].Slot == slot {
			w := q.LimitWindows[i]
			return &w
		}
	}
	return nil
}

// codexHasCredits reports whether credits pay for requests past the limits.
func codexHasCredits(h http.Header) bool {
	has, _ := headerValue(h, "x-codex-credits-has-credits")
	unlimited, _ := headerValue(h, "x-codex-credits-unlimited")
	return strings.EqualFold(has, "true") || strings.EqualFold(unlimited, "true")
}

func codexWindowFromHeaders(h http.Header, slot protocol.PoolLimitWindowSlot, prev *protocol.PoolLimitWindow, nowMS int64) (*protocol.PoolLimitWindow, bool) {
	prefix := "x-codex-" + string(slot)
	used := headerNumber(h, prefix+"-used-percent")
	reset := codexResetAt(h, prefix, nowMS)
	minutes := headerNumber(h, prefix+"-window-minutes")
	over, _ := headerValue(h, prefix+"-over-limit")
	overLimit := strings.EqualFold(over, "true")
	if used == nil && reset == nil && !overLimit {
		return prev, false
	}
	var util *float64
	switch {
	case used != nil:
		util = f64(math.Max(0, math.Min(1, *used/100)))
	case prev != nil:
		util = prev.Utilization
	}
	var winMin *int
	switch {
	case minutes != nil && *minutes > 0:
		winMin = intp(int(math.Round(*minutes)))
	case prev != nil:
		winMin = prev.WindowMinutes
	}
	next := reset
	if next == nil && prev != nil && prev.ResetAt != nil && *prev.ResetAt > nowMS {
		next = prev.ResetAt
	}
	if winMin == nil && next == nil && !overLimit && (util == nil || *util == 0) {
		return nil, prev != nil
	}
	w := &protocol.PoolLimitWindow{Slot: slot, WindowMinutes: winMin}
	w.Utilization = util
	w.ResetAt = next
	switch {
	case overLimit && !codexHasCredits(h):
		w.Status = "rejected"
	case util != nil:
		w.Status = "allowed"
	}
	w.ObservedAt = nowMS
	w.Source = protocol.PoolQuotaSourceHeader
	return w, true
}

func compactWindows(ws ...*protocol.PoolLimitWindow) []protocol.PoolLimitWindow {
	out := []protocol.PoolLimitWindow{}
	for _, w := range ws {
		if w != nil {
			out = append(out, *w)
		}
	}
	return out
}

func withoutClaudeSlots(q protocol.PoolQuota) protocol.PoolQuota {
	q.FiveHourUtilization, q.FiveHourResetAt, q.FiveHourStatus = nil, nil, ""
	q.SevenDayUtilization, q.SevenDayResetAt, q.SevenDayStatus = nil, nil, ""
	q.RepresentativeClaim = ""
	q.FamilyWeekly = protocol.PoolFamilyWeekly{}
	return q
}

// QuotaFromCodexHeaders folds x-codex-{primary,secondary}-* headers into prev.
// A full window alone is no refusal: credits may pay for more. refusal says
// whether the provider did refuse this request.
func QuotaFromCodexHeaders(prev protocol.PoolQuota, h http.Header, refusal quotaRefusal, nowMS int64) protocol.PoolQuota {
	primary, pChanged := codexWindowFromHeaders(h, protocol.PoolSlotPrimary, previousWindow(prev, protocol.PoolSlotPrimary), nowMS)
	secondary, sChanged := codexWindowFromHeaders(h, protocol.PoolSlotSecondary, previousWindow(prev, protocol.PoolSlotSecondary), nowMS)
	if !pChanged && !sChanged {
		if refusal.refused {
			prev.HeldUntil = i64(refusal.until)
		}
		return prev
	}
	q := withoutClaudeSlots(prev)
	q.LimitWindows = compactWindows(primary, secondary)
	if refusal.refused {
		rejectFullest(q.LimitWindows, refusal.until)
	}
	q.ObservedAt = i64(nowMS)
	q.HeldUntil = nil
	return q
}

// rejectFullest marks the full windows as refused. When Codex names no window
// and none is full, the fullest is the best guess. until is when a refused
// window without a known reset resets.
func rejectFullest(ws []protocol.PoolLimitWindow, until int64) {
	best, marked := -1, false
	for i := range ws {
		if u := ws[i].Utilization; u != nil {
			if *u >= 1 {
				ws[i].Status = "rejected"
			}
			if best < 0 || *u > *ws[best].Utilization {
				best = i
			}
		}
		marked = marked || ws[i].Status == "rejected"
	}
	if best >= 0 && !marked {
		ws[best].Status = "rejected"
	}
	for i := range ws {
		if ws[i].Status == "rejected" && ws[i].ResetAt == nil {
			ws[i].ResetAt = i64(until)
		}
	}
}

// codexQuotaRefusal reports whether a 429 came from an exhausted window rather
// than short-term pacing, and when the request may be sent again.
func codexQuotaRefusal(h http.Header, body []byte, nowMS int64) quotaRefusal {
	var p struct {
		Error struct {
			Type            string   `json:"type"`
			ResetsAt        *float64 `json:"resets_at"`
			ResetsInSeconds *float64 `json:"resets_in_seconds"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &p)
	r := quotaRefusal{until: nowMS + RetryAfterMS(h.Get("Retry-After"), nowMS)}
	switch {
	case p.Error.ResetsAt != nil:
		r.until = EpochMS(*p.Error.ResetsAt)
	case p.Error.ResetsInSeconds != nil:
		r.until = nowMS + int64(math.Round(*p.Error.ResetsInSeconds*1000))
	}
	r.refused = p.Error.Type == codexLimitErrorType || IsCodexQuotaRejection(h)
	return r
}

// IsCodexQuotaRejection reports whether a 429's usage headers show an
// exhausted window that credits don't cover.
func IsCodexQuotaRejection(h http.Header) bool {
	if codexHasCredits(h) {
		return false
	}
	for _, slot := range []string{"primary", "secondary"} {
		prefix := "x-codex-" + slot
		if used := headerNumber(h, prefix+"-used-percent"); used != nil && *used >= 100 {
			return true
		}
		if v, _ := headerValue(h, prefix+"-over-limit"); strings.EqualFold(v, "true") {
			return true
		}
	}
	return false
}

type codexUsageWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	ResetAt            *float64 `json:"reset_at"`
	ResetAfterSeconds  *float64 `json:"reset_after_seconds"`
	LimitWindowSeconds *float64 `json:"limit_window_seconds"`
}

type codexUsagePayload struct {
	PlanType json.RawMessage `json:"plan_type"`
	Credits  *struct {
		HasCredits bool `json:"has_credits"`
		Unlimited  bool `json:"unlimited"`
	} `json:"credits"`
	RateLimit *struct {
		Allowed   *bool             `json:"allowed"`
		Primary   *codexUsageWindow `json:"primary_window"`
		Secondary *codexUsageWindow `json:"secondary_window"`
	} `json:"rate_limit"`
}

// accepts reports whether the provider takes requests past a full window.
func (p codexUsagePayload) accepts() bool {
	if p.Credits != nil && (p.Credits.HasCredits || p.Credits.Unlimited) {
		return true
	}
	return p.RateLimit.Allowed != nil && *p.RateLimit.Allowed
}

func codexWindowFromUsage(slot protocol.PoolLimitWindowSlot, w *codexUsageWindow, accepts bool, nowMS int64) *protocol.PoolLimitWindow {
	if w == nil || w.UsedPercent == nil {
		return nil
	}
	util := math.Max(0, math.Min(1, *w.UsedPercent/100))
	out := &protocol.PoolLimitWindow{Slot: slot}
	if w.LimitWindowSeconds != nil {
		if m := int(math.Round(*w.LimitWindowSeconds / 60)); m > 0 {
			out.WindowMinutes = intp(m)
		}
	}
	out.Utilization = f64(util)
	switch {
	case w.ResetAt != nil:
		out.ResetAt = i64(EpochMS(*w.ResetAt))
	case w.ResetAfterSeconds != nil:
		out.ResetAt = i64(nowMS + int64(math.Round(*w.ResetAfterSeconds*1000)))
	}
	out.Status = "allowed"
	if util >= 1 && !accepts {
		out.Status = "rejected"
	}
	out.ObservedAt = nowMS
	out.Source = protocol.PoolQuotaSourceUsage
	return out
}

// QuotaFromCodexUsage folds the wham/usage payload into prev. It returns the
// plan type when present and false when the payload has no rate limits.
func QuotaFromCodexUsage(prev protocol.PoolQuota, payload []byte, nowMS int64) (protocol.PoolQuota, string, bool) {
	var p codexUsagePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return prev, "", false
	}
	var plan string
	_ = json.Unmarshal(p.PlanType, &plan)
	plan = strings.TrimSpace(plan)
	if p.RateLimit == nil {
		return prev, plan, false
	}
	q := withoutClaudeSlots(prev)
	q.LimitWindows = compactWindows(
		codexWindowFromUsage(protocol.PoolSlotPrimary, p.RateLimit.Primary, p.accepts(), nowMS),
		codexWindowFromUsage(protocol.PoolSlotSecondary, p.RateLimit.Secondary, p.accepts(), nowMS),
	)
	q.ObservedAt = i64(nowMS)
	return q, plan, true
}

// refusedWindow reports whether the provider refuses requests in this window.
// Utilization only decides when the provider sent no status.
func refusedWindow(q protocol.PoolFamilyQuota, nowMS int64) bool {
	if q.ResetAt != nil && *q.ResetAt <= nowMS {
		return false
	}
	if q.Status != "" {
		return strings.EqualFold(q.Status, "rejected")
	}
	return q.Utilization != nil && *q.Utilization >= 1
}

// sharedQuota selects only the windows every model draws from.
const sharedQuota protocol.PoolModelFamily = ""

// quotaWindows lists the shared windows plus family's weekly window.
func quotaWindows(q protocol.PoolQuota, family protocol.PoolModelFamily) []protocol.PoolFamilyQuota {
	out := []protocol.PoolFamilyQuota{
		{Utilization: q.FiveHourUtilization, Status: q.FiveHourStatus, ResetAt: q.FiveHourResetAt},
		{Utilization: q.SevenDayUtilization, Status: q.SevenDayStatus, ResetAt: q.SevenDayResetAt},
	}
	for _, w := range q.LimitWindows {
		out = append(out, w.PoolFamilyQuota)
	}
	if fq := q.FamilyWeekly.Get(family); fq != nil {
		out = append(out, *fq)
	}
	return out
}

// IsQuotaExhausted reports whether the provider refuses family.
func IsQuotaExhausted(q protocol.PoolQuota, family protocol.PoolModelFamily, nowMS int64) bool {
	return slices.ContainsFunc(quotaWindows(q, family), func(w protocol.PoolFamilyQuota) bool { return refusedWindow(w, nowMS) })
}

// usesCredits reports whether a Codex window is full, so that further requests
// spend credits.
func usesCredits(q protocol.PoolQuota, nowMS int64) bool {
	return slices.ContainsFunc(q.LimitWindows, func(w protocol.PoolLimitWindow) bool {
		return w.Utilization != nil && *w.Utilization >= 1 && (w.ResetAt == nil || *w.ResetAt > nowMS)
	})
}

// IsPastThreshold reports whether other accounts should be preferred over
// this one for family. The provider may still accept it.
func IsPastThreshold(q protocol.PoolQuota, family protocol.PoolModelFamily, threshold float64, nowMS int64) bool {
	return slices.ContainsFunc(quotaWindows(q, family), func(w protocol.PoolFamilyQuota) bool {
		return refusedWindow(w, nowMS) || (w.Utilization != nil && *w.Utilization >= threshold && (w.ResetAt == nil || *w.ResetAt > nowMS))
	})
}

// BlockingResetAt returns when the last refused window resets, or nil when
// none is refused or one has no known reset.
func BlockingResetAt(q protocol.PoolQuota, family protocol.PoolModelFamily, nowMS int64) *int64 {
	var latest *int64
	for _, w := range quotaWindows(q, family) {
		if !refusedWindow(w, nowMS) {
			continue
		}
		if w.ResetAt == nil {
			return nil
		}
		if latest == nil || *w.ResetAt > *latest {
			latest = i64(*w.ResetAt)
		}
	}
	return latest
}

// GoverningWeeklyResetAt returns the weekly reset that weekly-reset routing
// ranks by: the family window, then the shared 7-day window, then a Codex
// window that spans a week.
func GoverningWeeklyResetAt(q protocol.PoolQuota, family protocol.PoolModelFamily) *int64 {
	if fq := q.FamilyWeekly.Get(family); fq != nil && fq.ResetAt != nil {
		return fq.ResetAt
	}
	if q.SevenDayResetAt != nil {
		return q.SevenDayResetAt
	}
	for _, w := range q.LimitWindows {
		if w.WindowMinutes != nil && *w.WindowMinutes == weeklyWindowMin {
			return w.ResetAt
		}
	}
	return nil
}

// EffectiveUtilization returns the highest utilization across every unexpired
// window that family draws from, or 0 when none is known.
func EffectiveUtilization(q protocol.PoolQuota, family protocol.PoolModelFamily, nowMS int64) float64 {
	highest := 0.0
	include := func(util *float64, resetAt *int64) {
		if util != nil && (resetAt == nil || *resetAt > nowMS) {
			highest = max(highest, *util)
		}
	}
	include(q.FiveHourUtilization, q.FiveHourResetAt)
	include(q.SevenDayUtilization, q.SevenDayResetAt)
	if fq := q.FamilyWeekly.Get(family); fq != nil {
		include(fq.Utilization, fq.ResetAt)
	}
	for _, w := range q.LimitWindows {
		include(w.Utilization, w.ResetAt)
	}
	return highest
}

// AccountStatus derives the router's view of one account.
func AccountStatus(a protocol.PoolAccount, q protocol.PoolQuota, nowMS int64) protocol.PoolAccountStatus {
	switch {
	case !a.Enabled:
		return protocol.PoolStatusDisabled
	case q.Error != "":
		return protocol.PoolStatusError
	case q.HeldUntil != nil && *q.HeldUntil > nowMS:
		return protocol.PoolStatusHeld
	case IsQuotaExhausted(q, sharedQuota, nowMS):
		return protocol.PoolStatusExhausted
	}
	return protocol.PoolStatusReady
}
