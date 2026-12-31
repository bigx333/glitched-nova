package protocol

import (
	"errors"
	"fmt"
	"net/url"
)

// PoolProvider names the upstream a pooled account authenticates against.
type PoolProvider string

const (
	PoolProviderClaude PoolProvider = "claude"
	PoolProviderCodex  PoolProvider = "codex"
)

func (p PoolProvider) Valid() bool {
	return p == PoolProviderClaude || p == PoolProviderCodex
}

// PoolAccountKind is how a pooled account authenticates.
type PoolAccountKind string

const (
	PoolAccountKindOAuth  PoolAccountKind = "oauth"
	PoolAccountKindAPIKey PoolAccountKind = "api-key"
)

func (k PoolAccountKind) Valid() bool {
	return k == PoolAccountKindOAuth || k == PoolAccountKindAPIKey
}

// PoolRoutingMode picks how the router orders ready accounts.
// Sequential follows priority; weekly-reset prefers the account whose weekly
// window resets soonest so expiring quota is spent first; load-balance spreads
// new conversations by active load and remaining quota.
type PoolRoutingMode string

const (
	PoolRoutingSequential  PoolRoutingMode = "sequential"
	PoolRoutingWeeklyReset PoolRoutingMode = "weekly-reset"
	PoolRoutingLoadBalance PoolRoutingMode = "load-balance"
)

func (m PoolRoutingMode) Valid() bool {
	return m == PoolRoutingSequential || m == PoolRoutingWeeklyReset || m == PoolRoutingLoadBalance
}

// PoolParentMode decides whether a paired child daemon proxies through its
// parent's pool or keeps an isolated pool of its own.
type PoolParentMode string

const (
	PoolParentProxy   PoolParentMode = "proxy"
	PoolParentIsolate PoolParentMode = "isolate"
)

func (m PoolParentMode) Valid() bool {
	return m == PoolParentProxy || m == PoolParentIsolate
}

// PoolAccountStatus is the router's derived view of one account.
type PoolAccountStatus string

const (
	PoolStatusDisabled  PoolAccountStatus = "disabled"
	PoolStatusReady     PoolAccountStatus = "ready"
	PoolStatusHeld      PoolAccountStatus = "held"
	PoolStatusExhausted PoolAccountStatus = "exhausted"
	PoolStatusError     PoolAccountStatus = "error"
)

func (s PoolAccountStatus) Valid() bool {
	switch s {
	case PoolStatusDisabled, PoolStatusReady, PoolStatusHeld, PoolStatusExhausted, PoolStatusError:
		return true
	}
	return false
}

// PoolModelFamily groups models that share a per-family weekly quota.
type PoolModelFamily string

const (
	PoolFamilyFable  PoolModelFamily = "fable"
	PoolFamilySonnet PoolModelFamily = "sonnet"
	PoolFamilyOpus   PoolModelFamily = "opus"
	PoolFamilyHaiku  PoolModelFamily = "haiku"
	PoolFamilyOther  PoolModelFamily = "other"
)

// AllPoolModelFamilies lists every family in display order.
func AllPoolModelFamilies() []PoolModelFamily {
	return []PoolModelFamily{PoolFamilyFable, PoolFamilySonnet, PoolFamilyOpus, PoolFamilyHaiku, PoolFamilyOther}
}

func (f PoolModelFamily) Valid() bool {
	switch f {
	case PoolFamilyFable, PoolFamilySonnet, PoolFamilyOpus, PoolFamilyHaiku, PoolFamilyOther:
		return true
	}
	return false
}

// PoolLimitWindowSlot names Codex's primary or secondary usage window.
type PoolLimitWindowSlot string

const (
	PoolSlotPrimary   PoolLimitWindowSlot = "primary"
	PoolSlotSecondary PoolLimitWindowSlot = "secondary"
)

func (s PoolLimitWindowSlot) Valid() bool {
	return s == PoolSlotPrimary || s == PoolSlotSecondary
}

// PoolQuotaSource records where a quota observation came from.
type PoolQuotaSource string

const (
	PoolQuotaSourceHeader PoolQuotaSource = "header"
	PoolQuotaSourceUsage  PoolQuotaSource = "usage"
)

func (s PoolQuotaSource) Valid() bool {
	return s == PoolQuotaSourceHeader || s == PoolQuotaSourceUsage
}

// PoolFamilyQuota is one observed usage window. A nil Utilization means
// unknown, never 0%.
type PoolFamilyQuota struct {
	Utilization *float64        `json:"utilization,omitempty"`
	ResetAt     *int64          `json:"resetAt,omitempty"`
	Status      string          `json:"status,omitempty"`
	ObservedAt  int64           `json:"observedAt"`
	Source      PoolQuotaSource `json:"source"`
}

