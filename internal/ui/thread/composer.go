// Package thread implements Nova's Home (/new) hero composer, Thread Chat
// virtualized streaming timeline, inline RuntimeRequest takeover cards
// (Clarify, Permission, Environment), MessageQueue, rich multiline Composer
// with @ mentions, / slash commands, model/effort pickers, ContextMeter, and
// ComposerFooter.
//
// Strictly zero transient MyGo ui.* build values are stored in structs,
// globals, or goroutines.
package thread

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const maxAttachmentBytes = 16 << 20 // 16 MiB

// attachmentUploader is optionally implemented by state.Backend adapters that
// upload raw attachment bytes to novad's /api/attachments endpoint.
type attachmentUploader interface {
	UploadAttachment(ctx context.Context, threadID, filename, mimeType string, data []byte) (protocol.Attachment, error)
}

type readerAttachmentUploader interface {
	UploadAttachment(ctx context.Context, threadID, filename, mimeType string, body io.Reader) (*protocol.Attachment, error)
}

// composerAttachment is a file or media item staged in the composer before sending.
type composerAttachment struct {
	ID       string
	Filename string
	Path     string
	MimeType string
	Size     int64
	Thumb    *ui.Bitmap // preview of an image attachment; nil shows a chip
}

// composerEnvDraft holds a pending environment variable added via the composer + menu.
type composerEnvDraft struct {
	Key    string
	Value  string
	Secret bool
}

// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
// composerState holds persistent per-composer state stored via ui.Local.
// All fields are plain Go types or non-transient ui.Handle values.
type composerState struct {
	Initialized            bool
	UserPickedModel        bool
	UserPickedPerm         bool
	UserPickedSpeed        bool
	SkipPersistDefaultPerm bool
	Draft                  string
	ProviderID             string
	ModelID                string
	Effort                 protocol.ReasoningEffort
	Speed                  protocol.ModelSpeed
	SpeedChangedAt         time.Time
	PermissionMode         protocol.PermissionMode
	Attachments            []composerAttachment
	EnvVars                []composerEnvDraft
	FolderID               string
	TagIDs                 []string

	// HomeView-specific launch configuration
	Launching               bool
	HostID                  string
	HostProvidersRequested  map[string]bool
	ProjectID               string
	RunOn                   string // "worktree" | "checkout" | "existing_worktree" | "scratch"
	WorktreePath            string
	Branch                  string
	UserPickedBranch        bool // Branch is an explicit base-branch pick, not a resolved default
	SkipProjectSetup        bool
	RequireProject          bool
	ShowCustomWorktreeInput bool

	// Live Markdown styling of Draft, cached by text.
	markdown composerMarkdownCache

	// Inline drawers / popovers
	ShowAttachBar     bool
	AttachPathText    string
	PendingUploads    int // attachment uploads queued or in flight; sending waits for them
	uploadQueue       []queuedUpload
	uploadRunning     bool
	ShowEnvPanel      bool
	NewEnvKey         string
	NewEnvVal         string
	NewEnvSecret      bool
	ShowContextPop    bool
	ShowBranchMenu    bool
	ShowModelPop      bool
	ActiveModelFamily string
	ShowAccessPop     bool
	AccessChangedAt   time.Time
	AccessChangedMode protocol.PermissionMode

	// Real @ file mention RPC cache & debounce state
	MentionCache       map[string][]string
	MentionInFlightKey string
	MentionBackendErr  bool
	MentionSeq         uint64
	MentionLastReqAt   time.Time

	// Real git.branches RPC cache per workspace root / thread
	BranchCache       map[string]protocol.GitBranchesResult
	BranchInFlightKey string
	BranchFailedKeys  map[string]bool

	// Lazy prompt suggestion hydration & caret placement state
	PromptSugHydrated    map[string]bool
	PromptSugInFlightKey string
	PendingCaretEnd      bool

	// Non-transient MyGo handles
	InputHandle   ui.Handle
	AttachHandle  ui.Handle
	ContextHandle ui.Handle
}

type composerStateKey struct{}

// composerOptions configures how renderComposer behaves for HomeView vs ChatView.
type composerOptions struct {
	KeyPrefix         string
	ThreadID          string // empty for HomeView
	IsHome            bool
	IsRunning         bool
	Disabled          bool
	KeepDraftOnSubmit bool
	SubmitLabel       string
	Placeholder       string
	OnSubmit          func(text string)
	OnStop            func()
	OnCompact         func()
	OnFork            func()
	OnRollback        func(checkpointID string)
}

type providerModelGroup struct {
	ProviderID    string
	ProviderName  string
	DefaultModel  string
	Available     bool
	Authenticated bool
	LocalOnly     bool
	EffortLevels  []string
	Models        []protocol.ModelInfo
}

type slashCommandSpec struct {
	Command      string
	Label        string
	Description  string
	Icon         string
	ThreadOnly   bool
	IsSkill      bool
	SkillName    string
	SkillContent string
}

var builtinSlashCommands = []slashCommandSpec{
	{Command: "/compact", Label: "Compact context", Description: "Summarize earlier turns to free context window", Icon: "arrow.down.right.and.arrow.up.left", ThreadOnly: true},
	{Command: "/clear", Label: "Clear draft", Description: "Reset the current composer input", Icon: "xmark"},
	{Command: "/plan", Label: "Plan mode", Description: "Toggle read-only planning mode for this thread", Icon: "doc.text"},
	{Command: "/diff", Label: "Open diffs", Description: "Open or focus the Diffs pane", Icon: "doc.on.doc", ThreadOnly: true},
	{Command: "/files", Label: "Open files", Description: "Browse repository files in the Files pane", Icon: "folder", ThreadOnly: true},
	{Command: "/shell", Label: "Open terminal", Description: "Launch a local PTY shell tab", Icon: "terminal", ThreadOnly: true},
	{Command: "/review", Label: "Code review", Description: "Insert a structured code review prompt", Icon: "magnifyingglass"},
	{Command: "/fork", Label: "Fork thread", Description: "Fork conversation into a new thread", Icon: "arrow.triangle.branch", ThreadOnly: true},
	{Command: "/rollback", Label: "Rollback turn", Description: "Restore workspace to latest turn checkpoint", Icon: "arrow.uturn.backward", ThreadOnly: true},
}

type mentionCandidate struct {
	Label string
	Value string
	Kind  string // "file" | "symbol" | "thread"
	Icon  string
}

// runBackend executes an RPC call off the UI thread when attached to a live
// window (marshaling apply via st.Dispatch), or synchronously in headless
// ui.NewTester runs so tests remain deterministic and race-free.
func runBackend(st *state.AppState, work func(ctx context.Context) error, apply func(err error)) {
	runBackendWithTimeout(st, 20*time.Second, work, apply)
}

