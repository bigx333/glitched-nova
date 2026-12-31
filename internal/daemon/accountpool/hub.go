package accountpool

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	usageRefreshIntervalMS   = int64(5 * 60 * 1000)
	exhaustedUsageIntervalMS = int64(30 * 1000)
	maxInlineHoldMS          = int64(20 * 1000)
	maxRefreshBackoffMS      = int64(60 * 1000)
	maxRefreshBackoffs       = 1024
	maxFailureDetailBytes    = 1024
	failureDisposalTimeout   = 250 * time.Millisecond
	maxPeekBytes             = 16 << 10
	peekTimeout              = 5 * time.Second
	affinityIdleTTLMS        = int64(65 * 60 * 1000) // outlives the 1h prompt cache
	defaultMaxAffinity       = 4096
	maxRequestBodyBytes      = 256 << 20
	outageInitialDelayMS     = int64(2 * 1000)
	outageMaxDelayMS         = int64(8 * 1000)
	parentInFlightKey        = "parent"
)

var droppedResponseHeaders = map[string]bool{
	"content-encoding": true, "content-length": true, "connection": true, "keep-alive": true,
	"proxy-authenticate": true, "proxy-authorization": true, "te": true, "trailer": true,
	"transfer-encoding": true, "upgrade": true,
}

var retryableStatus = map[int]bool{401: true, 403: true, 408: true, 500: true, 502: true, 503: true, 504: true, 529: true}

type affinityBinding struct {
	key        string
	accountID  string
	lastUsedAt int64
	confirmed  bool
}

type activeAccount struct{ accountID string }

type pacingFlight struct {
	heldUntil int64
	done      chan struct{}
}

type secretUse struct {
	rejected    bool
	accessToken string
}

type flightKind int

const (
	flightRefresh flightKind = iota
	flightRejectionCheck
)

type secretFlight struct {
	kind   flightKind
	use    secretUse
	done   chan struct{}
	secret AccountSecret
	err    error
}

type refreshBackoff struct {
	rejected    bool
	accessToken string
	retryAt     int64
	delayMS     int64
	err         error
}

// refreshRejection remembers a refresh token the provider rejected, so the hub
// never sends it again.
type refreshRejection struct {
	refreshToken string
	err          error
}

// providerOutage delays requests to a provider that cannot be reached.
type providerOutage struct {
	retryAt int64
	delayMS int64
}

type routingAttempt struct {
	binding  *affinityBinding
	active   *activeAccount
	pinnedID string
}

type candidate struct {
	account protocol.PoolAccount
	quota   protocol.PoolQuota
}

type selection struct {
	candidate
	keepAffinity bool
	accept       func()
}

type failure struct {
	status  int
	message string
	header  http.Header
	// resetAt is when the pool can serve again, set when that is too long to
	// keep a CLI waiting; window is the limit in the way, if known, and
	// account the one it belongs to.
	resetAt int64
	window  *protocol.PoolLimitWindow
	account protocol.PoolAccount
}

type upstreamCall struct {
	resp    *http.Response
	cancel  context.CancelFunc
	release func()
}

// Hub forwards pooled requests and owns every piece of live router state.
// SQLite holds the durable copy of quotas, bindings, and cursors.
type Hub struct {
	store        *store.Store
	secrets      *SecretStore
	adapters     map[protocol.PoolProvider]providerAdapter
	client       *http.Client
	now          func() int64
	drainTimeout time.Duration
	maxAffinity  int
	parentRoute  func(context.Context, protocol.PoolProvider) (*ParentPool, bool)
	onServed     func(providerID, sessionID string, shared bool)
	onChange     func()
	onUsage      func() // runs after an account's usage may have changed

	quotaMu   sync.Mutex
	secretMu  sync.Mutex
	persistMu sync.Mutex

	mu               sync.Mutex
	accepting        bool
	stopCtx          context.Context
	stopCancel       context.CancelFunc
	inFlight         map[string]int
	upstreams        map[*upstreamCall]struct{}
	drainWaiters     []chan struct{}
	flights          map[string]*secretFlight
	backoffs         map[string]*refreshBackoff
	rejections       map[string]refreshRejection
	outages          map[protocol.PoolProvider]providerOutage
	pacing           map[string]*pacingFlight
	affinity         map[string]*list.Element
	affinityOrder    *list.List
	active           map[protocol.PoolProvider]*activeAccount
	usageRefreshes   map[string]chan struct{}
	lastUsageRefresh map[string]int64
	pickSeq          uint64
	lastPicked       map[string]uint64
	// served maps a provider and conversation to the key of the account that
	// last answered it.
	served map[string]string
	// organizations has the Claude organization of accounts, once seen.
	organizations map[string]string
	// usageProblems says why the last usage check of an account failed.
	usageProblems map[string]usageProblem
}

func newHub(st *store.Store, secrets *SecretStore, adapters map[protocol.PoolProvider]providerAdapter, client *http.Client, now func() int64) *Hub {
	stopCtx, stopCancel := context.WithCancel(context.Background())
	stopCancel()
	return &Hub{
		store: st, secrets: secrets, adapters: adapters, client: client, now: now,
		drainTimeout: 60 * time.Second, maxAffinity: defaultMaxAffinity,
		parentRoute: func(context.Context, protocol.PoolProvider) (*ParentPool, bool) { return nil, false },
		onChange:    func() {},
		onUsage:     func() {},
		stopCtx:     stopCtx, stopCancel: stopCancel,
		inFlight: map[string]int{}, upstreams: map[*upstreamCall]struct{}{},
		flights: map[string]*secretFlight{}, backoffs: map[string]*refreshBackoff{},
		rejections: map[string]refreshRejection{}, outages: map[protocol.PoolProvider]providerOutage{},
		pacing: map[string]*pacingFlight{}, affinity: map[string]*list.Element{}, affinityOrder: list.New(),
		active: map[protocol.PoolProvider]*activeAccount{}, usageRefreshes: map[string]chan struct{}{},
		lastUsageRefresh: map[string]int64{}, lastPicked: map[string]uint64{}, served: map[string]string{},
		organizations: map[string]string{}, usageProblems: map[string]usageProblem{},
	}
}

func (h *Hub) start(ctx context.Context) error {
	bindings, err := h.store.LoadPoolAffinityBindings(ctx, h.now()-affinityIdleTTLMS, h.maxAffinity)
	if err != nil {
		return err
	}
	active, err := h.store.LoadPoolActiveAccounts(ctx)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.affinity = map[string]*list.Element{}
	h.affinityOrder = list.New()
	for _, b := range bindings {
		h.affinity[b.Key] = h.affinityOrder.PushBack(&affinityBinding{key: b.Key, accountID: b.AccountID, lastUsedAt: b.LastUsedAt, confirmed: true})
	}
	h.active = map[protocol.PoolProvider]*activeAccount{}
	for p, id := range active {
		h.active[p] = &activeAccount{accountID: id}
	}
	h.pacing = map[string]*pacingFlight{}
	h.stopCtx, h.stopCancel = context.WithCancel(context.Background())
	h.accepting = true
	return nil
}

