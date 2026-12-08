package accountpool

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// A Nova daemon started inside a pooled session (a nested daemon) finds its
// parent's hub through these variables and can proxy through it.
const (
	ParentURLEnv      = "NOVA_ACCOUNT_POOL_PARENT_URL"
	ParentTokenEnv    = "NOVA_ACCOUNT_POOL_PARENT_TOKEN"
	HubTokenHeader    = "x-nova-account-pool-token"
	availabilityPath  = "/availability"
	parentAvailTTLMS  = int64(30 * 1000)
	parentAvailTimout = 2 * time.Second
)

// ParentPool is the parent hub a nested daemon may proxy to.
type ParentPool struct {
	BaseURL string
	Token   string
}

// ReadParentPool parses the parent markers, or returns nil when they are
// missing or malformed.
func ReadParentPool(getenv func(string) string) *ParentPool {
	raw, token := strings.TrimSpace(getenv(ParentURLEnv)), strings.TrimSpace(getenv(ParentTokenEnv))
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || !hubTokenPattern.MatchString(token) {
		return nil
	}
	return &ParentPool{BaseURL: strings.TrimRight(raw, "/"), Token: token}
}

var parentDroppedHeaders = map[string]bool{
	"authorization": true, "x-api-key": true, HubTokenHeader: true, "host": true, "content-length": true, "connection": true,
}

// ParentRequestHeaders strips the child's credentials and presents the
// parent token instead.
func ParentRequestHeaders(inbound http.Header, token string) http.Header {
	out := http.Header{}
	for name, vals := range inbound {
		if parentDroppedHeaders[strings.ToLower(name)] {
			continue
		}
		out[name] = append([]string(nil), vals...)
	}
	out.Set(HubTokenHeader, token)
	return out
}

// ParentAvailability caches the parent's /availability answer for 30s.
type ParentAvailability struct {
	parent ParentPool
	client *http.Client
	now    func() int64

	mu        sync.Mutex
	value     protocol.PoolAvailability
	expiresAt int64
	loaded    bool
}

// NewParentAvailability returns a cache for parent.
func NewParentAvailability(parent ParentPool, client *http.Client, now func() int64) *ParentAvailability {
	return &ParentAvailability{parent: parent, client: client, now: now}
}

// Get returns the cached availability, refreshing it once the TTL passes.
// An unreachable parent reads as unavailable.
func (p *ParentAvailability) Get(ctx context.Context) protocol.PoolAvailability {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loaded && p.expiresAt > p.now() {
		return p.value
	}
	p.value = p.load(ctx)
	p.expiresAt = p.now() + parentAvailTTLMS
	p.loaded = true
	return p.value
}

func (p *ParentAvailability) load(ctx context.Context) protocol.PoolAvailability {
	raw, _, err := getJSON(ctx, p.client, p.parent.BaseURL+availabilityPath, http.Header{http.CanonicalHeaderKey(HubTokenHeader): {p.parent.Token}}, parentAvailTimout)
	var out protocol.PoolAvailability
	if err != nil || raw == nil || json.Unmarshal(raw, &out) != nil {
		return protocol.PoolAvailability{}
	}
	return out
}