func runBackendWithTimeout(st *state.AppState, timeout time.Duration, work func(ctx context.Context) error, apply func(err error)) {
	if st == nil {
		return
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if st.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := work(ctx)
		if apply != nil {
			apply(err)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		err := work(ctx)
		if apply != nil {
			st.Dispatch(func() {
				apply(err)
			})
		}
	}()
}

// groupedProviders returns providers and live-discovered models strictly from
// AppState (hydrated from daemon CLI probes). Never fabricates hardcoded models.
func groupedProviders(st *state.AppState) []providerModelGroup {
	return groupedProvidersForHost(st, "")
}

// groupedProvidersForHost returns providers and live-discovered models scoped to
// hostID, falling back cleanly to local models when hostID is local, empty, or
// has not yet reported remote models.
func groupedProvidersForHost(st *state.AppState, hostID string) []providerModelGroup {
	byProv := make(map[string]*providerModelGroup)
	order := make([]string, 0, 4)

	ensureGroup := func(id, name, defModel string, avail, auth bool) *providerModelGroup {
		labName := theme.LabName(id)
		if labName == "" {
			labName = strings.TrimSpace(name)
		}
		if g, ok := byProv[id]; ok {
			if labName != "" {
				g.ProviderName = labName
			}
			if defModel != "" && g.DefaultModel == "" {
				g.DefaultModel = defModel
			}
			return g
		}
		g := &providerModelGroup{
			ProviderID:    id,
			ProviderName:  labName,
			DefaultModel:  defModel,
			Available:     avail,
			Authenticated: auth,
		}
		byProv[id] = g
		order = append(order, id)
		return g
	}

	if st != nil {
		provs := st.ProvidersForHost(hostID)
		models := st.ModelsForHost(hostID)
		if len(provs) == 0 && len(models) == 0 && st.IsRemoteHost(hostID) {
			provs = st.ProvidersForHost("")
			models = st.ModelsForHost("")
		}
		for _, pr := range provs {
			g := ensureGroup(pr.ID, pr.Name, pr.DefaultModel, pr.Available, pr.Authenticated)
			if len(pr.Capabilities.EffortLevels) > 0 && len(g.EffortLevels) == 0 {
				g.EffortLevels = slices.Clone(pr.Capabilities.EffortLevels)
			}
			for _, m := range pr.Models {
				if m.ID != "" && m.Enabled {
					g.Models = append(g.Models, m)
				}
			}
		}
		for _, m := range models {
			if m.ID == "" || !m.Enabled {
				continue
			}
			provID := m.ProviderID
			if provID == "" {
				provID = "claude"
			}
			g := ensureGroup(provID, "", "", true, true)
			if !slices.ContainsFunc(g.Models, func(x protocol.ModelInfo) bool { return x.ID == m.ID }) {
				g.Models = append(g.Models, m)
			}
		}
	}

	out := make([]providerModelGroup, 0, len(order))
	for _, id := range order {
		out = append(out, *byProv[id])
	}
	return out
}

func activeHostForComposer(st *state.AppState, cs *composerState, threadID string) string {
	if threadID != "" && st != nil {
		if th, ok := st.FindThread(threadID); ok && th.HostID != "" {
			return th.HostID
		}
	}
	if cs != nil {
		return cs.HostID
	}
	return ""
}

func isDefaultProviderModel(g providerModelGroup, m protocol.ModelInfo) bool {
	if g.DefaultModel != "" {
		return m.ID == g.DefaultModel
	}
	return slices.Contains(m.Tags, "default")
}

func modelExistsInGroups(groups []providerModelGroup, providerID, modelID string) bool {
	if modelID == "" {
		return false
	}
	for _, g := range groups {
		if providerID != "" && g.ProviderID != providerID {
			continue
		}
		if slices.ContainsFunc(g.Models, func(m protocol.ModelInfo) bool { return m.ID == modelID }) {
			return true
		}
	}
	return false
}

func providerForModel(groups []providerModelGroup, modelID string) string {
	if modelID == "" {
		return ""
	}
	for _, g := range groups {
		if slices.ContainsFunc(g.Models, func(m protocol.ModelInfo) bool { return m.ID == modelID }) {
			return g.ProviderID
		}
	}
	return ""
}

func pickDefaultProviderModel(groups []providerModelGroup, preferredProviderID string) (providerID, modelID string, ok bool) {
	pickFrom := func(g providerModelGroup) (string, string, bool) {
		if len(g.Models) == 0 {
			return "", "", false
		}
		if g.DefaultModel != "" && slices.ContainsFunc(g.Models, func(m protocol.ModelInfo) bool { return m.ID == g.DefaultModel }) {
			return g.ProviderID, g.DefaultModel, true
		}
		for _, m := range g.Models {
			if slices.Contains(m.Tags, "default") {
				return g.ProviderID, m.ID, true
			}
		}
		return g.ProviderID, g.Models[0].ID, true
	}

	if preferredProviderID != "" {
		for _, g := range groups {
			if g.ProviderID == preferredProviderID {
				if pid, mid, found := pickFrom(g); found {
					return pid, mid, true
				}
			}
		}
	}
	// Prefer authenticated & available providers first.
	for _, g := range groups {
		if g.Available && g.Authenticated {
			if pid, mid, found := pickFrom(g); found {
				return pid, mid, true
			}
		}
	}
	// Fall back to any provider with discovered models.
	for _, g := range groups {
		if pid, mid, found := pickFrom(g); found {
			return pid, mid, true
		}
	}
	// If an authenticated provider returned 0 models, select it provider-scoped.
	if preferredProviderID != "" {
		for _, g := range groups {
			if g.ProviderID == preferredProviderID && g.Available && g.Authenticated {
				return g.ProviderID, "", true
			}
		}
	}
	for _, g := range groups {
		if g.Available && g.Authenticated {
			return g.ProviderID, "", true
		}
	}
	return "", "", false
}

func resolveComposerDefaults(cs *composerState, st *state.AppState, threadID string) {
	if !cs.Initialized {
		cs.Initialized = true
		cs.RunOn = "worktree"
		cs.Branch = "main"
		cs.Effort = protocol.EffortMedium
		cs.PermissionMode = protocol.PermissionSupervised

		if st != nil {
			if st.Preferences.DefaultProviderID != "" {
				cs.ProviderID = st.Preferences.DefaultProviderID
			}
			if st.Preferences.DefaultModelID != "" {
				cs.ModelID = st.Preferences.DefaultModelID
			}
			if st.Preferences.DefaultEffort != "" {
				cs.Effort = st.Preferences.DefaultEffort
			}
			if st.Preferences.DefaultPermissions != "" {
				cs.PermissionMode = st.Preferences.DefaultPermissions
			}
			if threadID != "" {
				if th, ok := st.FindThread(threadID); ok {
					if th.ProviderID != "" {
						cs.ProviderID = th.ProviderID
					}
					if th.ModelID != "" {
						cs.ModelID = th.ModelID
					}
					if th.Effort != "" {
						cs.Effort = th.Effort
					}
					if th.Speed != "" {
						cs.Speed = th.Speed
					}
					if th.PermissionMode != "" {
						cs.PermissionMode = th.PermissionMode
					}
					if th.FolderID != "" {
						cs.FolderID = th.FolderID
					}
					if len(th.Tags) > 0 {
						cs.TagIDs = slices.Clone(th.Tags)
					}
				}
			} else if hostProjs := st.ProjectsForHost(cs.HostID); len(hostProjs) > 0 {
				cs.ProjectID = hostProjs[0].ID
				if hostProjs[0].DefaultBranch != "" {
					cs.Branch = hostProjs[0].DefaultBranch
				}
			}
		}
	}

	// Keep permission mode synced with thread / preferences before manual override.
	if !cs.UserPickedPerm && st != nil {
		if threadID != "" {
			if th, ok := st.FindThread(threadID); ok && th.PermissionMode != "" {
				cs.PermissionMode = th.PermissionMode
			}
		} else if st.Preferences.DefaultPermissions != "" {
			cs.PermissionMode = st.Preferences.DefaultPermissions
		}
	}

	// Keep speed synced with thread before manual override.
	if !cs.UserPickedSpeed && st != nil && threadID != "" && cs.Speed == protocol.ModelSpeedStandard {
		if th, ok := st.FindThread(threadID); ok && th.Speed != "" {
			cs.Speed = th.Speed
		}
	}

	if st == nil {
		return
	}
	if cs.UserPickedModel {
		if threadID == "" && st.IsCloudProviderHost(cs.HostID) && cs.ProviderID != "" {
			groups := groupedProvidersForHost(st, cs.HostID)
			if len(groups) > 0 && !slices.ContainsFunc(groups, func(g providerModelGroup) bool { return g.ProviderID == cs.ProviderID }) {
				cs.UserPickedModel = false
			} else {
				return
			}
		} else {
			return
		}
	}

	// Keep model/provider synced when daemon hydration or a CLI probe completes
	// after the initial render pass.
	if threadID != "" {
		if th, ok := st.FindThread(threadID); ok {
			if cs.ProviderID == "" && th.ProviderID != "" {
				cs.ProviderID = th.ProviderID
			}
			if cs.ModelID == "" && th.ModelID != "" {
				cs.ModelID = th.ModelID
			}
		}
	} else {
		if cs.ProviderID == "" && st.Preferences.DefaultProviderID != "" {
			cs.ProviderID = st.Preferences.DefaultProviderID
		}
		if cs.ModelID == "" && st.Preferences.DefaultModelID != "" {
			cs.ModelID = st.Preferences.DefaultModelID
		}
	}

	hostID := activeHostForComposer(st, cs, threadID)
	groups := groupedProvidersForHost(st, hostID)
	if len(groups) == 0 {
		return
	}

	// Fill missing ProviderID when a concrete model matches a known provider.
	if cs.ModelID != "" && cs.ProviderID == "" {
		if pid := providerForModel(groups, cs.ModelID); pid != "" {
			cs.ProviderID = pid
		}
	}

	// Auto-select a real (ProviderID, ModelID) when unset, or when HomeView has
	// a stale/legacy/host-incompatible model or provider ID.
	hasAnyModels := slices.ContainsFunc(groups, func(g providerModelGroup) bool { return len(g.Models) > 0 })
	providerMissing := cs.ProviderID != "" && !slices.ContainsFunc(groups, func(g providerModelGroup) bool { return g.ProviderID == cs.ProviderID })
	needsAutoPick := cs.ModelID == "" || (threadID == "" && ((hasAnyModels && !modelExistsInGroups(groups, cs.ProviderID, cs.ModelID)) || providerMissing))
	if needsAutoPick {
		preferred := cs.ProviderID
		if preferred == "" {
			preferred = st.Preferences.DefaultProviderID
		}
		if pid, mid, ok := pickDefaultProviderModel(groups, preferred); ok {
			cs.ProviderID = pid
			cs.ModelID = mid
		}
	}

	if cs.Speed != protocol.ModelSpeedStandard && modelExistsInGroups(groups, cs.ProviderID, cs.ModelID) {
		if !slices.Contains(supportedSpeedsForModel(groups, cs.ProviderID, cs.ModelID), cs.Speed) {
			cs.Speed = protocol.ModelSpeedStandard
		}
	}
}

// ModelDisplayNameForHost returns the human-readable model label for hostID,
// providerID, and modelID using live discovered provider models.
func ModelDisplayNameForHost(st *state.AppState, hostID, providerID, modelID string) string {
	return modelDisplayNameForHost(st, hostID, providerID, modelID)
}

func modelDisplayName(st *state.AppState, providerID, modelID string) string {
	return modelDisplayNameForHost(st, "", providerID, modelID)
}

func modelDisplayNameForHost(st *state.AppState, hostID, providerID, modelID string) string {
	trimmed := strings.TrimSpace(modelID)
	groups := groupedProvidersForHost(st, hostID)
	if trimmed != "" && !strings.EqualFold(trimmed, "default") && !strings.EqualFold(trimmed, "cli default") {
		for _, g := range groups {
			if providerID != "" && g.ProviderID != providerID {
				continue
			}
			for _, m := range g.Models {
				if m.ID == trimmed {
					if m.Name != "" {
						return m.Name
					}
					return m.ID
				}
			}
		}
		for _, g := range groups {
			for _, m := range g.Models {
				if m.ID == trimmed {
					if m.Name != "" {
						return m.Name
					}
					return m.ID
				}
			}
		}
		return trimmed
	}
	if providerID != "" {
		if lab := theme.LabName(providerID); lab != "" {
			return lab + " Default"
		}
		for _, g := range groups {
			if g.ProviderID == providerID {
				return g.ProviderName + " Default"
			}
		}
		return strings.ToUpper(providerID[:1]) + providerID[1:] + " Default"
	}
	if st != nil && st.ProvidersLoading {
		return "Loading models…"
	}
	return "Select model"
}

func refreshComposerModels(st *state.AppState, hostID string) {
	if st == nil || st.Backend == nil {
		return
	}
	st.ProvidersLoading = true
	var res protocol.ProviderListResult
	runBackend(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProviderProbe, protocol.ProviderProbeParams{HostID: hostID}, &res); err == nil {
			return nil
		}
		if st.IsRemoteHost(hostID) {
			return st.Backend.Call(ctx, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hostID}, &res)
		}
		listed, err := st.Backend.ListProviders(ctx)
		if err != nil {
			return err
		}
		res = listed
		return nil
	}, func(err error) {
		st.ProvidersLoading = false
		if err != nil {
			st.PushToast(state.ToastError, "Model refresh failed", err.Error())
			return
		}
		if st.IsRemoteHost(hostID) {
			st.SetHostProviders(hostID, res.Providers)
			st.PushToast(state.ToastSuccess, "Models refreshed", fmt.Sprintf("Loaded %d models on %s", len(st.ModelsForHost(hostID)), st.HostDisplayName(hostID)))
			return
		}
		st.SetProviders(res.Providers)
		st.PushToast(state.ToastSuccess, "Models refreshed", fmt.Sprintf("Loaded %d live CLI models", len(st.Models)))
	})
}

// renderMessageQueue renders queued follow-up messages waiting while an agent run is active.
func renderMessageQueue(st *state.AppState, threadID string) ui.Element {
	if st == nil || threadID == "" {
		return ui.Element{}
	}
	rawQueued := st.QueuedMessages[threadID]
	queued := make([]protocol.QueuedMessage, 0, len(rawQueued))
	for _, qm := range rawQueued {
		if strings.EqualFold(strings.TrimSpace(qm.Mode), protocol.QueuedMessageModeNotification) {
			continue
		}
		queued = append(queued, qm)
	}
	if len(queued) == 0 {
		return ui.Element{}
	}
	p := theme.Current()

	box := theme.CardSurface(ui.Column().Key("msg-queue-"+threadID), p).
		FillWidth().
		Padding(theme.Space8, theme.Space8).
		Gap(theme.Space4).
		Shrink(0)

	box.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space4)).Children(func() {
			theme.Icon("tray.full", 12, p.TextMuted)
			theme.Label(theme.SmallStrong, fmt.Sprintf("Queued follow-ups (%d)", len(queued)), p.Text).SingleLine()
			ui.Spacer()
			theme.Label(theme.Small, "Runs next when current turn settles", p.TextMuted).SingleLine()
		})

		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for i, item := range queued {
			qm := item
			idx := i
			ui.Row().Key("qrow-"+qm.ID).
				Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space4), style.Radius(theme.RowRadius), style.Align(style.Center), style.Gap(theme.Space8)).
				Children(func() {
					theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d", idx+1), p.TextFaint)).SingleLine().Width(14).Shrink(0)
					theme.Label(theme.Body, strings.TrimSpace(qm.Text), p.Text).SingleLine().Grow(1).Shrink(1).MinWidth(0)
					theme.Button("qsend-"+qm.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "bolt", Label: "Send now"}).
						OnClick(func() { steerQueuedMessage(st, threadID, qm) })
					cancelBtn := theme.ButtonFrame("qcancel-"+qm.ID, theme.ButtonGhost, theme.SizeCompact, false).
						Label("Cancel queued message")
					cancelBtn.OnClick(func() { cancelQueuedMessage(st, threadID, qm.ID) })
					cancelBtn.Children(func() { ui.Text("Cancel").Style(style.SingleLine(true)) })
				})
		}
	})
	return box
}

// composerCanSteer reports whether the thread's provider can take a message
// into its running turn (ProviderCapabilities.SteerInFlight). While a turn is
// running the hub steers into that turn's provider, so the composer's provider
// pick only applies when the thread is idle.
func composerCanSteer(st *state.AppState, cs *composerState, threadID string) bool {
	if st == nil {
		return false
	}
	provID := ""
	th, ok := st.FindThread(threadID)
	running := ok && th != nil && (th.ActiveRunID != "" || th.Status == protocol.ThreadStatusWorking)
	if running {
		provID = th.ProviderID
	}
	if provID == "" && cs != nil {
		provID = cs.ProviderID
	}
	if provID == "" && ok && th != nil {
		provID = th.ProviderID
	}
	if provID == "" {
		return false
	}
	hostID := activeHostForComposer(st, cs, threadID)
	provs := st.ProvidersForHost(hostID)
	if len(provs) == 0 && st.IsRemoteHost(hostID) {
		provs = st.ProvidersForHost("")
	}
	for _, pr := range provs {
		if pr.ID == provID {
			return pr.Capabilities.SteerInFlight
		}
	}
	return false
}

// busyDeliveryFor picks how a message sent while the agent is busy is
// delivered: "steer" by default when the provider supports it, otherwise
// "queue" (or when the user chose Queue).
func busyDeliveryFor(st *state.AppState, cs *composerState, threadID string) string {
	if !composerCanSteer(st, cs, threadID) || st.Preferences.QueueWhileBusy() {
		return "queue"
	}
	return "steer"
}

func steerQueuedMessage(st *state.AppState, threadID string, qm protocol.QueuedMessage) {
	if st == nil {
		return
	}
	st.QueuedMessages[threadID] = slices.DeleteFunc(st.QueuedMessages[threadID], func(x protocol.QueuedMessage) bool {
		return x.ID == qm.ID
	})
	// Append steered message optimistically to timeline.
	now := time.Now()
	st.ActiveMessages[threadID] = append(st.ActiveMessages[threadID], protocol.Message{
		ID:        "msg-steer-" + qm.ID,
		ThreadID:  threadID,
		Role:      protocol.RoleUser,
		Status:    "complete",
		Text:      qm.Text,
		CreatedAt: now,
		UpdatedAt: now,
	})
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageQueueNow, protocol.MessageQueueItemParams{
			ThreadID: threadID,
			ItemID:   qm.ID,
		}, nil)
	}, nil)
}

func cancelQueuedMessage(st *state.AppState, threadID, itemID string) {
	if st == nil {
		return
	}
	st.QueuedMessages[threadID] = slices.DeleteFunc(st.QueuedMessages[threadID], func(x protocol.QueuedMessage) bool {
		return x.ID == itemID
	})
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{
			ThreadID: threadID,
			ItemID:   itemID,
		}, nil)
	}, nil)
}