func (h *Hub) stop(ctx context.Context) {
	h.mu.Lock()
	h.accepting = false
	h.stopCancel()
	if h.inFlightTotalLocked() == 0 {
		h.mu.Unlock()
		return
	}
	waiter := make(chan struct{})
	h.drainWaiters = append(h.drainWaiters, waiter)
	h.mu.Unlock()
	timer := time.NewTimer(h.drainTimeout)
	defer timer.Stop()
	select {
	case <-waiter:
		return
	case <-timer.C:
	case <-ctx.Done():
	}
	h.mu.Lock()
	for up := range h.upstreams {
		up.cancel()
	}
	h.mu.Unlock()
}

func (h *Hub) inFlightTotalLocked() int {
	total := 0
	for _, n := range h.inFlight {
		total += n
	}
	return total
}

func (h *Hub) acquire(key string, cancel context.CancelFunc) *upstreamCall {
	up := &upstreamCall{cancel: cancel}
	h.mu.Lock()
	h.inFlight[key]++
	h.upstreams[up] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	up.release = func() {
		once.Do(func() {
			cancel()
			h.mu.Lock()
			defer h.mu.Unlock()
			delete(h.upstreams, up)
			if h.inFlight[key]--; h.inFlight[key] <= 0 {
				delete(h.inFlight, key)
			}
			if h.inFlightTotalLocked() == 0 {
				for _, w := range h.drainWaiters {
					close(w)
				}
				h.drainWaiters = nil
			}
		})
	}
	return up
}

func (h *Hub) accountActivity(accountID string) (int, *protocol.PoolUsageFailure) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var failure *protocol.PoolUsageFailure
	if p := h.usageProblems[accountID]; p.text != "" {
		failure = &protocol.PoolUsageFailure{Reason: p.text, Since: p.since}
	}
	return h.inFlight[accountID], failure
}

func (h *Hub) inFlightTotal() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inFlightTotalLocked()
}

func (h *Hub) isAccepting() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accepting
}

func (h *Hub) quota(ctx context.Context, id string) protocol.PoolQuota {
	q, err := h.store.GetPoolQuota(ctx, id)
	if err != nil {
		return protocol.PoolQuota{AccountID: id, PoolQuotaState: protocol.PoolQuotaState{LimitWindows: []protocol.PoolLimitWindow{}}}
	}
	return q
}

func (h *Hub) updateQuota(ctx context.Context, id string, fn func(protocol.PoolQuota) protocol.PoolQuota) protocol.PoolQuota {
	ctx = context.WithoutCancel(ctx)
	h.quotaMu.Lock()
	if _, err := h.store.GetPoolAccount(ctx, id); err != nil {
		h.quotaMu.Unlock()
		return protocol.PoolQuota{AccountID: id, PoolQuotaState: protocol.PoolQuotaState{LimitWindows: []protocol.PoolLimitWindow{}}}
	}
	next := fn(h.quota(ctx, id))
	next.AccountID = id
	recovered := false
	if err := h.store.UpsertPoolQuota(ctx, next); err == nil && next.ObservedAt != nil {
		// Fresh usage from response headers ends a failed refresh streak too.
		// Keep any backoff for the usage endpoint.
		h.mu.Lock()
		if p := h.usageProblems[id]; p.text != "" && *next.ObservedAt > p.since {
			h.usageProblems[id] = usageProblem{retryAt: p.retryAt}
			recovered = true
		}
		h.mu.Unlock()
	}
	h.quotaMu.Unlock()
	h.onUsage()
	if recovered {
		h.onChange()
	}
	return next
}

func (h *Hub) removeAccount(ctx context.Context, id string) (bool, error) {
	h.secretMu.Lock()
	h.quotaMu.Lock()
	h.persistMu.Lock()
	removed, err := h.store.DeletePoolAccount(ctx, id)
	if err == nil && removed {
		_ = h.secrets.DeleteAccount(id)
		h.mu.Lock()
		delete(h.backoffs, id)
		delete(h.rejections, id)
		delete(h.pacing, id)
		delete(h.lastUsageRefresh, id)
		delete(h.lastPicked, id)
		delete(h.organizations, id)
		delete(h.usageProblems, id)
		for k, el := range h.affinity {
			if el.Value.(*affinityBinding).accountID == id {
				h.affinityOrder.Remove(el)
				delete(h.affinity, k)
			}
		}
		for p, act := range h.active {
			if act != nil && act.accountID == id {
				delete(h.active, p)
			}
		}
		h.mu.Unlock()
	}
	h.persistMu.Unlock()
	h.quotaMu.Unlock()
	h.secretMu.Unlock()
	return removed, err
}

func (h *Hub) persistAffinity(ctx context.Context, key string) {
	h.persistMu.Lock()
	defer h.persistMu.Unlock()
	h.mu.Lock()
	b := h.affinityGetLocked(key)
	var accountID string
	var lastUsedAt int64
	if b != nil {
		accountID, lastUsedAt = b.accountID, b.lastUsedAt
	}
	h.mu.Unlock()
	if accountID == "" {
		_ = h.store.DeletePoolAffinityBinding(ctx, key)
		return
	}
	if _, err := h.store.GetPoolAccount(ctx, accountID); err != nil {
		return
	}
	_ = h.store.UpsertPoolAffinityBinding(ctx, key, accountID, lastUsedAt)
}

func (h *Hub) persistActive(ctx context.Context, provider protocol.PoolProvider) {
	h.persistMu.Lock()
	defer h.persistMu.Unlock()
	h.mu.Lock()
	act := h.active[provider]
	var accountID string
	if act != nil {
		accountID = act.accountID
	}
	h.mu.Unlock()
	if accountID == "" {
		return
	}
	if _, err := h.store.GetPoolAccount(ctx, accountID); err != nil {
		return
	}
	_ = h.store.UpsertPoolActiveAccount(ctx, provider, accountID)
}

func (h *Hub) markError(ctx context.Context, id, message string) {
	if len(message) > 1000 {
		message = message[:1000]
	}
	h.updateQuota(ctx, id, func(q protocol.PoolQuota) protocol.PoolQuota {
		q.Error = message
		return q
	})
	h.onChange()
}

func (h *Hub) listAccounts(ctx context.Context) ([]protocol.PoolAccount, error) {
	accounts, err := h.store.ListPoolAccounts(ctx)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(accounts, func(i, j int) bool { return accounts[i].Priority < accounts[j].Priority })
	return accounts, nil
}

func readBearer(v string) string {
	if len(v) > 7 && strings.EqualFold(v[:7], "bearer ") {
		return strings.TrimSpace(v[7:])
	}
	return ""
}

func (h *Hub) authenticate(r *http.Request) string {
	token := r.Header.Get(HubTokenHeader)
	if token == "" {
		token = readBearer(r.Header.Get("Authorization"))
	}
	hostID, err := h.secrets.Authenticate(token)
	if err != nil {
		return ""
	}
	return hostID
}

