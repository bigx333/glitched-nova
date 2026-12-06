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

// composerState holds persistent per-composer state stored via ui.Local.
// All fields are plain Go types or non-transient ui.Handle values.
type composerState struct {
	Initialized            bool
	UserPickedModel        bool
	UserPickedPerm         bool
	UserPickedSpeed        bool
	SkipPersistDefaultPerm bool
	Draft           string
	ProviderID      string
	ModelID         string
	Effort          protocol.ReasoningEffort
	Speed           protocol.ModelSpeed
	SpeedChangedAt  time.Time
	PermissionMode  protocol.PermissionMode
	Attachments     []composerAttachment
	EnvVars         []composerEnvDraft
	FolderID        string
	TagIDs          []string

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
func renderMessageQueue(c *ui.Context, st *state.AppState, threadID string) ui.Element {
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
	p := theme.Current(c)
	tk := novaStyle(p)

	box := ui.Column(c.Key("msg-queue-"+threadID)).
		FillWidth().
		Padding(8, 10).
		Gap(6).
		Radius(novaRadiusCard).
		Background(tk.Section).
		Border(0.5, tk.Border1).
		Shrink(0)

	box.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				theme.Icon(c, "tray.full", 12, tk.PrimaryInk)
				ui.Text(c, fmt.Sprintf("Queued follow-ups (%d)", len(queued))).
					FontSize(12).
					FontWeight(500).
					TextColor(p.Text).
					SingleLine()
			})
			ui.Text(c, "Runs next when current turn settles").
				FontSize(11.5).
				TextColor(tk.Muted2).
				SingleLine()
		})

		for i, item := range queued {
			qm := item
			idx := i
			ui.Row(c.Key("qrow-"+qm.ID)).
				FillWidth().
				Padding(6, 8).
				Radius(novaRadiusControl).
				Background(tk.Card).
				Border(0.5, tk.Border1).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Children(func() {
					ui.Row(c).Grow(1).AlignItems(ui.Center).Gap(6).Children(func() {
						theme.Badge(c, fmt.Sprintf("#%d", idx+1), tk.Muted2, tk.Secondary)
						ui.Text(c, strings.TrimSpace(qm.Text)).
							FontSize(12.5).
							TextColor(p.Text).
							SingleLine()
					})

					ui.Row(c).AlignItems(ui.Center).Gap(4).Shrink(0).Children(func() {
						sendNowBtn := ui.ButtonBase(c.Key("qsend-"+qm.ID)).
							Height(24).
							Padding(0, 8).
							Radius(novaRadiusControl).
							Background(p.AccentSoft).
							AlignItems(ui.Center).
							Gap(4).
							Label("Send now")
						if sendNowBtn.Hovered() {
							sendNowBtn.Background(p.Accent.Alpha(0.22))
						}
						sendNowBtn.OnClick(func() {
							steerQueuedMessage(st, threadID, qm)
						})
						sendNowBtn.Children(func() {
							theme.Icon(c, "bolt", 11, tk.PrimaryInk)
							ui.Text(c, "Send now").FontSize(11.5).FontWeight(500).TextColor(tk.PrimaryInk).SingleLine()
						})

						cancelBtn := ui.ButtonBase(c.Key("qcancel-"+qm.ID)).
							Height(24).
							Padding(0, 7).
							Radius(novaRadiusControl).
							Background(tk.Card).
							Border(0.5, tk.Border2).
							AlignItems(ui.Center).
							Label("Cancel queued message")
						if cancelBtn.Hovered() {
							cancelBtn.Background(p.DangerSoft)
						}
						cancelBtn.OnClick(func() {
							cancelQueuedMessage(st, threadID, qm.ID)
						})
						cancelBtn.Children(func() {
							ui.Text(c, "Cancel").FontSize(11.5).TextColor(tk.Muted1).SingleLine()
						})
					})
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

// renderComposer builds Glitched Nova's floating Radius(20) frosted composer card
// (shared by HomeView and ChatView).
func renderComposer(c *ui.Context, st *state.AppState, cs *composerState, opts composerOptions) ui.Element {
	p := threadPalette(c, st)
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

	outer := ui.Column(c.Key(opts.KeyPrefix+"-composer-outer")).
		FillWidth().
		Gap(6).
		Shrink(0)

	outer.Children(func() {
		// Inline @ mention suggestion popup above composer
		if query, active := activeMentionQuery(cs.Draft); active {
			renderMentionPopup(c, st, cs, opts.KeyPrefix, opts.ThreadID, query)
		}

		// Inline / slash command picker above composer
		if prefix, active := activeSlashPrefix(cs.Draft); active {
			renderSlashPopup(c, st, cs, opts, prefix)
		}

		// Optional inline attachment path adder
		if cs.ShowAttachBar {
			renderAttachBar(c, st, cs, opts)
		}

		// Optional inline environment variables panel
		if cs.ShowEnvPanel {
			renderEnvDraftPanel(c, st, cs, opts.KeyPrefix, opts.ThreadID)
		}

		// Glitched floating Radius(20) frosted composer card.
		card := ui.Column(c.Key(opts.KeyPrefix + "-composer-card")).
			FillWidth().
			Radius(composerRadius)
		if opts.IsHome {
			card.MinHeight(heroComposerMinH)
		}

		if card.FocusWithin() || cs.InputHandle.Focused(c) {
			card.Shadow(0, 0, 0, 3, p.Accent.Alpha(0.22))
		}
		if !opts.Disabled {
			if dropped := card.DroppedFiles(); len(dropped) > 0 {
				attachLocalFiles(st, cs, opts.ThreadID, dropped)
			}
			if card.FileDragOver() {
				card.Shadow(0, 0, 0, 3, p.Accent.Alpha(0.5))
			}
		}

		if !isCaptain {
			fxMode := cs.AccessChangedMode
			if fxMode == "" {
				fxMode = cs.PermissionMode
			}
			ApplyAccessEffects(card, fxMode, cs.AccessChangedAt, reduceMotion)
		}

		theme.Frosted(c, card, p).
			Shadow(0, 12, 32, 0, composerShadowColor(p)).
			Clip().
			Children(func() {
				theme.WorkingGlow(c, card, opts.IsRunning, composerRadius, p.Accent)

				renderAttachmentThumbs(c, cs, opts.KeyPrefix, tk)

				// Staged attachments / metadata chip strip
				hasChipAttachments := slices.ContainsFunc(cs.Attachments, func(a composerAttachment) bool { return a.Thumb == nil })
				if hasChipAttachments || len(cs.EnvVars) > 0 || cs.FolderID != "" || len(cs.TagIDs) > 0 {
					ui.Row(c.Key(opts.KeyPrefix+"-chips")).
						FillWidth().
						Padding(12, 14, 0, 14).
						Wrap().
						Gap(6).
						AlignItems(ui.Center).
						Children(func() {
							for _, att := range cs.Attachments {
								if att.Thumb != nil {
									continue
								}
								a := att
								ui.Row(c.Key(opts.KeyPrefix+"-att-"+a.ID)).
									AlignItems(ui.Center).
									Gap(5).
									Padding(2, 7).
									Radius(novaRadiusControl).
									Background(tk.Secondary).
									Border(0.5, tk.Border1).
									Children(func() {
										theme.Icon(c, "doc.text", 11, tk.PrimaryInk)
										ui.Text(c, a.Filename).FontSize(12).TextColor(p.Text).SingleLine()
										rm := ui.ButtonBase(c.Key(opts.KeyPrefix+"-rmatt-"+a.ID)).
											Size(16, 16).
											Center().
											Radius(4).
											Label("Remove " + a.Filename)
										if rm.Hovered() {
											rm.Background(tk.SecondaryHover)
										}
										rm.OnClick(func() {
											cs.Attachments = slices.DeleteFunc(cs.Attachments, func(x composerAttachment) bool { return x.ID == a.ID })
										})
										rm.Children(func() {
											theme.Icon(c, "xmark", 9, tk.Muted2)
										})
									})
							}
							if len(cs.EnvVars) > 0 {
								theme.Pill(c, "bolt", fmt.Sprintf("%d env", len(cs.EnvVars)), tk.Info, p.InfoSoft)
							}
							if cs.FolderID != "" && st != nil {
								for _, f := range st.Folders {
									if f.ID == cs.FolderID {
										theme.Pill(c, "folder", f.Name, tk.Muted1, tk.Secondary)
										break
									}
								}
							}
							if len(cs.TagIDs) > 0 && st != nil {
								for _, tid := range cs.TagIDs {
									for _, tag := range st.Tags {
										if tag.ID == tid {
											theme.Pill(c, "pin", tag.Name, tk.PrimaryInk, p.AccentSoft)
											break
										}
									}
								}
							}
						})
				}

				// Multiline TextArea inside the frosted card.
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

				ta := ui.TextArea(c.Key(opts.KeyPrefix+"-textarea"), &cs.Draft).
					Bind(&cs.InputHandle).
					FillWidth().
					MinHeight(64).
					Lines(2, 10).
					Placeholder(placeholder).
					PlaceholderColor(placeholderColor).
					Background(ui.Transparent).
					Border(0, ui.Transparent).
					FocusRing(false).
					Padding(14, 16, 4, 16).
					FontSize(14).
					FontWeight(450).
					Label(placeholder)
				if opts.IsHome {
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
				if ta.Changed() && st != nil {
					st.WakeWind()
				}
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
					renderPromptSuggestionBar(c, st, cs, opts.KeyPrefix, opts.ThreadID, offeredSuggestion, p, tk)
				}

				// Bottom controls row INSIDE the floating card.
				ui.Row(c.Key(opts.KeyPrefix + "-toolbar")).
					FillWidth().
					Padding(6, 10, 8, 10).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(8).
					Children(func() {
						// Left controls: Two-Pane Model Picker | optional 1x16 divider | optional Access Picker (hidden on Captains)
						// Shrinks before the right controls: on a narrow composer the
						// access picker's label ellipsizes instead of running under them.
						ui.Row(c).AlignItems(ui.Center).Gap(2).Shrink(1).MinWidth(0).ClipX().Children(func() {
							renderModelPickerButton(c, st, cs, opts.KeyPrefix, opts.ThreadID)
							if !isCaptain {
								ui.Box(c).Size(1, 16).Background(p.Border).Margin(0, 4).Shrink(0)
								renderPermissionModeButton(c, st, cs, opts.KeyPrefix, opts.ThreadID)
							}
						})

						// Right controls: ContextMeter (thread only) + Paperclip attach + Queue pill + Circular 30x30 Send/Stop
						ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
							if !opts.IsHome && opts.ThreadID != "" {
								renderContextMeter(c, st, cs, opts.ThreadID, opts.OnCompact)
							}

							attachTip := "Attach files"
							if reason := composerImagesUnsupported(st, cs, opts.ThreadID); reason != "" {
								attachTip = "Attach files (images disabled: " + reason + ")"
							}
							attachBtn := theme.GhostButton(c, opts.KeyPrefix+"-attach-btn", p, cs.ShowAttachBar).
								Size(28, 28).
								Padding(0).
								Center().
								Shrink(0).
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
								paperclipIcon(c, 14, attachColor)
							})

							hasContent := !opts.Disabled && !composerUploadsPending(cs) && (strings.TrimSpace(cs.Draft) != "" || len(cs.Attachments) > 0)
							if opts.IsRunning && !opts.Disabled {
								if hasContent {
									// One send pill whose action follows Settings → "Messages sent
									// while the agent is working" (steer by default).
									steer := busyDeliveryFor(st, cs, opts.ThreadID) == "steer"
									label, tip := "Queue", "Send after this turn"
									if steer {
										label, tip = "Steer", "Send into the running turn"
									}
									busyBtn := ui.ButtonBase(c.Key(opts.KeyPrefix+"-busy-send-btn")).
										Height(30).
										Padding(0, 12).
										Radius(15).
										Border(1, p.Border).
										Background(ui.Transparent).
										AlignItems(ui.Center).
										Gap(6).
										Shrink(0).
										Cursor(ui.CursorPointer).
										Transition(theme.HoverFade).
										Tooltip(tip).
										Label(label)
									if busyBtn.Hovered() {
										busyBtn.Background(p.SurfaceHover)
									}
									busyBtn.OnClick(func() {
										submitNow(cs.Draft)
									})
									busyBtn.Children(func() {
										if steer {
											theme.Icon(c, "bolt", 12, p.TextMuted)
										} else {
											clockIcon(c, 12, p.TextMuted)
										}
										ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(p.Text).SingleLine()
									})
								}

								stopBtn := ui.ButtonBase(c.Key(opts.KeyPrefix+"-stop-btn")).
									Size(30, 30).
									Center().
									Radius(15).
									Shrink(0).
									Cursor(ui.CursorPointer).
									Tooltip("Stop run (⌘.)").
									Label("Stop")
								stopBg := p.Accent
								if stopBtn.Pressed() {
									stopBg = p.AccentPressed
								} else if stopBtn.Hovered() {
									stopBg = p.AccentHover
								}
								stopBtn.Background(stopBtn.AnimateColor("stop-bg", stopBg, ui.Animation{Duration: 150 * time.Millisecond, Ease: theme.Ease}))
								if !reduceMotion {
									pose := ui.Pose{}
									if stopBtn.Pressed() {
										pose.Scale = 0.97
									}
									stopBtn.AnimatePose(pose, ui.Animation{Duration: 140 * time.Millisecond, Ease: theme.EaseOut})
								}
								stopBtn.OnClick(func() {
									if opts.OnStop != nil {
										opts.OnStop()
									}
								})
								stopBtn.Children(func() {
									ui.Box(c).Size(10, 10).Radius(2).Background(p.AccentText)
								})
							} else {
								submitLabel := opts.SubmitLabel
								if submitLabel == "" {
									submitLabel = "Send"
								}
								sendBtn := ui.ButtonBase(c.Key(opts.KeyPrefix+"-send-btn")).
									Size(30, 30).
									Center().
									Radius(15).
									Shrink(0).
									Cursor(ui.CursorPointer).
									Tooltip(submitLabel).
									Label(submitLabel).
									Disabled(!hasContent)
								sendBg := p.Accent
								arrowCol := p.AccentText
								if !hasContent {
									if p.Dark {
										sendBg = p.Text.Alpha(0.14)
									} else {
										sendBg = p.Text.Alpha(0.09)
									}
									arrowCol = p.TextMuted
								} else if sendBtn.Pressed() {
									sendBg = p.AccentPressed
								} else if sendBtn.Hovered() {
									sendBg = p.AccentHover
								}
								sendBtn.Background(sendBtn.AnimateColor("send-bg", sendBg, ui.Animation{Duration: 150 * time.Millisecond, Ease: theme.Ease}))
								if !reduceMotion {
									pose := ui.Pose{}
									if sendBtn.Pressed() && hasContent {
										pose.Scale = 0.97
									}
									sendBtn.AnimatePose(pose, ui.Animation{Duration: 140 * time.Millisecond, Ease: theme.EaseOut})
								}
								sendBtn.OnClick(func() {
									submitNow(cs.Draft)
								})
								sendBtn.Children(func() {
									sendArrowIcon(c, arrowCol)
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
	c *ui.Context,
	st *state.AppState,
	cs *composerState,
	keyPrefix string,
	threadID string,
	suggestion string,
	p theme.Palette,
	tk novaTokens,
) {
	ui.Row(c.Key(keyPrefix+"-prompt-sug-bar")).
		FillWidth().
		Padding(0, 14, 2, 14).
		AlignItems(ui.Center).
		Gap(6).
		Shrink(0).
		Children(func() {
			acceptBtn := ui.ButtonBase(c.Key(keyPrefix+"-prompt-sug-accept")).
				Height(22).
				Padding(0, 8).
				Radius(theme.PillRadius).
				Background(p.AccentSoft).
				Border(0.5, p.Accent.Alpha(0.28)).
				AlignItems(ui.Center).
				Gap(5).
				Shrink(0).
				Cursor(ui.CursorPointer).
				Transition(theme.HoverFade).
				Tooltip("Press Tab or click to insert suggested prompt").
				Label("Accept suggested prompt")
			if acceptBtn.Hovered() {
				acceptBtn.Background(p.Accent.Alpha(0.20))
			}
			acceptBtn.OnClick(func() {
				cs.Draft = suggestion
				cs.PendingCaretEnd = true
				cs.InputHandle.Focus(c)
			})
			acceptBtn.Children(func() {
				theme.Icon(c, "sparkles", 11, tk.PrimaryInk)
				ui.Text(c, "⇥ Tab").FontSize(11).FontWeight(550).TextColor(tk.PrimaryInk).SingleLine()
			})

			dismissBtn := ui.ButtonBase(c.Key(keyPrefix+"-prompt-sug-dismiss")).
				Size(22, 22).
				Center().
				Radius(theme.PillRadius).
				Shrink(0).
				Cursor(ui.CursorPointer).
				Transition(theme.HoverFade).
				Tooltip("Dismiss suggestion (Esc)").
				Label("Dismiss suggested prompt")
			dismissCol := p.TextMuted
			if dismissBtn.Hovered() {
				dismissBtn.Background(p.SurfaceHover)
				dismissCol = p.Text
			}
			dismissBtn.OnClick(func() {
				if st != nil {
					st.DismissPromptSuggestion(threadID)
				}
				cs.InputHandle.Focus(c)
			})
			dismissBtn.Children(func() {
				theme.Icon(c, "xmark", 10, dismissCol)
			})
		})
}

// renderContextMeter renders the token-usage pill and breakdown popover with Compact button.
func renderContextMeter(c *ui.Context, st *state.AppState, cs *composerState, threadID string, onCompact func()) {
	p := threadPalette(c, st)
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

	tk := novaStyle(p)
	label, pct, limitKnown := contextMeterLabel(usage)
	fg := tk.Muted2
	if pct >= 85 {
		fg = tk.Destructive
	} else if pct >= 65 {
		fg = tk.WarningFg
	}

	anchor := ui.ButtonBase(c.Key("ctx-meter-"+threadID)).
		Bind(&cs.ContextHandle).
		Height(28).
		Padding(0, 7).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Gap(5).
		Tooltip("Context window usage").
		Label("Context " + label)
	if anchor.Hovered() {
		anchor.Background(tk.Secondary)
	}
	anchor.OnClick(func() {
		cs.ShowContextPop = !cs.ShowContextPop
	})
	anchor.Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(fg)
		short := formatCompactTokens(usage.UsedTokens)
		if limitKnown {
			short = fmt.Sprintf("%.0f%%", pct)
		}
		ui.Text(c, short).
			FontSize(12).
			FontWeight(500).
			TextColor(fg).
			FontFeatures("tnum").
			SingleLine()
	})

	ui.Popover(c.Key("ctx-pop-"+threadID), anchor, &cs.ShowContextPop, func() {
		ui.Column(c).Width(260).Padding(12).Gap(8).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, "Context Window").FontSize(12.5).Bold().TextColor(p.Text)
				ui.Text(c, label).FontSize(11).TextColor(fg).FontFeatures("tnum")
			})

			if limitKnown {
				barPct := float32(pct)
				if barPct > 100 {
					barPct = 100
				}
				if barPct < 2 && usage.UsedTokens > 0 {
					barPct = 2
				}
				ui.Column(c).FillWidth().Height(10).Justify(ui.Center).Children(func() {
					ui.Row(c).FillWidth().Height(6).Radius(3).Background(p.Surface).Clip().
						Role(ui.RoleMeter).Label("Context used").Value(fmt.Sprintf("%.0f%%", pct)).Children(func() {
						ui.Box(c).Width(236 * barPct / 100).FillHeight().Background(fg)
					})
					if tickFrac, ok := contextMeterCompactTickFraction(usage); ok {
						ui.Box(c).Key("ctx-compact-tick-"+threadID).Absolute().
							Left(min(max(236*tickFrac-0.75, 0), 234.5)).Top(0).Size(1.5, 10).Radius(0.75).
							Background(p.Text.Alpha(0.7)).PassThrough().
							Role(ui.RoleImage).Label("Auto-compact threshold")
					}
				})
			}

			// Segment breakdown
			if len(usage.Segments) > 0 {
				theme.Divider(c)
				for _, seg := range usage.Segments {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, seg.Label).FontSize(11.5).TextColor(p.TextSecondary)
						ui.Text(c, formatCompactTokens(seg.Tokens)).FontSize(11.5).TextColor(p.TextMuted).FontFeatures("tnum")
					})
				}
			}
			if usage.CompactAtTokens > 0 {
				ui.Text(c, "Auto-compact at "+formatCompactTokens(usage.CompactAtTokens)).
					FontSize(11).
					TextColor(p.TextMuted)
			}

			renderThreadUsageSection(c, st, threadID)

			theme.Divider(c)
			ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
				ui.PrimaryButton(c.Key("ctx-compact-"+threadID), "Compact").
					Height(26).
					Padding(0, 10).
					FontSize(12).
					OnClick(func() {
						cs.ShowContextPop = false
						if onCompact != nil {
							onCompact()
						}
					})
			})
		})
	})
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