// renderComposer builds the composer card shared by HomeView and ChatView.
func renderComposer(st *state.AppState, cs *composerState, opts composerOptions) ui.Element {
	c := ui.Current()
	p := threadPalette(st)
	tk := novaStyle(p)
	reduceMotion := c.Preferences().ReduceMotion
	resolveComposerDefaults(cs, st, opts.ThreadID)

	isCaptain := false
	if st != nil && opts.ThreadID != "" {
		if th, ok := st.FindThread(opts.ThreadID); ok && th != nil && th.Kind == protocol.ThreadKindCaptain {
			isCaptain = true
			cs.PermissionMode = protocol.PermissionFullAccess
			cs.UserPickedPerm = true
		}
	}

	// Best-effort lazy hydration of prompt prediction when opening an idle thread.
	ensurePromptSuggestionLoaded(st, cs, opts)
	offeredSuggestion := activeComposerPromptSuggestion(st, cs, opts)

	// Cmd+. stops an active run in a thread.
	if opts.IsRunning && opts.OnStop != nil {
		// TODO(mygo 1.0): c.OnWindowShortcut is gone: ui.Shortcut(mods, key, fn), for as long as the component is shown
		c.OnWindowShortcut(ui.Cmd, ui.KeyPeriod, opts.OnStop)
	}

	// submitBlocked reports (and toasts) why the composer cannot send right
	// now. Callers check it before clearing the text field so a blocked send
	// keeps the draft and attachments.
	submitBlocked := func() bool {
		if opts.Disabled {
			return true
		}
		if composerUploadsPending(cs) {
			if st != nil {
				st.PushToast(state.ToastInfo, "Attachments still uploading", "Your message will be ready to send when they finish.")
			}
			return true
		}
		if slices.ContainsFunc(cs.Attachments, func(a composerAttachment) bool { return isImageMIME(a.MimeType) }) {
			if reason := composerImagesUnsupported(st, cs, opts.ThreadID); reason != "" {
				if st != nil {
					st.PushToast(state.ToastWarning, "Remove images to send", reason)
				}
				return true
			}
		}
		return false
	}
	// submit sends raw. clearInput empties the live text field; it runs only
	// once the send is going ahead, so a blocked send keeps the draft.
	submit := func(raw string, clearInput func()) {
		if opts.Disabled {
			return
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" && len(cs.Attachments) == 0 {
			return
		}
		if isCaptain {
			cs.PermissionMode = protocol.PermissionFullAccess
		}
		// Built-in commands send nothing, so attachments cannot block them.
		if runBuiltinSlashCommand(trimmed, st, cs, opts) {
			if !opts.KeepDraftOnSubmit {
				clearInput()
			}
			cs.Draft = ""
			return
		}
		if submitBlocked() {
			return
		}
		if !opts.KeepDraftOnSubmit {
			clearInput()
		}
		if runSkillSlashCommand(trimmed, st, cs, opts) {
			// The skill prompt went out with the attachments.
			cs.Draft = ""
			if !opts.KeepDraftOnSubmit {
				cs.Attachments = nil
			}
			return
		}
		if opts.OnSubmit != nil {
			opts.OnSubmit(trimmed)
		}
		if !opts.KeepDraftOnSubmit {
			cs.Draft = ""
			cs.Attachments = nil
		}
	}
	submitNow := func(raw string) { submit(raw, func() {}) }

	outer := ui.Column().Key(opts.KeyPrefix+"-composer-outer").
		Style(style.Width(style.Fill), style.Gap(6), style.NoShrink(true))

	outer.Children(func() {
		// Inline @ mention suggestion popup above composer
		if query, active := activeMentionQuery(cs.Draft); active {
			renderMentionPopup(st, cs, opts.KeyPrefix, opts.ThreadID, query)
		}

		// Inline / slash command picker above composer
		if prefix, active := activeSlashPrefix(cs.Draft); active {
			renderSlashPopup(st, cs, opts, prefix)
		}

		// Optional inline attachment path adder
		if cs.ShowAttachBar {
			renderAttachBar(st, cs, opts)
		}

		// Optional inline environment variables panel
		if cs.ShowEnvPanel {
			renderEnvDraftPanel(st, cs, opts.KeyPrefix, opts.ThreadID)
		}

		// The composer card: card surface and edge, accent ring and glow on focus.
		card := ui.Column().Key(opts.KeyPrefix + "-composer-card").
			Style(style.Width(style.Fill))
		if opts.IsHome {
			// TODO(mygo 1.0): .MinHeight is an attribute now: put s.MinHeight(…) in the element's Style, given a signal or a function of the state
			card.MinHeight(heroComposerMinH)
		}

		focus := float32(0)
		if card.FocusWithin() || cs.InputHandle.Focused() {
			focus = 1
		}
		// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
		styleComposerCard(card, p, card.AnimateTo("composer-focus", focus, ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut}))
		if !opts.Disabled {
			// TODO(mygo 1.0): DroppedFiles() is gone: use .OnFileDrop(func(files []string) { … })
			if dropped := card.DroppedFiles(); len(dropped) > 0 {
				attachLocalFiles(st, cs, opts.ThreadID, dropped)
			}
			// TODO(mygo 1.0): FileDragOver() is gone: use .OnFileDragOver(func(over bool) { … })
			if card.FileDragOver() {
				// TODO(mygo 1.0): .Shadow is an attribute now: put s.Shadow(…) in the element's Style, given a signal or a function of the state
				card.Shadow(0, 0, 0, 2, p.Accent.Alpha(0.5))
			}
		}

		if !isCaptain {
			fxMode := cs.AccessChangedMode
			if fxMode == "" {
				fxMode = cs.PermissionMode
			}
			ApplyAccessEffects(card, fxMode, cs.AccessChangedAt, reduceMotion)
		}

		// TODO(mygo 1.0): .Clip is an attribute now: put s.Clip(…) in the element's Style, given a signal or a function of the state
		card.
			Clip().
			Children(func() {
				theme.WorkingGlow(card, opts.IsRunning, composerCardRadius, p.Accent)

				renderAttachmentThumbs(cs, opts.KeyPrefix, tk)

				// Staged attachments / metadata chip strip
				hasChipAttachments := slices.ContainsFunc(cs.Attachments, func(a composerAttachment) bool { return a.Thumb == nil })
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if hasChipAttachments || len(cs.EnvVars) > 0 || cs.FolderID != "" || len(cs.TagIDs) > 0 {
					ui.Row().Key(opts.KeyPrefix+"-chips").
						Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space12, 0, theme.Space12), style.Wrap(true), style.Gap(theme.Space6), style.Align(style.Center)).
						Children(func() {
							for _, att := range cs.Attachments {
								if att.Thumb != nil {
									continue
								}
								a := att
								// A neutral chip with a remove button at its end.
								// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
								// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
								ui.Row().Key(opts.KeyPrefix+"-att-"+a.ID).
									Style(style.Align(style.Center), style.Gap(theme.Space4), style.Height(theme.SizeCompact.Height()), style.Padding(0, theme.Space4, 0, theme.Space8), style.Radius(theme.PillRadius), style.Background(p.Hover)).
									Children(func() {
										theme.Icon("doc.text", 12, p.TextMuted)
										theme.Label(theme.SmallStrong, a.Filename, p.TextSecondary).SingleLine()
										// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
										rm := ui.ButtonBase().Key(opts.KeyPrefix+"-rmatt-"+a.ID).
											Size(16, 16).
											Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.PillRadius)).
											Transition(theme.HoverFade).
											Label("Remove " + a.Filename)
										// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
										if rm.Hovered() {
											// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
											rm.Background(p.Active)
										}
										rm.OnClick(func() {
											cs.Attachments = slices.DeleteFunc(cs.Attachments, func(x composerAttachment) bool { return x.ID == a.ID })
										})
										rm.Children(func() {
											theme.Icon("xmark", 9, p.TextMuted)
										})
									})
							}
							if len(cs.EnvVars) > 0 {
								theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneInfo, Icon: "bolt", Label: fmt.Sprintf("%d env", len(cs.EnvVars))})
							}
							if cs.FolderID != "" && st != nil {
								for _, f := range st.Folders {
									if f.ID == cs.FolderID {
										theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "folder", Label: f.Name})
										break
									}
								}
							}
							if len(cs.TagIDs) > 0 && st != nil {
								for _, tid := range cs.TagIDs {
									for _, tag := range st.Tags {
										if tag.ID == tid {
											hue := p.Accent
											if parsed, ok := theme.ParseHex(tag.Color); ok {
												hue = parsed
											}
											theme.DotChip(hue, tag.Name)
											break
										}
									}
								}
							}
						})
				}

				// Multiline TextArea inside the card.
				placeholder := opts.Placeholder
				if placeholder == "" {
					if opts.IsRunning && busyDeliveryFor(st, cs, opts.ThreadID) == "steer" {
						placeholder = "Steer the agent... (Enter sends into this turn, / for commands, @ for context)"
					} else if opts.IsRunning {
						placeholder = "Queue a follow-up message... (/ for commands, @ for context)"
					} else {
						placeholder = "Ask anything, / for commands, @ for context"
					}
				}
				placeholderColor := p.TextFaint
				if offeredSuggestion != "" {
					placeholder = offeredSuggestion
					placeholderColor = p.TextMuted
				}

				// TODO(mygo 1.0): ui.TextArea takes a signal in 1.0, not a pointer: keep cs.Draft in a *ui.Signal and pass it
				// TODO(mygo 1.0): .PlaceholderColor(placeholderColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.PlaceholderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): Bind is gone: keep the element with .Ref(&el)
				ta := ui.TextArea(&cs.Draft).
					Lines(2, 10).
					Placeholder(placeholder).Key(opts.KeyPrefix+"-textarea").
					Bind(&cs.InputHandle).
					Style(style.Width(style.Fill), style.MinHeight(64), style.PlaceholderColor(placeholderColor), style.Background(style.Transparent), style.BorderWidth(0), style.BorderColor(style.Transparent), style.Padding(theme.Space12, theme.Space16, theme.Space4, theme.Space16)).FocusRing(false).
					Label(placeholder)
				theme.Prose.Apply(ta).TextColor(p.Text)
				if opts.IsHome {
					// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
					ta.Grow(1)
				}
				if !ta.Composing() {
					ta.TextRanges(cs.markdown.rangesFor(cs.Draft, composerMarkdownPaletteFor(p))...)
				}
				if cs.PendingCaretEnd {
					cs.PendingCaretEnd = false
					n := utf8.RuneCountInString(cs.Draft)
					ta.SetTextSelection(n, n)
				}
				// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
				if ta.Changed() && st != nil {
					st.WakeWind()
				}
				// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
				svc := c.Services()
				ta.OnPaste(func(text string) bool {
					clip := svc.ReadClipboardData(transfer.FileList, transfer.PNG)
					return pasteComposerImages(st, cs, opts.ThreadID, clip, text)
				})

				cmdEnterMode := st != nil && st.Preferences.SubmitBehavior == "cmd_enter"
				ta.OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyTab && k.Mods == 0 && offeredSuggestion != "" && k.Text() == "" {
						k.SetText(offeredSuggestion)
						cs.Draft = offeredSuggestion
						cs.PendingCaretEnd = true
						return true
					}
					if k.Key == ui.KeyEscape {
						if composerPopupOpen(cs) {
							cs.ShowAttachBar = false
							cs.ShowEnvPanel = false
							cs.ShowContextPop = false
							cs.ShowModelPop = false
							cs.ShowAccessPop = false
							return true
						}
						if !opts.IsRunning && offeredSuggestion != "" && k.Text() == "" {
							if st != nil {
								st.DismissPromptSuggestion(opts.ThreadID)
							}
							return true
						}
						if opts.IsRunning && opts.OnStop != nil && strings.TrimSpace(k.Text()) == "" {
							opts.OnStop()
							return true
						}
						return false
					}
					if k.Key != ui.KeyEnter {
						return false
					}
					if opts.Disabled {
						return true
					}
					if cmdEnterMode {
						if k.Mods&ui.Cmd != 0 {
							submit(k.Text(), func() { k.SetText("") })
							return true
						}
						return false
					}
					// Default: Enter submits, Shift+Enter inserts a newline.
					if k.Mods == 0 {
						submit(k.Text(), func() { k.SetText("") })
						return true
					}
					return false
				})

				// Inline prompt prediction hint bar right below the TextArea.
				if offeredSuggestion != "" {
					renderPromptSuggestionBar(st, cs, opts.KeyPrefix, opts.ThreadID, offeredSuggestion, p, tk)
				}

				// Bottom controls row INSIDE the floating card.
				ui.Row().Key(opts.KeyPrefix+"-toolbar").
					Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space8, theme.Space8, 0), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8)).
					Children(func() {
						// Left controls: Two-Pane Model Picker | optional 1x16 divider | optional Access Picker (hidden on Captains)
						// Shrinks before the right controls: on a narrow composer the
						// access picker's label ellipsizes instead of running under them.
						// The bar's left inset is this row's padding, so the clip
						// leaves room for the model picker's effort glow.
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space2), style.Padding(0, 0, 0, theme.Space8), style.Shrink(1), style.MinWidth(0), style.Overflow(style.ClipX)).Children(func() {
							renderModelPickerButton(st, cs, opts.KeyPrefix, opts.ThreadID)
							if !isCaptain {
								renderPermissionModeButton(st, cs, opts.KeyPrefix, opts.ThreadID)
							}
						})

						// Right controls: context meter (thread only), attach, queue pill, and the send or stop button
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).Children(func() {
							if !opts.IsHome && opts.ThreadID != "" {
								renderContextMeter(st, cs, opts.ThreadID, opts.OnCompact)
							}

							attachTip := "Attach files"
							if reason := composerImagesUnsupported(st, cs, opts.ThreadID); reason != "" {
								attachTip = "Attach files (images disabled: " + reason + ")"
							}
							attachBtn := theme.ButtonFrame(opts.KeyPrefix+"-attach-btn", theme.ButtonGhost, theme.SizeDefault, cs.ShowAttachBar).
								Width(theme.SizeDefault.Height()).
								Padding(0).
								Tooltip(attachTip).
								Label("Attach files")
							attachColor := p.TextMuted
							if cs.ShowAttachBar || attachBtn.Hovered() {
								attachColor = p.Text
							}
							attachBtn.OnClick(func() {
								cs.ShowEnvPanel = false
								if OnPickAttachmentFiles != nil {
									pickComposerAttachments(st, cs, opts.ThreadID)
									return
								}
								cs.ShowAttachBar = !cs.ShowAttachBar
							})
							attachBtn.Children(func() {
								paperclipIcon(14, attachColor)
							})

							hasContent := !opts.Disabled && !composerUploadsPending(cs) && (strings.TrimSpace(cs.Draft) != "" || len(cs.Attachments) > 0)
							if opts.IsRunning && !opts.Disabled {
								// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
								if hasContent {
									// One send pill whose action follows Settings → "Messages sent
									// while the agent is working" (steer by default).
									steer := busyDeliveryFor(st, cs, opts.ThreadID) == "steer"
									label, tip := "Queue", "Send after this turn"
									if steer {
										label, tip = "Steer", "Send into the running turn"
									}
									busyBtn := theme.ButtonFrame(opts.KeyPrefix+"-busy-send-btn", theme.ButtonSecondary, theme.SizeDefault, false).
										Height(composerSendSize).
										Radius(theme.PillRadius).
										Tooltip(tip).
										Label(label)
									busyBtn.OnClick(func() {
										submitNow(cs.Draft)
									})
									busyBtn.Children(func() {
										if steer {
											theme.Icon("bolt", 12, p.TextMuted)
										} else {
											clockIcon(12, p.TextMuted)
										}
										ui.Text(label).Style(style.SingleLine(true))
									})
								}

								stopBtn := ui.ButtonBase().Key(opts.KeyPrefix+"-stop-btn").
									Size(composerSendSize, composerSendSize).
									Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.PillRadius), style.NoShrink(true), style.Cursor(style.CursorPointer)).
									Tooltip("Stop run (⌘.)").
									Label("Stop")
								stopBg := p.Accent
								// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
								// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
								if stopBtn.Pressed() {
									stopBg = p.AccentPressed
								} else if stopBtn.Hovered() {
									stopBg = p.AccentHover
								}
								// TODO(mygo 1.0): .InsetShadow is an attribute now: put s.InsetShadow(…) in the element's Style, given a signal or a function of the state
								// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
								// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
								stopBtn.Background(stopBtn.AnimateColor("stop-bg", stopBg, composerSendAnim)).
									InsetShadow(0, 1, 0, 0, style.RGBA(255, 255, 255, 0.18))
								if !reduceMotion {
									pose := style.Transform{}
									// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
									if stopBtn.Pressed() {
										pose.Scale = 0.97
									}
									// TODO(mygo 1.0): transforms are attributes in 1.0 (s.X, s.Y, s.Scale, s.Rotate…, or s.Pose(s.Transform{…})), animated with ui.Animate(…); ui.Transforms([]s.Transform{…}) composes them in the order given, as the calls did
									stopBtn.AnimatePose(pose, composerSendAnim)
								}
								stopBtn.OnClick(func() {
									if opts.OnStop != nil {
										opts.OnStop()
									}
								})
								stopBtn.Children(func() {
									// TODO(mygo 1.0): .Background(p.AccentText) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
									ui.Box().Size(10, 10).Style(style.Radius(theme.InnerRadius), style.Background(p.AccentText))
								})
							} else {
								submitLabel := opts.SubmitLabel
								if submitLabel == "" {
									submitLabel = "Send"
								}
								sendBtn := ui.ButtonBase().Key(opts.KeyPrefix+"-send-btn").
									Size(composerSendSize, composerSendSize).
									Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.PillRadius), style.NoShrink(true), style.Cursor(style.CursorPointer)).
									Tooltip(submitLabel).
									Label(submitLabel).
									Disabled(!hasContent)
								// The one primary control: accent when there is
								// something to send, a quiet well otherwise.
								sendBg := p.Accent
								arrowCol := p.AccentText
								// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
								// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
								switch {
								case !hasContent:
									sendBg = p.Active
									arrowCol = p.TextFaint
								case sendBtn.Pressed():
									sendBg = p.AccentPressed
								case sendBtn.Hovered():
									sendBg = p.AccentHover
									// TODO(mygo 1.0): .Shadow is an attribute now: put s.Shadow(…) in the element's Style, given a signal or a function of the state
									sendBtn.Shadow(0, 4, 14, 0, p.AccentGlow)
								}
								// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
								sendBtn.Background(sendBtn.AnimateColor("send-bg", sendBg, composerSendAnim))
								if hasContent {
									// TODO(mygo 1.0): .InsetShadow is an attribute now: put s.InsetShadow(…) in the element's Style, given a signal or a function of the state
									sendBtn.InsetShadow(0, 1, 0, 0, style.RGBA(255, 255, 255, 0.18))
								}
								if !reduceMotion {
									pose := style.Transform{}
									// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
									if sendBtn.Pressed() && hasContent {
										pose.Scale = 0.97
									}
									sendBtn.AnimatePose(pose, composerSendAnim)
								}
								sendBtn.OnClick(func() {
									submitNow(cs.Draft)
								})
								sendBtn.Children(func() {
									sendArrowIcon(arrowCol)
								})
							}
						})
					})
			})
	})

	return outer
}