func writeAdapterError(w http.ResponseWriter, a providerAdapter, f failure) {
	for k, vs := range f.header {
		w.Header()[k] = vs
	}
	w.Header().Set("Content-Type", "application/json")
	body := a.errorBody(f, w.Header())
	w.WriteHeader(f.status)
	_, _ = w.Write(body)
}

func retryAfterHeader(v string) http.Header {
	if v == "" {
		return nil
	}
	return http.Header{"Retry-After": {v}}
}

func (h *Hub) handle(w http.ResponseWriter, r *http.Request, provider protocol.PoolProvider, routePath string) {
	adapter := h.adapters[provider]
	hostID := h.authenticate(r)
	if hostID == "" {
		writeAdapterError(w, adapter, failure{status: http.StatusUnauthorized, message: "Invalid Account Pooler bearer token."})
		return
	}
	if !h.isAccepting() {
		writeAdapterError(w, adapter, failure{status: http.StatusServiceUnavailable, message: "Account Pooler is not accepting requests."})
		return
	}
	var body []byte
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
		if err != nil {
			writeAdapterError(w, adapter, failure{status: http.StatusBadRequest, message: "Account Pooler could not read the request body."})
			return
		}
	}
	if parent, available := h.parentRoute(r.Context(), provider); parent != nil {
		h.forwardToParent(w, r, body, adapter, hostID, routePath, *parent, available)
		return
	}
	h.forward(w, r, adapter.parseRequest(body, r.Header), adapter, hostID, routePath)
}

func (h *Hub) forwardToParent(w http.ResponseWriter, r *http.Request, body []byte, adapter providerAdapter, hostID, routePath string, parent ParentPool, available bool) {
	tryLocal := func() bool {
		parsed := adapter.parseRequest(body, r.Header)
		if !h.canServeLocally(r.Context(), adapter.provider(), &parsed) {
			return false
		}
		h.forward(w, r, parsed, adapter, hostID, routePath)
		return true
	}
	if !available && tryLocal() {
		return
	}
	upCtx, cancel := context.WithCancel(r.Context())
	up := h.acquire(parentInFlightKey, cancel)
	target := parent.BaseURL + routePath
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(upCtx, r.Method, target, reader)
	if err == nil {
		req.Header = ParentRequestHeaders(r.Header, parent.Token)
		client := h.client
		if parent.client != nil {
			client = parent.client
		}
		up.resp, err = client.Do(req)
	}
	if err != nil {
		up.release()
		if r.Context().Err() != nil {
			writeAdapterError(w, adapter, failure{status: 499, message: "Account Pooler request was canceled."})
			return
		}
		if errors.Is(err, errRelayFull) {
			writeAdapterError(w, adapter, failure{
				status: http.StatusServiceUnavailable, header: retryAfterHeader("30"),
				message: "Too many requests wait for the Nova app that owns the pool. Open Nova there, then retry.",
			})
			return
		}
		// Only fall back if the request couldn't reach the parent. Retrying
		// after it may have started the response could charge both pools.
		if available && (hostUnreachable(err) || errors.Is(err, errRelayDetached)) && h.isAccepting() && tryLocal() {
			return
		}
		message := "Account Pooler could not reach the parent pool."
		if errors.Is(err, errRelayDetached) {
			message = "Account Pooler lost its connection to the Nova app that owns the pool. Open Nova there, then retry."
		}
		writeAdapterError(w, adapter, failure{status: http.StatusBadGateway, message: message})
		return
	}
	h.noteServed(adapter.provider(), up.resp.Header, up.resp.StatusCode, true)
	writeUpstream(w, up)
}

