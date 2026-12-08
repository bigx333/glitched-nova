package visuals

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/visual"
)

type tableSort struct {
	column string
	desc   bool
}

// WidgetController retains per-visual WidgetState instances outside virtualized
// list builders so scrolling offscreen and back preserves interactive state.
type WidgetController struct {
	mu       sync.Mutex
	fetcher  ArtifactFetcher
	debounce time.Duration
	states   map[string]*WidgetState
}

// NewWidgetController creates a controller that persists widget state via fetcher.
func NewWidgetController(fetcher ArtifactFetcher, debounce time.Duration) *WidgetController {
	if debounce <= 0 {
		debounce = defaultStateSaveDebounce
	}
	return &WidgetController{
		fetcher:  fetcher,
		debounce: debounce,
		states:   make(map[string]*WidgetState),
	}
}

// StateFor returns the retained WidgetState for visualID@v<version>, creating
// and initializing it from spec.State overlaid with persistedUIStateJSON once.
func (wc *WidgetController) StateFor(visualID string, version int, spec visual.WidgetSpec, persistedUIStateJSON string) *WidgetState {
	if version <= 0 {
		version = 1
	}
	cacheKey := visualVersionKey(visualID, version)
	wc.mu.Lock()
	defer wc.mu.Unlock()
	if st, ok := wc.states[cacheKey]; ok {
		return st
	}
	st := newWidgetState(visualID, version, spec.State, persistedUIStateJSON, wc.fetcher, wc.debounce)
	wc.states[cacheKey] = st
	return st
}

// Close cancels pending persistence timers for all retained widget states.
func (wc *WidgetController) Close() {
	wc.mu.Lock()
	defer wc.mu.Unlock()
	for _, st := range wc.states {
		st.Close()
	}
	clear(wc.states)
}

// WidgetState holds reactive state signals and persistence debouncing for one
// declarative widget instance.
type WidgetState struct {
	mu           sync.RWMutex
	visualID     string
	version      int
	values       map[string]any
	rev          *ui.Signal[uint64]
	boolSigs     map[string]*ui.Signal[bool]
	floatSigs    map[string]*ui.Signal[float64]
	strSigs      map[string]*ui.Signal[string]
	sortSigs     map[string]*ui.Signal[tableSort]
	fetcher      ArtifactFetcher
	saveDebounce time.Duration
	saveTimer    *time.Timer
	closed       bool

	PendingConfirm *ui.Signal[*PendingPromptAction]
}

// NewWidgetState creates a standalone WidgetState seeded from initialState and
// overlaid with persistedUIStateJSON.
func NewWidgetState(visualID string, version int, initialState map[string]any, persistedUIStateJSON string, fetcher ArtifactFetcher) *WidgetState {
	return newWidgetState(visualID, version, initialState, persistedUIStateJSON, fetcher, defaultStateSaveDebounce)
}

func newWidgetState(visualID string, version int, initialState map[string]any, persistedUIStateJSON string, fetcher ArtifactFetcher, debounce time.Duration) *WidgetState {
	if version <= 0 {
		version = 1
	}
	if debounce <= 0 {
		debounce = defaultStateSaveDebounce
	}
	vals := make(map[string]any, len(initialState))
	for k, v := range initialState {
		vals[k] = normalizeStateValue(v)
	}
	overlayPersistedState(vals, persistedUIStateJSON)
	return &WidgetState{
		visualID:       visualID,
		version:        version,
		values:         vals,
		rev:            ui.NewSignal(uint64(0)),
		boolSigs:       make(map[string]*ui.Signal[bool]),
		floatSigs:      make(map[string]*ui.Signal[float64]),
		strSigs:        make(map[string]*ui.Signal[string]),
		sortSigs:       make(map[string]*ui.Signal[tableSort]),
		fetcher:        fetcher,
		saveDebounce:   debounce,
		PendingConfirm: ui.NewSignal[*PendingPromptAction](nil),
	}
}

func overlayPersistedState(dst map[string]any, rawJSON string) {
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" || len(trimmed) > visual.MaxUIStateBytes {
		return
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil || parsed == nil {
		return
	}
	for k, v := range parsed {
		existing, ok := dst[k]
		if !ok {
			continue
		}
		nv := normalizeStateValue(v)
		if samePrimitiveKind(existing, nv) {
			dst[k] = nv
		}
	}
}

func normalizeStateValue(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case float32:
		return float64(x)
	default:
		return v
	}
}

func samePrimitiveKind(a, b any) bool {
	switch a.(type) {
	case bool:
		_, ok := b.(bool)
		return ok
	case string:
		_, ok := b.(string)
		return ok
	case float64:
		_, ok := b.(float64)
		return ok
	default:
		return false
	}
}

// Snapshot subscribes the active MyGo reactive scope to widget state changes
// and returns a copy of the current state map.
func (ws *WidgetState) Snapshot() map[string]any {
	_ = ws.rev.Get()
	return ws.SnapshotUntracked()
}