func composerPopupOpen(cs *composerState) bool {
	if cs == nil {
		return false
	}
	return cs.ShowAttachBar || cs.ShowEnvPanel || cs.ShowContextPop || cs.ShowModelPop || cs.ShowAccessPop
}

func promptSuggestionHydrationKey(st *state.AppState, th *protocol.Thread, threadID string) string {
	msgCount := 0
	lastRunID := ""
	if st != nil {
		msgs := st.ActiveMessages[threadID]
		msgCount = len(msgs)
		if msgCount > 0 {
			lastRunID = msgs[msgCount-1].RunID
		}
	}
	var turnEnded int64
	if th != nil && th.LastTurnEndedAt != nil {
		turnEnded = th.LastTurnEndedAt.UnixNano()
	}
	conn := state.ConnDisconnected
	if st != nil {
		conn = st.Connection
	}
	return fmt.Sprintf("%s:%d:%s:%d:%s", threadID, msgCount, lastRunID, turnEnded, conn)
}

func ensurePromptSuggestionLoaded(st *state.AppState, cs *composerState, opts composerOptions) {
	if st == nil || st.Backend == nil || cs == nil {
		return
	}
	if opts.IsHome || opts.ThreadID == "" || opts.IsRunning || opts.Disabled || state.IsPendingLaunchID(opts.ThreadID) {
		return
	}
	if !st.Preferences.PromptSuggestionsEnabled() {
		return
	}
	th, ok := st.FindThread(opts.ThreadID)
	if !ok || th == nil || th.Archived || th.ActiveRunID != "" || th.Status == protocol.ThreadStatusWorking {
		return
	}
	if len(st.PendingRequestsFor(opts.ThreadID)) > 0 {
		return
	}

	key := promptSuggestionHydrationKey(st, th, opts.ThreadID)
	if cs.PromptSugHydrated != nil && cs.PromptSugHydrated[key] {
		return
	}
	if _, already := st.PromptSuggestions[opts.ThreadID]; already {
		if cs.PromptSugHydrated == nil {
			cs.PromptSugHydrated = make(map[string]bool)
		}
		cs.PromptSugHydrated[key] = true
		return
	}
	if cs.PromptSugInFlightKey == key {
		return
	}

	cs.PromptSugInFlightKey = key
	tid := opts.ThreadID
	var res protocol.ThreadPromptSuggestionResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodThreadPromptSuggestion, protocol.IDParams{ID: tid}, &res)
	}, func(err error) {
		if cs.PromptSugInFlightKey == key {
			cs.PromptSugInFlightKey = ""
		}
		if cs.PromptSugHydrated == nil {
			cs.PromptSugHydrated = make(map[string]bool)
		}
		if len(cs.PromptSugHydrated) > 32 {
			clear(cs.PromptSugHydrated)
		}
		cs.PromptSugHydrated[key] = true
		if err != nil {
			// Best-effort hydration: ignore ErrBackendUnavailable and transient errors quietly.
			return
		}
		if res.Suggestion == nil {
			return
		}
		cur, found := st.FindThread(tid)
		if !found || cur == nil || cur.Archived || cur.ActiveRunID != "" || cur.Status == protocol.ThreadStatusWorking {
			return
		}
		if _, already := st.PromptSuggestions[tid]; !already {
			st.SetPromptSuggestion(tid, res.Suggestion)
		}
	})
}

func activeComposerPromptSuggestion(st *state.AppState, cs *composerState, opts composerOptions) string {
	if st == nil || cs == nil {
		return ""
	}
	if opts.IsHome || opts.ThreadID == "" || opts.IsRunning || opts.Disabled {
		return ""
	}
	if cs.Draft != "" || len(cs.Attachments) > 0 || composerPopupOpen(cs) {
		return ""
	}
	text, _, ok := st.ActivePromptSuggestion(opts.ThreadID)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

func renderPromptSuggestionBar(

	st *state.AppState,
	cs *composerState,
	keyPrefix string,
	threadID string,
	suggestion string,
	p theme.Palette,
	tk novaTokens,
) {
	ui.Row().Key(keyPrefix+"-prompt-sug-bar").
		Style(style.Width(style.Fill), style.Padding(0, theme.Space12, theme.Space2, theme.Space12), style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .Background(p.AccentSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
			acceptBtn := ui.ButtonBase().Key(keyPrefix+"-prompt-sug-accept").
				Style(style.Height(theme.SizeCompact.Height()), style.Padding(0, theme.Space8), style.Radius(theme.PillRadius), style.Background(p.AccentSoft), style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true), style.Cursor(style.CursorPointer)).
				Transition(theme.HoverFade).
				Tooltip("Press Tab or click to insert suggested prompt").
				Label("Accept suggested prompt")
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if acceptBtn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				acceptBtn.Background(p.Accent.Alpha(0.20))
			}
			acceptBtn.OnClick(func() {
				cs.Draft = suggestion
				cs.PendingCaretEnd = true
				cs.InputHandle.Focus()
			})
			acceptBtn.Children(func() {
				theme.Icon("sparkles", 11, p.AccentInk)
				theme.Label(theme.SmallStrong, "⇥ Tab", p.AccentInk).SingleLine()
			})

			dismissBtn := ui.ButtonBase().Key(keyPrefix+"-prompt-sug-dismiss").
				Size(theme.SizeCompact.Height(), theme.SizeCompact.Height()).
				Style(style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.PillRadius), style.NoShrink(true), style.Cursor(style.CursorPointer)).
				Transition(theme.HoverFade).
				Tooltip("Dismiss suggestion (Esc)").
				Label("Dismiss suggested prompt")
			dismissCol := p.TextMuted
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if dismissBtn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				dismissBtn.Background(p.Hover)
				dismissCol = p.Text
			}
			dismissBtn.OnClick(func() {
				if st != nil {
					st.DismissPromptSuggestion(threadID)
				}
				cs.InputHandle.Focus()
			})
			dismissBtn.Children(func() {
				theme.Icon("xmark", 10, dismissCol)
			})
		})
}