func writeUpstream(w http.ResponseWriter, up *upstreamCall) {
	defer up.release()
	defer up.resp.Body.Close()
	for k, vs := range up.resp.Header {
		if !droppedResponseHeaders[strings.ToLower(k)] {
			w.Header()[k] = vs
		}
	}
	w.WriteHeader(up.resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	mediaType, _, _ := mime.ParseMediaType(up.resp.Header.Get("Content-Type"))
	sse := mediaType == "text/event-stream"
	buf := make([]byte, 32<<10)
	for {
		n, err := up.resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) {
			return
		}
		if !sse {
			panic(http.ErrAbortHandler)
		}
		msg := strconv.Quote(err.Error())
		_, _ = fmt.Fprintf(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":%s}}\n\n", msg)
		if flusher != nil {
			flusher.Flush()
		}
		return
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func waitDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func affinityKey(provider protocol.PoolProvider, hostID, id string) string {
	if id == "" {
		return ""
	}
	return strconv.Quote(string(provider)) + "|" + strconv.Quote(hostID) + "|" + strconv.Quote(id)
}

func (h *Hub) forward(w http.ResponseWriter, r *http.Request, parsed ParsedRequest, adapter providerAdapter, hostID, routePath string) {
	h.mu.Lock()
	stopCtx := h.stopCtx
	h.mu.Unlock()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(stopCtx, cancel)()

	abort := func() {
		if r.Context().Err() != nil {
			writeAdapterError(w, adapter, failure{status: 499, message: "Account Pooler request was canceled."})
			return
		}
		writeAdapterError(w, adapter, failure{status: http.StatusServiceUnavailable, message: "Account Pooler stopped accepting requests."})
	}

	provider := adapter.provider()
	all, err := h.listAccounts(ctx)
	if err != nil {
		writeAdapterError(w, adapter, failure{status: http.StatusInternalServerError, message: err.Error()})
		return
	}
	var accounts []protocol.PoolAccount
	candidateIDs := map[string]bool{}
	for _, a := range all {
		if a.Provider == provider {
			accounts = append(accounts, a)
			candidateIDs[a.ID] = true
		}
	}
	family := parsed.Family
	key := affinityKey(provider, hostID, parsed.AffinityID)
	parentKey := ""
	if key != "" {
		parentKey = affinityKey(provider, hostID, parsed.ParentAffinityID)
	}

	unreachable := func(retryAfterMS int64) {
		writeAdapterError(w, adapter, failure{
			status: http.StatusBadGateway, message: "Account Pooler could not reach " + adapter.upstreamName() + ".",
			header: retryAfterHeader(strconv.FormatInt((retryAfterMS+999)/1000, 10)),
		})
	}
	if slices.ContainsFunc(accounts, func(a protocol.PoolAccount) bool { return a.Enabled }) {
		if wait := h.outageWait(provider); wait > 0 {
			unreachable(wait)
			return
		}
	}

	attempted := map[string]bool{}
	waited := map[string]bool{}
	routing := &routingAttempt{}
	previous := ""
	var fail *failure
	usageRefreshed := false

	for len(attempted) < len(candidateIDs) {
		if ctx.Err() != nil {
			abort()
			return
		}
		sel, err := h.selectAccount(ctx, provider, candidateIDs, attempted, family, key, parentKey, previous, routing)
		if err != nil {
			if ctx.Err() != nil {
				abort()
				return
			}
			writeAdapterError(w, adapter, failure{status: http.StatusInternalServerError, message: err.Error()})
			return
		}
		if sel == nil {
			if usageRefreshed {
				break
			}
			usageRefreshed = true
			h.refreshExhaustedUsage(ctx, candidateIDs, attempted, family)
			continue
		}
		id := sel.account.ID
		var pacing *pacingFlight
		var heldUntil int64
		if sel.quota.HeldUntil != nil {
			heldUntil = *sel.quota.HeldUntil
		}
		heldMS := heldUntil - h.now()
		h.mu.Lock()
		activePacing := h.pacing[id]
		if activePacing != nil && (activePacing.heldUntil != heldUntil || heldMS <= 0) {
			h.releasePacingLocked(id, activePacing)
			activePacing = nil
		}
		h.mu.Unlock()
		if heldMS > 0 {
			switch {
			case activePacing != nil:
				pacing = activePacing
				waited[id] = true
				if waitDone(ctx, activePacing.done) != nil {
					abort()
					return
				}
			case heldMS > maxInlineHoldMS || waited[id]:
				fail = &failure{
					status:  http.StatusTooManyRequests,
					message: "The current Account Pooler account is temporarily rate limited.",
					header:  retryAfterHeader(strconv.FormatInt(int64(math.Ceil(float64(heldMS)/1000)), 10)),
				}
				if heldMS > maxInlineHoldMS {
					fail.resetAt = heldUntil
				}
				if sel.keepAffinity {
					writeAdapterError(w, adapter, *fail)
					return
				}
				attempted[id] = true
				previous = id
				continue
			default:
				waited[id] = true
				sleepCtx(ctx, time.Duration(heldMS)*time.Millisecond)
				continue
			}
		}
		previous = id
		attempted[id] = true
		if changed, _ := h.store.RecordPoolAccountUsed(context.WithoutCancel(ctx), id, h.now(), hostID); changed {
			h.onChange()
		}
		releasePacing := func() {
			if pacing != nil {
				h.mu.Lock()
				h.releasePacingLocked(id, pacing)
				h.mu.Unlock()
				pacing = nil
			}
		}
		secret, err := h.freshSecret(ctx, sel.account, adapter, secretUse{})
		if err != nil {
			releasePacing()
			if ctx.Err() != nil {
				abort()
				return
			}
			var transient *transientRefreshError
			if errors.As(err, &transient) {
				fail = &failure{status: http.StatusServiceUnavailable, message: transient.msg}
			} else {
				h.markError(ctx, id, err.Error())
			}
			continue
		}
		authRetried := false
		paced := waited[id]
	attempt:
		for {
			if ctx.Err() != nil {
				abort()
				return
			}
			up, err := h.fetchUpstream(r, routePath, parsed.ForAccount(sel.account.AccountUUID), sel.account, secret, adapter)
			if err != nil {
				releasePacing()
				if ctx.Err() != nil {
					abort()
					return
				}
				var hdrErr *headerError
				if errors.As(err, &hdrErr) {
					h.markError(ctx, id, hdrErr.Error())
					break attempt
				}
				if hostUnreachable(err) {
					// Every account shares the host, so trying the others cannot help.
					unreachable(h.recordOutage(provider))
					return
				}
				fail = &failure{status: http.StatusBadGateway, message: "Account Pooler could not reach " + adapter.upstreamName() + "."}
				break attempt
			}
			h.clearOutage(provider)
			if r.Context().Err() != nil {
				discardUpstream(up, false)
				abort()
				return
			}
			resp := up.resp
			now := h.now()
			var refusal quotaRefusal
			if resp.StatusCode == http.StatusTooManyRequests {
				refusal = adapter.quotaRefusal(resp.Header, func() []byte { return peekBody(up) }, now)
			}
			h.updateQuota(ctx, id, func(q protocol.PoolQuota) protocol.PoolQuota {
				return adapter.quotaFromHeaders(q, resp.Header, family, refusal, now)
			})
			ok := resp.StatusCode/100 == 2
			if pacing != nil && !ok {
				releasePacing()
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				if refusal.refused {
					discardUpstream(up, false)
					h.onChange()
					break attempt
				}
				waitMS := RetryAfterMS(resp.Header.Get("Retry-After"), h.now())
				held := h.now() + waitMS
				h.updateQuota(ctx, id, func(q protocol.PoolQuota) protocol.PoolQuota {
					q.HeldUntil = i64(held)
					return q
				})
				h.onChange()
				if !paced && waitMS <= maxInlineHoldMS {
					paced = true
					pacing = h.startPacing(id, held, waitMS)
					discardUpstream(up, false)
					if waitDone(ctx, pacing.done) != nil {
						abort()
						return
					}
					continue
				}
				// Codex would silently wait out a long Retry-After passed through.
				silentWait := provider == protocol.PoolProviderCodex && waitMS > maxInlineHoldMS
				if !sel.keepAffinity || silentWait {
					fail = &failure{
						status: http.StatusTooManyRequests, message: discardUpstream(up, true),
						header: retryAfterHeader(strconv.FormatInt(int64(math.Ceil(float64(waitMS)/1000)), 10)),
					}
					if silentWait {
						fail.resetAt = held
					}
					if sel.keepAffinity {
						writeAdapterError(w, adapter, *fail)
						return
					}
					break attempt
				}
			}
			if retryableStatus[resp.StatusCode] {
				retryAfter := resp.Header.Get("Retry-After")
				detail := discardUpstream(up, true)
				if ctx.Err() != nil {
					abort()
					return
				}
				msg := detail
				if msg == "" {
					msg = fmt.Sprintf("%s returned HTTP %d.", adapter.upstreamName(), resp.StatusCode)
				}
				fail = &failure{status: resp.StatusCode, message: msg, header: retryAfterHeader(retryAfter)}
				if resp.StatusCode == http.StatusUnauthorized && secret.oauth() && !authRetried {
					authRetried = true
					next, err := h.freshSecret(ctx, sel.account, adapter, secretUse{rejected: true, accessToken: secret.AccessToken})
					if err != nil {
						if ctx.Err() != nil {
							abort()
							return
						}
						var transient *transientRefreshError
						if errors.As(err, &transient) {
							fail = &failure{status: http.StatusServiceUnavailable, message: transient.msg}
						} else {
							h.markAuthError(ctx, sel.account, secret, err.Error())
						}
						break attempt
					}
					secret = next
					continue
				}
				if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
					h.markAuthError(ctx, sel.account, secret, fail.message)
				}
				break attempt
			}
			if ok {
				sel.accept()
			}
			h.nameAccount(resp.Header, sel.account, parsed.AffinityID, resp.StatusCode)
			writeUpstream(w, up)
			return
		}
	}
	if ctx.Err() != nil {
		abort()
		return
	}
	if fail != nil {
		writeAdapterError(w, adapter, *fail)
		return
	}
	limited := h.noEligible(ctx, accounts, family)
	if limited.window != nil {
		// The error reports this account's usage.
		h.nameAccount(limited.header, limited.account, parsed.AffinityID, limited.status)
	}
	writeAdapterError(w, adapter, limited)
}

func (h *Hub) startPacing(id string, heldUntil, waitMS int64) *pacingFlight {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := &pacingFlight{heldUntil: heldUntil, done: make(chan struct{})}
	h.pacing[id] = p
	stopCtx := h.stopCtx
	go func() {
		sleepCtx(stopCtx, time.Duration(waitMS)*time.Millisecond)
		close(p.done)
	}()
	return p
}

func (h *Hub) releasePacingLocked(id string, p *pacingFlight) {
	if h.pacing[id] == p {
		delete(h.pacing, id)
	}
}

type headerError struct{ err error }

func (e *headerError) Error() string { return e.err.Error() }

// hostUnreachable reports a failure to connect at all: DNS, refused, timed
// out, or no route. Connections that drop later are not included.
func hostUnreachable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")
}

