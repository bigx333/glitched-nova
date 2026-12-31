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

	// client overrides the hub's upstream client; relayed parents set it.
	client *http.Client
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

// ParentAvailability caches the parent's /availability answer for ttlMS
// (30s by default).
type ParentAvailability struct {
	parent ParentPool
	client *http.Client
	now    func() int64
	ttlMS  int64
	// keepOnError keeps the last answer when the parent cannot be reached.
	keepOnError bool

	mu        sync.Mutex
	value     protocol.PoolAvailability
	expiresAt int64
	loaded    bool
}

// NewParentAvailability returns a cache for parent.
func NewParentAvailability(parent ParentPool, client *http.Client, now func() int64) *ParentAvailability {
	return &ParentAvailability{parent: parent, client: client, now: now, ttlMS: parentAvailTTLMS}
}

// Last returns the cached availability without contacting the parent.
func (p *ParentAvailability) Last() protocol.PoolAvailability {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.value
}

// Expire makes the next Get ask the parent again.
func (p *ParentAvailability) Expire() {
	p.mu.Lock()
	p.loaded = false
	p.mu.Unlock()
}

// Get returns the cached availability, refreshing it once the TTL passes.
// An unreachable parent reads as unavailable unless keepOnError is set.
func (p *ParentAvailability) Get(ctx context.Context) protocol.PoolAvailability {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loaded && p.expiresAt > p.now() {
		return p.value
	}
	next, ok := p.load(ctx)
	// A canceled caller tells us nothing about the parent. Leave the
	// cache expired so the next request checks again.
	if ctx.Err() != nil {
		return p.value
	}
	if ok || !p.keepOnError {
		p.value = next
	}
	p.expiresAt = p.now() + p.ttlMS
	p.loaded = true
	return p.value
}

func (p *ParentAvailability) load(ctx context.Context) (protocol.PoolAvailability, bool) {
	raw, _, err := getJSON(ctx, p.client, p.parent.BaseURL+availabilityPath, http.Header{http.CanonicalHeaderKey(HubTokenHeader): {p.parent.Token}}, parentAvailTimout)
	var out protocol.PoolAvailability
	if err != nil || raw == nil || json.Unmarshal(raw, &out) != nil {
		return protocol.PoolAvailability{}, false
	}
	return out, true
}