// renderContextMeter renders the token-usage pill and breakdown popover with Compact button.
func renderContextMeter(st *state.AppState, cs *composerState, threadID string, onCompact func()) {
	p := threadPalette(st)
	var usage *protocol.ContextUsage
	if st != nil {
		if th, ok := st.FindThread(threadID); ok {
			usage = th.ContextUsage
		}
	}
	if usage == nil {
		// Derive lightweight estimate from thread messages when daemon hasn't pushed usage yet.
		var est int64 = 1200
		if st != nil {
			for _, m := range st.MessagesFor(threadID) {
				est += int64(len(m.Text)/4 + 24)
			}
		}
		limit := int64(200000)
		usage = &protocol.ContextUsage{
			UsedTokens:  est,
			LimitTokens: limit,
			PercentUsed: float64(est) / float64(limit) * 100,
			Segments: []protocol.ContextSegment{
				{Label: "system", Tokens: 800},
				{Label: "messages", Tokens: max(est-800, 0)},
			},
		}
	}

	label, pct, limitKnown := contextMeterLabel(usage)
	dot, fg := p.TextFaint, p.TextMuted
	if pct >= 85 {
		t := p.Tone(theme.ToneDanger)
		dot, fg = t.Solid, t.Ink
	} else if pct >= 65 {
		t := p.Tone(theme.ToneWarning)
		dot, fg = t.Solid, t.Ink
	}

	anchor := theme.ButtonFrame("ctx-meter-"+threadID, theme.ButtonGhost, theme.SizeDefault, cs.ShowContextPop).
		Bind(&cs.ContextHandle).
		Padding(0, theme.Space8).
		Gap(theme.Space6).
		Tooltip("Context window usage").
		Label("Context " + label)
	anchor.OnClick(func() {
		cs.ShowContextPop = !cs.ShowContextPop
	})
	anchor.Children(func() {
		theme.Dot(dot)
		short := formatCompactTokens(usage.UsedTokens)
		if limitKnown {
			short = fmt.Sprintf("%.0f%%", pct)
		}
		theme.Tabular(theme.Label(theme.SmallStrong, short, fg)).SingleLine()
	})

	// TODO(mygo 1.0): ui.Popover takes a signal in 1.0, not a pointer: keep cs.ShowContextPop in a *ui.Signal and pass it
	ui.Popover(anchor, &cs.ShowContextPop, func() {
		ui.Column().Style(style.Width(260), style.Padding(theme.Space12), style.Gap(theme.Space8)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				theme.Label(theme.BodyStrong, "Context Window", p.Text)
				theme.Tabular(theme.Label(theme.Small, label, fg))
			})

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if limitKnown {
				barPct := float32(pct)
				if barPct > 100 {
					barPct = 100
				}
				if barPct < 2 && usage.UsedTokens > 0 {
					barPct = 2
				}
				ui.Column().Style(style.Width(style.Fill), style.Height(10), style.Justify(style.Center)).Children(func() {
					// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().Style(style.Width(style.Fill), style.Height(6), style.Radius(theme.PillRadius), style.Background(p.Hover), style.Overflow(style.Clip)).
						Role(ui.RoleMeter).Label("Context used").Value(fmt.Sprintf("%.0f%%", pct)).Children(func() {
						// TODO(mygo 1.0): .Width(236 * barPct / 100) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						// TODO(mygo 1.0): .Background(dot) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Box().Style(style.Width(236*barPct/100), style.Height(style.Fill), style.Background(dot))
					})
					if tickFrac, ok := contextMeterCompactTickFraction(usage); ok {
						// TODO(mygo 1.0): .Left(min(max(236*tickFrac-0.75, 0), 234.5)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Left(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						// TODO(mygo 1.0): .Background(p.Text.Alpha(0.7)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Box().Key("ctx-compact-tick-"+threadID).Style(style.Position(style.Absolute), style.Left(min(max(236*tickFrac-0.75, 0), 234.5)), style.Top(0), style.Radius(0.75), style.Background(p.Text.Alpha(0.7))).Size(1.5, 10).
							PassThrough(true).
							Role(ui.RoleImage).Label("Auto-compact threshold")
					}
				})
			}

			// Segment breakdown
			if len(usage.Segments) > 0 {
				theme.Divider()
				for _, seg := range usage.Segments {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
						theme.Label(theme.Small, seg.Label, p.TextSecondary)
						theme.Tabular(theme.Label(theme.Small, formatCompactTokens(seg.Tokens), p.TextMuted))
					})
				}
			}
			if usage.CompactAtTokens > 0 {
				theme.Label(theme.Small, "Auto-compact at "+formatCompactTokens(usage.CompactAtTokens), p.TextMuted)
			}

			renderThreadUsageSection(st, threadID)

			theme.Divider()
			ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
				theme.Button("ctx-compact-"+threadID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Compact"}).
					OnClick(func() {
						cs.ShowContextPop = false
						if onCompact != nil {
							onCompact()
						}
					})
			})
		})
	}).Key("ctx-pop-" + threadID)

}

// contextMeterCompactTickFraction places the auto-compact marker along a
// bar scaled to the full context window. ok is false when there is no
// threshold inside the window to mark.
func contextMeterCompactTickFraction(usage *protocol.ContextUsage) (float32, bool) {
	if usage == nil || usage.LimitTokens <= 0 || usage.CompactAtTokens <= 0 || usage.CompactAtTokens >= usage.LimitTokens {
		return 0, false
	}
	return float32(usage.CompactAtTokens) / float32(usage.LimitTokens), true
}

// contextMeterLabel formats usage for the context meter. With no known limit
// it shows the token count alone rather than "/ 0 (0%)".
func contextMeterLabel(usage *protocol.ContextUsage) (label string, pct float64, limitKnown bool) {
	used := formatCompactTokens(usage.UsedTokens)
	if usage.LimitTokens <= 0 {
		return used, 0, false
	}
	pct = usage.PercentUsed
	if pct <= 0 {
		pct = float64(usage.UsedTokens) / float64(usage.LimitTokens) * 100
	}
	return fmt.Sprintf("%s / %s (%.0f%%)", used, formatCompactTokens(usage.LimitTokens), pct), pct, true
}

func composerWorkspaceRoot(st *state.AppState, cs *composerState, threadID string) string {
	if st != nil && threadID != "" {
		if th, ok := st.FindThread(threadID); ok && th != nil {
			if strings.TrimSpace(th.WorktreePath) != "" {
				return strings.TrimSpace(th.WorktreePath)
			}
			if th.ProjectID != "" {
				for _, pr := range st.Projects {
					if pr.ID == th.ProjectID && strings.TrimSpace(pr.RootPath) != "" {
						return strings.TrimSpace(pr.RootPath)
					}
				}
			}
		}
	}
	if threadID == "" && cs != nil && cs.RunOn == "existing_worktree" && strings.TrimSpace(cs.WorktreePath) != "" {
		return strings.TrimSpace(cs.WorktreePath)
	}
	if st != nil && cs != nil && cs.ProjectID != "" {
		for _, pr := range st.Projects {
			if pr.ID == cs.ProjectID {
				if root := strings.TrimSpace(pr.RootPath); root != "" {
					return root
				}
				return strings.TrimSpace(cs.WorktreePath)
			}
		}
	}
	if cs != nil && strings.TrimSpace(cs.WorktreePath) != "" {
		return strings.TrimSpace(cs.WorktreePath)
	}
	if st != nil && len(st.Projects) > 0 && strings.TrimSpace(st.Projects[0].RootPath) != "" {
		return strings.TrimSpace(st.Projects[0].RootPath)
	}
	return ""
}

func detectAttachmentMIME(filename string, data []byte) string {
	if ext := filepath.Ext(filename); ext != "" {
		if raw := mime.TypeByExtension(ext); raw != "" {
			if mediaType, _, err := mime.ParseMediaType(raw); err == nil && mediaType != "" {
				return mediaType
			}
			return raw
		}
	}
	if len(data) > 0 {
		if detected := http.DetectContentType(data); detected != "" {
			if mediaType, _, err := mime.ParseMediaType(detected); err == nil && mediaType != "" {
				return mediaType
			}
			return detected
		}
	}
	return "application/octet-stream"
}

func readAttachmentFile(st *state.AppState, cs *composerState, threadID, rawPath string) (string, string, string, []byte, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", "", "", nil, errors.New("file path is required")
	}
	fullPath := trimmed
	if !filepath.IsAbs(fullPath) {
		if root := composerWorkspaceRoot(st, cs, threadID); root != "" {
			candidate := filepath.Join(root, fullPath)
			if _, err := os.Stat(candidate); err == nil {
				fullPath = candidate
			}
		}
	}
	info, err := os.Stat(fullPath)
	if err != nil {
		return "", "", "", nil, err
	}
	if info.IsDir() {
		return "", "", "", nil, errors.New("cannot attach a directory")
	}
	if info.Size() > maxAttachmentBytes {
		return "", "", "", nil, fmt.Errorf("%s exceeds 16 MiB limit (%d bytes)", filepath.Base(fullPath), info.Size())
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return "", "", "", nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxAttachmentBytes+1))
	if err != nil {
		return "", "", "", nil, err
	}
	if len(data) > maxAttachmentBytes {
		return "", "", "", nil, fmt.Errorf("%s exceeds 16 MiB limit", filepath.Base(fullPath))
	}
	filename := filepath.Base(fullPath)
	mimeType := detectAttachmentMIME(filename, data)
	return fullPath, filename, mimeType, data, nil
}

// uploadLocalFile reads one file and uploads it, calling done exactly once
// when it has finished, failed or been rejected.
func uploadLocalFile(st *state.AppState, cs *composerState, threadID, rawPath string, done func()) {
	async := false
	defer func() {
		if !async {
			done()
		}
	}()
	fullPath, filename, mimeType, data, err := readAttachmentFile(st, cs, threadID, rawPath)
	if err != nil {
		if st != nil {
			st.PushToast(state.ToastError, "Attachment read failed", err.Error())
		}
		return
	}
	if isImageMIME(mimeType) {
		if reason := composerImagesUnsupported(st, cs, threadID); reason != "" {
			if st != nil {
				st.PushToast(state.ToastWarning, "Image not attached", reason)
			}
			return
		}
	}
	thumb := attachmentThumbnail(mimeType, data)

	var backend state.Backend
	if st != nil {
		backend = st.Backend
	}

	if uploader, ok := backend.(attachmentUploader); ok {
		async = true
		var uploaded protocol.Attachment
		runBackend(st, func(ctx context.Context) error {
			att, uerr := uploader.UploadAttachment(ctx, threadID, filename, mimeType, data)
			if uerr != nil {
				return uerr
			}
			uploaded = att
			return nil
		}, func(uerr error) {
			defer done()
			if uerr != nil {
				if st != nil {
					st.PushToast(state.ToastError, "Attachment upload failed", uerr.Error())
				}
				return
			}
			if strings.TrimSpace(uploaded.ID) == "" {
				if st != nil {
					st.PushToast(state.ToastError, "Attachment upload failed", "backend returned empty attachment ID")
				}
				return
			}
			name := uploaded.Filename
			if name == "" {
				name = filename
			}
			mt := uploaded.MimeType
			if mt == "" {
				mt = mimeType
			}
			sz := uploaded.Size
			if sz == 0 {
				sz = int64(len(data))
			}
			cs.Attachments = append(cs.Attachments, composerAttachment{
				ID:       uploaded.ID,
				Filename: name,
				Path:     fullPath,
				MimeType: mt,
				Size:     sz,
				Thumb:    thumb,
			})
			cs.AttachPathText = ""
			cs.ShowAttachBar = false
		})
		return
	}

	if uploader, ok := backend.(readerAttachmentUploader); ok {
		async = true
		var uploaded *protocol.Attachment
		runBackend(st, func(ctx context.Context) error {
			att, uerr := uploader.UploadAttachment(ctx, threadID, filename, mimeType, bytes.NewReader(data))
			if uerr != nil {
				return uerr
			}
			uploaded = att
			return nil
		}, func(uerr error) {
			defer done()
			if uerr != nil || uploaded == nil || strings.TrimSpace(uploaded.ID) == "" {
				msg := "backend returned empty attachment ID"
				if uerr != nil {
					msg = uerr.Error()
				}
				if st != nil {
					st.PushToast(state.ToastError, "Attachment upload failed", msg)
				}
				return
			}
			name := uploaded.Filename
			if name == "" {
				name = filename
			}
			mt := uploaded.MimeType
			if mt == "" {
				mt = mimeType
			}
			sz := uploaded.Size
			if sz == 0 {
				sz = int64(len(data))
			}
			cs.Attachments = append(cs.Attachments, composerAttachment{
				ID:       uploaded.ID,
				Filename: name,
				Path:     fullPath,
				MimeType: mt,
				Size:     sz,
				Thumb:    thumb,
			})
			cs.AttachPathText = ""
			cs.ShowAttachBar = false
		})
		return
	}

	// Offline fallback when no upload-capable backend is wired.
	cs.Attachments = append(cs.Attachments, composerAttachment{
		ID:       fmt.Sprintf("local-att-%d", time.Now().UnixNano()),
		Filename: filename,
		Path:     fullPath,
		MimeType: mimeType,
		Size:     int64(len(data)),
		Thumb:    thumb,
	})
	cs.AttachPathText = ""
	cs.ShowAttachBar = false
}