// outageWait returns how long requests to provider should still hold off.
func (h *Hub) outageWait(provider protocol.PoolProvider) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return max(0, h.outages[provider].retryAt-h.now())
}

// recordOutage starts or extends provider's outage and returns the wait.
// Requests that fail together count once.
func (h *Hub) recordOutage(provider protocol.PoolProvider) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	o := h.outages[provider]
	if o.retryAt <= now {
		o.delayMS = min(outageMaxDelayMS, max(outageInitialDelayMS, o.delayMS*2))
		o.retryAt = now + o.delayMS
		h.outages[provider] = o
	}
	return o.retryAt - now
}

func (h *Hub) clearOutage(provider protocol.PoolProvider) {
	h.mu.Lock()
	delete(h.outages, provider)
	h.mu.Unlock()
}

// forgetRejection lets the hub try id's refresh token again.
func (h *Hub) forgetRejection(id string) {
	h.mu.Lock()
	delete(h.rejections, id)
	h.mu.Unlock()
}

func (h *Hub) fetchUpstream(r *http.Request, routePath string, body []byte, account protocol.PoolAccount, secret AccountSecret, adapter providerAdapter) (*upstreamCall, error) {
	cfg, err := h.store.GetPoolConfig(r.Context())
	if err != nil {
		return nil, err
	}
	header, err := adapter.requestHeaders(r.Header, account, secret)
	if err != nil {
		return nil, &headerError{err: err}
	}
	upCtx, cancel := context.WithCancel(r.Context())
	up := h.acquire(account.ID, cancel)
	var reader io.Reader
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(upCtx, r.Method, adapter.upstreamURL(cfg, routePath, r.URL.RawQuery), reader)
	if err != nil {
		up.release()
		return nil, err
	}
	req.Header = header
	resp, err := h.client.Do(req)
	if err != nil {
		up.release()
		return nil, err
	}
	up.resp = resp
	return up, nil
}

// peekBody returns the start of an error response's body and leaves the body
// readable from its start.
func peekBody(up *upstreamCall) []byte {
	timer := time.AfterFunc(peekTimeout, up.cancel)
	defer timer.Stop()
	body := up.resp.Body
	raw, _ := io.ReadAll(io.LimitReader(body, maxPeekBytes))
	up.resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), body), body}
	return raw
}

func discardUpstream(up *upstreamCall, readDetail bool) string {
	defer up.release()
	defer up.resp.Body.Close()
	if !readDetail {
		return ""
	}
	timer := time.AfterFunc(failureDisposalTimeout, up.cancel)
	defer timer.Stop()
	raw, _ := io.ReadAll(io.LimitReader(up.resp.Body, maxFailureDetailBytes))
	return strings.TrimSpace(string(raw))
}

func (h *Hub) noEligible(ctx context.Context, accounts []protocol.PoolAccount, family protocol.PoolModelFamily) failure {
	enabled := false
	for _, a := range accounts {
		enabled = enabled || a.Enabled
	}
	if !enabled {
		return failure{status: http.StatusServiceUnavailable, message: "Account Pooler has no enabled account"}
	}
	now := h.now()
	var next *int64
	var window *protocol.PoolLimitWindow
	var account protocol.PoolAccount
	for _, a := range accounts {
		if !a.Enabled {
			continue
		}
		q := h.quota(ctx, a.ID)
		if q.Error != "" {
			continue
		}
		reset := BlockingResetAt(q, family, now)
		if reset == nil && IsQuotaExhausted(q, family, now) {
			continue
		}
		at := int64(0)
		if q.HeldUntil != nil {
			at = *q.HeldUntil
		}
		if reset != nil && *reset > at {
			at = *reset
		}
		if at > now && (next == nil || at < *next) {
			next, window, account = i64(at), nil, a
			for _, w := range q.LimitWindows {
				if refusedWindow(w.PoolFamilyQuota, now) && w.ResetAt != nil && *w.ResetAt == at {
					window = &w
				}
			}
		}
	}
	target := now + 1000
	if next != nil {
		target = *next
	}
	retry := max(int64(1), int64(math.Ceil(float64(target-now)/1000)))
	fail := failure{
		status: http.StatusTooManyRequests, message: "No Account Pooler account is currently eligible.",
		header: retryAfterHeader(strconv.FormatInt(retry, 10)),
	}
	if target-now > maxInlineHoldMS {
		fail.resetAt, fail.window, fail.account = target, window, account
	}
	return fail
}

func (h *Hub) affinityGetLocked(key string) *affinityBinding {
	if key == "" {
		return nil
	}
	if el := h.affinity[key]; el != nil {
		return el.Value.(*affinityBinding)
	}
	return nil
}

func (h *Hub) affinitySetLocked(key string, b *affinityBinding) {
	b.key = key
	if el := h.affinity[key]; el != nil {
		h.affinityOrder.Remove(el)
	}
	h.affinity[key] = h.affinityOrder.PushBack(b)
}

func (h *Hub) bindAffinityLocked(key string, binding *affinityBinding, boundID, selectedID string, now int64) (*affinityBinding, []string) {
	if key != "" && binding == nil {
		binding = &affinityBinding{accountID: selectedID, lastUsedAt: now}
		h.affinitySetLocked(key, binding)
	} else if binding != nil && boundID != "" && binding.accountID == selectedID {
		binding.lastUsedAt = now
		h.affinitySetLocked(key, binding)
	}
	var evicted []string
	for h.affinityOrder.Len() > h.maxAffinity {
		oldest := h.affinityOrder.Remove(h.affinityOrder.Front()).(*affinityBinding)
		delete(h.affinity, oldest.key)
		evicted = append(evicted, oldest.key)
	}
	return binding, evicted
}

func (h *Hub) deleteAffinityKeys(ctx context.Context, keys []string) {
	for _, k := range keys {
		_ = h.store.DeletePoolAffinityBinding(context.WithoutCancel(ctx), k)
	}
}

func findCandidate(list []*candidate, id string) *candidate {
	if id == "" {
		return nil
	}
	for _, c := range list {
		if c.account.ID == id {
			return c
		}
	}
	return nil
}