// PoolFamilyWeekly holds the weekly quota per model family. Every key is
// always serialized so a missing family reads as null, not absent.
type PoolFamilyWeekly struct {
	Fable  *PoolFamilyQuota `json:"fable"`
	Sonnet *PoolFamilyQuota `json:"sonnet"`
	Opus   *PoolFamilyQuota `json:"opus"`
	Haiku  *PoolFamilyQuota `json:"haiku"`
	Other  *PoolFamilyQuota `json:"other"`
}

func (w *PoolFamilyWeekly) slot(f PoolModelFamily) **PoolFamilyQuota {
	switch f {
	case PoolFamilyFable:
		return &w.Fable
	case PoolFamilySonnet:
		return &w.Sonnet
	case PoolFamilyOpus:
		return &w.Opus
	case PoolFamilyHaiku:
		return &w.Haiku
	case PoolFamilyOther:
		return &w.Other
	}
	return nil
}

// Get returns the quota for f, or nil when unknown or unobserved.
func (w PoolFamilyWeekly) Get(f PoolModelFamily) *PoolFamilyQuota {
	if p := w.slot(f); p != nil {
		return *p
	}
	return nil
}

// Set stores q for f. An unknown family is ignored.
func (w *PoolFamilyWeekly) Set(f PoolModelFamily, q *PoolFamilyQuota) {
	if p := w.slot(f); p != nil {
		*p = q
	}
}

// PoolLimitWindow is one Codex usage window.
type PoolLimitWindow struct {
	Slot          PoolLimitWindowSlot `json:"slot"`
	WindowMinutes *int                `json:"windowMinutes,omitempty"`
	PoolFamilyQuota
}

// PoolConfig is the pool-wide configuration.
type PoolConfig struct {
	AnthropicUpstreamBaseURL string          `json:"anthropicUpstreamBaseUrl"`
	CodexUpstreamBaseURL     string          `json:"codexUpstreamBaseUrl"`
	SwitchThreshold          float64         `json:"switchThreshold"`
	RoutingMode              PoolRoutingMode `json:"routingMode"`
	ParentMode               PoolParentMode  `json:"parentMode"`
}

// DefaultPoolConfig returns the configuration used when none is stored.
func DefaultPoolConfig() PoolConfig {
	return PoolConfig{
		AnthropicUpstreamBaseURL: "https://api.anthropic.com",
		CodexUpstreamBaseURL:     "https://chatgpt.com/backend-api/codex",
		SwitchThreshold:          0.98,
		RoutingMode:              PoolRoutingSequential,
		ParentMode:               PoolParentProxy,
	}
}

// Validate reports the first field that breaks the config's invariants.
func (c PoolConfig) Validate() error {
	if err := validateHTTPURL(c.AnthropicUpstreamBaseURL); err != nil {
		return fmt.Errorf("anthropicUpstreamBaseUrl: %w", err)
	}
	if err := validateHTTPURL(c.CodexUpstreamBaseURL); err != nil {
		return fmt.Errorf("codexUpstreamBaseUrl: %w", err)
	}
	if !(c.SwitchThreshold > 0 && c.SwitchThreshold <= 1) {
		return fmt.Errorf("switchThreshold: must be greater than 0 and at most 1, got %v", c.SwitchThreshold)
	}
	if !c.RoutingMode.Valid() {
		return fmt.Errorf("routingMode: unknown mode %q", c.RoutingMode)
	}
	if !c.ParentMode.Valid() {
		return fmt.Errorf("parentMode: unknown mode %q", c.ParentMode)
	}
	return nil
}

// Apply returns c with every set field of u copied over it.
func (c PoolConfig) Apply(u PoolConfigUpdate) PoolConfig {
	if u.AnthropicUpstreamBaseURL != nil {
		c.AnthropicUpstreamBaseURL = *u.AnthropicUpstreamBaseURL
	}
	if u.CodexUpstreamBaseURL != nil {
		c.CodexUpstreamBaseURL = *u.CodexUpstreamBaseURL
	}
	if u.SwitchThreshold != nil {
		c.SwitchThreshold = *u.SwitchThreshold
	}
	if u.RoutingMode != nil {
		c.RoutingMode = *u.RoutingMode
	}
	if u.ParentMode != nil {
		c.ParentMode = *u.ParentMode
	}
	return c
}

var errNotHTTPURL = errors.New("must be an HTTP or HTTPS URL")

func validateHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errNotHTTPURL
	}
	return nil
}