func renderAttachBar(c *ui.Context, st *state.AppState, cs *composerState, opts composerOptions) {
	p := theme.Current(c)
	tk := novaStyle(p)
	keyPrefix := opts.KeyPrefix
	submitAttach := func() {
		attachLocalFile(st, cs, opts.ThreadID, cs.AttachPathText)
	}
	ui.Row(c.Key(keyPrefix+"-attach-bar")).
		FillWidth().
		Padding(8, 10).
		Radius(novaRadiusCard).
		Background(tk.Card).
		Border(0.5, tk.Border2).
		AlignItems(ui.Center).
		Gap(8).
		Children(func() {
			theme.Icon(c, "doc.text", 13, tk.Muted1)
			inp := ui.TextInput(c.Key(keyPrefix+"-attach-input"), &cs.AttachPathText).
				Bind(&cs.AttachHandle).
				Grow(1).
				Height(30).
				Padding(0, 10).
				Placeholder("Enter file path to attach (e.g. internal/app/main.go)").
				FontSize(12)
			inp.OnSubmit(submitAttach)

			addLbl := "Attach"
			if cs.PendingUploads > 0 {
				addLbl = "Uploading..."
			}
			addBtn := ui.Button(c.Key(keyPrefix+"-attach-add"), addLbl).
				Height(28).
				Radius(novaRadiusControl).
				FontSize(12).
				Disabled(cs.PendingUploads > 0)
			addBtn.OnClick(submitAttach)
			theme.IconButton(c.Key(keyPrefix+"-attach-close"), "xmark", "Close", false).
				OnClick(func() { cs.ShowAttachBar = false })
		})
}