func (h *Hub) selectAccount(
	ctx context.Context,
	provider protocol.PoolProvider,
	candidateIDs, attempted map[string]bool,
	family protocol.PoolModelFamily,
	key, parentKey, previous string,
	routing *routingAttempt,
) (*selection, error) {
	accounts, err := h.listAccounts(ctx)
	if err != nil {
		return nil, err
	}
	quotas, err := h.store.ListPoolQuotas(ctx)
	if err != nil {
		return nil, err
	}
	cfg, err := h.store.GetPoolConfig(ctx)
	if err != nil {
		return nil, err
	}
	now := h.now()
	threshold := cfg.SwitchThreshold
	// usable accounts are the ones the provider still accepts. Those past the
	// switch threshold only take new work once no account below it can.
	var available, usable, included []*candidate
	for _, a := range accounts {
		if a.Provider != provider || !a.Enabled {
			continue
		}
		q, ok := quotas[a.ID]
		if !ok {
			q = protocol.PoolQuota{AccountID: a.ID, PoolQuotaState: protocol.PoolQuotaState{LimitWindows: []protocol.PoolLimitWindow{}}}
		}
		if q.Error != "" || IsQuotaExhausted(q, sharedQuota, now) {
			continue
		}
		c := &candidate{account: a, quota: q}
		available = append(available, c)
		if IsQuotaExhausted(q, family, now) {
			continue
		}
		usable = append(usable, c)
		if !IsPastThreshold(q, family, threshold, now) {
			included = append(included, c)
		}
	}
	unattemptedID := func(id string) bool { return candidateIDs[id] && !attempted[id] }
	// Spend credits only while no account within its limits can take the
	// request, not even for a conversation bound to the account.
	onCredits := func(c *candidate) bool { return usesCredits(c.quota, now) }
	if slices.ContainsFunc(usable, func(c *candidate) bool {
		return !onCredits(c) && unattemptedID(c.account.ID) && (c.quota.HeldUntil == nil || *c.quota.HeldUntil <= now)
	}) {
		usable = slices.DeleteFunc(usable, onCredits)
		available = slices.DeleteFunc(available, onCredits)
	}
	eligible := usable
	if slices.ContainsFunc(included, func(c *candidate) bool {
		return unattemptedID(c.account.ID) && (c.quota.HeldUntil == nil || *c.quota.HeldUntil <= now)
	}) {
		eligible = included
	}
	var candidates []*candidate
	for _, c := range eligible {
		if !unattemptedID(c.account.ID) {
			continue
		}
		if c.quota.HeldUntil == nil || *c.quota.HeldUntil <= now {
			candidates = append(candidates, c)
		}
	}

	switch cfg.RoutingMode {
	case protocol.PoolRoutingWeeklyReset:
		weeklyReset := func(c *candidate) int64 {
			if r := GoverningWeeklyResetAt(c.quota, family); r != nil {
				return *r
			}
			return math.MaxInt64
		}
		sort.SliceStable(candidates, func(i, j int) bool { return weeklyReset(candidates[i]) < weeklyReset(candidates[j]) })
		if len(candidates) == 0 {
			return nil, nil
		}
		return &selection{candidate: *candidates[0], accept: func() {}}, nil
	case protocol.PoolRoutingLoadBalance:
		return h.selectLoadBalanced(ctx, family, key, now, available, usable, candidates, attempted, unattemptedID, routing), nil
	}

	h.mu.Lock()
	binding := h.affinityGetLocked(key)
	boundID := ""
	if binding != nil && now-binding.lastUsedAt < affinityIdleTTLMS {
		boundID = binding.accountID
	}
	bound := findCandidate(usable, boundID)
	var inherited *candidate
	if bound == nil && parentKey != "" {
		if parent := h.affinityGetLocked(parentKey); parent != nil && now-parent.lastUsedAt < affinityIdleTTLMS {
			if inherited = findCandidate(usable, parent.accountID); inherited != nil && !unattemptedID(inherited.account.ID) {
				inherited = nil
			}
		}
	}
	active := h.active[provider]
	var activeCand *candidate
	if active != nil {
		activeCand = findCandidate(eligible, active.accountID)
	}
	anchor := previous
	if anchor == "" {
		anchor = boundID
	}
	if anchor == "" && active != nil {
		anchor = active.accountID
	}
	anchorIndex := -1
	for i, a := range accounts {
		if anchor != "" && a.ID == anchor {
			anchorIndex = i
			break
		}
	}
	var next *candidate
	for _, a := range append(append([]protocol.PoolAccount{}, accounts[anchorIndex+1:]...), accounts[:anchorIndex+1]...) {
		if next = findCandidate(candidates, a.ID); next != nil {
			break
		}
	}
	var selected *candidate
	switch {
	case bound != nil && unattemptedID(bound.account.ID):
		selected = bound
	case inherited != nil:
		selected = inherited
	case boundID == "" && previous == "" && activeCand != nil && unattemptedID(activeCand.account.ID):
		selected = activeCand
	default:
		selected = next
	}
	if selected == nil {
		h.mu.Unlock()
		return nil, nil
	}
	selectedID := selected.account.ID
	if routing.active == nil {
		if binding != nil && boundID != "" && binding.confirmed {
			routing.pinnedID = boundID
		}
		if routing.pinnedID == "" && inherited != nil {
			routing.pinnedID = inherited.account.ID
		}
	}
	binding, evicted := h.bindAffinityLocked(key, binding, boundID, selectedID, now)
	bindingConfirmed := binding != nil && boundID != "" && binding.confirmed
	if active == nil {
		active = &activeAccount{accountID: selectedID}
		h.active[provider] = active
	}
	if routing.binding == nil {
		routing.binding = binding
	}
	if routing.active == nil {
		routing.active = active
	}
	h.mu.Unlock()
	h.deleteAffinityKeys(ctx, evicted)

	// A request that only family's weekly window sends elsewhere must not move
	// the pin (family refused there) or the cursor (family past the threshold).
	familyRefused := bindingConfirmed && bound == nil && findCandidate(available, boundID) != nil
	rebind := key != "" && !familyRefused &&
		(bound == nil || bound.account.ID == selectedID || (binding == routing.binding && attempted[bound.account.ID]))
	activeQuota := findCandidate(available, active.accountID)
	familyDetour := activeQuota != nil && !IsPastThreshold(activeQuota.quota, sharedQuota, threshold, now) &&
		IsPastThreshold(activeQuota.quota, family, threshold, now)
	advance := !familyDetour &&
		(activeCand == nil || active.accountID == selectedID || (active == routing.active && attempted[active.accountID]))
	persistCtx := context.WithoutCancel(ctx)
	return &selection{
		candidate:    *selected,
		keepAffinity: routing.pinnedID != "" && selectedID == routing.pinnedID,
		accept: func() {
			h.mu.Lock()
			var accepted bool
			if rebind && h.affinityGetLocked(key) == binding {
				h.affinitySetLocked(key, &affinityBinding{accountID: selectedID, lastUsedAt: h.now(), confirmed: true})
				accepted = true
			}
			advanced := advance && h.active[provider] == active
			if advanced {
				h.active[provider] = &activeAccount{accountID: selectedID}
			}
			h.mu.Unlock()
			if accepted {
				h.persistAffinity(persistCtx, key)
			}
			if advanced {
				h.persistActive(persistCtx, provider)
			}
		},
	}, nil
}