// PoolConfigUpdate is a partial PoolConfig; nil fields stay unchanged.
type PoolConfigUpdate struct {
	AnthropicUpstreamBaseURL *string          `json:"anthropicUpstreamBaseUrl,omitempty"`
	CodexUpstreamBaseURL     *string          `json:"codexUpstreamBaseUrl,omitempty"`
	SwitchThreshold          *float64         `json:"switchThreshold,omitempty"`
	RoutingMode              *PoolRoutingMode `json:"routingMode,omitempty"`
	ParentMode               *PoolParentMode  `json:"parentMode,omitempty"`
}

// PoolAvailability reports, per provider, whether pooled routing is on.
type PoolAvailability struct {
	Claude bool `json:"claude"`
	Codex  bool `json:"codex"`
}

// Serves reports whether provider is available.
func (a PoolAvailability) Serves(provider PoolProvider) bool {
	switch provider {
	case PoolProviderClaude:
		return a.Claude
	case PoolProviderCodex:
		return a.Codex
	}
	return false
}

// PoolParentStatus describes the parent pool a child daemon proxies to.
type PoolParentStatus struct {
	BaseURL      string           `json:"baseUrl"`
	Mode         PoolParentMode   `json:"mode"`
	Availability PoolAvailability `json:"availability"`
}

// PoolAccount is one pooled account. Secrets never travel in this struct.
type PoolAccount struct {
	ID               string          `json:"id"`
	Provider         PoolProvider    `json:"provider"`
	Kind             PoolAccountKind `json:"kind"`
	Label            string          `json:"label"`
	Email            string          `json:"email,omitempty"`
	AccountUUID      string          `json:"accountUuid,omitempty"`
	CodexAccountID   string          `json:"codexAccountId,omitempty"`
	SubscriptionType string          `json:"subscriptionType,omitempty"`
	RateLimitTier    string          `json:"rateLimitTier,omitempty"`
	Enabled          bool            `json:"enabled"`
	Priority         int             `json:"priority"`
	CreatedAt        int64           `json:"createdAt"`
	LastUsedAt       *int64          `json:"lastUsedAt,omitempty"`
	LastUsedHostID   string          `json:"lastUsedHostId,omitempty"`
}

// PoolQuotaState is the last observed quota for an account. It is shared by
// PoolQuota (stored) and PoolAccountSummary (served).
type PoolQuotaState struct {
	FiveHourUtilization *float64          `json:"fiveHourUtilization,omitempty"`
	FiveHourResetAt     *int64            `json:"fiveHourResetAt,omitempty"`
	FiveHourStatus      string            `json:"fiveHourStatus,omitempty"`
	SevenDayUtilization *float64          `json:"sevenDayUtilization,omitempty"`
	SevenDayResetAt     *int64            `json:"sevenDayResetAt,omitempty"`
	SevenDayStatus      string            `json:"sevenDayStatus,omitempty"`
	RepresentativeClaim string            `json:"representativeClaim,omitempty"`
	FamilyWeekly        PoolFamilyWeekly  `json:"familyWeekly"`
	LimitWindows        []PoolLimitWindow `json:"limitWindows"`
	ObservedAt          *int64            `json:"observedAt,omitempty"`
	HeldUntil           *int64            `json:"heldUntil,omitempty"`
	Error               string            `json:"error,omitempty"`
}

// PoolQuota is the stored quota row for one account.
type PoolQuota struct {
	AccountID string `json:"accountId"`
	PoolQuotaState
}

// PoolUsageFailure describes a failed usage refresh without changing routing.
type PoolUsageFailure struct {
	Reason string `json:"reason"`
	Since  int64  `json:"since"` // first consecutive failure, Unix milliseconds
}

// PoolAccountSummary is an account joined with its quota and live router state.
type PoolAccountSummary struct {
	PoolAccount
	LastUsedHostName string `json:"lastUsedHostName,omitempty"`
	PoolQuotaState
	UsageFailure *PoolUsageFailure `json:"usageFailure,omitempty"`
	InFlight     int               `json:"inFlight"`
	Status       PoolAccountStatus `json:"status"`
}

// PoolHubTokenSummary describes the token a host uses to reach this pool.
type PoolHubTokenSummary struct {
	HostID     string `json:"hostId"`
	HostName   string `json:"hostName,omitempty"`
	MintedAt   int64  `json:"mintedAt"`
	LastUsedAt *int64 `json:"lastUsedAt,omitempty"`
}

