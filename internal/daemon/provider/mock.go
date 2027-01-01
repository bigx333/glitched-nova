package provider

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"glitched-nova/internal/protocol"

	"github.com/google/uuid"
)

const MockDriverID = "mock"

// MockToolScript describes a deterministic tool call emitted during a scripted turn.
type MockToolScript struct {
	ItemID       string
	ToolName     string
	Kind         protocol.TurnItemKind
	Title        string
	InputSummary string
	OutputChunks []string
	TouchedPaths []string
	ExitCode     *int
	Error        string
}

// MockRequestScript describes an interactive permission or clarify prompt raised
// during a scripted turn. The turn blocks until RespondRequest is called or the
// turn/session is stopped.
type MockRequestScript struct {
	ID          string
	Kind        protocol.RuntimeRequestKind
	Title       string
	Description string
	ToolName    string
	Command     string
	TargetPath  string
	Questions   []protocol.ClarifyQuestion
	EnvFields   []protocol.EnvRequestField
	Reason      string
	OnceOnly    bool
	RawInput    bool
	ToolCallID  string
}

// MockTurnScript scripts the exact sequence of normalized events emitted when
// SendTurn is called on a MockSession.
type MockTurnScript struct {
	ReasoningChunks  []string
	TextChunks       []string
	Tools            []MockToolScript
	Requests         []MockRequestScript
	Usage            *protocol.TokenUsage
	Outcome          string // defaults to "settled"
	Error            string
	Limits           *RateLimitUpdate   // told before the turn ends
	LateLimits       *RateLimitUpdate   // told just after
	PromptSuggestion string             // optional suggestion emitted after a settled turn
	Background       []BackgroundWork   // left running when the turn ends
	Plans            []PlanUpdatedEvent // told before the turn ends
	StepDelay        time.Duration
	WaitUntilStopped bool          // blocks until StopTurn or Close
	StopDelay        time.Duration // with WaitUntilStopped: delay before the interrupted turn ends, like a real CLI winding down
	AckSteers        *bool
	DropSteers       bool // runtime discards each steer undelivered (EventSteerDropped)
	CrashAfterSteer  bool // exits session immediately on steer without acking
}

// MockRecordedResolution records a resolution submitted to RespondRequest.
type MockRecordedResolution struct {
	RequestID  string
	Resolution map[string]any
}

// MockAdapter is a deterministic, in-memory ProviderAdapter for fast
// orchestrator and UI tests.
type MockAdapter struct {
	mu           sync.Mutex
	driverID     string
	name         string
	capabilities protocol.ProviderCapabilities
	models       []protocol.ModelInfo
	probeInfo    *protocol.ProviderInfo
	probeErr     error
	scripts      []MockTurnScript
	sessions     []*MockSession
}

// MockLoginEnv is the variable that names the login of a MockAdapter's session.
const MockLoginEnv = "MOCK_LOGIN"

// LoginID implements LoginTeller. An empty variable is a login that nothing tells
// from others.
func (a *MockAdapter) LoginID(env map[string]string) string {
	if login, ok := env[MockLoginEnv]; ok {
		return login
	}
	return "mock"
}

// NewMockAdapter creates a MockAdapter preconfigured with sensible defaults and
// optional scripted turns.
func NewMockAdapter(scripts ...MockTurnScript) *MockAdapter {
	return &MockAdapter{
		driverID: MockDriverID,
		name:     "Mock Provider",
		capabilities: protocol.ProviderCapabilities{
			Streaming:       true,
			Reasoning:       true,
			ToolUse:         true,
			Images:          true,
			SteerInFlight:   true,
			StopTurnInPlace: true,
			ResumeSession:   true,
			ForkSession:     true,
			RollbackTurn:    true,
			DenyReason:      true,
			Prewarm:         true,
			PermissionModes: []string{
				string(protocol.PermissionSupervised),
				string(protocol.PermissionAutoEdit),
				string(protocol.PermissionFullAccess),
				string(protocol.PermissionPlan),
			},
			EffortLevels: []string{
				string(protocol.EffortLow),
				string(protocol.EffortMedium),
				string(protocol.EffortHigh),
			},
			NativePlanMode:    true,
			PromptSuggestions: true,
			SteerAttachments:  true,
		},
		models: []protocol.ModelInfo{
			{
				ID:              "mock-sonnet",
				ProviderID:      MockDriverID,
				Name:            "Mock Sonnet",
				Family:          "mock",
				ContextWindow:   200000,
				MaxOutputTokens: 32000,
				SupportsImages:  true,
				SupportsEffort:  true,
				Enabled:         true,
				Favorite:        true,
			},
		},
		scripts: scripts,
	}
}