func renderEnvDraftPanel(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	ui.Column(c.Key(keyPrefix+"-env-panel")).
		FillWidth().
		Padding(10, 12).
		Gap(6).
		Radius(novaRadiusCard).
		Background(tk.Card).
		Border(0.5, tk.Border2).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, "Environment variables").FontSize(12).Bold().TextColor(p.Text)
				theme.IconButton(c.Key(keyPrefix+"-env-close"), "xmark", "Close", false).
					OnClick(func() { cs.ShowEnvPanel = false })
			})
			for i, ev := range cs.EnvVars {
				idx := i
				valText := ev.Value
				if ev.Secret {
					valText = "••••••••"
				}
				ui.Row(c.Key(fmt.Sprintf("%s-env-%d", keyPrefix, idx))).
					FillWidth().
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Padding(4, 6).
					Radius(5).
					Background(p.Panel).
					Children(func() {
						ui.Text(c, ev.Key+"="+valText).Font("monospace").FontSize(11.5).TextColor(p.Text)
						theme.IconButton(c.Key(fmt.Sprintf("%s-rmenv-%d", keyPrefix, idx)), "xmark", "Remove", false).
							OnClick(func() {
								if idx >= 0 && idx < len(cs.EnvVars) {
									cs.EnvVars = slices.Delete(cs.EnvVars, idx, idx+1)
								}
							})
					})
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				ui.TextInput(c.Key(keyPrefix+"-env-key"), &cs.NewEnvKey).Width(140).Placeholder("KEY").FontSize(12)
				valInput := ui.TextInput(c.Key(keyPrefix+"-env-val"), &cs.NewEnvVal).Grow(1).Placeholder("VALUE").FontSize(12)
				if cs.NewEnvSecret {
					valInput.Password()
				}
				ui.Checkbox(c.Key(keyPrefix+"-env-sec"), &cs.NewEnvSecret, "Secret")
				ui.Button(c.Key(keyPrefix+"-env-add"), "Add").Height(26).FontSize(12).OnClick(func() {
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

func renderMentionPopup(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix, threadID, query string) {
	root := composerWorkspaceRoot(st, cs, threadID)
	ensureMentionSearch(st, cs, root, query)
	items := mentionCandidates(st, cs, threadID, root, query)
	if len(items) == 0 {
		return
	}
	p := theme.Current(c)
	tk := novaStyle(p)
	ui.Column(c.Key(keyPrefix+"-mention-pop")).
		FillWidth().
		Padding(6).
		Gap(2).
		Radius(novaRadiusCard).
		Background(tk.Card).
		Border(0.5, tk.Border2).
		Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.08)).
		Children(func() {
			ui.Row(c).Padding(2, 6, 4, 6).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, "Mention file or symbol").FontSize(11.5).FontWeight(500).TextColor(tk.Muted2)
				ui.Text(c, "@"+query).Font("monospace").FontSize(11.5).TextColor(tk.PrimaryInk)
			})
			for i, item := range items {
				cand := item
				row := ui.ButtonBase(c.Key(fmt.Sprintf("%s-ment-%d", keyPrefix, i))).
					FillWidth().
					Height(28).
					Padding(0, 8).
					Radius(novaRadiusControl).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(8).
					Label("Mention " + cand.Label)
				if row.Hovered() {
					row.Background(tk.Secondary)
				}
				row.OnClick(func() {
					replaceTrailingToken(&cs.Draft, "@"+cand.Value+" ")
					cs.InputHandle.Focus(c)
				})
				row.Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).Children(func() {
						theme.Icon(c, cand.Icon, 12, tk.Muted1)
						ui.Text(c, cand.Label).FontSize(12.5).TextColor(p.Text).SingleLine()
					})
					theme.Badge(c, cand.Kind, tk.Muted2, tk.Secondary)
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

func renderSlashPopup(c *ui.Context, st *state.AppState, cs *composerState, opts composerOptions, prefix string) {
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
	p := theme.Current(c)
	tk := novaStyle(p)
	ui.Column(c.Key(opts.KeyPrefix+"-slash-pop")).
		FillWidth().
		Padding(6).
		Gap(2).
		Radius(novaRadiusCard).
		Background(tk.Card).
		Border(0.5, tk.Border2).
		Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.08)).
		Children(func() {
			ui.Text(c, "Slash commands").FontSize(11.5).FontWeight(500).TextColor(tk.Muted2).Padding(2, 6, 4, 6)
			for _, cmd := range matches {
				sc := cmd
				row := ui.ButtonBase(c.Key(opts.KeyPrefix+"-slash-"+sc.Command)).
					FillWidth().
					Height(28).
					Padding(0, 8).
					Radius(novaRadiusControl).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(8).
					Label(sc.Command + " " + sc.Label)
				if row.Hovered() {
					row.Background(tk.Secondary)
				}
				row.OnClick(func() {
					if sc.Command == "/review" {
						cs.Draft = "Please review the current git diff for bugs, edge cases, and regressions."
						cs.InputHandle.Focus(c)
						return
					}
					if sc.IsSkill {
						cs.Draft = formatSkillPrompt(sc.SkillName, sc.Description, sc.SkillContent, "")
						cs.InputHandle.Focus(c)
						return
					}
					if runBuiltinSlashCommand(sc.Command, st, cs, opts) {
						cs.Draft = ""
					}
				})
				row.Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(7).Grow(1).Children(func() {
						theme.Icon(c, sc.Icon, 12, tk.Muted1)
						ui.Text(c, sc.Command).Font("monospace").FontSize(12).FontWeight(500).TextColor(p.Text).SingleLine()
						ui.Text(c, sc.Description).FontSize(12).TextColor(tk.Muted2).SingleLine()
					})
					if sc.IsSkill {
						theme.Badge(c, "skill", tk.PrimaryInk, p.AccentSoft)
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
func renderComposerFooter(c *ui.Context, st *state.AppState, cs *composerState, threadID string) ui.Element {
	p := threadPalette(c, st)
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

	tk := novaStyle(p)
	return ui.Row(c.Key("composer-footer-"+threadID)).
		FillWidth().
		MinHeight(28).
		Padding(8, 6, 0, 6).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Shrink(0).
		Children(func() {
			// Left: Subtle ghost strip for host, workspace/project/worktree, and branch switcher
			ui.Row(c).Grow(1).Shrink(1).MinWidth(0).Clip().AlignItems(ui.Center).Gap(6).Children(func() {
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
					ui.Row(c.Key("footer-host-badge-"+threadID)).
						Height(22).
						Padding(0, 6).
						Radius(novaRadiusControl).
						Background(p.SurfaceHover).
						AlignItems(ui.Center).
						Gap(4).
						Shrink(0).
						Children(func() {
							theme.Icon(c, hostIcon, 11, p.TextMuted)
							ui.Text(c, hostName).FontSize(11.5).FontWeight(500).TextColor(p.TextMuted).SingleLine()
						})
				}

				wsBtn := ui.ButtonBase(c.Key("footer-workspace-"+threadID)).
					Height(24).
					Padding(0, 6).
					Radius(novaRadiusControl).
					AlignItems(ui.Center).
					Gap(4).
					Shrink(1).
					MinWidth(0).
					Cursor(ui.CursorPointer).
					Transition(theme.HoverFade).
					Tooltip("Workspace: " + wsLabel).
					Label("Workspace " + wsLabel)
				wfg := p.TextMuted
				if wsBtn.Hovered() {
					wsBtn.Background(p.SurfaceHover)
					wfg = p.Text
				} else {
					wsBtn.Background(ui.Transparent)
				}
				wsBtn.Children(func() {
					theme.Icon(c, wsIcon, 12, wfg)
					ui.Text(c, wsDisplay).FontSize(12).FontWeight(500).TextColor(wfg).SingleLine()
					theme.Icon(c, "chevron.down", 9.5, p.TextFaint)
				})
				wsBtn.PopoverMenuButton(func(m *ui.Menu) {
					if st != nil && len(st.Projects) > 0 {
						for _, pr := range st.Projects {
							proj := pr
							wts := st.WorktreesForProject(proj.ID)
							m.Submenu(proj.Name, func(sub *ui.Menu) {
								isNewWT := th != nil && th.ProjectID == proj.ID && th.WorktreeMode == "worktree"
								if sub.Item("New worktree in "+proj.Name).
									Subtitle("Create an isolated git worktree").
									Radio(isNewWT).
									Chosen() {
									updateThreadWorkspace(st, cs, threadID, proj.ID, "worktree", "", proj.DefaultBranch)
								}
								isCheckout := th != nil && th.ProjectID == proj.ID && th.WorktreeMode == "checkout"
								if sub.Item("Current checkout in "+proj.Name).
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
					At:   ui.AnchorTopStart,
					Self: ui.AnchorBottomStart,
				})

				branchBtn := ui.ButtonBase(c.Key("footer-branch-"+threadID)).
					Height(24).
					Padding(0, 6).
					Radius(novaRadiusControl).
					AlignItems(ui.Center).
					Gap(4).
					Shrink(1).
					MinWidth(0).
					Cursor(ui.CursorPointer).
					Transition(theme.HoverFade).
					Tooltip("Branch: " + branch).
					Label("Branch " + branch)
				bfg := p.TextMuted
				if branchBtn.Hovered() {
					branchBtn.Background(p.SurfaceHover)
					bfg = p.Text
				} else {
					branchBtn.Background(ui.Transparent)
				}
				branchBtn.Children(func() {
					theme.Icon(c, "arrow.triangle.pull", 11.5, bfg)
					ui.Text(c, branchDisplay).Font("monospace").FontSize(12).FontWeight(500).TextColor(bfg).SingleLine()
					theme.Icon(c, "chevron.down", 9.5, p.TextFaint)
				})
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
					At:   ui.AnchorTopStart,
					Self: ui.AnchorBottomStart,
				})
			})

			// Right: Bare clickable +N -M DiffStat chip opening Diffs pane
			additions, deletions, files := 0, 0, 0
			if diffStat != nil {
				additions = diffStat.Additions
				deletions = diffStat.Deletions
				files = diffStat.FilesChanged
			}
			diffChip := ui.ButtonBase(c.Key("footer-diffstat-"+threadID)).
				Height(24).
				Padding(0, 7).
				Radius(novaRadiusControl).
				AlignItems(ui.Center).
				Gap(5).
				Shrink(0).
				Tooltip("Open Diffs pane (⌘D)").
				Label(fmt.Sprintf("Diff stat +%d -%d", additions, deletions))
			if diffChip.Hovered() {
				diffChip.Background(tk.Secondary)
			}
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
				theme.Icon(c, "doc.on.doc", 11.5, tk.Muted2)
				ui.Text(c, fmt.Sprintf("+%d", additions)).
					Font("monospace").
					FontSize(12).
					FontWeight(500).
					TextColor(tk.DiffAdd).
					FontFeatures("tnum").
					SingleLine()
				ui.Text(c, fmt.Sprintf("-%d", deletions)).
					Font("monospace").
					FontSize(12).
					FontWeight(500).
					TextColor(tk.DiffDel).
					FontFeatures("tnum").
					SingleLine()
				if files > 0 {
					ui.Text(c, fmt.Sprintf("(%d)", files)).
						FontSize(11).
						TextColor(tk.Muted2).
						FontFeatures("tnum").
						SingleLine()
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