func renderAttachBar(st *state.AppState, cs *composerState, opts composerOptions) {
	c := ui.Current()
	p := theme.Current()
	keyPrefix := opts.KeyPrefix
	submitAttach := func() {
		attachLocalFile(st, cs, opts.ThreadID, cs.AttachPathText)
	}
	theme.CardSurface(ui.Row().Key(keyPrefix+"-attach-bar"), p).
		FillWidth().
		Padding(theme.Space8).
		AlignItems(style.Center).
		Gap(theme.Space8).
		Children(func() {
			theme.Icon("doc.text", theme.IconControl, p.TextMuted)
			// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
			inp := theme.Field(c.Key(keyPrefix+"-attach-input"), &cs.AttachPathText, theme.FieldSpec{Mono: true}).
				Bind(&cs.AttachHandle).
				Grow(1).
				Placeholder("Enter file path to attach (e.g. internal/app/main.go)")
			inp.OnSubmit(submitAttach)

			addLbl := "Attach"
			if cs.PendingUploads > 0 {
				addLbl = "Uploading..."
			}
			addBtn := theme.Button(keyPrefix+"-attach-add", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: addLbl, Disabled: cs.PendingUploads > 0})
			addBtn.OnClick(submitAttach)
			theme.IconButton(c.Key(keyPrefix+"-attach-close"), "xmark", "Close", false).
				OnClick(func() { cs.ShowAttachBar = false })
		})
}

func renderEnvDraftPanel(st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	c := ui.Current()
	p := theme.Current()
	theme.CardSurface(ui.Column().Key(keyPrefix+"-env-panel"), p).
		FillWidth().
		Padding(theme.Space8, theme.Space12).
		Gap(theme.Space6).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				theme.Label(theme.BodyStrong, "Environment variables", p.Text)
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				theme.IconButton(c.Key(keyPrefix+"-env-close"), "xmark", "Close", false).
					OnClick(func() { cs.ShowEnvPanel = false })
			})
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for i, ev := range cs.EnvVars {
				idx := i
				valText := ev.Value
				if ev.Secret {
					valText = "••••••••"
				}
				// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Key(fmt.Sprintf("%s-env-%d", keyPrefix, idx)).
					Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Padding(theme.Space2, theme.Space6), style.Radius(theme.ControlRadius), style.Background(p.Hover)).
					Children(func() {
						theme.Label(theme.Mono, ev.Key+"="+valText, p.Text)
						theme.IconButton(c.Key(fmt.Sprintf("%s-rmenv-%d", keyPrefix, idx)), "xmark", "Remove", false).
							OnClick(func() {
								if idx >= 0 && idx < len(cs.EnvVars) {
									cs.EnvVars = slices.Delete(cs.EnvVars, idx, idx+1)
								}
							})
					})
			}
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				theme.Field(c.Key(keyPrefix+"-env-key"), &cs.NewEnvKey, theme.FieldSpec{Mono: true}).Width(140).Placeholder("KEY")
				valInput := theme.Field(c.Key(keyPrefix+"-env-val"), &cs.NewEnvVal, theme.FieldSpec{Mono: true}).Grow(1).Placeholder("VALUE")
				if cs.NewEnvSecret {
					valInput.Password()
				}
				// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep cs.NewEnvSecret in a *ui.Signal and pass it
				ui.Checkbox(&cs.NewEnvSecret, "Secret").Key(keyPrefix + "-env-sec")
				theme.Button(keyPrefix+"-env-add", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Add"}).OnClick(func() {
					k := strings.TrimSpace(cs.NewEnvKey)
					if k == "" {
						return
					}
					v := cs.NewEnvVal
					sec := cs.NewEnvSecret
					cs.EnvVars = append(cs.EnvVars, composerEnvDraft{Key: k, Value: v, Secret: sec})
					if st != nil && threadID != "" {
						runBackend(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodProjectEnvSet, protocol.ProjectEnvSetParams{
								Scope:   protocol.EnvScopeThread,
								ScopeID: threadID,
								Key:     k,
								Value:   v,
								Secret:  sec,
							}, nil)
						}, nil)
					}
					cs.NewEnvKey = ""
					cs.NewEnvVal = ""
				})
			})
		})
}

func activeMentionQuery(draft string) (string, bool) {
	if draft == "" {
		return "", false
	}
	idx := strings.LastIndexAny(draft, " \t\n")
	token := draft
	if idx >= 0 {
		token = draft[idx+1:]
	}
	if !strings.HasPrefix(token, "@") {
		return "", false
	}
	return strings.TrimPrefix(token, "@"), true
}

func activeSlashPrefix(draft string) (string, bool) {
	trimmed := strings.TrimLeft(draft, " \t")
	if !strings.HasPrefix(trimmed, "/") || strings.ContainsAny(trimmed, " \t\n") {
		return "", false
	}
	return strings.ToLower(trimmed), true
}

func mentionCacheKey(root, query string) string {
	return root + "\x00" + strings.ToLower(strings.TrimSpace(query))
}

func ensureMentionSearch(st *state.AppState, cs *composerState, root, query string) {
	if st == nil || st.Backend == nil || cs == nil || strings.TrimSpace(root) == "" {
		return
	}
	if cs.MentionCache == nil {
		cs.MentionCache = make(map[string][]string)
	}
	cacheKey := mentionCacheKey(root, query)
	if _, ok := cs.MentionCache[cacheKey]; ok {
		return
	}
	if cs.MentionInFlightKey == cacheKey {
		return
	}

	cs.MentionInFlightKey = cacheKey
	cs.MentionSeq++
	now := time.Now()
	needDebounce := st.Window() != nil && !cs.MentionLastReqAt.IsZero() && now.Sub(cs.MentionLastReqAt) < 120*time.Millisecond
	cs.MentionLastReqAt = now
	q := strings.TrimSpace(query)

	var res protocol.SearchResult
	runBackend(st, func(ctx context.Context) error {
		if needDebounce {
			select {
			case <-time.After(120 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return st.Backend.Call(ctx, protocol.MethodSearchFiles, protocol.SearchFilesParams{
			RootPath: root,
			Query:    q,
			Limit:    12,
		}, &res)
	}, func(err error) {
		if cs.MentionInFlightKey == cacheKey {
			cs.MentionInFlightKey = ""
		}
		if err != nil {
			if errors.Is(err, state.ErrBackendUnavailable) {
				cs.MentionBackendErr = true
			}
			return
		}
		cs.MentionBackendErr = false
		if cs.MentionCache == nil {
			cs.MentionCache = make(map[string][]string)
		}
		// Keep cache bounded cleanly.
		if len(cs.MentionCache) > 64 {
			clear(cs.MentionCache)
		}
		cs.MentionCache[cacheKey] = slices.Clone(res.Files)
	})
}

func mentionCandidates(st *state.AppState, cs *composerState, threadID, root, query string) []mentionCandidate {
	q := strings.ToLower(strings.TrimSpace(query))
	seen := make(map[string]bool)
	out := make([]mentionCandidate, 0, 12)
	add := func(label, value, kind, icon string, filter bool) {
		if value == "" || seen[value] {
			return
		}
		if filter && q != "" && !strings.Contains(strings.ToLower(label), q) && !strings.Contains(strings.ToLower(value), q) {
			return
		}
		seen[value] = true
		out = append(out, mentionCandidate{Label: label, Value: value, Kind: kind, Icon: icon})
	}

	usedBackendFiles := false
	if cs != nil && cs.MentionCache != nil && root != "" && !cs.MentionBackendErr {
		if files, ok := cs.MentionCache[mentionCacheKey(root, query)]; ok {
			usedBackendFiles = true
			for _, f := range files {
				add(f, f, "file", "doc.text", false)
			}
		}
	}

	if st != nil {
		// Fall back to TouchedPaths only when backend search is unavailable or no root exists.
		if !usedBackendFiles && (st.Backend == nil || root == "" || (cs != nil && cs.MentionBackendErr)) && threadID != "" {
			for _, it := range st.TurnItemsFor(threadID) {
				for _, path := range it.TouchedPaths {
					add(path, path, "file", "doc.text", true)
				}
			}
		}
		for _, pr := range st.Projects {
			add(pr.Name, pr.Name, "project", "folder", true)
		}
		for _, th := range st.Threads {
			if th.ID != threadID && th.Title != "" {
				add(th.Title, "thread:"+th.ID, "thread", "bubble.left.and.bubble.right", true)
			}
		}
	}

	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func renderMentionPopup(st *state.AppState, cs *composerState, keyPrefix, threadID, query string) {
	root := composerWorkspaceRoot(st, cs, threadID)
	ensureMentionSearch(st, cs, root, query)
	items := mentionCandidates(st, cs, threadID, root, query)
	if len(items) == 0 {
		return
	}
	p := theme.Current()
	theme.PopoverSurface(ui.Column().Key(keyPrefix+"-mention-pop"), p).
		FillWidth().
		Padding(theme.Space4).
		Transition(theme.Enter(theme.EnterPop)).
		Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Mention file or symbol", Trailing: func() {
				theme.Label(theme.Mono, "@"+query, p.AccentInk).SingleLine()
			}})
			for i, item := range items {
				cand := item
				row := theme.ListRow(fmt.Sprintf("%s-ment-%d", keyPrefix, i), theme.ListRowSpec{}).
					Label("Mention " + cand.Label)
				row.OnClick(func() {
					replaceTrailingToken(&cs.Draft, "@"+cand.Value+" ")
					cs.InputHandle.Focus()
				})
				row.Children(func() {
					theme.Icon(cand.Icon, theme.IconControl, p.TextMuted)
					theme.Label(theme.Body, cand.Label, p.Text).SingleLine().Grow(1).Shrink(1).MinWidth(0)
					theme.NeutralChip(cand.Kind)
				})
			}
		})
}

func availableSlashCommands(st *state.AppState, opts composerOptions) []slashCommandSpec {
	out := make([]slashCommandSpec, 0, len(builtinSlashCommands)+8)
	seen := make(map[string]bool, len(builtinSlashCommands)+8)
	for _, cmd := range builtinSlashCommands {
		if cmd.ThreadOnly && (opts.IsHome || opts.ThreadID == "") {
			continue
		}
		seen[cmd.Command] = true
		out = append(out, cmd)
	}
	if st != nil {
		for _, sk := range st.Skills {
			if !sk.Enabled {
				continue
			}
			name := strings.TrimSpace(sk.Name)
			if name == "" {
				continue
			}
			slug := "/" + strings.ToLower(strings.ReplaceAll(name, " ", "-"))
			if seen[slug] {
				continue
			}
			seen[slug] = true
			desc := strings.TrimSpace(sk.Description)
			if desc == "" {
				desc = "Apply skill " + name
			}
			out = append(out, slashCommandSpec{
				Command:      slug,
				Label:        name,
				Description:  desc,
				Icon:         "sparkles",
				IsSkill:      true,
				SkillName:    name,
				SkillContent: sk.Content,
			})
		}
	}
	return out
}

func formatSkillPrompt(name, desc, content, extraArgs string) string {
	var base string
	if body := strings.TrimSpace(content); body != "" {
		base = body
	} else if d := strings.TrimSpace(desc); d != "" {
		base = fmt.Sprintf("Apply skill %s: %s", name, d)
	} else {
		base = fmt.Sprintf("Apply skill %s", name)
	}
	if args := strings.TrimSpace(extraArgs); args != "" {
		return base + "\n\n" + args
	}
	return base
}

func renderSlashPopup(st *state.AppState, cs *composerState, opts composerOptions, prefix string) {
	all := availableSlashCommands(st, opts)
	matches := make([]slashCommandSpec, 0, len(all))
	for _, cmd := range all {
		if strings.HasPrefix(cmd.Command, prefix) {
			matches = append(matches, cmd)
		}
	}
	if len(matches) == 0 {
		return
	}
	p := theme.Current()
	theme.PopoverSurface(ui.Column().Key(opts.KeyPrefix+"-slash-pop"), p).
		FillWidth().
		Padding(theme.Space4).
		Transition(theme.Enter(theme.EnterPop)).
		Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Slash commands"})
			for _, cmd := range matches {
				sc := cmd
				row := theme.ListRow(opts.KeyPrefix+"-slash-"+sc.Command, theme.ListRowSpec{}).
					Label(sc.Command + " " + sc.Label)
				row.OnClick(func() {
					if sc.Command == "/review" {
						cs.Draft = "Please review the current git diff for bugs, edge cases, and regressions."
						cs.InputHandle.Focus()
						return
					}
					if sc.IsSkill {
						cs.Draft = formatSkillPrompt(sc.SkillName, sc.Description, sc.SkillContent, "")
						cs.InputHandle.Focus()
						return
					}
					if runBuiltinSlashCommand(sc.Command, st, cs, opts) {
						cs.Draft = ""
					}
				})
				row.Children(func() {
					theme.Icon(sc.Icon, theme.IconControl, p.TextMuted)
					theme.Label(theme.Mono, sc.Command, p.Text).SingleLine().Shrink(0)
					theme.Label(theme.Small, sc.Description, p.TextMuted).SingleLine().Grow(1).Shrink(1).MinWidth(0)
					if sc.IsSkill {
						theme.TonalChip(theme.ToneAccent, "skill")
					}
				})
			}
		})
}