func (m *MockAdapter) SetDriverID(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.driverID = id
	for i := range m.models {
		m.models[i].ProviderID = id
	}
}

func (m *MockAdapter) SetProbeInfo(info protocol.ProviderInfo, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := info
	m.probeInfo = &cp
	m.probeErr = err
}

func (m *MockAdapter) SetScripts(scripts ...MockTurnScript) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scripts = append([]MockTurnScript(nil), scripts...)
}

func (m *MockAdapter) SetCapabilities(caps protocol.ProviderCapabilities) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.capabilities = caps
}

func (m *MockAdapter) SetModels(models []protocol.ModelInfo) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.models = append([]protocol.ModelInfo(nil), models...)
}

func (m *MockAdapter) Sessions() []*MockSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*MockSession, len(m.sessions))
	copy(out, m.sessions)
	return out
}

func (m *MockAdapter) DriverID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.driverID
}

func (m *MockAdapter) Capabilities() protocol.ProviderCapabilities {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.capabilities
}

func (m *MockAdapter) Models(_ context.Context) ([]protocol.ModelInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]protocol.ModelInfo, len(m.models))
	copy(out, m.models)
	return out, nil
}

func (m *MockAdapter) Probe(_ context.Context) (protocol.ProviderInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.probeErr != nil {
		return protocol.ProviderInfo{}, m.probeErr
	}
	if m.probeInfo != nil {
		return *m.probeInfo, nil
	}
	now := time.Now().UTC()
	defaultModel := ""
	if len(m.models) > 0 {
		defaultModel = m.models[0].ID
	}
	models := make([]protocol.ModelInfo, len(m.models))
	copy(models, m.models)
	return protocol.ProviderInfo{
		ID:            m.driverID,
		Name:          m.name,
		BinaryPath:    "/mock/" + m.driverID,
		Version:       "mock-1.0.0",
		Available:     true,
		Authenticated: true,
		AccountLabel:  "mock@local",
		PlanLabel:     "local",
		DefaultModel:  defaultModel,
		Capabilities:  m.capabilities,
		Models:        models,
		CheckedAt:     &now,
	}, nil
}

func (m *MockAdapter) StartSession(ctx context.Context, req SessionRequest, ctrl *TurnControl) (Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ctrl == nil {
		ctrl = NewTurnControl(ctx)
	}
	m.mu.Lock()
	driverID := m.driverID
	scripts := append([]MockTurnScript(nil), m.scripts...)
	m.mu.Unlock()

	sid := req.ProviderSessionID
	resumed := sid != ""
	if sid == "" {
		sid = "mock_sess_" + uuid.NewString()
	}

	s := &MockSession{
		driverID:          driverID,
		req:               req,
		ctrl:              ctrl,
		providerSessionID: sid,
		scripts:           scripts,
		events:            make(chan AgentEvent, 256),
		done:              make(chan struct{}),
		pendingReqs:       make(map[string]chan map[string]any),
		steerCh:           make(chan RoutedSteer, 16),
	}
	s.promptSuggestionsEnabled.Store(req.PromptSuggestions)
	ctrl.SetStopHook(s.StopTurn)

	m.mu.Lock()
	m.sessions = append(m.sessions, s)
	m.mu.Unlock()

	s.emit(AgentEvent{
		Kind: EventSessionStarted,
		SessionStarted: &SessionStartedEvent{
			ProviderID:        driverID,
			ProviderSessionID: sid,
			Model:             normalizeWireModel(req.Model),
			Cwd:               req.Cwd,
			Resumed:           resumed,
		},
	})

	go func() {
		select {
		case <-ctrl.Context().Done():
			_ = s.Close()
		case <-s.done:
		}
	}()

	return s, nil
}