// PoolStatus is the pool.status result.
type PoolStatus struct {
	Route               string                `json:"route"`
	EnabledAccountCount int                   `json:"enabledAccountCount"`
	InFlight            int                   `json:"inFlight"`
	Accepting           bool                  `json:"accepting"`
	Hosts               []PoolHubTokenSummary `json:"hosts"`
	Accounts            []PoolAccountSummary  `json:"accounts"`
	Routing             PoolAvailability      `json:"routing"`
	Config              PoolConfig            `json:"config"`
	Parent              *PoolParentStatus     `json:"parent,omitempty"`
}

type PoolAccountListResult struct {
	Accounts []PoolAccountSummary `json:"accounts"`
}

// PoolAccountSourceKind is where pool.account.add takes credentials from.
type PoolAccountSourceKind string

const (
	PoolAccountSourceAPIKey PoolAccountSourceKind = "api-key"
)

func (k PoolAccountSourceKind) Valid() bool {
	return k == PoolAccountSourceAPIKey
}

type PoolAccountAddParams struct {
	Provider   PoolProvider          `json:"provider"`
	SourceKind PoolAccountSourceKind `json:"sourceKind"`
	// APIKey is required when SourceKind is api-key and ignored otherwise.
	APIKey   string `json:"apiKey,omitempty"`
	Label    string `json:"label,omitempty"`
	Priority *int   `json:"priority,omitempty"`
}

type PoolAccountAddResult struct {
	Account PoolAccountSummary `json:"account"`
}

type PoolAccountIDParams struct {
	ID string `json:"id"`
}

type PoolAccountRemoveResult struct {
	Removed bool `json:"removed"`
}

type PoolAccountSetPriorityParams struct {
	AccountID string `json:"accountId"`
	Priority  int    `json:"priority"`
}

type PoolAccountReorderParams struct {
	Provider   PoolProvider `json:"provider"`
	AccountIDs []string     `json:"accountIds"`
}

// PoolAccountRefreshParams is the pool.account.refreshUsage input; the result
// is a PoolAccountSummary.
type PoolAccountRefreshParams struct {
	ID string `json:"id"`
}

// PoolRoutingSetParams is the pool.routing.set input; the result is a
// PoolAvailability.
type PoolRoutingSetParams struct {
	Provider PoolProvider `json:"provider"`
	Enabled  bool         `json:"enabled"`
}

type PoolBypassSetParams struct {
	ThreadID string `json:"threadId"`
	Bypassed bool   `json:"bypassed"`
}

type PoolBypassGetParams struct {
	ThreadID string `json:"threadId"`
}

type PoolBypassStatus struct {
	ThreadID string `json:"threadId"`
	Bypassed bool   `json:"bypassed"`
}

// PoolTokenRotateParams is the pool.token.rotate input; the result is a
// PoolHubTokenSummary.
type PoolTokenRotateParams struct {
	HostID string `json:"hostId"`
}

type PoolClaudeLoginStartResult struct {
	SessionID    string `json:"sessionId"`
	AuthorizeURL string `json:"authorizeUrl"`
}

// PoolClaudeLoginCompleteParams is the pool.login.claudeComplete input; the
// result is a PoolAccountSummary.
type PoolClaudeLoginCompleteParams struct {
	SessionID string `json:"sessionId"`
	Pasted    string `json:"pasted"`
}

type PoolCodexLoginStartResult struct {
	SessionID       string `json:"sessionId"`
	VerificationURI string `json:"verificationUri"`
	UserCode        string `json:"userCode"`
	ExpiresAt       int64  `json:"expiresAt"`
	IntervalMS      int64  `json:"intervalMs"`
}

type PoolCodexLoginPollParams struct {
	SessionID string `json:"sessionId"`
}

// PoolLoginPollStatus is the state of a Codex device-code login.
type PoolLoginPollStatus string

const (
	PoolLoginPending  PoolLoginPollStatus = "pending"
	PoolLoginComplete PoolLoginPollStatus = "complete"
	PoolLoginError    PoolLoginPollStatus = "error"
)

func (s PoolLoginPollStatus) Valid() bool {
	return s == PoolLoginPending || s == PoolLoginComplete || s == PoolLoginError
}

// PoolCodexLoginPollResult carries Account when Status is complete and
// Message when Status is error.
type PoolCodexLoginPollResult struct {
	Status  PoolLoginPollStatus `json:"status"`
	Account *PoolAccountSummary `json:"account,omitempty"`
	Message string              `json:"message,omitempty"`
}

type PoolCodexLoginCancelParams struct {
	SessionID string `json:"sessionId"`
}

type PoolCodexLoginCancelResult struct {
	Cancelled bool `json:"cancelled"`
}