// slashCommandFields splits a "/cmd args" draft into its lower-cased command
// and the rest, or reports ok=false when it is not a slash command.
func slashCommandFields(trimmed string) (cmd string, fields []string, rest string, ok bool) {
	if !strings.HasPrefix(trimmed, "/") {
		return "", nil, "", false
	}
	fields = strings.Fields(trimmed)
	if len(fields) == 0 {
		return "", nil, "", false
	}
	return strings.ToLower(fields[0]), fields, strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0])), true
}

// runBuiltinSlashCommand runs a built-in command such as /clear or /fork. These
// act locally and send no message. It reports whether it handled trimmed.
func runBuiltinSlashCommand(trimmed string, st *state.AppState, cs *composerState, opts composerOptions) bool {
	cmd, fields, _, ok := slashCommandFields(trimmed)
	if !ok {
		return false
	}

	switch cmd {
	case "/clear":
		cs.Draft = ""
		return true
	case "/compact":
		if opts.OnCompact != nil {
			opts.OnCompact()
			return true
		}
		return false
	case "/diff":
		if st != nil && opts.ThreadID != "" {
			st.OpenPaneTab(opts.ThreadID, "", state.PaneTab{Kind: state.PaneDiffs, Title: "Diffs", Closable: true})
			return true
		}
		return false
	case "/files":
		if st != nil && opts.ThreadID != "" {
			st.OpenPaneTab(opts.ThreadID, "", state.PaneTab{Kind: state.PaneFiles, Title: "Files", Closable: true})
			return true
		}
		return false
	case "/shell":
		if st != nil && opts.ThreadID != "" {
			st.OpenPaneTab(opts.ThreadID, "", state.PaneTab{Kind: state.PaneShell, Title: "Shell", Closable: true})
			return true
		}
		return false
	case "/plan":
		nextMode := protocol.PermissionPlan
		toastTitle := "Plan mode enabled"
		toastBody := "Agent will operate read-only until switched back."
		if cs.PermissionMode == protocol.PermissionPlan {
			nextMode = protocol.PermissionSupervised
			if st != nil && st.Preferences.DefaultPermissions != "" && st.Preferences.DefaultPermissions != protocol.PermissionPlan {
				nextMode = st.Preferences.DefaultPermissions
			}
			toastTitle = "Plan mode disabled"
			toastBody = fmt.Sprintf("Switched thread permissions back to %s.", nextMode)
		}
		cs.PermissionMode = nextMode
		if st != nil {
			if opts.ThreadID != "" {
				if th, ok := st.FindThread(opts.ThreadID); ok {
					th.PermissionMode = nextMode
				}
				modeCopy := nextMode
				tid := opts.ThreadID
				runBackend(st, func(ctx context.Context) error {
					_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
						ID:             tid,
						PermissionMode: &modeCopy,
					})
					return err
				}, func(err error) {
					if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
						st.PushToast(state.ToastError, "Mode update failed", err.Error())
					}
				})
			}
			st.PushToast(state.ToastInfo, toastTitle, toastBody)
		}
		return true
	case "/fork":
		if opts.OnFork != nil {
			opts.OnFork()
			return true
		}
		if st != nil && opts.ThreadID != "" {
			forkThread(st, opts.ThreadID, "")
			return true
		}
		return false
	case "/rollback":
		cpID := ""
		if len(fields) > 1 {
			cpID = fields[1]
		}
		if opts.OnRollback != nil {
			opts.OnRollback(cpID)
			return true
		}
		if st != nil && opts.ThreadID != "" {
			rollbackThread(st, opts.ThreadID, cpID, nil)
			return true
		}
		return false
	}
	return false
}

// runSkillSlashCommand expands a typed /<skill> command and submits it as a
// prompt. It reports whether it submitted.
func runSkillSlashCommand(trimmed string, st *state.AppState, cs *composerState, opts composerOptions) bool {
	cmd, _, rest, ok := slashCommandFields(trimmed)
	if !ok {
		return false
	}
	for _, sc := range availableSlashCommands(st, opts) {
		if sc.IsSkill && sc.Command == cmd {
			expanded := formatSkillPrompt(sc.SkillName, sc.Description, sc.SkillContent, rest)
			if opts.OnSubmit != nil {
				opts.OnSubmit(expanded)
				return true
			}
			cs.Draft = expanded
			return false
		}
	}
	return false
}

func forkThread(st *state.AppState, threadID, fromMessageID string) {
	if st == nil || threadID == "" {
		return
	}
	var forked protocol.Thread
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodThreadFork, protocol.ThreadForkParams{
			ThreadID:      threadID,
			FromMessageID: fromMessageID,
		}, &forked)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Fork failed", err.Error())
			return
		}
		if strings.TrimSpace(forked.ID) == "" {
			st.PushToast(state.ToastError, "Fork failed", "daemon returned empty forked thread ID")
			return
		}
		st.UpsertThread(forked)
		st.OpenOrFocusThread(forked.ID)
		title := forked.Title
		if title == "" {
			title = forked.ID
		}
		st.PushToast(state.ToastSuccess, "Thread forked", title)
	})
}

func rollbackThread(st *state.AppState, threadID, checkpointID string, onRolledBack func()) {
	if st == nil || threadID == "" {
		return
	}
	resolvedCP := strings.TrimSpace(checkpointID)
	noCheckpoints := false
	runBackend(st, func(ctx context.Context) error {
		if resolvedCP == "" {
			var cps protocol.GitCheckpointsResult
			if err := st.Backend.Call(ctx, protocol.MethodGitCheckpoints, protocol.IDParams{ID: threadID}, &cps); err != nil {
				return err
			}
			if len(cps.Checkpoints) == 0 {
				noCheckpoints = true
				return nil
			}
			latest := cps.Checkpoints[len(cps.Checkpoints)-1]
			for _, cp := range cps.Checkpoints {
				if cp.TurnIndex > latest.TurnIndex {
					latest = cp
				}
			}
			resolvedCP = latest.ID
		}
		return st.Backend.Call(ctx, protocol.MethodThreadRollback, protocol.ThreadRollbackParams{
			ThreadID:     threadID,
			CheckpointID: resolvedCP,
		}, nil)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Rollback failed", err.Error())
			return
		}
		if noCheckpoints {
			st.PushToast(state.ToastInfo, "No checkpoints available", "No turn checkpoints exist for this thread yet.")
			return
		}
		st.PushToast(state.ToastSuccess, "Rolled back", "Restored workspace to checkpoint "+resolvedCP)
		if onRolledBack != nil {
			onRolledBack()
		}
	})
}

// branchCacheKey keys git.branches results by host and directory, so a
// remote path never reuses a local path's branches.
func branchCacheKey(hostID, root, threadID string) string {
	key := strings.TrimSpace(root)
	if key == "" && threadID != "" {
		key = "thread:" + threadID
	}
	if key == "" {
		return ""
	}
	return strings.TrimSpace(hostID) + "\x00" + key
}

func ensureBranchesLoaded(st *state.AppState, cs *composerState, hostID, root, threadID string) (protocol.GitBranchesResult, bool) {
	if cs == nil || (st != nil && st.IsCloudProviderHost(hostID)) {
		return protocol.GitBranchesResult{}, false
	}
	key := branchCacheKey(hostID, root, threadID)
	if key == "" {
		return protocol.GitBranchesResult{}, false
	}
	if cs.BranchCache != nil {
		if res, ok := cs.BranchCache[key]; ok {
			return res, true
		}
	}
	if st == nil || st.Backend == nil {
		return protocol.GitBranchesResult{}, false
	}
	if cs.BranchFailedKeys != nil && cs.BranchFailedKeys[key] {
		return protocol.GitBranchesResult{}, false
	}
	if cs.BranchInFlightKey == key {
		return protocol.GitBranchesResult{}, false
	}

	cs.BranchInFlightKey = key
	var res protocol.GitBranchesResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodGitBranches, protocol.GitStatusParams{
			HostID:       strings.TrimSpace(hostID),
			WorktreePath: strings.TrimSpace(root),
			ThreadID:     threadID,
		}, &res)
	}, func(err error) {
		if cs.BranchInFlightKey == key {
			cs.BranchInFlightKey = ""
		}
		if err != nil {
			if cs.BranchFailedKeys == nil {
				cs.BranchFailedKeys = make(map[string]bool)
			}
			cs.BranchFailedKeys[key] = true
			return
		}
		if cs.BranchCache == nil {
			cs.BranchCache = make(map[string]protocol.GitBranchesResult)
		}
		cs.BranchCache[key] = res
	})

	if cs.BranchCache != nil {
		if loaded, ok := cs.BranchCache[key]; ok {
			return loaded, true
		}
	}
	return protocol.GitBranchesResult{}, false
}

func replaceTrailingToken(s *string, replacement string) {
	if s == nil {
		return
	}
	idx := strings.LastIndexAny(*s, " \t\n")
	if idx < 0 {
		*s = replacement
		return
	}
	*s = (*s)[:idx+1] + replacement
}

func updateThreadWorkspace(st *state.AppState, cs *composerState, threadID, projectID, mode, worktreePath, baseBranch string) {
	if st == nil || threadID == "" {
		return
	}
	pid := strings.TrimSpace(projectID)
	md := strings.TrimSpace(mode)
	wp := strings.TrimSpace(worktreePath)
	bb := strings.TrimSpace(baseBranch)

	params := protocol.ThreadUpdateParams{
		ID:           threadID,
		ProjectID:    &pid,
		WorktreeMode: &md,
	}
	if wp != "" {
		params.WorktreePath = &wp
	}
	if bb != "" {
		params.BaseBranch = &bb
	}

	var (
		updated      protocol.Thread
		refreshedWTs []protocol.Worktree
		refreshed    bool
	)
	runBackend(st, func(ctx context.Context) error {
		th, err := st.Backend.UpdateThread(ctx, params)
		if err != nil {
			return err
		}
		updated = th
		var wtRes protocol.WorktreeListResult
		if werr := st.Backend.Call(ctx, protocol.MethodWorktreeList, protocol.WorktreeListParams{}, &wtRes); werr == nil {
			refreshedWTs = wtRes.Worktrees
			refreshed = true
		}
		return nil
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Workspace update failed", err.Error())
			return
		}
		if updated.ID == "" {
			updated.ID = threadID
		}
		// Preserve cached fields if a minimal test backend returned only ID.
		if prev, ok := st.FindThread(threadID); ok {
			if updated.Title == "" {
				updated.Title = prev.Title
			}
			if updated.Kind == "" {
				updated.Kind = prev.Kind
			}
			if updated.Status == "" {
				updated.Status = prev.Status
			}
			if updated.ProjectID == "" && pid != "" {
				updated.ProjectID = pid
			}
			if updated.WorktreeMode == "" && md != "" {
				updated.WorktreeMode = md
			}
			if updated.WorktreePath == "" && wp != "" {
				updated.WorktreePath = wp
			}
			if updated.Branch == "" && bb != "" {
				updated.Branch = bb
			}
		}
		st.UpsertThread(updated)
		if refreshed {
			st.Worktrees = refreshedWTs
		}
		if cs != nil {
			if cs.BranchCache != nil {
				clear(cs.BranchCache)
			}
			if cs.BranchFailedKeys != nil {
				clear(cs.BranchFailedKeys)
			}
			cs.BranchInFlightKey = ""
		}
		summary := "Moved to Scratch workspace"
		if updated.ProjectID != "" {
			projName := updated.ProjectID
			for _, pr := range st.Projects {
				if pr.ID == updated.ProjectID {
					projName = pr.Name
					break
				}
			}
			switch updated.WorktreeMode {
			case "checkout":
				summary = "Checkout · " + projName
			case "existing_worktree", "worktree":
				if updated.WorktreePath != "" {
					summary = "Worktree · " + filepath.Base(updated.WorktreePath)
				} else {
					summary = "Worktree · " + projName
				}
			default:
				summary = projName
			}
		}
		st.PushToast(state.ToastSuccess, "Workspace updated", summary)
	})
}