// MockSession is a deterministic Session returned by MockAdapter.StartSession.
type MockSession struct {
	driverID          string
	req               SessionRequest
	ctrl              *TurnControl
	providerSessionID string

	promptSuggestionsEnabled atomic.Bool

	mu          sync.Mutex
	scripts     []MockTurnScript
	turnIndex   int
	closed      bool
	stopCount   int
	sentTurns   []TurnInput
	steers      []RoutedSteer
	resolutions []MockRecordedResolution
	pendingReqs map[string]chan map[string]any
	turnDone    chan struct{}
	activeStop  chan struct{}
	steerCh     chan RoutedSteer
	takesNoSteer bool // Since its turn has come to its end.
	lateSteers   bool // See TakeLateSteers.
	resting     Resting

	emitMu       sync.RWMutex
	eventsClosed bool
	events       chan AgentEvent
	done         chan struct{}
	refuse       error
	planProblems map[protocol.PermissionMode]string
}

func (s *MockSession) Events() <-chan AgentEvent {
	return s.events
}

func (s *MockSession) ProviderSessionID() string {
	return s.providerSessionID
}

// SetPromptSuggestionsEnabled toggles prompt suggestions on the mock session.
func (s *MockSession) SetPromptSuggestionsEnabled(enabled bool) {
	s.promptSuggestionsEnabled.Store(enabled)
}

// PromptSuggestionsEnabled reports whether prompt suggestions are currently enabled on this mock session.
func (s *MockSession) PromptSuggestionsEnabled() bool {
	return s.promptSuggestionsEnabled.Load()
}

// EmitPromptSuggestion emits an explicit EventPromptSuggestion for testing.
func (s *MockSession) EmitPromptSuggestion(runID, text string) {
	s.emit(AgentEvent{
		Kind:  EventPromptSuggestion,
		RunID: runID,
		PromptSuggestion: &PromptSuggestionEvent{
			RunID: runID,
			Text:  text,
		},
	})
}

// Request returns the SessionRequest used to launch this mock session.
func (s *MockSession) Request() SessionRequest {
	return s.req
}

func (s *MockSession) SentTurns() []TurnInput {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TurnInput, len(s.sentTurns))
	copy(out, s.sentTurns)
	return out
}

func (s *MockSession) RecordedSteers() []RoutedSteer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RoutedSteer, len(s.steers))
	copy(out, s.steers)
	return out
}

func (s *MockSession) RecordedResolutions() []MockRecordedResolution {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]MockRecordedResolution, len(s.resolutions))
	copy(out, s.resolutions)
	return out
}

func (s *MockSession) StopCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopCount
}

func (s *MockSession) emit(ev AgentEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.ThreadID == "" {
		ev.ThreadID = s.req.ThreadID
	}
	if ev.RunID == "" {
		ev.RunID = s.req.RunID
	}

	s.emitMu.RLock()
	defer s.emitMu.RUnlock()
	if s.eventsClosed {
		return
	}
	select {
	case s.events <- ev:
	case <-s.done:
	}
}

func (s *MockSession) SendTurn(ctx context.Context, input TurnInput) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	if s.turnDone != nil {
		select {
		case <-s.turnDone:
		default:
			s.mu.Unlock()
			return ErrTurnInProgress
		}
	}
	s.sentTurns = append(s.sentTurns, input)
	var script MockTurnScript
	if s.turnIndex < len(s.scripts) {
		script = s.scripts[s.turnIndex]
	} else {
		script = MockTurnScript{
			TextChunks: []string{"mock reply: " + input.Text},
			Outcome:    "settled",
		}
	}
	s.turnIndex++
	s.takesNoSteer = false

	turnID := input.TurnID
	if turnID == "" {
		turnID = fmt.Sprintf("mock_turn_%d", s.turnIndex)
	}
	msgID := input.MessageID
	if msgID == "" {
		msgID = fmt.Sprintf("mock_msg_%d", s.turnIndex)
	}

	runID := strings.TrimSpace(input.RunID)
	if runID == "" {
		runID = s.req.RunID
	}

	stopCh := make(chan struct{})
	turnDone := make(chan struct{})
	s.activeStop = stopCh
	s.turnDone = turnDone
	s.mu.Unlock()

	s.ctrl.BeginTurn(turnID)

	if input.Compact {
		s.emit(AgentEvent{Kind: EventCompacted, Compacted: &CompactedEvent{Error: script.Error}})
		script = MockTurnScript{Usage: script.Usage, StepDelay: script.StepDelay, WaitUntilStopped: script.WaitUntilStopped}
	}
	go s.runTurn(runID, turnID, msgID, script, stopCh, turnDone)
	return nil
}