func (h *Hub) selectLoadBalanced(
	ctx context.Context,
	family protocol.PoolModelFamily,
	key string,
	now int64,
	available, usable, candidates []*candidate,
	attempted map[string]bool,
	unattemptedID func(string) bool,
	routing *routingAttempt,
) *selection {
	h.mu.Lock()
	binding := h.affinityGetLocked(key)
	boundID := ""
	if binding != nil && now-binding.lastUsedAt < affinityIdleTTLMS {
		boundID = binding.accountID
	}
	bound := findCandidate(usable, boundID)
	selected := bound
	if bound == nil || !unattemptedID(bound.account.ID) {
		selected = h.leastLoadedLocked(candidates, family, now)
	}
	if selected == nil {
		h.mu.Unlock()
		return nil
	}
	selectedID := selected.account.ID
	h.pickSeq++
	h.lastPicked[selectedID] = h.pickSeq
	binding, evicted := h.bindAffinityLocked(key, binding, boundID, selectedID, now)
	bindingConfirmed := binding != nil && boundID != "" && binding.confirmed
	if routing.binding == nil {
		routing.binding = binding
	}
	h.mu.Unlock()
	h.deleteAffinityKeys(ctx, evicted)

	familyDetour := bindingConfirmed && findCandidate(available, boundID) != nil && bound == nil
	rebind := key != "" && !familyDetour &&
		(bound == nil || bound.account.ID == selectedID || (binding == routing.binding && attempted[bound.account.ID]))
	persistCtx := context.WithoutCancel(ctx)
	return &selection{
		candidate: *selected,
		accept: func() {
			h.mu.Lock()
			accepted := rebind && h.affinityGetLocked(key) == binding
			if accepted {
				h.affinitySetLocked(key, &affinityBinding{accountID: selectedID, lastUsedAt: h.now(), confirmed: true})
			}
			h.mu.Unlock()
			if accepted {
				h.persistAffinity(persistCtx, key)
			}
		},
	}
}

func (h *Hub) leastLoadedLocked(candidates []*candidate, family protocol.PoolModelFamily, now int64) *candidate {
	if len(candidates) == 0 {
		return nil
	}
	type rank struct {
		metered     bool
		inFlight    int
		utilization float64
		lastPicked  uint64
		lastUsedAt  int64
	}
	ranks := make(map[*candidate]rank, len(candidates))
	for _, c := range candidates {
		r := rank{
			metered:     c.account.Kind == protocol.PoolAccountKindAPIKey,
			inFlight:    h.inFlight[c.account.ID],
			utilization: EffectiveUtilization(c.quota, family, now),
			lastPicked:  h.lastPicked[c.account.ID],
		}
		if c.account.LastUsedAt != nil {
			r.lastUsedAt = *c.account.LastUsedAt
		}
		ranks[c] = r
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := ranks[candidates[i]], ranks[candidates[j]]
		switch {
		case a.metered != b.metered:
			return !a.metered
		case a.inFlight != b.inFlight:
			return a.inFlight < b.inFlight
		case a.utilization != b.utilization:
			return a.utilization < b.utilization
		case a.lastPicked != b.lastPicked:
			return a.lastPicked < b.lastPicked
		}
		return a.lastUsedAt < b.lastUsedAt
	})
	return candidates[0]
}

func (h *Hub) freshSecret(ctx context.Context, account protocol.PoolAccount, adapter providerAdapter, use secretUse) (AccountSecret, error) {
	for {
		h.mu.Lock()
		existing := h.flights[account.ID]
		if existing == nil {
			flight := &secretFlight{kind: flightRefresh, use: use, done: make(chan struct{})}
			h.flights[account.ID] = flight
			h.mu.Unlock()
			go h.runRefresh(account, adapter, flight)
			if err := waitDone(ctx, flight.done); err != nil {
				return AccountSecret{}, err
			}
			return flight.secret, flight.err
		}
		h.mu.Unlock()
		if err := waitDone(ctx, existing.done); err != nil {
			return AccountSecret{}, err
		}
		if existing.kind == flightRejectionCheck {
			continue
		}
		h.mu.Lock()
		current := h.flights[account.ID]
		backoff := h.backoffs[account.ID]
		existingUse := existing.use
		h.mu.Unlock()
		if current != nil && current != existing {
			continue
		}
		if existing.err != nil {
			return AccountSecret{}, existing.err
		}
		secret := existing.secret
		if secret.oauth() && backoff != nil && backoff.rejected && backoff.accessToken == secret.AccessToken {
			continue
		}
		if !use.rejected || !secret.oauth() || secret.AccessToken != use.accessToken ||
			(existingUse.rejected && existingUse.accessToken == use.accessToken) {
			return secret, nil
		}
	}
}

func (h *Hub) finishFlight(id string, f *secretFlight) {
	h.mu.Lock()
	if h.flights[id] == f {
		delete(h.flights, id)
	}
	h.mu.Unlock()
	close(f.done)
}

func (h *Hub) runRefresh(account protocol.PoolAccount, adapter providerAdapter, flight *secretFlight) {
	defer h.finishFlight(account.ID, flight)
	ctx := context.Background()
	secret, err := h.secrets.ReadAccount(account.ID)
	if err != nil {
		flight.err = err
		return
	}
	h.mu.Lock()
	backoff := h.backoffs[account.ID]
	if !secret.oauth() || (backoff != nil && backoff.accessToken != secret.AccessToken) {
		delete(h.backoffs, account.ID)
		backoff = nil
	}
	use := flight.use
	explicitlyRejected := secret.oauth() && use.rejected && secret.AccessToken == use.accessToken
	force := explicitlyRejected || (backoff != nil && backoff.rejected)
	if force && secret.oauth() {
		flight.use = secretUse{rejected: true, accessToken: secret.AccessToken}
	}
	h.mu.Unlock()
	if q := h.quota(ctx, account.ID); q.Error != "" {
		flight.err = errors.New(q.Error)
		return
	}
	now := h.now()
	stillValid := secret.oauth() && secret.ExpiresAt != nil && *secret.ExpiresAt > now
	if backoff != nil && now < backoff.retryAt && (!explicitlyRejected || backoff.rejected) {
		if !force && stillValid {
			flight.secret = secret
			return
		}
		flight.err = backoff.err
		return
	}
	h.mu.Lock()
	rejection, wasRejected := h.rejections[account.ID]
	h.mu.Unlock()
	if wasRejected && rejection.refreshToken == secret.RefreshToken && oauthDue(secret, force, now) {
		if !force && stillValid {
			flight.secret = secret
		} else {
			flight.err = rejection.err
		}
		return
	}
	next, refreshed, err := adapter.refreshSecret(ctx, secret, force)
	refreshFailed := err != nil
	if err == nil {
		if refreshed {
			h.secretMu.Lock()
			if _, gerr := h.store.GetPoolAccount(ctx, account.ID); gerr != nil {
				err = gerr
			} else {
				err = h.secrets.WriteAccount(account.ID, next)
			}
			h.secretMu.Unlock()
		}
		if err == nil {
			h.mu.Lock()
			delete(h.backoffs, account.ID)
			h.mu.Unlock()
			if refreshed {
				h.updateQuota(ctx, account.ID, func(q protocol.PoolQuota) protocol.PoolQuota {
					q.Error = ""
					return q
				})
			}
			flight.secret = next
			return
		}
	}
	var transient *transientRefreshError
	h.mu.Lock()
	defer h.mu.Unlock()
	if !errors.As(err, &transient) || !secret.oauth() {
		delete(h.backoffs, account.ID)
		if refreshFailed && secret.oauth() {
			h.rejections[account.ID] = refreshRejection{refreshToken: secret.RefreshToken, err: err}
			if !force && stillValid {
				// The access token still works; use it until it expires.
				flight.secret = secret
				return
			}
		}
		flight.err = err
		return
	}
	delay := int64(1000)
	if backoff != nil {
		delay = backoff.delayMS * 2
	}
	delay = min(maxRefreshBackoffMS, max(delay, transient.retryAfterMS))
	h.backoffs[account.ID] = &refreshBackoff{rejected: force, accessToken: secret.AccessToken, retryAt: h.now() + delay, delayMS: delay, err: err}
	for id := range h.backoffs {
		if len(h.backoffs) <= maxRefreshBackoffs {
			break
		}
		if id != account.ID {
			delete(h.backoffs, id)
		}
	}
	if !force && stillValid {
		flight.secret = secret
		return
	}
	flight.err = err
}