// SnapshotUntracked returns a copy of the current state map without subscribing.
func (ws *WidgetState) SnapshotUntracked() map[string]any {
	ws.mu.RLock()
	defer ws.mu.RUnlock()
	out := make(map[string]any, len(ws.values))
	for k, v := range ws.values {
		out[k] = v
	}
	return out
}

// Peek returns the current value for key without subscribing.
func (ws *WidgetState) Peek(key string) (any, bool) {
	ws.mu.RLock()
	defer ws.mu.RUnlock()
	v, ok := ws.values[key]
	return v, ok
}

// PeekString returns the string representation of key without subscribing.
func (ws *WidgetState) PeekString(key string) string {
	v, ok := ws.Peek(key)
	if !ok {
		return ""
	}
	if str, ok := v.(string); ok {
		return str
	}
	return fmt.Sprint(v)
}

// Set updates key in state, syncs any bound typed signals, notifies reactive
// readers, and schedules debounced persistence.
func (ws *WidgetState) Set(key string, val any) {
	nv := normalizeStateValue(val)
	ws.mu.Lock()
	if cur, ok := ws.values[key]; ok && stateValEqual(cur, nv) {
		ws.mu.Unlock()
		return
	}
	ws.values[key] = nv
	bs := ws.boolSigs[key]
	fs := ws.floatSigs[key]
	ss := ws.strSigs[key]
	ws.mu.Unlock()

	if bs != nil {
		if b, ok := nv.(bool); ok && bs.Peek() != b {
			bs.Set(b)
		}
	}
	if fs != nil {
		if f, ok := toFloat64(nv); ok && fs.Peek() != f {
			fs.Set(f)
		}
	}
	if ss != nil {
		if str, ok := nv.(string); ok && ss.Peek() != str {
			ss.Set(str)
		}
	}
	ws.rev.Set(ws.rev.Peek() + 1)
	ws.schedulePersist()
}

func (ws *WidgetState) syncFromSignal(key string, val any) {
	nv := normalizeStateValue(val)
	ws.mu.Lock()
	if cur, ok := ws.values[key]; ok && stateValEqual(cur, nv) {
		ws.mu.Unlock()
		return
	}
	ws.values[key] = nv
	ws.mu.Unlock()
	ws.rev.Set(ws.rev.Peek() + 1)
	ws.schedulePersist()
}

// BoolSignal returns a persistent *ui.Signal[bool] bound to state[key].
func (ws *WidgetState) BoolSignal(key string) *ui.Signal[bool] {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if sig, ok := ws.boolSigs[key]; ok {
		return sig
	}
	initVal, _ := ws.values[key].(bool)
	sig := ui.NewSignal(initVal)
	ws.boolSigs[key] = sig
	return sig
}

// FloatSignal returns a persistent *ui.Signal[float64] bound to state[key].
func (ws *WidgetState) FloatSignal(key string) *ui.Signal[float64] {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if sig, ok := ws.floatSigs[key]; ok {
		return sig
	}
	initVal, _ := toFloat64(ws.values[key])
	sig := ui.NewSignal(initVal)
	ws.floatSigs[key] = sig
	return sig
}

// StringSignal returns a persistent *ui.Signal[string] bound to state[key].
func (ws *WidgetState) StringSignal(key string) *ui.Signal[string] {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if sig, ok := ws.strSigs[key]; ok {
		return sig
	}
	initVal, _ := ws.values[key].(string)
	sig := ui.NewSignal(initVal)
	ws.strSigs[key] = sig
	return sig
}

func (ws *WidgetState) tableSortSignal(tableKey string) *ui.Signal[tableSort] {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if sig, ok := ws.sortSigs[tableKey]; ok {
		return sig
	}
	sig := ui.NewSignal(tableSort{})
	ws.sortSigs[tableKey] = sig
	return sig
}

func (ws *WidgetState) schedulePersist() {
	ws.mu.Lock()
	if ws.closed || ws.fetcher == nil || ws.visualID == "" {
		ws.mu.Unlock()
		return
	}
	if ws.saveTimer != nil {
		ws.saveTimer.Stop()
	}
	delay := ws.saveDebounce
	ws.saveTimer = time.AfterFunc(delay, ws.flushPersist)
	ws.mu.Unlock()
}

func (ws *WidgetState) flushPersist() {
	ws.mu.Lock()
	if ws.closed || ws.fetcher == nil {
		ws.mu.Unlock()
		return
	}
	raw, err := json.Marshal(ws.values)
	fetcher := ws.fetcher
	id := ws.visualID
	ws.mu.Unlock()
	if err != nil || len(raw) > visual.MaxUIStateBytes {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = fetcher.SaveUIState(ctx, id, string(raw))
}

// Close stops any pending persistence timer.
func (ws *WidgetState) Close() {
	ws.mu.Lock()
	ws.closed = true
	if ws.saveTimer != nil {
		ws.saveTimer.Stop()
		ws.saveTimer = nil
	}
	ws.mu.Unlock()
}

func stateValEqual(a, b any) bool {
	if fa, okA := toFloat64(a); okA {
		if fb, okB := toFloat64(b); okB {
			return fa == fb
		}
		return false
	}
	return a == b
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return n, true
	case float32:
		f := float64(n)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}