func (s *MockSession) runTurn(runID, turnID, msgID string, script MockTurnScript, stopCh <-chan struct{}, turnDone chan struct{}) {
	// The turn is over before EventTurnCompleted is visible, so a consumer that
	// sends the next turn as soon as it sees completion is not rejected.
	finish := sync.OnceFunc(func() {
		s.ctrl.EndTurn()
		close(turnDone)
	})
	defer finish()

	s.emit(AgentEvent{
		Kind: EventTurnStarted,
		TurnStarted: &TurnStartedEvent{
			TurnID:    turnID,
			MessageID: msgID,
		},
	})
	if s.ctrl.MarkTurnStarted(turnID) {
		s.emitTurnEnd(finish, turnID, msgID, "interrupted", nil, "")
		return
	}

	ackSteers := true
	if script.AckSteers != nil {
		ackSteers = *script.AckSteers
	}

	checkSteers := func() bool {
		for {
			select {
			case st := <-s.steerCh:
				if script.CrashAfterSteer {
					_ = s.Close()
					return true
				}
				s.settleSteer(st, script, ackSteers, turnID)
			default:
				return false
			}
		}
	}

	waitStep := func() string {
		if script.StepDelay <= 0 {
			if checkSteers() {
				return "aborted"
			}
			select {
			case <-s.done:
				return "aborted"
			case <-stopCh:
				return "interrupted"
			default:
				return ""
			}
		}
		timer := time.NewTimer(script.StepDelay)
		defer timer.Stop()
		for {
			select {
			case st := <-s.steerCh:
				if script.CrashAfterSteer {
					_ = s.Close()
					return "aborted"
				}
				s.settleSteer(st, script, ackSteers, turnID)
			case <-s.done:
				return "aborted"
			case <-stopCh:
				return "interrupted"
			case <-timer.C:
				return ""
			}
		}
	}

	for i, chunk := range script.ReasoningChunks {
		if outcome := waitStep(); outcome != "" {
			s.emitTurnEnd(finish, turnID, msgID, outcome, script.Usage, "")
			return
		}
		s.emit(AgentEvent{
			Kind: EventReasoningDelta,
			ReasoningDelta: &ReasoningDeltaEvent{
				MessageID: msgID,
				Index:     i,
				Delta:     chunk,
			},
		})
	}

	for _, tool := range script.Tools {
		if outcome := waitStep(); outcome != "" {
			s.emitTurnEnd(finish, turnID, msgID, outcome, script.Usage, "")
			return
		}
		itemID := tool.ItemID
		if itemID == "" {
			itemID = "item_" + uuid.NewString()
		}
		kind := tool.Kind
		if kind == "" {
			kind = classifyToolKind(tool.ToolName)
		}
		title := tool.Title
		if title == "" {
			title = tool.ToolName
		}
		s.emit(AgentEvent{
			Kind: EventToolCallUpdate,
			ToolCallUpdate: &ToolCallUpdateEvent{
				ItemID:       itemID,
				ToolCallID:   itemID,
				Kind:         kind,
				Phase:        protocol.TurnPhaseRunning,
				ToolName:     tool.ToolName,
				Title:        title,
				InputSummary: tool.InputSummary,
				TouchedPaths: tool.TouchedPaths,
			},
		})
		var offset int64
		var combined string
		for _, outChunk := range tool.OutputChunks {
			s.emit(AgentEvent{
				Kind: EventCommandOutputChunk,
				CommandOutputChunk: &CommandOutputChunkEvent{
					ItemID:     itemID,
					ToolCallID: itemID,
					Stream:     "stdout",
					Chunk:      outChunk,
					Offset:     offset,
				},
			})
			offset += int64(len(outChunk))
			combined += outChunk
		}
		phase := protocol.TurnPhaseDone
		if tool.Error != "" || (tool.ExitCode != nil && *tool.ExitCode != 0) {
			phase = protocol.TurnPhaseFailed
		}
		s.emit(AgentEvent{
			Kind: EventToolCallUpdate,
			ToolCallUpdate: &ToolCallUpdateEvent{
				ItemID:        itemID,
				ToolCallID:    itemID,
				Kind:          kind,
				Phase:         phase,
				ToolName:      tool.ToolName,
				Title:         title,
				InputSummary:  tool.InputSummary,
				OutputPreview: truncatePreview(combined, 500),
				TouchedPaths:  tool.TouchedPaths,
				ExitCode:      tool.ExitCode,
				Error:         tool.Error,
			},
		})
	}

	for _, req := range script.Requests {
		reqID := req.ID
		if reqID == "" {
			reqID = "mock_req_" + uuid.NewString()
		}
		resCh := make(chan map[string]any, 1)
		s.mu.Lock()
		s.pendingReqs[reqID] = resCh
		s.mu.Unlock()

		s.emit(AgentEvent{
			Kind: EventRuntimeRequest,
			RuntimeRequest: &RuntimeRequestEvent{
				Request: protocol.RuntimeRequest{
					ID:          reqID,
					ThreadID:    s.req.ThreadID,
					RunID:       s.req.RunID,
					Kind:        req.Kind,
					Status:      protocol.RequestStatusPending,
					Title:       req.Title,
					Description: req.Description,
					ToolName:    req.ToolName,
					Command:     req.Command,
					TargetPath:  req.TargetPath,
					Questions:   req.Questions,
					EnvFields:   req.EnvFields,
					Reason:      req.Reason,
					OnceOnly:    req.OnceOnly,
					RawInput:    req.RawInput,
					ToolCallID:  req.ToolCallID,
					CreatedAt:   time.Now().UTC(),
				},
			},
		})

		select {
		case <-resCh:
		case <-stopCh:
			s.emitTurnEnd(finish, turnID, msgID, "interrupted", script.Usage, "")
			return
		case <-s.done:
			s.emitTurnEnd(finish, turnID, msgID, "aborted", script.Usage, "")
			return
		}
	}

	for i, chunk := range script.TextChunks {
		if outcome := waitStep(); outcome != "" {
			s.emitTurnEnd(finish, turnID, msgID, outcome, script.Usage, "")
			return
		}
		s.emit(AgentEvent{
			Kind: EventTextDelta,
			TextDelta: &TextDeltaEvent{
				MessageID: msgID,
				Index:     i,
				Delta:     chunk,
			},
		})
	}

	if script.WaitUntilStopped {
		for {
			select {
			case st := <-s.steerCh:
				if script.CrashAfterSteer {
					_ = s.Close()
					return
				}
				s.settleSteer(st, script, ackSteers, turnID)
			case <-stopCh:
				select {
				case <-time.After(script.StopDelay):
				case <-s.done:
				}
				s.emitTurnEnd(finish, turnID, msgID, "interrupted", script.Usage, "")
				return
			case <-s.done:
				s.emitTurnEnd(finish, turnID, msgID, "aborted", script.Usage, "")
				return
			}
		}
	}

	s.mu.Lock()
	s.takesNoSteer = true
	s.mu.Unlock()
	if checkSteers() {
		return
	}

	if script.Usage != nil {
		s.emit(AgentEvent{
			Kind:        EventUsageUpdate,
			UsageUpdate: &UsageUpdateEvent{Usage: *script.Usage},
		})
	}

	for _, plan := range script.Plans {
		s.emit(AgentEvent{Kind: EventPlanUpdated, PlanUpdated: &plan})
	}

	s.emit(AgentEvent{Kind: EventBackgroundWork, BackgroundWork: script.Background})
	outcome := script.Outcome
	if outcome == "" {
		outcome = "settled"
	}
	if script.Error != "" && outcome == "settled" {
		outcome = "error"
	}
	if script.Limits != nil {
		s.emit(AgentEvent{Kind: EventUsageLimits, UsageLimits: script.Limits})
	}
	s.emitTurnEnd(finish, turnID, msgID, outcome, script.Usage, script.Error)
	if script.LateLimits != nil {
		s.emit(AgentEvent{Kind: EventUsageLimits, UsageLimits: script.LateLimits})
	}
	if outcome == "settled" && script.PromptSuggestion != "" && s.promptSuggestionsEnabled.Load() {
		s.emit(AgentEvent{
			Kind:  EventPromptSuggestion,
			RunID: runID,
			PromptSuggestion: &PromptSuggestionEvent{
				RunID: runID,
				Text:  script.PromptSuggestion,
			},
		})
	}
}