func moveTargetHosts(st *state.AppState, currentHostID string) []protocol.Host {
	if st == nil {
		return nil
	}
	curRemote := st.IsRemoteHost(currentHostID)
	out := make([]protocol.Host, 0, len(st.Hosts)+1)
	hasLocal := false
	for _, h := range st.Hosts {
		if h.IsLocal || h.Kind == protocol.HostKindLocal || h.ID == "local" {
			hasLocal = true
			if curRemote {
				out = append(out, h)
			}
			continue
		}
		if h.ID == "" || h.ID == currentHostID {
			continue
		}
		if h.Kind == protocol.HostKindSandbox {
			if h.Status != protocol.HostStatusError {
				out = append(out, h)
			}
			continue
		}
		if h.Status == protocol.HostStatusOnline || h.Status == protocol.HostStatusConnecting {
			out = append(out, h)
		}
	}
	if curRemote && !hasLocal {
		out = append([]protocol.Host{{
			ID:        "local",
			Name:      "Local Mac",
			Kind:      protocol.HostKindLocal,
			Transport: protocol.HostTransportLocal,
			Status:    protocol.HostStatusOnline,
			IsLocal:   true,
			Enabled:   true,
		}}, out...)
	}
	return out
}

func moveThreadToHost(st *state.AppState, threadID, targetHostID string) {
	if st == nil || threadID == "" || targetHostID == "" {
		return
	}
	params := protocol.ThreadMoveHostParams{
		ThreadID:          threadID,
		TargetHostID:      targetHostID,
		IncludeDirtyPatch: true,
		ArchiveSource:     true,
	}
	var res protocol.ThreadMoveHostResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodThreadMoveHost, params, &res)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Failed to move thread", err.Error())
			return
		}
		if src, ok := st.FindThread(threadID); ok {
			src.Archived = true
		}
		if res.TargetThread.ID != "" {
			if res.TargetThread.HostID == "" && st.IsRemoteHost(targetHostID) {
				res.TargetThread.HostID = targetHostID
			}
			st.UpsertThread(res.TargetThread)
			st.OpenOrFocusThread(res.TargetThread.ID)
		}
		dest := st.HostDisplayName(targetHostID)
		body := "Moved to " + dest
		if len(res.Warnings) > 0 {
			body += " · Warning: " + strings.Join(res.Warnings, "; ")
		}
		st.PushToast(state.ToastSuccess, "Thread moved", body)
	})
}

// renderComposerFooter renders Glitched's subtle env-row directly below the
// floating composer card: workspace/worktree, host, branch switcher, Move to
// Machine / Sandbox menu, and clickable +N -M DiffStat strip.
func renderComposerFooter(st *state.AppState, cs *composerState, threadID string) ui.Element {
	p := threadPalette(st)
	var th *protocol.Thread
	if st != nil {
		th, _ = st.FindThread(threadID)
	}

	wsLabel := "Scratch workspace"
	wsIcon := "folder"
	branch := ""
	var diffStat *protocol.DiffStat

	if th != nil {
		switch th.WorktreeMode {
		case "worktree", "existing_worktree":
			wsLabel = "Worktree"
			wsIcon = "arrow.triangle.branch"
		case "checkout":
			wsLabel = "Checkout"
		case "scratch":
			wsLabel = "Scratch"
		default:
			if th.ProjectID == "" {
				wsLabel = "Scratch"
			} else {
				wsLabel = "Local"
			}
		}
		if th.ProjectID == "" && (th.WorktreeMode == "" || th.WorktreeMode == "scratch") {
			wsLabel = "Scratch workspace"
		} else if th.WorktreePath != "" {
			wsLabel += " · " + filepath.Base(th.WorktreePath)
		} else if st != nil && th.ProjectID != "" {
			for _, pr := range st.Projects {
				if pr.ID == th.ProjectID {
					wsLabel += " · " + pr.Name
					break
				}
			}
		}
		if th.Branch != "" {
			branch = th.Branch
		}
		diffStat = th.DiffStat
	}

	root := composerWorkspaceRoot(st, cs, threadID)
	hostID := ""
	if th != nil {
		hostID = th.HostID
	}
	fetched, hasFetched := ensureBranchesLoaded(st, cs, hostID, root, threadID)
	if branch == "" && hasFetched && fetched.Current != "" {
		branch = fetched.Current
	}
	if branch == "" {
		branch = "main"
	}

	branchChoices := make([]string, 0, len(fetched.Branches)+2)
	addBranch := func(b string) {
		b = strings.TrimSpace(b)
		if b != "" && !slices.Contains(branchChoices, b) {
			branchChoices = append(branchChoices, b)
		}
	}
	if hasFetched && (len(fetched.Branches) > 0 || fetched.Current != "") {
		addBranch(branch)
		addBranch(fetched.Current)
		for _, b := range fetched.Branches {
			addBranch(b)
		}
	} else {
		// Offline/empty fallback only.
		addBranch(branch)
		if len(branchChoices) == 0 {
			addBranch("main")
		}
	}

	wsDisplay := truncateLabel(wsLabel, 24)
	branchDisplay := truncateLabel(branch, 22)

	// TODO(mygo 1.0): .MinHeight(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.MinHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	return ui.Row().Key("composer-footer-"+threadID).
		Style(style.Width(style.Fill), style.MinHeight(theme.SizeDefault.Height()), style.Padding(theme.Space8, theme.Space6, 0, theme.Space6), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.NoShrink(true)).
		Children(func() {
			// Left: quiet ghost controls for host, workspace and branch.
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Overflow(style.Clip), style.Align(style.Center), style.Gap(theme.Space2)).Children(func() {
				if th != nil && st != nil && st.IsRemoteHost(th.HostID) {
					hostIcon := "laptopcomputer"
					if pid, ok := state.ParseCloudProviderHostID(th.HostID); ok {
						hostIcon = state.SandboxProviderIcon(pid)
					} else if h, ok := st.HostByID(th.HostID); ok && h.Kind == protocol.HostKindSandbox {
						if h.Sandbox != nil {
							hostIcon = state.SandboxProviderIcon(h.Sandbox.ProviderID)
						} else {
							hostIcon = "cloud"
						}
					}
					hostName := st.HostDisplayName(th.HostID)
					// TODO(mygo 1.0): envControl no longer takes a context: give the key to the element it makes with .Key
					envControl(hostIcon, hostName, "Host: "+hostName, "", false)
				}

				// TODO(mygo 1.0): envControl no longer takes a context: give the key to the element it makes with .Key
				wsBtn := envControl(wsIcon, wsDisplay, "Workspace "+wsLabel, "Workspace: "+wsLabel, true)
				wsBtn.PopoverMenuButton(func(m *ui.Menu) {
					if st != nil && len(st.Projects) > 0 {
						for _, pr := range st.Projects {
							proj := pr
							wts := st.WorktreesForProject(proj.ID)
							m.Submenu(proj.Name, func(sub *ui.Menu) {
								isNewWT := th != nil && th.ProjectID == proj.ID && th.WorktreeMode == "worktree"
								if sub.Item("New worktree in " + proj.Name).
									Subtitle("Create an isolated git worktree").
									Radio(isNewWT).
									Chosen() {
									updateThreadWorkspace(st, cs, threadID, proj.ID, "worktree", "", proj.DefaultBranch)
								}
								isCheckout := th != nil && th.ProjectID == proj.ID && th.WorktreeMode == "checkout"
								if sub.Item("Current checkout in " + proj.Name).
									Subtitle(proj.RootPath).
									Radio(isCheckout).
									Chosen() {
									updateThreadWorkspace(st, cs, threadID, proj.ID, "checkout", "", proj.DefaultBranch)
								}
								if len(wts) > 0 {
									sub.Separator()
									for _, wt := range wts {
										w := wt
										isCurWT := th != nil && th.WorktreePath != "" && th.WorktreePath == w.Path
										if sub.Item(worktreeMenuLabel(w)).
											Subtitle(w.Path).
											Radio(isCurWT).
											Chosen() {
											updateThreadWorkspace(st, cs, threadID, proj.ID, "existing_worktree", w.Path, w.Branch)
										}
									}
								}
							})
						}
						m.Separator()
					}
					curHostID := ""
					if th != nil {
						curHostID = th.HostID
					}
					addFooterLabel := "+ Add project…"
					if st != nil && !st.IsLocalMacHost(curHostID) && !st.IsCloudProviderHost(curHostID) {
						addFooterLabel = "+ Add project on " + st.HostDisplayName(curHostID) + "…"
					}
					if m.Item(addFooterLabel).Chosen() && st != nil {
						targetHostID := curHostID
						st.OpenAddProjectModal(targetHostID, "", func(proj protocol.Project) {
							if proj.ID == "" {
								return
							}
							updateThreadWorkspace(st, cs, threadID, proj.ID, "worktree", "", proj.DefaultBranch)
						})
					}
					if targets := moveTargetHosts(st, curHostID); len(targets) > 0 {
						m.Separator()
						m.Submenu("Move to Machine / Sandbox", func(sub *ui.Menu) {
							for _, target := range targets {
								dst := target
								name := dst.Name
								if name == "" {
									name = st.HostDisplayName(dst.ID)
								}
								subLabel := hostMenuSubtitle(dst)
								if dst.IsLocal || dst.Kind == protocol.HostKindLocal {
									if st.IsRemoteHub() {
										subLabel = "Active VPS hub"
									} else {
										subLabel = "This computer"
									}
								}
								if sub.Item(name).Subtitle(subLabel).Chosen() {
									moveThreadToHost(st, threadID, dst.ID)
								}
							}
						})
					}
					if th == nil || th.Kind != protocol.ThreadKindCaptain {
						m.Separator()
						isScratch := th == nil || (th.ProjectID == "" && (th.WorktreeMode == "" || th.WorktreeMode == "scratch"))
						if m.Item("Move to Scratch").Radio(isScratch).Chosen() {
							updateThreadWorkspace(st, cs, threadID, "", "scratch", "", "")
						}
					}
				}, ui.PopoverMenuButtonOptions{
					At:   style.AnchorTopStart,
					Self: style.AnchorBottomStart,
				})

				// TODO(mygo 1.0): envControl no longer takes a context: give the key to the element it makes with .Key
				branchBtn := envControl("arrow.triangle.pull", branchDisplay, "Branch "+branch, "Branch: "+branch, true)
				branchBtn.PopoverMenuButton(func(m *ui.Menu) {
					for _, b := range branchChoices {
						br := b
						if m.Item(br).Radio(br == branch).Chosen() {
							if th != nil {
								th.Branch = br
								wp := th.WorktreePath
								if wp == "" {
									wp = root
								}
								if cs != nil && cs.BranchCache != nil {
									cacheKey := strings.TrimSpace(root)
									if cacheKey == "" {
										cacheKey = "thread:" + threadID
									}
									if cur, ok := cs.BranchCache[cacheKey]; ok {
										cur.Current = br
										cs.BranchCache[cacheKey] = cur
									}
								}
								runBackend(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodGitCheckout, protocol.GitCheckoutParams{
										WorktreePath: wp,
										ThreadID:     threadID,
										Branch:       br,
									}, nil)
								}, nil)
							}
						}
					}
				}, ui.PopoverMenuButtonOptions{
					At:   style.AnchorTopStart,
					Self: style.AnchorBottomStart,
				})
			})

			// Right: Bare clickable +N -M DiffStat chip opening Diffs pane
			additions, deletions, files := 0, 0, 0
			if diffStat != nil {
				additions = diffStat.Additions
				deletions = diffStat.Deletions
				files = diffStat.FilesChanged
			}
			diffChip := theme.ButtonFrame("footer-diffstat-"+threadID, theme.ButtonGhost, theme.SizeCompact, false).
				Padding(0, theme.Space6).
				Tooltip("Open Diffs pane (⌘D)").
				Label(fmt.Sprintf("Diff stat +%d -%d", additions, deletions))
			diffChip.OnClick(func() {
				if st != nil {
					st.OpenPaneTab(threadID, "", state.PaneTab{
						Kind:     state.PaneDiffs,
						Title:    "Diffs",
						Closable: true,
					})
				}
			})
			diffChip.Children(func() {
				theme.Icon("doc.on.doc", 12, p.TextMuted)
				theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("+%d", additions), p.DiffAdd)).SingleLine()
				theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("−%d", deletions), p.DiffDel)).SingleLine()
				if files > 0 {
					theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d files", files), p.TextMuted)).SingleLine()
				}
			})
		})
}

func truncateLabel(s string, maxRunes int) string {
	r := []rune(s)
	if maxRunes <= 1 || len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func formatCompactTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// applyChatQuotes drains the "Add to chat" quotes queued for threadID ("" for
// Home) into the composer draft and asks for the caret at the end. It reports
// whether anything was added.
func applyChatQuotes(st *state.AppState, cs *composerState, threadID string) bool {
	quotes := st.TakeChatQuotes(threadID)
	if len(quotes) == 0 {
		return false
	}
	for _, q := range quotes {
		cs.Draft = state.AppendQuoteToDraft(cs.Draft, q)
	}
	cs.PendingCaretEnd = true
	return true
}