func (h *Hub) markAuthError(ctx context.Context, account protocol.PoolAccount, rejected AccountSecret, message string) {
	if !rejected.oauth() {
		h.markError(ctx, account.ID, message)
		return
	}
	for {
		h.mu.Lock()
		existing := h.flights[account.ID]
		if existing != nil {
			h.mu.Unlock()
			if waitDone(ctx, existing.done) != nil {
				return
			}
			continue
		}
		flight := &secretFlight{kind: flightRejectionCheck, done: make(chan struct{})}
		h.flights[account.ID] = flight
		h.mu.Unlock()
		current, err := h.secrets.ReadAccount(account.ID)
		h.mu.Lock()
		backoff := h.backoffs[account.ID]
		h.mu.Unlock()
		if err == nil && ctx.Err() == nil && current.oauth() && current.AccessToken == rejected.AccessToken &&
			!(backoff != nil && backoff.rejected && backoff.accessToken == current.AccessToken) {
			h.markError(ctx, account.ID, message)
		}
		h.finishFlight(account.ID, flight)
		return
	}
}

func (h *Hub) refreshUsage(ctx context.Context, id string, force bool) {
	minInterval := usageRefreshIntervalMS
	if force {
		minInterval = 0
	}
	h.refreshUsageOf(ctx, minInterval, func(a protocol.PoolAccount) bool { return id == "" || a.ID == id })
}

func (h *Hub) refreshExhaustedUsage(ctx context.Context, candidateIDs, attempted map[string]bool, family protocol.PoolModelFamily) {
	now := h.now()
	h.refreshUsageOf(ctx, exhaustedUsageIntervalMS, func(a protocol.PoolAccount) bool {
		if !candidateIDs[a.ID] || attempted[a.ID] {
			return false
		}
		q := h.quota(ctx, a.ID)
		return q.Error == "" && IsQuotaExhausted(q, family, now)
	})
}

// refreshUsageOf checks the matching accounts one at a time per provider:
// a burst of usage checks gets rate limited.
func (h *Hub) refreshUsageOf(ctx context.Context, minIntervalMS int64, match func(protocol.PoolAccount) bool) {
	accounts, err := h.listAccounts(ctx)
	if err != nil {
		return
	}
	byProvider := map[protocol.PoolProvider][]protocol.PoolAccount{}
	for _, a := range accounts {
		if a.Enabled && a.Kind == protocol.PoolAccountKindOAuth && match(a) {
			byProvider[a.Provider] = append(byProvider[a.Provider], a)
		}
	}
	var wg sync.WaitGroup
	for _, group := range byProvider {
		wg.Go(func() {
			for _, a := range group {
				if ctx.Err() != nil {
					return
				}
				h.refreshAccountUsage(ctx, a, minIntervalMS)
			}
		})
	}
	wg.Wait()
}

func (h *Hub) refreshAccountUsage(ctx context.Context, account protocol.PoolAccount, minIntervalMS int64) {
	adapter := h.adapters[account.Provider]
	h.mu.Lock()
	if h.inFlight[account.ID] > 0 {
		h.mu.Unlock()
		return
	}
	if running := h.usageRefreshes[account.ID]; running != nil {
		h.mu.Unlock()
		_ = waitDone(ctx, running)
		return
	}
	now := h.now()
	last, checked := h.lastUsageRefresh[account.ID]
	tooSoon := minIntervalMS > 0 && now < h.usageProblems[account.ID].retryAt
	if tooSoon || checked && now-last < minIntervalMS {
		h.mu.Unlock()
		return
	}
	h.lastUsageRefresh[account.ID] = now
	done := make(chan struct{})
	h.usageRefreshes[account.ID] = done
	wantOrg := h.organizations[account.ID] == ""
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.usageRefreshes, account.ID)
		h.mu.Unlock()
		close(done)
	}()
	secret, err := h.freshSecret(ctx, account, adapter, secretUse{})
	if ctx.Err() != nil {
		return // Whoever asked has left, which says nothing about the account.
	}
	if err != nil {
		h.noteUsageProblem(account.ID, loginProblem(adapter, err))
		return
	}
	if !secret.oauth() {
		return
	}
	update, err := adapter.fetchUsage(ctx, account, secret, wantOrg)
	if err != nil {
		if ctx.Err() == nil {
			h.noteUsageProblem(account.ID, unreachableUsage(adapter))
		}
		return
	}
	persist := context.WithoutCancel(ctx)
	h.noteOrganization(account.ID, update.organizationUUID)
	understood := false
	if update.apply != nil {
		h.updateQuota(persist, account.ID, func(q protocol.PoolQuota) protocol.PoolQuota {
			next, ok := update.apply(q, h.now())
			if understood = ok; ok {
				return next
			}
			return q
		})
	}
	if understood {
		h.noteUsageProblem(account.ID, usageProblem{})
	} else {
		h.noteUsageProblem(account.ID, refusedUsage(adapter, update.status, h.now()))
	}
	if update.subscriptionType != "" && update.subscriptionType != account.SubscriptionType {
		_, _ = h.store.SetPoolAccountSubscriptionType(persist, account.ID, update.subscriptionType)
	}
	if update.accountUUID != "" {
		_, _ = h.store.SetPoolAccountUUID(persist, account.ID, update.accountUUID)
	}
}