// settleSteer acks a steer the turn received, drops it, or (AckSteers=false)
// leaves it unacked in the ledger.
func (s *MockSession) settleSteer(st RoutedSteer, script MockTurnScript, ackSteers bool, turnID string) {
	switch {
	case script.DropSteers:
		if dropped, ok := s.ctrl.AckSteer(st.ID); ok {
			s.emit(AgentEvent{Kind: EventSteerDropped, SteerDropped: &SteerDroppedEvent{Steer: dropped, State: "cancelled"}})
		}
	case ackSteers:
		s.ctrl.AckSteer(st.ID)
		s.emit(AgentEvent{
			Kind: EventSteered,
			Steered: &SteeredEvent{
				SteerID: st.ID,
				Text:    st.Text,
				TurnID:  turnID,
			},
		})
	}
}

func (s *MockSession) emitTurnEnd(finish func(), turnID, msgID, outcome string, usage *protocol.TokenUsage, errText string) {
	finish()
	s.emit(AgentEvent{
		Kind: EventTurnCompleted,
		TurnCompleted: &TurnCompletedEvent{
			TurnID:    turnID,
			MessageID: msgID,
			Outcome:   outcome,
			Usage:     usage,
			Error:     errText,
		},
	})
}

// TakeLateSteers has the session take steers while it has no turn, for a test that plays
// a turn of the provider's own.
func (s *MockSession) TakeLateSteers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lateSteers = true
}

func (s *MockSession) Steer(ctx context.Context, steerID, text string, attachments []TurnAttachment) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	if s.takesNoSteer && !s.lateSteers {
		s.mu.Unlock()
		return ErrNoActiveTurn
	}
	entry := s.ctrl.RecordSteer(steerID, text, attachments)
	sent := entry
	sent.Text = text
	s.steers = append(s.steers, sent)
	select {
	case s.steerCh <- entry: // In the lock: a turn about to end sees it, or takes none.
		s.mu.Unlock()
		return nil
	default:
		s.mu.Unlock()
	}

	select {
	case s.steerCh <- entry:
		return nil
	case <-s.done:
		return ErrSessionClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *MockSession) StopTurn(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	s.stopCount++
	stopCh := s.activeStop
	s.activeStop = nil
	s.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	return nil
}

func (s *MockSession) RespondRequest(ctx context.Context, reqID string, resolution map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if err := s.refuse; err != nil {
		s.mu.Unlock()
		return err
	}
	ch, ok := s.pendingReqs[reqID]
	if ok {
		delete(s.pendingReqs, reqID)
		cp := make(map[string]any, len(resolution))
		for k, v := range resolution {
			cp[k] = v
		}
		s.resolutions = append(s.resolutions, MockRecordedResolution{
			RequestID:  reqID,
			Resolution: cp,
		})
	}
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrRequestNotFound, reqID)
	}
	ch <- resolution
	return nil
}

func (s *MockSession) Close() error {
	s.mu.Lock()
	already := s.closed
	s.closed = true
	turnDone := s.turnDone
	s.mu.Unlock()

	if !already {
		close(s.done)
	}
	if turnDone != nil {
		<-turnDone
	}

	s.emitMu.Lock()
	if !s.eventsClosed {
		s.eventsClosed = true
		close(s.events)
	}
	s.emitMu.Unlock()
	return nil
}

// CompactSupport lets tests compact a mock conversation.
func (a *MockAdapter) CompactSupport() CompactSupport { return CompactSupport{Instructions: true} }

// Emit has the session report ev by itself, outside a turn.
func (s *MockSession) Emit(ev AgentEvent) { s.emit(ev) }

// RefuseAnswers has every answer to a request fail with err.
func (s *MockSession) RefuseAnswers(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = err
}

// SetPlanAccessProblem scripts what PlanAccessProblem says about access.
func (s *MockSession) SetPlanAccessProblem(access protocol.PermissionMode, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.planProblems = map[protocol.PermissionMode]string{access: why}
}

// PlanAccessProblem implements PlanAccessSession.
func (s *MockSession) PlanAccessProblem(access protocol.PermissionMode) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.planProblems[access]
}

// SetRest scripts what the session says about being ended.
func (s *MockSession) SetRest(r Resting) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resting = r
}

// Rest says what SetRest was given.
func (s *MockSession) Rest() Resting {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resting
}
