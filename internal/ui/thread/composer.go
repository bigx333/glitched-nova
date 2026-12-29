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
	"github.com/egoist/mygo/ui/richtext"
	"glitched-nova/internal/ui/blockedit"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/annotate"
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
	SHA256   string
	Thumb    *ui.Bitmap // preview of an image attachment; nil shows a chip
	// Card is what a browser annotation's JSON shows as a card, with its
	// screenshot, the attachment named Card.Image; nil for other files.
	Card *annotate.Card
}

// composerEnvDraft holds a pending environment variable added via the composer + menu.
type composerEnvDraft struct {
	Key    string
	Value  string
	Secret bool
}

// composerState holds persistent per-composer state using retained signals.
type composerState struct {
	Initialized            bool
	UserPickedModel        bool
	UserPickedPerm         bool
	UserPickedSpeed        bool
	threadSeen             threadRunsWith // what the thread ran with when last looked at
	SkipPersistDefaultPerm bool
	Draft                  *ui.Signal[string]
	ProviderID             *ui.Signal[string]
	ModelID                *ui.Signal[string]
	Effort                 *ui.Signal[protocol.ReasoningEffort]
	Speed                  *ui.Signal[protocol.ModelSpeed]
	SpeedChangedAt         *ui.Signal[time.Time]
	PermissionMode         *ui.Signal[protocol.PermissionMode]
	Attachments            *ui.Signal[[]composerAttachment]
	OpenAnnotation         *ui.Signal[string] // the annotation card opened to its detail, by attachment ID
	EnvVars                *ui.Signal[[]composerEnvDraft]
	FolderID               *ui.Signal[string]
	TagIDs                 *ui.Signal[[]string]
	LinkedThreads          *ui.Signal[[]protocol.LinkedThreadRef]
	ThreadDragOver         *ui.Signal[bool] // a linkable sidebar thread is dragged over the view

	// HomeView-specific launch configuration
	Launching               *ui.Signal[bool]
	HostID                  *ui.Signal[string]
	HostProvidersRequested  map[string]bool
	ProjectID               *ui.Signal[string]
	RunOn                   *ui.Signal[string] // "worktree" | "checkout" | "existing_worktree" | "scratch"
	WorktreePath            *ui.Signal[string]
	Branch                  *ui.Signal[string]
	UserPickedBranch        bool // Branch is an explicit base-branch pick, not a resolved default
	SkipProjectSetup        *ui.Signal[bool]
	RequireProject          *ui.Signal[bool]
	ShowCustomWorktreeInput *ui.Signal[bool]

	// Live Markdown styling of Draft, cached by text.
	markdown composerMarkdownCache
	// editor edits Draft as prose and code blocks; codeHL colors the
	// blocks, and codePicker is a block's open language list.
	editor     composerEditor
	codeHL     composerCodeHighlighter
	codePicker composerCodePicker
	// editorFocused follows the editor's focus, and codePicker's
	// searchFocused its language search's, for window shortcuts on keys
	// that type to keep off them (the Needs you card's hotkeys).
	editorFocused *ui.Signal[bool]
	// takeovers is the state of the thread's Needs you stack, for
	// the submit-and-next key to know whether a permission card shows.
	takeovers *takeoverUIState

	// Inline drawers / popovers
	ShowAttachBar     *ui.Signal[bool]
	AttachPathText    *ui.Signal[string]
	PendingUploads    *ui.Signal[int] // attachment uploads queued or in flight; sending waits for them
	uploadQueue       []queuedUpload
	uploadRunning     bool
	ShowEnvPanel      *ui.Signal[bool]
	NewEnvKey         *ui.Signal[string]
	NewEnvVal         *ui.Signal[string]
	NewEnvSecret      *ui.Signal[bool]
	ShowContextPop    *ui.Signal[bool]
	ShowBranchMenu    *ui.Signal[bool]
	ShowModelPop      *ui.Signal[bool]
	ActiveModelFamily *ui.Signal[string]
	ShowAccessPop     *ui.Signal[bool]
	AccessChangedAt   *ui.Signal[time.Time]
	AccessChangedMode *ui.Signal[protocol.PermissionMode]

	// Real @ file mention RPC cache & debounce state
	MentionCache       map[string][]string
	MentionInFlightKey string
	MentionBackendErr  bool
	MentionSeq         uint64
	MentionLastReqAt   time.Time
	MentionRev         *ui.Signal[uint64]

	// Real git.branches RPC cache per workspace root / thread
	BranchCache       map[string]protocol.GitBranchesResult
	BranchInFlightKey string
	BranchFailedKeys  map[string]bool
	BranchRev         *ui.Signal[uint64]

	// Lazy prompt suggestion hydration & caret placement state
	PromptSugHydrated    map[string]bool
	PromptSugInFlightKey string
	PendingCaretEnd      bool
	// mountAnnotations are browser annotations queued before the view
	// mounted, attached once it has (postMountAnnotations).
	mountAnnotations []state.ChatQuote

	// Retained element references
	// Editor is the draft editor's element, for its focus.
	Editor    ui.Element
	AttachEl  ui.Element
	ContextEl ui.Element
}

func (cs *composerState) initSignals() {
	if cs.Draft == nil {
		cs.Draft = ui.NewSignal("")
	}
	if cs.editorFocused == nil {
		cs.editorFocused = ui.NewSignal(false)
	}
	if cs.codePicker.heads == nil {
		cs.codePicker.heads = ui.NewSignalFunc[[]composerCodeHead](nil, nil)
		cs.codePicker.query = ui.NewSignal("")
		cs.codePicker.searchFocused = ui.NewSignal(false)
	}
	if cs.ProviderID == nil {
		cs.ProviderID = ui.NewSignal("")
	}
	if cs.ModelID == nil {
		cs.ModelID = ui.NewSignal("")
	}
	if cs.Effort == nil {
		cs.Effort = ui.NewSignal(protocol.ReasoningEffort(""))
	}
	if cs.Speed == nil {
		cs.Speed = ui.NewSignal(protocol.ModelSpeed(""))
	}
	if cs.SpeedChangedAt == nil {
		cs.SpeedChangedAt = ui.NewSignal(time.Time{})
	}
	if cs.PermissionMode == nil {
		cs.PermissionMode = ui.NewSignal(protocol.PermissionMode(""))
	}
	if cs.Attachments == nil {
		cs.Attachments = ui.NewSignalFunc[[]composerAttachment](nil, nil)
	}
	if cs.OpenAnnotation == nil {
		cs.OpenAnnotation = ui.NewSignal("")
	}
	if cs.EnvVars == nil {
		cs.EnvVars = ui.NewSignalFunc[[]composerEnvDraft](nil, nil)
	}
	if cs.FolderID == nil {
		cs.FolderID = ui.NewSignal("")
	}
	if cs.TagIDs == nil {
		cs.TagIDs = ui.NewSignalFunc[[]string](nil, slices.Equal)
	}
	if cs.LinkedThreads == nil {
		cs.LinkedThreads = ui.NewSignalFunc([]protocol.LinkedThreadRef(nil), slices.Equal)
	}
	if cs.ThreadDragOver == nil {
		cs.ThreadDragOver = ui.NewSignal(false)
	}
	if cs.Launching == nil {
		cs.Launching = ui.NewSignal(false)
	}
	if cs.HostID == nil {
		cs.HostID = ui.NewSignal("")
	}
	if cs.ProjectID == nil {
		cs.ProjectID = ui.NewSignal("")
	}
	if cs.RunOn == nil {
		cs.RunOn = ui.NewSignal("")
	}
	if cs.WorktreePath == nil {
		cs.WorktreePath = ui.NewSignal("")
	}
	if cs.Branch == nil {
		cs.Branch = ui.NewSignal("")
	}
	if cs.SkipProjectSetup == nil {
		cs.SkipProjectSetup = ui.NewSignal(false)
	}
	if cs.RequireProject == nil {
		cs.RequireProject = ui.NewSignal(false)
	}
	if cs.ShowCustomWorktreeInput == nil {
		cs.ShowCustomWorktreeInput = ui.NewSignal(false)
	}
	if cs.ShowAttachBar == nil {
		cs.ShowAttachBar = ui.NewSignal(false)
	}
	if cs.AttachPathText == nil {
		cs.AttachPathText = ui.NewSignal("")
	}
	if cs.PendingUploads == nil {
		cs.PendingUploads = ui.NewSignal(0)
	}
	if cs.ShowEnvPanel == nil {
		cs.ShowEnvPanel = ui.NewSignal(false)
	}
	if cs.NewEnvKey == nil {
		cs.NewEnvKey = ui.NewSignal("")
	}
	if cs.NewEnvVal == nil {
		cs.NewEnvVal = ui.NewSignal("")
	}
	if cs.NewEnvSecret == nil {
		cs.NewEnvSecret = ui.NewSignal(false)
	}
	if cs.ShowContextPop == nil {
		cs.ShowContextPop = ui.NewSignal(false)
	}
	if cs.ShowBranchMenu == nil {
		cs.ShowBranchMenu = ui.NewSignal(false)
	}
	if cs.ShowModelPop == nil {
		cs.ShowModelPop = ui.NewSignal(false)
	}
	if cs.ActiveModelFamily == nil {
		cs.ActiveModelFamily = ui.NewSignal("")
	}
	if cs.ShowAccessPop == nil {
		cs.ShowAccessPop = ui.NewSignal(false)
	}
	if cs.AccessChangedAt == nil {
		cs.AccessChangedAt = ui.NewSignal(time.Time{})
	}
	if cs.AccessChangedMode == nil {
		cs.AccessChangedMode = ui.NewSignal(protocol.PermissionMode(""))
	}
	if cs.MentionRev == nil {
		cs.MentionRev = ui.NewSignal(uint64(0))
	}
	if cs.BranchRev == nil {
		cs.BranchRev = ui.NewSignal(uint64(0))
	}
}

func newComposerState() *composerState {
	cs := &composerState{}
	cs.initSignals()
	return cs
}

func newComposerStateFor(st *state.AppState, threadID string) *composerState {
	cs := &composerState{}
	snap := computeComposerDefaults(composerDefaultsSnapshot{}, st, threadID)
	cs.Initialized = snap.Initialized
	cs.UserPickedModel = snap.UserPickedModel
	cs.threadSeen = snap.Seen
	cs.ProviderID = ui.NewSignal(snap.ProviderID)
	cs.ModelID = ui.NewSignal(snap.ModelID)
	cs.Effort = ui.NewSignal(snap.Effort)
	cs.Speed = ui.NewSignal(snap.Speed)
	cs.PermissionMode = ui.NewSignal(snap.PermissionMode)
	cs.FolderID = ui.NewSignal(snap.FolderID)
	cs.TagIDs = ui.NewSignalFunc(snap.TagIDs, slices.Equal)
	cs.HostID = ui.NewSignal(snap.HostID)
	cs.ProjectID = ui.NewSignal(snap.ProjectID)
	cs.RunOn = ui.NewSignal(snap.RunOn)
	cs.Branch = ui.NewSignal(snap.Branch)
	cs.initSignals()
	return cs
}

// composerOptions configures how renderComposer behaves for HomeView vs ChatView.
type composerOptions struct {
	KeyPrefix         string
	ThreadID          string // empty for HomeView
	IsHome            bool
	IsRunning         bool
	IsRunningFn       func() bool
	Disabled          bool
	DisabledFn        func() bool
	KeepDraftOnSubmit bool
	SubmitLabel       string
	Placeholder       string
	PlaceholderFn     func() string
	OnSubmit          func(text string)
	OnSubmitAs        func(text, delivery string) // sends as "steer" or "queue", whatever the setting
	OnStop            func()
	OnCompact         func()
	OnFork            func()
	OnRollback        func(checkpointID string)
}

func (o composerOptions) isRunning() bool {
	if o.IsRunningFn != nil {
		return o.IsRunningFn()
	}
	return o.IsRunning
}

func (o composerOptions) disabled() bool {
	if o.DisabledFn != nil {
		return o.DisabledFn()
	}
	return o.Disabled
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
	SkillText    string // the skill's own description, empty when it has none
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
	if cs != nil && cs.HostID != nil {
		return cs.HostID.Get()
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

// threadRunsWith is what a thread's next message is sent with.
type threadRunsWith struct {
	ProviderID string
	ModelID    string
	Effort     protocol.ReasoningEffort
	Speed      protocol.ModelSpeed
}

// follow takes over what changed on the thread since it was last looked at:
// a model chosen in another window or on the phone. What is picked here
// changes the thread too, so the thread's newest change is the newest pick.
func (cur *composerDefaultsSnapshot) follow(th *protocol.Thread) {
	now := threadRunsWith{th.ProviderID, th.ModelID, th.Effort, th.Speed}
	if now == cur.Seen {
		return
	}
	if now.ModelID != "" && (now.ModelID != cur.Seen.ModelID || now.ProviderID != cur.Seen.ProviderID) {
		cur.ModelID = now.ModelID
		if now.ProviderID != "" {
			cur.ProviderID = now.ProviderID
		}
	}
	if now.Effort != "" && now.Effort != cur.Seen.Effort {
		cur.Effort = now.Effort
	}
	if now.Speed != cur.Seen.Speed {
		cur.Speed = now.Speed
	}
	cur.Seen = now
}

type composerDefaultsSnapshot struct {
	Initialized     bool
	UserPickedModel bool
	UserPickedPerm  bool
	UserPickedSpeed bool
	Seen            threadRunsWith
	ProviderID      string
	ModelID         string
	Effort          protocol.ReasoningEffort
	Speed           protocol.ModelSpeed
	PermissionMode  protocol.PermissionMode
	FolderID        string
	TagIDs          []string
	HostID          string
	ProjectID       string
	RunOn           string
	Branch          string
}

func computeComposerDefaults(cur composerDefaultsSnapshot, st *state.AppState, threadID string) composerDefaultsSnapshot {
	if !cur.Initialized {
		cur.Initialized = true
		cur.RunOn = "worktree"
		cur.Branch = "main"
		cur.Effort = protocol.EffortMedium
		cur.PermissionMode = protocol.PermissionSupervised

		if st != nil {
			if st.Preferences.DefaultProviderID != "" {
				cur.ProviderID = st.Preferences.DefaultProviderID
			}
			if st.Preferences.DefaultModelID != "" {
				cur.ModelID = st.Preferences.DefaultModelID
			}
			if st.Preferences.DefaultEffort != "" {
				cur.Effort = st.Preferences.DefaultEffort
			}
			if st.Preferences.DefaultPermissions != "" {
				cur.PermissionMode = st.Preferences.DefaultPermissions
			}
			if threadID != "" {
				if th, ok := st.FindThread(threadID); ok {
					if th.ProviderID != "" {
						cur.ProviderID = th.ProviderID
					}
					if th.ModelID != "" {
						cur.ModelID = th.ModelID
					}
					if th.Effort != "" {
						cur.Effort = th.Effort
					}
					if th.Speed != "" {
						cur.Speed = th.Speed
					}
					if th.PermissionMode != "" {
						cur.PermissionMode = th.PermissionMode
					}
					if th.FolderID != "" {
						cur.FolderID = th.FolderID
					}
					if len(th.Tags) > 0 {
						cur.TagIDs = slices.Clone(th.Tags)
					}
				}
			} else if hostProjs := st.ProjectsForHost(cur.HostID); len(hostProjs) > 0 {
				cur.ProjectID = hostProjs[0].ID
				if hostProjs[0].DefaultBranch != "" {
					cur.Branch = hostProjs[0].DefaultBranch
				}
			}
		}
	}

	// A thread's own settings count, wherever they were changed. On Home it
	// is the preferences, until something is picked.
	if st != nil && threadID != "" {
		if th, ok := st.FindThread(threadID); ok {
			if th.PermissionMode != "" {
				cur.PermissionMode = th.PermissionMode
			}
			cur.follow(th)
		}
	} else if !cur.UserPickedPerm && st != nil {
		if st.Preferences.DefaultPermissions != "" {
			cur.PermissionMode = st.Preferences.DefaultPermissions
		}
	}

	// Keep speed synced with thread before manual override.
	if !cur.UserPickedSpeed && st != nil && threadID != "" && cur.Speed == protocol.ModelSpeedStandard {
		if th, ok := st.FindThread(threadID); ok && th.Speed != "" {
			cur.Speed = th.Speed
		}
	}

	if st == nil {
		return cur
	}
	if cur.UserPickedModel {
		if threadID == "" && st.IsCloudProviderHost(cur.HostID) && cur.ProviderID != "" {
			groups := groupedProvidersForHost(st, cur.HostID)
			if len(groups) > 0 && !slices.ContainsFunc(groups, func(g providerModelGroup) bool { return g.ProviderID == cur.ProviderID }) {
				cur.UserPickedModel = false
			} else {
				return cur
			}
		} else {
			return cur
		}
	}

	// Keep model/provider synced when daemon hydration or a CLI probe completes
	// after the initial render pass.
	if threadID != "" {
		if th, ok := st.FindThread(threadID); ok {
			if cur.ProviderID == "" && th.ProviderID != "" {
				cur.ProviderID = th.ProviderID
			}
			if cur.ModelID == "" && th.ModelID != "" {
				cur.ModelID = th.ModelID
			}
		}
	} else {
		if cur.ProviderID == "" && st.Preferences.DefaultProviderID != "" {
			cur.ProviderID = st.Preferences.DefaultProviderID
		}
		if cur.ModelID == "" && st.Preferences.DefaultModelID != "" {
			cur.ModelID = st.Preferences.DefaultModelID
		}
	}

	hostID := cur.HostID
	if threadID != "" {
		if th, ok := st.FindThread(threadID); ok && th.HostID != "" {
			hostID = th.HostID
		}
	}
	groups := groupedProvidersForHost(st, hostID)
	if len(groups) == 0 {
		return cur
	}

	// Fill missing ProviderID when a concrete model matches a known provider.
	if cur.ModelID != "" && cur.ProviderID == "" {
		if pid := providerForModel(groups, cur.ModelID); pid != "" {
			cur.ProviderID = pid
		}
	}

	// Auto-select a real (ProviderID, ModelID) when unset, or when HomeView has
	// a stale/legacy/host-incompatible model or provider ID.
	hasAnyModels := slices.ContainsFunc(groups, func(g providerModelGroup) bool { return len(g.Models) > 0 })
	providerMissing := cur.ProviderID != "" && !slices.ContainsFunc(groups, func(g providerModelGroup) bool { return g.ProviderID == cur.ProviderID })
	needsAutoPick := cur.ModelID == "" || (threadID == "" && ((hasAnyModels && !modelExistsInGroups(groups, cur.ProviderID, cur.ModelID)) || providerMissing))
	if needsAutoPick {
		preferred := cur.ProviderID
		if preferred == "" {
			preferred = st.Preferences.DefaultProviderID
		}
		if pid, mid, ok := pickDefaultProviderModel(groups, preferred); ok {
			cur.ProviderID = pid
			cur.ModelID = mid
		}
	}

	if cur.Speed != protocol.ModelSpeedStandard && modelExistsInGroups(groups, cur.ProviderID, cur.ModelID) {
		if !slices.Contains(supportedSpeedsForModel(groups, cur.ProviderID, cur.ModelID), cur.Speed) {
			cur.Speed = protocol.ModelSpeedStandard
		}
	}
	return cur
}

func resolveComposerDefaults(cs *composerState, st *state.AppState, threadID string) {
	if cs == nil {
		return
	}
	cs.initSignals()
	cur := composerDefaultsSnapshot{
		Initialized:     cs.Initialized,
		UserPickedModel: cs.UserPickedModel,
		UserPickedPerm:  cs.UserPickedPerm,
		UserPickedSpeed: cs.UserPickedSpeed,
		Seen:            cs.threadSeen,
		ProviderID:      cs.ProviderID.Peek(),
		ModelID:         cs.ModelID.Peek(),
		Effort:          cs.Effort.Peek(),
		Speed:           cs.Speed.Peek(),
		PermissionMode:  cs.PermissionMode.Peek(),
		FolderID:        cs.FolderID.Peek(),
		TagIDs:          cs.TagIDs.Peek(),
		HostID:          cs.HostID.Peek(),
		ProjectID:       cs.ProjectID.Peek(),
		RunOn:           cs.RunOn.Peek(),
		Branch:          cs.Branch.Peek(),
	}
	next := computeComposerDefaults(cur, st, threadID)
	cs.Initialized = next.Initialized
	cs.UserPickedModel = next.UserPickedModel
	cs.threadSeen = next.Seen
	cs.ProviderID.Set(next.ProviderID)
	cs.ModelID.Set(next.ModelID)
	cs.Effort.Set(next.Effort)
	cs.Speed.Set(next.Speed)
	cs.PermissionMode.Set(next.PermissionMode)
	cs.FolderID.Set(next.FolderID)
	cs.TagIDs.Set(next.TagIDs)
	cs.HostID.Set(next.HostID)
	cs.ProjectID.Set(next.ProjectID)
	cs.RunOn.Set(next.RunOn)
	cs.Branch.Set(next.Branch)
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
	st.Touch(state.DomainData)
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
		st.Touch(state.DomainData)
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
	c := ui.Current()
	pFn := func() theme.Palette {
		st.Track(state.DomainTheme)
		return threadPaletteCtx(c, st)
	}
	queuedItems := func() []protocol.QueuedMessage {
		st.TrackThreadMessages(threadID)
		rawQueued := st.QueuedMessages[threadID]
		queued := make([]protocol.QueuedMessage, 0, len(rawQueued))
		for _, qm := range rawQueued {
			if strings.EqualFold(strings.TrimSpace(qm.Mode), protocol.QueuedMessageModeNotification) {
				continue
			}
			queued = append(queued, qm)
		}
		return queued
	}
	ui.Show(func() bool { return len(queuedItems()) > 0 }, func() {
		box := theme.CardSurface(ui.Column().Key("msg-queue-"+threadID), theme.Palette{}).
			Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8), style.Gap(theme.Space4), style.NoShrink(true))

		box.Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space4)).Children(func() {
				theme.Icon("tray.full", 12, ui.Untrack(pFn).TextMuted)
				theme.SmallStrong.Apply(ui.Text(func() string {
					return fmt.Sprintf("Queued follow-ups (%d)", len(queuedItems()))
				})).Style(style.TextColor(func() style.Color { return pFn().Text }), style.SingleLine(true))
				ui.Spacer()
				theme.Small.Apply(ui.Text("Runs next when current turn settles")).
					Style(style.TextColor(func() style.Color { return pFn().TextMuted }), style.SingleLine(true))
			})

			type indexedQueued struct {
				idx int
				qm  protocol.QueuedMessage
			}
			indexedFn := func() []indexedQueued {
				qs := queuedItems()
				out := make([]indexedQueued, len(qs))
				for i, qm := range qs {
					out[i] = indexedQueued{idx: i, qm: qm}
				}
				return out
			}
			ui.For(indexedFn, func(it indexedQueued) string { return it.qm.ID }, func(it indexedQueued) {
				qm := it.qm
				ui.Row().Key("qrow-"+qm.ID).
					Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space4), style.Radius(theme.RowRadius), style.Align(style.Center), style.Gap(theme.Space8)).
					Children(func() {
						theme.Tabular(theme.Small.Apply(ui.Text(fmt.Sprintf("%d", it.idx+1)))).
							Style(style.TextColor(func() style.Color { return pFn().TextFaint }), style.SingleLine(true), style.Width(14), style.NoShrink(true))
						theme.Body.Apply(ui.Text(queuedPreview(qm))).
							Style(style.TextColor(func() style.Color { return pFn().Text }), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						renderQueuedImages(c, st, threadID, qm, func() novaTokens { return novaStyle(pFn()) })
						theme.Button("qsend-"+qm.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "bolt", Label: "Send now"}).
							OnClick(func() { steerQueuedMessage(st, threadID, qm) })
						cancelBtn := theme.ButtonFrame("qcancel-"+qm.ID, theme.ButtonGhost, theme.SizeCompact, false).
							Label("Cancel queued message")
						cancelBtn.OnClick(func() { cancelQueuedMessage(st, threadID, qm.ID) })
						cancelBtn.Children(func() { ui.Text("Cancel").Style(style.SingleLine(true)) })
					})
			})
		})
	})
	return ui.Element{}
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
	if ok && th != nil && th.Subagent != nil {
		return false
	}
	running := ok && th != nil && (th.ActiveRunID != "" || th.Status == protocol.ThreadStatusWorking)
	if running {
		provID = th.ProviderID
	}
	if provID == "" && cs != nil && cs.ProviderID != nil {
		provID = cs.ProviderID.Get()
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

// queuedImagesShown is how many images a queued message shows in its row; the
// lightbox has the others too.
const queuedImagesShown = 3

// renderQueuedImages shows a queued message's images as small previews that
// open the image.
func renderQueuedImages(c *ui.Context, st *state.AppState, threadID string, qm protocol.QueuedMessage, tkFn func() novaTokens) {
	var images []protocol.Attachment
	for _, a := range qm.Attachments {
		if isImageMIME(sentAttachmentMIME(a)) {
			images = append(images, a)
		}
	}
	if len(images) == 0 {
		return
	}
	tile := func(key, label string, a protocol.Attachment) ui.Element {
		return ui.ButtonBase().Key(key).
			Style(
				style.Width(theme.SizeCompact.Height()),
				style.Height(theme.SizeCompact.Height()),
				style.NoShrink(true),
				style.Align(style.Center),
				style.Justify(style.Center),
				style.Radius(theme.RowRadius),
				style.Overflow(style.Clip),
				style.Background(func() style.Color { return tkFn().Secondary }),
				style.BorderWidth(theme.HairlineWidth),
				style.BorderColor(func() style.Color { return tkFn().Border2 }),
				style.Hover(style.BorderColor(style.Palette.BorderStrong)),
			).
			Label(label).
			OnClick(func() { openSentAttachment(st, threadID, qm.Attachments, a) })
	}
	ui.Row().Key("qimgs-"+qm.ID).Style(style.NoShrink(true), style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
		for _, a := range images[:min(len(images), queuedImagesShown)] {
			tile("qimg-"+qm.ID+"-"+a.ID, "Open "+a.Filename, a).Tooltip(a.Filename).Children(func() {
				ui.Dynamic(func() {
					sentThumbsRev.Get()
					if thumb := sentAttachmentThumbCtx(c, st, a); thumb != nil {
						ui.Image(thumb).Fit(ui.Cover).
							Style(style.Width(theme.SizeCompact.Height()), style.Height(theme.SizeCompact.Height())).
							Label("Image " + a.Filename)
						return
					}
					theme.Icon("photo", theme.IconControl, style.Palette.TextMuted)
				})
			})
		}
		if more := len(images) - queuedImagesShown; more > 0 {
			next := images[queuedImagesShown]
			tile("qimg-"+qm.ID+"-more", fmt.Sprintf("Open %d more images", more), next).Children(func() {
				theme.Small.Apply(ui.Text(fmt.Sprintf("+%d", more))).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
		}
	})
}

// queuedPreview is a queued message in one line: its attachments' names if it
// has no text.
func queuedPreview(qm protocol.QueuedMessage) string {
	if text := strings.TrimSpace(linkedMessagePreview(qm.Text)); text != "" {
		return text
	}
	names := make([]string, len(qm.Attachments))
	for i, a := range qm.Attachments {
		names[i] = a.Filename
	}
	return strings.Join(names, ", ")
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
		ID:          "msg-steer-" + qm.ID,
		ThreadID:    threadID,
		Role:        protocol.RoleUser,
		Status:      "complete",
		Text:        qm.Text,
		Attachments: slices.Clone(qm.Attachments),
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	st.Touch(state.DomainMessages)
	epoch := st.HubEpoch()
	backend := st.Backend
	var queue protocol.MessageQueueListResult
	runBackendWithTimeout(st, st.MessageTimeout(threadID, 20*time.Second), func(ctx context.Context) error {
		err := backend.Call(ctx, protocol.MethodMessageQueueNow, protocol.MessageQueueItemParams{
			ThreadID: threadID,
			ItemID:   qm.ID,
		}, nil)
		// QueueSendNow may have removed the item before dispatch failed.
		if err != nil {
			_ = backend.Call(ctx, protocol.MethodMessageQueueList, protocol.IDParams{ID: threadID}, &queue)
		}
		return err
	}, func(err error) {
		if err == nil || epoch != st.HubEpoch() {
			return
		}
		st.ActiveMessages[threadID] = slices.DeleteFunc(st.ActiveMessages[threadID], func(m protocol.Message) bool { return m.ID == "msg-steer-"+qm.ID })
		same := func(item protocol.QueuedMessage) bool { return item.ID == qm.ID }
		if i := slices.IndexFunc(queue.Items, same); i >= 0 && !slices.ContainsFunc(st.QueuedMessages[threadID], same) {
			st.QueuedMessages[threadID] = append(st.QueuedMessages[threadID], queue.Items[i])
		}
		st.Touch(state.DomainMessages, state.DomainData)
		st.PushToast(state.ToastError, "Could not send queued message", err.Error())
	})
}

func cancelQueuedMessage(st *state.AppState, threadID, itemID string) {
	if st == nil {
		return
	}
	queue := st.QueuedMessages[threadID]
	at := slices.IndexFunc(queue, func(x protocol.QueuedMessage) bool { return x.ID == itemID })
	if at < 0 {
		return
	}
	item := queue[at]
	st.QueuedMessages[threadID] = slices.Delete(slices.Clone(queue), at, at+1)
	st.Touch(state.DomainMessages)
	epoch, backend := st.HubEpoch(), st.Backend
	var left protocol.MessageQueueListResult
	var listErr error
	runBackend(st, func(ctx context.Context) error {
		err := backend.Call(ctx, protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{
			ThreadID: threadID,
			ItemID:   itemID,
		}, nil)
		if err != nil {
			listErr = backend.Call(ctx, protocol.MethodMessageQueueList, protocol.IDParams{ID: threadID}, &left)
		}
		return err
	}, func(err error) {
		if err == nil || epoch != st.HubEpoch() {
			return
		}
		// The message still waits, unless the hub says it was sent already.
		same := func(x protocol.QueuedMessage) bool { return x.ID == itemID }
		now := st.QueuedMessages[threadID]
		if (listErr != nil || slices.ContainsFunc(left.Items, same)) && !slices.ContainsFunc(now, same) {
			st.QueuedMessages[threadID] = slices.Insert(slices.Clone(now), min(at, len(now)), item)
		}
		st.Touch(state.DomainMessages, state.DomainData)
		st.PushToast(state.ToastError, "Could not cancel the queued message", err.Error())
	})
}

// takeBackMode returns to the access a thread had when the hub didn't take
// the new one, unless another was chosen meanwhile.
func takeBackMode(st *state.AppState, cs *composerState, threadID string, prev, tried protocol.PermissionMode, err error) {
	st.UpdateThreadCopies(threadID, func(th *protocol.Thread) {
		if th.PermissionMode == tried {
			th.PermissionMode = prev
		}
	})
	if cs.PermissionMode.Peek() == tried {
		cs.PermissionMode.Set(prev)
	}
	st.Touch(state.DomainThreads)
	st.PushToast(state.ToastError, "The access was not changed", err.Error())
}

// renderComposer builds the composer card shared by HomeView and ChatView.
func renderComposer(st *state.AppState, cs *composerState, opts composerOptions) ui.Element {
	c := ui.Current()
	cs.initSignals()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	tkFn := func() novaTokens { return novaStyle(pFn()) }
	reduceMotion := func() bool { return c.Preferences().ReduceMotion }

	isCaptainFn := func() bool {
		if st != nil && opts.ThreadID != "" {
			st.Track(state.DomainThreads)
			if th, ok := st.FindThread(opts.ThreadID); ok && th != nil && th.Kind == protocol.ThreadKindCaptain {
				return true
			}
		}
		return false
	}

	// Keep composer defaults synced when AppState hydrates/updates after mount,
	// and write inside Watch's apply so OwnedWrites stays clean.
	if !cs.Initialized {
		c.Post(func() {
			resolveComposerDefaults(cs, st, opts.ThreadID)
		})
	}
	type composerSyncKey struct {
		dataVer uint64
		hostID  string
		provID  string
		modelID string
	}
	ui.Watch(func() composerSyncKey {
		var dv uint64
		if st != nil {
			dv = st.Track(state.DomainData, state.DomainThreads)
		}
		return composerSyncKey{
			dataVer: dv,
			hostID:  cs.HostID.Get(),
			provID:  cs.ProviderID.Get(),
			modelID: cs.ModelID.Get(),
		}
	}, func(_, _ composerSyncKey) {
		resolveComposerDefaults(cs, st, opts.ThreadID)
	})

	// Best-effort lazy hydration of prompt prediction when opening an idle thread.
	c.Post(func() { ensurePromptSuggestionLoaded(st, cs, opts) })
	type sugSyncKey struct {
		ver      uint64
		running  bool
		disabled bool
	}
	ui.Watch(func() sugSyncKey {
		var ver uint64
		if st != nil {
			ver = st.Track(state.DomainData, state.DomainThreads) + st.TrackThreadMessages(opts.ThreadID)
		}
		return sugSyncKey{ver: ver, running: opts.isRunning(), disabled: opts.disabled()}
	}, func(_, _ sugSyncKey) {
		ensurePromptSuggestionLoaded(st, cs, opts)
	})

	// Trigger backend @ file search whenever the active mention query or workspace root changes.
	type mentionWatchKey struct {
		host   string
		active bool
		query  string
		root   string
	}
	ui.Watch(func() mentionWatchKey {
		if st != nil {
			st.Track(state.DomainData, state.DomainThreads)
		}
		q, active := activeMentionQuery(cs.Draft.Get())
		if !active {
			return mentionWatchKey{}
		}
		return mentionWatchKey{
			active: true,
			query:  q,
			host:   composerWorkspaceHost(st, cs, opts.ThreadID),
			root:   composerWorkspaceRoot(st, cs, opts.ThreadID),
		}
	}, func(cur, _ mentionWatchKey) {
		if cur.active {
			ensureMentionSearch(st, cs, cur.host, cur.root, cur.query)
		}
	})
	if q, active := activeMentionQuery(cs.Draft.Peek()); active {
		c.Post(func() {
			ensureMentionSearch(st, cs, composerWorkspaceHost(st, cs, opts.ThreadID), composerWorkspaceRoot(st, cs, opts.ThreadID), q)
		})
	}

	offeredSuggestionFn := func() string {
		if st != nil {
			st.Track(state.DomainData, state.DomainThreads)
			st.TrackThreadMessages(opts.ThreadID)
		}
		return activeComposerPromptSuggestion(st, cs, opts)
	}

	// submitBlocked reports (and toasts) why the composer cannot send right
	// now. Callers check it before clearing the text field so a blocked send
	// keeps the draft and attachments.
	submitBlocked := func() bool {
		if opts.disabled() {
			return true
		}
		if composerUploadsPending(cs) {
			if st != nil {
				st.PushToast(state.ToastInfo, "Attachments still uploading", "Your message will be ready to send when they finish.")
			}
			return true
		}
		if slices.ContainsFunc(cs.Attachments.Peek(), func(a composerAttachment) bool { return isImageMIME(a.MimeType) }) {
			if reason := composerImagesUnsupported(st, cs, opts.ThreadID); reason != "" {
				if dropCardScreenshots(st, cs, reason) {
					return false
				}
				if st != nil {
					st.PushToast(state.ToastWarning, "Remove images to send", reason)
				}
				return true
			}
		}
		return false
	}
	submitWith := func(opts composerOptions, raw string, clearInput func()) bool {
		if opts.disabled() {
			return false
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" && len(cs.Attachments.Peek()) == 0 && len(cs.LinkedThreads.Peek()) == 0 {
			return false
		}
		// Built-in commands send nothing, so attachments cannot block them.
		if runBuiltinSlashCommand(trimmed, st, cs, opts) {
			if !opts.KeepDraftOnSubmit {
				clearInput()
			}
			cs.resetDraft("")
			return false
		}
		if submitBlocked() {
			return false
		}
		if !opts.KeepDraftOnSubmit {
			clearInput()
		}
		if runSkillSlashCommand(trimmed, st, cs, opts) {
			// The skill prompt went out with the attachments and linked threads.
			cs.resetDraft("")
			if !opts.KeepDraftOnSubmit {
				cs.Attachments.Set(nil)
				cs.LinkedThreads.Set(nil)
			}
			return true
		}
		if opts.OnSubmit != nil {
			opts.OnSubmit(protocol.ComposeMessageWithLinkedThreads(trimmed, cs.LinkedThreads.Peek()))
		}
		if !opts.KeepDraftOnSubmit {
			cs.resetDraft("")
			cs.Attachments.Set(nil)
			cs.LinkedThreads.Set(nil)
		}
		return true
	}
	submit := func(raw string, clearInput func()) bool { return submitWith(opts, raw, clearInput) }
	submitNow := func(raw string) { submit(raw, func() {}) }
	submitAs := func(raw, delivery string) {
		as := opts
		as.OnSubmit = func(text string) {
			if opts.OnSubmitAs != nil {
				opts.OnSubmitAs(text, delivery)
			}
		}
		submitWith(as, raw, func() {})
	}

	outer := ui.Column().Key(opts.KeyPrefix+"-composer-outer").
		Style(style.Width(style.Fill), style.Gap(6), style.NoShrink(true))

	outer.Children(func() {
		// Cmd+. stops an active run in a thread.
		ui.Shortcut(ui.Cmd, ui.KeyPeriod, func() {
			if opts.isRunning() && opts.OnStop != nil {
				opts.OnStop()
			}
		})

		// Inline @ mention suggestion popup above composer
		ui.Show(func() bool {
			_, active := activeMentionQuery(cs.Draft.Get())
			return active
		}, func() {
			type mentionKey struct {
				host  string
				query string
				root  string
				rev   uint64
				data  uint64
			}
			ui.DynamicOn(func() mentionKey {
				var dv uint64
				if st != nil {
					dv = st.Track(state.DomainData, state.DomainThreads)
				}
				q, _ := activeMentionQuery(cs.Draft.Get())
				return mentionKey{
					query: q,
					host:  composerWorkspaceHost(st, cs, opts.ThreadID),
					root:  composerWorkspaceRoot(st, cs, opts.ThreadID),
					rev:   cs.MentionRev.Get(),
					data:  dv,
				}
			}, func(k mentionKey) {
				renderMentionPopup(st, cs, opts.KeyPrefix, opts.ThreadID, k.query)
			})
		})

		// Inline / slash command picker above composer
		ui.Show(func() bool {
			_, active := activeSlashPrefix(cs.Draft.Get())
			return active
		}, func() {
			type slashKey struct {
				prefix string
				data   uint64
			}
			ui.DynamicOn(func() slashKey {
				var dv uint64
				if st != nil {
					dv = st.Track(state.DomainData)
				}
				p, _ := activeSlashPrefix(cs.Draft.Get())
				return slashKey{prefix: p, data: dv}
			}, func(k slashKey) {
				renderSlashPopup(st, cs, opts, k.prefix)
			})
		})

		// Optional inline attachment path adder
		ui.Show(cs.ShowAttachBar.Get, func() {
			renderAttachBar(st, cs, opts)
		})

		// Optional inline environment variables panel
		ui.Show(cs.ShowEnvPanel.Get, func() {
			renderEnvDraftPanel(st, cs, opts.KeyPrefix, opts.ThreadID)
		})

		// The composer card: card surface and edge, accent ring and glow on
		// focus, stepping in around the send button at its corner.
		card := ui.Column().Key(opts.KeyPrefix + "-composer-card").
			Style(style.Width(style.Fill))
		if opts.IsHome {
			card.Style(style.MinHeight(heroComposerMinH))
		}

		focusAnim := ui.AnimateTo(func() float32 {
			if card.FocusWithin() {
				return 1
			}
			return 0
		}, ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut})
		dragOver := ui.NewSignal(false)
		cardDragOver := func() bool { return dragOver.Get() || cs.ThreadDragOver.Get() }
		card.OnFileDrop(func(files []string) {
			if !opts.disabled() && len(files) > 0 {
				attachLocalFiles(st, cs, opts.ThreadID, files)
			}
		})
		card.OnFileDragOver(func(over bool) {
			dragOver.Set(!opts.disabled() && over)
		})

		accessGlow := playAccessEffects(card, func() protocol.PermissionMode {
			if isCaptainFn() {
				return ""
			}
			m := cs.AccessChangedMode.Get()
			if m == "" {
				m = cs.PermissionMode.Get()
			}
			return m
		}, cs.AccessChangedAt.Get, reduceMotion, composerContour)

		hasContentFn := func() bool {
			return !opts.disabled() && !composerUploadsPending(cs) && (strings.TrimSpace(cs.Draft.Get()) != "" || len(cs.Attachments.Get()) > 0 || len(cs.LinkedThreads.Get()) > 0)
		}
		runningFn := func() bool { return opts.isRunning() && !opts.disabled() }

		body := func() {
			renderComposerAnnotations(st, cs, opts.KeyPrefix, pFn)
			renderAttachmentThumbs(st, cs, opts.KeyPrefix, tkFn)

			// Staged attachments / metadata chip strip
			hasChipsFn := func() bool {
				atts := cs.Attachments.Get()
				cardImages := annotationImages(attachmentCards(atts))
				hasChipAtt := slices.ContainsFunc(atts, func(a composerAttachment) bool { return a.Thumb == nil && shownApart(a, cardImages) })
				return hasChipAtt || len(cs.LinkedThreads.Get()) > 0 || len(cs.EnvVars.Get()) > 0 || cs.FolderID.Get() != "" || len(cs.TagIDs.Get()) > 0
			}
			attChipsFn := func() []composerAttachment {
				var out []composerAttachment
				atts := cs.Attachments.Get()
				cardImages := annotationImages(attachmentCards(atts))
				for _, att := range atts {
					if att.Thumb == nil && shownApart(att, cardImages) {
						out = append(out, att)
					}
				}
				return out
			}
			ui.Show(hasChipsFn, func() {
				ui.Row().Key(opts.KeyPrefix+"-chips").
					Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space12, 0, theme.Space12), style.Wrap(true), style.Gap(theme.Space6), style.Align(style.Center)).
					Children(func() {
						renderLinkedThreadChips(cs, opts.KeyPrefix, pFn)
						ui.For(attChipsFn, func(a composerAttachment) string { return a.ID }, func(a composerAttachment) {
							// A neutral chip with a remove button at its end.
							ui.Row().Key(opts.KeyPrefix+"-att-"+a.ID).
								Style(
									style.Align(style.Center),
									style.Gap(theme.Space4),
									style.Height(theme.SizeCompact.Height()),
									style.Padding(0, theme.Space4, 0, theme.Space8),
									style.Radius(theme.PillRadius),
									style.Background(func() style.Color { return pFn().Hover }),
								).
								Children(func() {
									name := func() {
										theme.Icon("doc.text", 12, ui.Untrack(pFn).TextMuted)
										theme.SmallStrong.Apply(ui.Text(a.Filename)).
											Style(style.TextColor(func() style.Color { return pFn().TextSecondary }), style.SingleLine(true))
									}
									if isImageMIME(a.MimeType) {
										ui.ButtonBase().Key(opts.KeyPrefix+"-openatt-"+a.ID).
											Style(style.Align(style.Center), style.Gap(theme.Space4), style.Radius(theme.PillRadius)).
											Label("Open " + a.Filename).
											OnClick(func() { openComposerImage(st, cs, a.ID) }).
											Children(name)
									} else {
										name()
									}
									rm := ui.ButtonBase().Key(opts.KeyPrefix+"-rmatt-"+a.ID).
										Style(
											style.Width(16),
											style.Height(16),
											style.Align(style.Center),
											style.Justify(style.Center),
											style.Radius(theme.PillRadius),
											style.Dynamic(func() style.Attr {
												return style.Hover(style.Background(pFn().Active))
											}),
											theme.HoverFade,
										).
										Label("Remove " + a.Filename)
									rm.OnClick(func() {
										cs.Attachments.Update(func(prev []composerAttachment) []composerAttachment {
											return slices.DeleteFunc(slices.Clone(prev), func(x composerAttachment) bool { return x.ID == a.ID })
										})
									})
									rm.Children(func() {
										theme.Icon("xmark", 9, ui.Untrack(pFn).TextMuted)
									})
								})
						})

						ui.Show(func() bool { return len(cs.EnvVars.Get()) > 0 }, func() {
							ui.Dynamic(func() {
								theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneInfo, Icon: "bolt", Label: fmt.Sprintf("%d env", len(cs.EnvVars.Get()))})
							})
						})

						ui.Show(func() bool {
							if st == nil {
								return false
							}
							st.Track(state.DomainData)
							return cs.FolderID.Get() != ""
						}, func() {
							ui.Dynamic(func() {
								if st == nil {
									return
								}
								st.Track(state.DomainData)
								fid := cs.FolderID.Get()
								for _, f := range st.Folders {
									if f.ID == fid {
										theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "folder", Label: f.Name})
										break
									}
								}
							})
						})

						if st != nil {
							ui.For(func() []string {
								st.Track(state.DomainData)
								return cs.TagIDs.Get()
							}, func(tid string) string { return tid }, func(tid string) {
								ui.Dynamic(func() {
									st.Track(state.DomainData)
									p := pFn()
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
								})
							})
						}
					})
			})

			// Multiline TextArea inside the card — mounted ONCE bound to cs.Draft.
			placeholderFn := func() string {
				if sug := offeredSuggestionFn(); sug != "" {
					return sug
				}
				if opts.PlaceholderFn != nil {
					if ph := opts.PlaceholderFn(); ph != "" {
						return ph
					}
				}
				if opts.Placeholder != "" {
					return opts.Placeholder
				}
				if opts.isRunning() && busyDeliveryFor(st, cs, opts.ThreadID) == "steer" {
					return "Steer the agent... (Enter sends into this turn, / for commands, @ for context)"
				}
				if opts.isRunning() {
					return "Queue a follow-up message... (/ for commands, @ for context)"
				}
				return "Ask anything, / for commands, @ for context"
			}
			placeholderColorFn := func() style.Color {
				p := pFn()
				if offeredSuggestionFn() != "" {
					return p.TextSecondary
				}
				return p.TextMuted
			}

			// The draft's editor: prose and code blocks, the blocks drawn as
			// cards with a language picker (composer_code_cards.go).
			cs.editor.bind(cs.Draft)
			doc := cs.editor.doc
			editorFocus := ui.NewSignal(false)
			onKey := func(key ui.Key, mods ui.Modifiers) bool {
				empty := doc.Document().Text().Len() == 0
				sug := ui.Untrack(offeredSuggestionFn)
				if key == ui.KeyTab && mods == 0 && sug != "" && empty {
					cs.Draft.Set(sug)
					ui.Flush()
					return true
				}
				// Escape with modifiers is the window's shortcut.
				if key == ui.KeyEscape && mods == 0 {
					if composerPopupOpen(cs) {
						cs.ShowAttachBar.Set(false)
						cs.ShowEnvPanel.Set(false)
						cs.ShowContextPop.Set(false)
						cs.ShowModelPop.Set(false)
						cs.ShowAccessPop.Set(false)
						return true
					}
					if !opts.isRunning() && sug != "" && empty {
						if st != nil {
							st.DismissPromptSuggestion(opts.ThreadID)
						}
						return true
					}
					if opts.isRunning() && opts.OnStop != nil && strings.TrimSpace(doc.Markdown()) == "" {
						opts.OnStop()
						return true
					}
					// Escape otherwise keeps the composer's focus, as it did
					// before the window let go of an Escape nothing took.
					return true
				}
				nextMods, nextKey, hasNext := state.ResolveShortcut(st, state.ActionComposerSubmitAndNext)
				if key != ui.KeyEnter && !(hasNext && key == nextKey && mods == nextMods) {
					return false
				}
				if opts.disabled() {
					return true
				}
				hasContent := strings.TrimSpace(doc.Markdown()) != "" || len(cs.Attachments.Peek()) > 0 || len(cs.LinkedThreads.Peek()) > 0
				allowMods, allowKey, hasAllow := state.ResolveShortcut(st, state.ActionRequestAllow)
				conflictsWithPermission := hasAllow && key == allowKey && mods == allowMods &&
					st != nil && cs.takeovers.showsPermission(st.PendingRequestsFor(opts.ThreadID))
				switch resolveComposerSubmitKey(key, mods, nextKey, nextMods, hasNext, doc.Composing(), hasContent, conflictsWithPermission) {
				case composerEnterConsume:
					return true
				case composerEnterSubmit:
					submit(doc.Markdown(), func() { cs.resetDraft("") })
					return true
				case composerEnterSubmitAndAdvance:
					nextID := st.NextTriageThreadID(opts.ThreadID, time.Now())
					if sent := submit(doc.Markdown(), func() { cs.resetDraft("") }); sent {
						if nextID != "" {
							editorFocus.Set(false)
							ui.Flush()
						}
						st.AdvanceToNextTriageThread(nextID)
					}
					return true
				}
				return false
			}
			// The Markdown and code colors of the draft as it is, made as
			// the editor follows its SpansVersion.
			mdPalFn := func() composerMarkdownPalette { return composerMarkdownPaletteFor(pFn()) }
			spansVersion := func() int {
				cs.markdown.rangesFor(doc.Markdown(), mdPalFn())
				cs.codeHL.sync(doc, cs.codeHL.themeFor(c.Theme()))
				return cs.markdown.gen + cs.codeHL.gen
			}
			spans := func(i int, st richtext.ParagraphStyle, sp []ui.Span) []ui.Span {
				return ui.Untrack(func() []ui.Span {
					return composerSpans(doc, &cs.markdown, mdPalFn(), &cs.codeHL, cs.codeHL.themeFor(c.Theme()))(i, st, sp)
				})
			}
			edBox := ui.Column().Key(opts.KeyPrefix+"-editor-box").
				Style(
					style.Width(style.Fill),
					style.Padding(composerTextPadTop, composerTextPadX, theme.Space4, composerTextPadX),
				)
			if opts.IsHome {
				edBox.Style(style.Grow(1))
			}
			edBox.Children(func() {
				// The editor is made anew only as its placeholder or colors
				// change while the draft is empty: richtext takes them as it
				// is made, and its placeholder hides under a composition.
				type editorKey struct {
					placeholder string
					text, muted style.Color
				}
				// The placeholder last shown stays while there is a draft or
				// a composition: a run ending under one doesn't make the
				// editor anew, nor drop what an input method composes.
				placeholder := ui.Untrack(placeholderFn)
				ui.DynamicOn(func() editorKey {
					p := pFn()
					if ph := placeholderFn(); doc.Document().Text().Len() == 0 && !doc.Composing() {
						placeholder = ph
					}
					return editorKey{placeholder: placeholder, text: p.Text, muted: placeholderColorFn()}
				}, func(k editorKey) {
					focused := cs.Editor.Valid() && cs.Editor.Focused()
					ed := blockedit.Editor(doc, blockedit.Options{
						Label:       k.placeholder,
						Placeholder: k.placeholder,
						FontSize:    composerEditorFontSize,
						LineHeight:  composerEditorLineHeight,
						Theme:       composerEditorTheme(k.text, k.muted),
						OnKey:       onKey,
						WindowKey: func(key ui.Key, mods ui.Modifiers) {
							if st != nil && st.WindowShortcut != nil {
								st.WindowShortcut(mods, key)
							}
						},
						Spans:        spans,
						SpansVersion: spansVersion,
						Space:        composerCodeSpace(doc),
						OnPaste: func() bool {
							clip := c.Clipboard().Data(transfer.FileList, transfer.PNG)
							return pasteComposerImages(st, cs, opts.ThreadID, clip, c.Clipboard().Text())
						},
						OnChange: func() {
							if st != nil {
								st.WakeWind()
							}
						},
					}).Key(opts.KeyPrefix+"-editor").Ref(&cs.Editor).FocusBind(editorFocus, true)
					ed.Label(placeholderFn)
					// The editor, a scroll container, clips the lines it
					// scrolls out of view, and the cards it draws behind them.
					ed.Style(style.Width(style.Fill))
					// As tall as its text, from two lines to ten, past which it
					// scrolls.
					ed.Style(style.MinHeight(composerEditorMinHeight), style.MaxHeight(composerEditorMaxHeight))
					if opts.IsHome {
						ed.Style(style.Grow(1))
					}
					// The cards, behind the text, where the editor laid the
					// blocks out.
					ed.Draw(func(pt *ui.Painter, r ui.Rect) {
						cards := composerCodeCardRects(doc.Blocks(), doc.Document().VisibleParagraphs(), r.X, r.W, r.Y, 1e4)
						paintComposerCodeCards(pt, cards, r, ui.Untrack(pFn))
						cs.codePicker.follow(c, cards, r)
					})
					if focused {
						c.Post(func() { ed.Focus() })
					}
					ui.Watch(ed.Focused, func(on, _ bool) { cs.editorFocused.Set(on) })
					ui.OnCleanup(func() { cs.editorFocused.Set(false) })
				})
				renderComposerCodeHeaders(cs, doc, opts.KeyPrefix, pFn)
			})
			if cs.PendingCaretEnd {
				c.Post(func() {
					if cs.PendingCaretEnd {
						cs.PendingCaretEnd = false
						cs.editor.caretToEnd()
					}
				})
			}

			// Inline prompt prediction hint bar right below the TextArea.
			ui.Show(func() bool { return offeredSuggestionFn() != "" }, func() {
				renderPromptSuggestionBar(st, cs, opts.KeyPrefix, opts.ThreadID, offeredSuggestionFn, pFn, tkFn)
			})

			// In a narrow split, put the actions below the pickers. Resize
			// in place so a focused picker or an open menu keeps its anchor.
			toolbar := ui.Row().Key(opts.KeyPrefix + "-toolbar")
			extent := toolbar.Size()
			stacked := ui.NewMemo(func() bool {
				w := extent.Get().Width
				if isCaptainFn() {
					return w > 0 && w < 371
				}
				return w > 0 && w < 510
			})
			toolbar.Style(style.Width(style.Fill), style.Dynamic(func() style.Attr {
				if stacked.Get() {
					// The gap keeps the pickers clear of the notch below them.
					return style.Of(style.Padding(theme.Space6, 0, theme.Space6, 0), style.Direction(style.Vertical), style.Align(style.End), style.Gap(theme.Space12))
				}
				return style.Of(style.Padding(theme.Space8, composerNotchRoom, theme.Space6, 0), style.Direction(style.Horizontal), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8))
			})).Children(func() {
				// Left controls: Two-Pane Model Picker | optional Access Picker (hidden on Captains)
				// The clip keeps a Space8 inset on both sides so the model
				// picker's effort glow is not cut beside its chevron when it
				// is the last control.
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space8, 0, theme.Space8), style.Shrink(1), style.MinWidth(0), style.Overflow(style.ClipX), style.Dynamic(func() style.Attr {
					if stacked.Get() {
						return style.Of(style.Width(style.Fill), style.Justify(style.SpaceBetween))
					}
					return style.Attr{}
				})).Children(func() {
					renderModelPickerButton(st, cs, opts.KeyPrefix, opts.ThreadID)
					ui.Show(func() bool { return !isCaptainFn() }, func() {
						renderPermissionModeButton(st, cs, opts.KeyPrefix, opts.ThreadID, func() bool { w := extent.Get().Width; return w > 0 && w < 355 })
					})
				})

				// Right controls: context meter (thread only), attach, steer or
				// queue. The send button sits beside them, in the card's notch.
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true), style.MinHeight(composerSendSize), style.Dynamic(func() style.Attr {
					if stacked.Get() {
						return style.Padding(0, composerNotchRoom, 0, theme.Space8)
					}
					return style.Attr{}
				})).Children(func() {
					if !opts.IsHome && opts.ThreadID != "" {
						renderContextMeter(st, cs, opts.ThreadID, opts.OnCompact)
					}

					attachTipFn := func() string {
						if st != nil {
							st.Track(state.DomainData, state.DomainThreads)
						}
						if reason := composerImagesUnsupported(st, cs, opts.ThreadID); reason != "" {
							return "Attach files (images disabled: " + reason + ")"
						}
						return "Attach files"
					}
					attachHover := ui.NewSignal(false)
					attachBtn := theme.ButtonFrame(opts.KeyPrefix+"-attach-btn", theme.ButtonGhost, theme.SizeDefault, false).
						Style(
							style.Width(theme.SizeDefault.Height()),
							style.Padding(0),
							style.Dynamic(func() style.Attr {
								if cs.ShowAttachBar.Get() {
									p := pFn()
									return style.Of(style.Background(p.Active), style.TextColor(p.Text))
								}
								return style.Attr{}
							}),
						).
						Tooltip(attachTipFn).
						Label("Attach files").
						OnHover(attachHover.Set)
					attachColorFn := func() style.Color {
						p := pFn()
						if cs.ShowAttachBar.Get() || attachHover.Get() {
							return p.Text
						}
						return p.TextMuted
					}
					attachBtn.OnClick(func() {
						cs.ShowEnvPanel.Set(false)
						if OnPickAttachmentFiles != nil {
							pickComposerAttachments(st, cs, opts.ThreadID)
							return
						}
						cs.ShowAttachBar.Set(!cs.ShowAttachBar.Peek())
					})
					attachBtn.Children(func() {
						paperclipIcon(14, attachColorFn)
					})

					// Enter follows Settings -> "Messages sent while the agent is
					// working". This sends one message the other way, so there is
					// none when the provider can only queue.
					ui.Show(func() bool {
						if st != nil {
							st.Track(state.DomainData, state.DomainThreads)
						}
						return runningFn() && hasContentFn() && composerCanSteer(st, cs, opts.ThreadID)
					}, func() {
						ui.DynamicOn(func() string {
							st.Track(state.DomainData)
							if busyDeliveryFor(st, cs, opts.ThreadID) == "steer" {
								return "queue"
							}
							return "steer"
						}, func(delivery string) {
							label, tip := "Queue", "Queue: send after this turn"
							if delivery == "steer" {
								label, tip = "Steer", "Steer: send into the current turn"
							}
							busyBtn := theme.ButtonFrame(opts.KeyPrefix+"-busy-send-btn", theme.ButtonSecondary, theme.SizeDefault, false).
								Style(style.Width(theme.SizeDefault.Height()), style.Padding(0), style.Radius(theme.PillRadius)).
								Tooltip(tip).
								Label(label)
							busyBtn.OnClick(func() {
								submitAs(cs.Draft.Peek(), delivery)
							})
							busyBtn.Children(func() {
								if delivery == "steer" {
									theme.Icon("bolt", 14, style.Palette.Text)
								} else {
									clockIcon(14, func() style.Color { return pFn().Text })
								}
							})
						})
					})
				})
			})
		}

		card.Children(func() {
			renderComposerSurface(pFn, func() []style.BoxShadow {
				return append(composerCardShadows(pFn, focusAnim.Get, cardDragOver), accessGlow()...)
			})
			// The edge moves all the time on Home, as the wave above it does.
			// A thread left idle holds it still, to draw no frames.
			edge := theme.SpectralEdge{
				Moving: func() bool { return opts.IsHome || card.FocusWithin() },
				Focus:  focusAnim.Get,
			}
			accent := ui.Untrack(pFn).Accent
			if opts.IsRunningFn != nil {
				theme.ContourEdge(opts.IsRunningFn, composerContour, edge, accent, cs.Draft.Get)
			} else {
				theme.ContourEdge(opts.IsRunning, composerContour, edge, accent, cs.Draft.Get)
			}

			// The padding is the edge the surface paints.
			ui.Column().Key(opts.KeyPrefix+"-composer-body").
				Style(style.Width(style.Fill), style.Grow(1), style.Padding(theme.HairlineWidth), style.Radius(composerCardRadius), style.Overflow(style.Clip)).
				Children(body)

			// The send or stop button, in the notch of the card's corner.
			ui.Box().Key(opts.KeyPrefix+"-composer-action").
				Style(style.Position(style.Absolute), style.Right(composerSendInset), style.Bottom(composerSendInset)).
				Children(func() {
					ui.Show(runningFn, func() {
						stopHover := ui.NewSignal(false)
						stopPress := ui.NewSignal(false)
						stopBg := ui.AnimateColorTo(func() style.Color {
							p := pFn()
							if stopPress.Get() {
								return p.AccentPressed
							}
							if stopHover.Get() {
								return p.AccentHover
							}
							return p.Accent
						}, composerSendAnim)
						stopScale := ui.AnimateTo(func() float32 {
							if !reduceMotion() && stopPress.Get() {
								return 0.97
							}
							return 1
						}, composerSendAnim)
						stopBtn := ui.ButtonBase().Key(opts.KeyPrefix+"-stop-btn").
							Style(
								style.Width(composerSendSize),
								style.Height(composerSendSize),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.Radius(theme.PillRadius),
								style.NoShrink(true),
								style.Cursor(style.CursorPointer),
								style.Background(stopBg.Get),
								style.Shadow(style.BoxShadow{Y: 1, Color: style.RGBA(255, 255, 255, 0.18), Inset: true}),
							).
							Style(ui.LivePose(ui.AnimatedPose{Scale: stopScale})).
							Tooltip("Stop run (⌘.)").
							Label("Stop").
							OnHover(stopHover.Set).
							OnPointer(func(ev ui.PointerEvent) {
								switch ev.Kind {
								case ui.PointerPress:
									if ev.Button == 0 {
										stopPress.Set(true)
									}
								case ui.PointerRelease, ui.PointerCancel:
									stopPress.Set(false)
								}
							})
						stopBtn.OnClick(func() {
							if opts.OnStop != nil {
								opts.OnStop()
							}
						})
						stopBtn.Children(func() {
							ui.Box().Style(
								style.Width(10),
								style.Height(10),
								style.Radius(theme.InnerRadius),
								style.Background(func() style.Color { return pFn().AccentText }),
							)
						})
					}, func() {
						submitLabel := opts.SubmitLabel
						if submitLabel == "" {
							submitLabel = "Send"
						}
						sendHover := ui.NewSignal(false)
						sendPress := ui.NewSignal(false)
						sendBg := ui.AnimateColorTo(func() style.Color {
							p := pFn()
							switch {
							case !hasContentFn():
								// Opaque: the notch has the canvas's art behind it.
								return p.Card.Mix(p.TextMuted, 0.30)
							case sendPress.Get():
								return p.AccentPressed
							case sendHover.Get():
								return p.AccentHover
							default:
								return p.Accent
							}
						}, composerSendAnim)
						sendScale := ui.AnimateTo(func() float32 {
							if !reduceMotion() && sendPress.Get() && hasContentFn() {
								return 0.97
							}
							return 1
						}, composerSendAnim)
						sendBtn := ui.ButtonBase().Key(opts.KeyPrefix+"-send-btn").
							Style(
								style.Width(composerSendSize),
								style.Height(composerSendSize),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.Radius(theme.PillRadius),
								style.NoShrink(true),
								style.Cursor(style.CursorPointer),
								style.Background(sendBg.Get),
								style.Shadow(func() []style.BoxShadow {
									if !hasContentFn() {
										return nil
									}
									sh := []style.BoxShadow{{Y: 1, Color: style.RGBA(255, 255, 255, 0.18), Inset: true}}
									if sendHover.Get() {
										sh = append(sh, style.BoxShadow{Y: 4, Blur: 14, Color: pFn().AccentGlow})
									}
									return sh
								}),
							).
							Style(ui.LivePose(ui.AnimatedPose{Scale: sendScale})).
							Tooltip(func() string { return composerSendTooltip(st, submitLabel) }).
							Label(submitLabel).
							Disabled(func() bool { return !hasContentFn() }).
							OnHover(sendHover.Set).
							OnPointer(func(ev ui.PointerEvent) {
								switch ev.Kind {
								case ui.PointerPress:
									if ev.Button == 0 {
										sendPress.Set(true)
									}
								case ui.PointerRelease, ui.PointerCancel:
									sendPress.Set(false)
								}
							})
						sendBtn.OnClick(func() {
							submitNow(cs.Draft.Peek())
						})
						sendBtn.Children(func() {
							sendArrowIcon(func() style.Color {
								p := pFn()
								if !hasContentFn() {
									return p.Text
								}
								return p.AccentText
							})
						})
					})
				})
		})
	})

	return outer
}

type composerEnterAction int

const (
	composerEnterUnhandled composerEnterAction = iota
	composerEnterConsume
	composerEnterSubmit
	composerEnterSubmitAndAdvance
)

// resolveComposerSubmitKey decides what key does in the composer: Enter
// sends, the submit-and-next binding sends and moves on, unless it is the
// key of a shown permission card's Allow.
func resolveComposerSubmitKey(key ui.Key, mods ui.Modifiers, nextKey ui.Key, nextMods ui.Modifiers, hasNext, composing, hasContent, conflictsWithPermission bool) composerEnterAction {
	matchesNext := hasNext && key == nextKey && mods == nextMods
	switch {
	case matchesNext && composing:
		return composerEnterConsume
	case matchesNext && (!hasContent || conflictsWithPermission):
		return composerEnterUnhandled
	case matchesNext:
		return composerEnterSubmitAndAdvance
	case key == ui.KeyEnter && mods == 0:
		return composerEnterSubmit
	}
	return composerEnterUnhandled
}

func composerSendTooltip(st *state.AppState, submitLabel string) string {
	if st != nil {
		st.Track(state.DomainData)
	}
	mods, key, ok := state.ResolveShortcut(st, state.ActionComposerSubmitAndNext)
	if !ok {
		return submitLabel + " (Enter)"
	}
	return submitLabel + " (Enter · " + state.FormatShortcut(mods, key) + " to send & next)"
}

func composerPopupOpen(cs *composerState) bool {
	if cs == nil {
		return false
	}
	return cs.ShowAttachBar.Get() || cs.ShowEnvPanel.Get() || cs.ShowContextPop.Get() || cs.ShowModelPop.Get() || cs.ShowAccessPop.Get()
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
	if opts.IsHome || opts.ThreadID == "" || opts.isRunning() || opts.disabled() || state.IsPendingLaunchID(opts.ThreadID) {
		return
	}
	if !st.Preferences.PromptSuggestionsEnabled() {
		return
	}
	th, ok := st.FindThread(opts.ThreadID)
	if !ok || th == nil || th.Archived || th.ActiveRunID != "" || th.Status == protocol.ThreadStatusWorking || st.BoatHostStatus(th.HostID).DeferReads {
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
	if opts.IsHome || opts.ThreadID == "" || opts.isRunning() || opts.disabled() {
		return ""
	}
	if cs.Draft.Get() != "" || len(cs.Attachments.Get()) > 0 || len(cs.LinkedThreads.Get()) > 0 || composerPopupOpen(cs) {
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
	suggestionFn func() string,
	pFn func() theme.Palette,
	_ func() novaTokens,
) {
	ui.Row().Key(keyPrefix+"-prompt-sug-bar").
		Style(style.Width(style.Fill), style.Padding(0, theme.Space12, theme.Space2, theme.Space12), style.Align(style.Center), style.Gap(theme.Space6), style.NoShrink(true)).
		Children(func() {
			acceptBtn := ui.ButtonBase().Key(keyPrefix+"-prompt-sug-accept").
				Style(
					style.Height(theme.SizeCompact.Height()),
					style.Padding(0, theme.Space8),
					style.Radius(theme.PillRadius),
					style.Background(func() style.Color { return pFn().AccentSoft }),
					style.Dynamic(func() style.Attr {
						return style.Hover(style.Background(pFn().Accent.Alpha(0.20)))
					}),
					theme.HoverFade,
					style.Align(style.Center),
					style.Gap(theme.Space4),
					style.NoShrink(true),
					style.Cursor(style.CursorPointer),
				).
				Tooltip("Press Tab or click to insert suggested prompt").
				Label("Accept suggested prompt")
			acceptBtn.OnClick(func() {
				sug := ui.Untrack(suggestionFn)
				cs.Draft.Set(sug)
				ui.Flush()
				if cs.Editor.Valid() {
					cs.editor.caretToEnd()
					cs.Editor.Focus()
				}
			})
			acceptBtn.Children(func() {
				p := ui.Untrack(pFn)
				theme.Icon("sparkles", 11, p.AccentInk)
				theme.SmallStrong.Apply(ui.Text("⇥ Tab")).
					Style(style.TextColor(func() style.Color { return pFn().AccentInk }), style.SingleLine(true))
			})

			dismissHover := ui.NewSignal(false)
			dismissBtn := ui.ButtonBase().Key(keyPrefix+"-prompt-sug-dismiss").
				Style(
					style.Width(theme.SizeCompact.Height()),
					style.Height(theme.SizeCompact.Height()),
					style.Align(style.Center),
					style.Justify(style.Center),
					style.Radius(theme.PillRadius),
					style.Dynamic(func() style.Attr {
						return style.Hover(style.Background(pFn().Hover))
					}),
					theme.HoverFade,
					style.NoShrink(true),
					style.Cursor(style.CursorPointer),
				).
				Tooltip("Dismiss suggestion (Esc)").
				Label("Dismiss suggested prompt").
				OnHover(dismissHover.Set)
			dismissBtn.OnClick(func() {
				if st != nil {
					st.DismissPromptSuggestion(threadID)
				}
				if cs.Editor.Valid() {
					cs.Editor.Focus()
				}
			})
			dismissBtn.Children(func() {
				ui.DynamicOn(dismissHover.Get, func(hovered bool) {
					p := ui.Untrack(pFn)
					col := p.TextMuted
					if hovered {
						col = p.Text
					}
					theme.Icon("xmark", 10, col)
				})
			})
		})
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
	if threadID == "" && cs != nil && cs.RunOn.Get() == "existing_worktree" && strings.TrimSpace(cs.WorktreePath.Get()) != "" {
		return strings.TrimSpace(cs.WorktreePath.Get())
	}
	if st != nil && cs != nil && cs.ProjectID.Get() != "" {
		pid := cs.ProjectID.Get()
		for _, pr := range st.Projects {
			if pr.ID == pid {
				if root := strings.TrimSpace(pr.RootPath); root != "" {
					return root
				}
				return strings.TrimSpace(cs.WorktreePath.Get())
			}
		}
	}
	if cs != nil {
		return strings.TrimSpace(cs.WorktreePath.Get())
	}
	return ""
}

// composerWorkspaceHost is the machine composerWorkspaceRoot's folder is on.
func composerWorkspaceHost(st *state.AppState, cs *composerState, threadID string) string {
	if st != nil && threadID != "" {
		if th, ok := st.FindThread(threadID); ok && th != nil {
			return th.HostID
		}
	}
	if st == nil || cs == nil {
		return ""
	}
	return homeBranchLookupHostID(st, cs, homeActiveProject(st, cs))
}

func detectAttachmentMIME(filename string, data []byte) string {
	if strings.HasSuffix(filename, protocol.AnnotationFileSuffix) {
		return protocol.AnnotationMIME
	}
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
	card := annotationCard(mimeType, data)

	var backend state.Backend
	if st != nil {
		backend = st.Backend
	}

	hubEpoch := st.HubEpoch()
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
			if st.HubEpoch() != hubEpoch {
				return
			}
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
			cs.Attachments.Update(func(prev []composerAttachment) []composerAttachment {
				return append(slices.Clone(prev), composerAttachment{
					ID:       uploaded.ID,
					Filename: name,
					Path:     fullPath,
					MimeType: mt,
					Size:     sz,
					SHA256:   uploaded.SHA256,
					Thumb:    thumb,
					Card:     card,
				})
			})
			cs.AttachPathText.Set("")
			cs.ShowAttachBar.Set(false)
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
			if st.HubEpoch() != hubEpoch {
				return
			}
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
			cs.Attachments.Update(func(prev []composerAttachment) []composerAttachment {
				return append(slices.Clone(prev), composerAttachment{
					ID:       uploaded.ID,
					Filename: name,
					Path:     fullPath,
					MimeType: mt,
					Size:     sz,
					SHA256:   uploaded.SHA256,
					Thumb:    thumb,
					Card:     card,
				})
			})
			cs.AttachPathText.Set("")
			cs.ShowAttachBar.Set(false)
		})
		return
	}

	// Offline fallback when no upload-capable backend is wired.
	cs.Attachments.Update(func(prev []composerAttachment) []composerAttachment {
		return append(slices.Clone(prev), composerAttachment{
			ID:       fmt.Sprintf("local-att-%d", time.Now().UnixNano()),
			Filename: filename,
			Path:     fullPath,
			MimeType: mimeType,
			Size:     int64(len(data)),
			Thumb:    thumb,
			Card:     card,
		})
	})
	cs.AttachPathText.Set("")
	cs.ShowAttachBar.Set(false)
}

func renderAttachBar(st *state.AppState, cs *composerState, opts composerOptions) {
	p := ui.Untrack(theme.Current)
	keyPrefix := opts.KeyPrefix
	submitAttach := func() {
		attachLocalFile(st, cs, opts.ThreadID, cs.AttachPathText.Peek())
	}
	theme.CardSurface(ui.Row().Key(keyPrefix+"-attach-bar"), theme.Palette{}).
		Style(style.Width(style.Fill), style.Padding(theme.Space8), style.Align(style.Center), style.Gap(theme.Space8)).
		Children(func() {
			theme.Icon("doc.text", theme.IconControl, p.TextMuted)
			inp := theme.Field(cs.AttachPathText, theme.FieldSpec{Mono: true}).
				Placeholder("Enter file path to attach (e.g. internal/app/main.go)").
				OnSubmit(submitAttach)
			inp.Key(keyPrefix + "-attach-input").
				Ref(&cs.AttachEl).
				Style(style.Grow(1))

			addBtn := theme.Button(keyPrefix+"-attach-add", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Attach"}).
				Label(func() string {
					if cs.PendingUploads.Get() > 0 {
						return "Uploading..."
					}
					return "Attach"
				}).
				Disabled(func() bool { return cs.PendingUploads.Get() > 0 })
			addBtn.OnClick(submitAttach)
			theme.IconButton("xmark", "Close", false).
				Key(keyPrefix + "-attach-close").
				OnClick(func() { cs.ShowAttachBar.Set(false) })
		})
}

func renderEnvDraftPanel(st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	theme.CardSurface(ui.Column().Key(keyPrefix+"-env-panel"), theme.Palette{}).
		Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space12), style.Gap(theme.Space6)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				theme.BodyStrong.Apply(ui.Text("Environment variables")).
					Style(style.TextColor(func() style.Color { return pFn().Text }))
				theme.IconButton("xmark", "Close", false).
					Key(keyPrefix + "-env-close").
					OnClick(func() { cs.ShowEnvPanel.Set(false) })
			})
			type indexedEnvDraft struct {
				idx int
				ev  composerEnvDraft
			}
			envItemsFn := func() []indexedEnvDraft {
				evs := cs.EnvVars.Get()
				out := make([]indexedEnvDraft, len(evs))
				for i, ev := range evs {
					out[i] = indexedEnvDraft{idx: i, ev: ev}
				}
				return out
			}
			ui.For(envItemsFn, func(item indexedEnvDraft) string { return fmt.Sprintf("%d:%s", item.idx, item.ev.Key) }, func(item indexedEnvDraft) {
				idx := item.idx
				ev := item.ev
				valText := ev.Value
				if ev.Secret {
					valText = "••••••••"
				}
				ui.Row().Key(fmt.Sprintf("%s-env-%d", keyPrefix, idx)).
					Style(
						style.Width(style.Fill),
						style.Align(style.Center),
						style.Justify(style.SpaceBetween),
						style.Padding(theme.Space2, theme.Space6),
						style.Radius(theme.ControlRadius),
						style.Background(func() style.Color { return pFn().Hover }),
					).
					Children(func() {
						theme.Mono.Apply(ui.Text(ev.Key + "=" + valText)).
							Style(style.TextColor(func() style.Color { return pFn().Text }))
						theme.IconButton("xmark", "Remove", false).
							Key(fmt.Sprintf("%s-rmenv-%d", keyPrefix, idx)).
							OnClick(func() {
								cs.EnvVars.Update(func(prev []composerEnvDraft) []composerEnvDraft {
									if idx >= 0 && idx < len(prev) {
										return slices.Delete(slices.Clone(prev), idx, idx+1)
									}
									return prev
								})
							})
					})
			})
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				theme.Field(cs.NewEnvKey, theme.FieldSpec{Mono: true}).
					Placeholder("KEY").
					Key(keyPrefix + "-env-key").
					Style(style.Width(140))
				theme.Field(cs.NewEnvVal, theme.FieldSpec{Mono: true}).
					Placeholder("VALUE").
					Password(cs.NewEnvSecret).
					Key(keyPrefix + "-env-val").
					Style(style.Grow(1))
				ui.Checkbox(cs.NewEnvSecret, "Secret").Key(keyPrefix + "-env-sec")
				theme.Button(keyPrefix+"-env-add", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Add"}).OnClick(func() {
					k := strings.TrimSpace(cs.NewEnvKey.Peek())
					if k == "" {
						return
					}
					v := cs.NewEnvVal.Peek()
					sec := cs.NewEnvSecret.Peek()
					cs.EnvVars.Update(func(prev []composerEnvDraft) []composerEnvDraft {
						return append(slices.Clone(prev), composerEnvDraft{Key: k, Value: v, Secret: sec})
					})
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
					cs.NewEnvKey.Set("")
					cs.NewEnvVal.Set("")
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

func mentionCacheKey(hostID, root, query string) string {
	return hostID + "\x00" + root + "\x00" + strings.ToLower(strings.TrimSpace(query))
}

func ensureMentionSearch(st *state.AppState, cs *composerState, hostID, root, query string) {
	if st == nil || st.Backend == nil || cs == nil || strings.TrimSpace(root) == "" {
		return
	}
	// A machine that sleeps isn't woken for a list of files.
	if st.IsCloudProviderHost(hostID) || st.BoatHostStatus(hostID).DeferReads {
		return
	}
	if cs.MentionCache == nil {
		cs.MentionCache = make(map[string][]string)
	}
	cacheKey := mentionCacheKey(hostID, root, query)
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
			HostID:   hostID,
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
		cs.MentionRev.Set(cs.MentionRev.Peek() + 1)
	})
}

func mentionCandidates(st *state.AppState, cs *composerState, threadID, hostID, root, query string) []mentionCandidate {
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
		if files, ok := cs.MentionCache[mentionCacheKey(hostID, root, query)]; ok {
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
		for _, th := range slices.Concat(st.Captains, st.Threads) {
			if th.Title == "" {
				continue
			}
			if _, ok := linkableThread(st, cs, threadID, th.ID); !ok {
				continue
			}
			if th.Kind == protocol.ThreadKindCaptain {
				add(th.Title, "thread:"+th.ID, "captain", "crown", true)
			} else {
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
	items := mentionCandidates(st, cs, threadID, composerWorkspaceHost(st, cs, threadID), root, query)
	if len(items) == 0 {
		return
	}
	p := ui.Untrack(theme.Current)
	theme.PopoverSurface(ui.Column().Key(keyPrefix+"-mention-pop"), p).
		Style(style.Width(style.Fill), style.Padding(theme.Space4), theme.Enter(theme.EnterPop)).
		Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Mention file or symbol", Trailing: func() {
				theme.Label(theme.Mono, "@"+query, p.AccentInk).Style(style.SingleLine(true))
			}})
			for i, item := range items {
				cand := item
				row := theme.ListRow(fmt.Sprintf("%s-ment-%d", keyPrefix, i), theme.ListRowSpec{}).
					Label("Mention " + cand.Label)
				row.OnClick(func() {
					d := cs.Draft.Peek()
					if id, isThread := strings.CutPrefix(cand.Value, "thread:"); isThread && (cand.Kind == "thread" || cand.Kind == "captain") {
						// Threads link as chips, as when dragged from the sidebar.
						replaceTrailingToken(&d, "")
						cs.Draft.Set(d)
						ui.Flush()
						stageLinkedThread(st, cs, threadID, id)
						return
					}
					replaceTrailingToken(&d, "@"+cand.Value+" ")
					cs.Draft.Set(d)
					ui.Flush()
					if cs.Editor.Valid() {
						cs.editor.caretToEnd()
						cs.Editor.Focus()
					}
				})
				row.Children(func() {
					theme.Icon(cand.Icon, theme.IconControl, p.TextMuted)
					theme.Label(theme.Body, cand.Label, p.Text).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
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
			if !sk.Enabled || sk.DisableModelInvocation {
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
				SkillText:    strings.TrimSpace(sk.Description),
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
	p := ui.Untrack(theme.Current)
	theme.PopoverSurface(ui.Column().Key(opts.KeyPrefix+"-slash-pop"), p).
		Style(style.Width(style.Fill), style.Padding(theme.Space4), theme.Enter(theme.EnterPop)).
		Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Slash commands"})
			for _, cmd := range matches {
				sc := cmd
				row := theme.ListRow(opts.KeyPrefix+"-slash-"+sc.Command, theme.ListRowSpec{}).
					Label(sc.Command + " " + sc.Label)
				row.OnClick(func() {
					if sc.Command == "/review" {
						rev := "Please review the current git diff for bugs, edge cases, and regressions."
						cs.Draft.Set(rev)
						ui.Flush()
						if cs.Editor.Valid() {
							cs.editor.caretToEnd()
							cs.Editor.Focus()
						}
						return
					}
					if sc.IsSkill {
						sp := formatSkillPrompt(sc.SkillName, sc.SkillText, sc.SkillContent, "")
						cs.Draft.Set(sp)
						ui.Flush()
						if cs.Editor.Valid() {
							cs.editor.caretToEnd()
							cs.Editor.Focus()
						}
						return
					}
					if runBuiltinSlashCommand(sc.Command, st, cs, opts) {
						cs.resetDraft("")
					}
				})
				row.Children(func() {
					theme.Icon(sc.Icon, theme.IconControl, p.TextMuted)
					theme.Label(theme.Mono, sc.Command, p.Text).Style(style.SingleLine(true), style.NoShrink(true))
					theme.Label(theme.Small, sc.Description, p.TextMuted).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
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
		cs.resetDraft("")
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
			st.FocusShell(opts.ThreadID)
			return true
		}
		return false
	case "/plan":
		var captain *protocol.Thread
		if st != nil {
			if th, ok := st.FindThread(opts.ThreadID); ok && th != nil && th.Kind == protocol.ThreadKindCaptain {
				captain = th
			}
		}
		// A Captain has no access picker to come back with, so plan mode can
		// only be ended there, not begun.
		if captain != nil && captain.PermissionMode != protocol.PermissionPlan {
			st.PushToast(state.ToastInfo, "No plan mode here", captainAccessNote(captain.PermissionMode))
			return true
		}
		nextMode := protocol.PermissionPlan
		toastTitle := "Plan mode enabled"
		toastBody := "Agent will operate read-only until switched back."
		if captain != nil || cs.PermissionMode.Peek() == protocol.PermissionPlan {
			nextMode = protocol.PermissionSupervised
			if captain == nil && st != nil && st.Preferences.DefaultPermissions != "" && st.Preferences.DefaultPermissions != protocol.PermissionPlan {
				nextMode = st.Preferences.DefaultPermissions
			}
			toastTitle = "Plan mode disabled"
			toastBody = fmt.Sprintf("Switched thread permissions back to %s.", nextMode)
		}
		cs.UserPickedPerm = true
		prevMode := cs.PermissionMode.Peek()
		cs.PermissionMode.Set(nextMode)
		if st != nil {
			if opts.ThreadID != "" {
				if th, ok := st.FindThread(opts.ThreadID); ok {
					th.PermissionMode = nextMode
					st.Touch(state.DomainThreads)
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
					if err != nil {
						takeBackMode(st, cs, tid, prevMode, modeCopy, err)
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
			expanded := formatSkillPrompt(sc.SkillName, sc.SkillText, sc.SkillContent, rest)
			if opts.OnSubmit != nil {
				opts.OnSubmit(protocol.ComposeMessageWithLinkedThreads(expanded, cs.LinkedThreads.Peek()))
				return true
			}
			cs.Draft.Set(expanded)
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
	hostID := ""
	if th, ok := st.FindThread(threadID); ok && th != nil {
		hostID = strings.TrimSpace(th.HostID)
	}
	isBoat := hostID != "" && st.BoatHostStatus(hostID).Label != ""
	needsWake := isBoat && st.BoatHostStatus(hostID).DeferReads
	epoch := st.HubEpoch()
	call := state.PinCall(st.Backend)
	var connected protocol.Host
	runBackendWithTimeout(st, st.MessageTimeout(threadID, 20*time.Second), func(ctx context.Context) error {
		if needsWake {
			if err := call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: hostID}, &connected); err != nil {
				return err
			}
		}
		if resolvedCP == "" {
			var cps protocol.GitCheckpointsResult
			err := call(ctx, protocol.MethodGitCheckpoints, protocol.IDParams{ID: threadID}, &cps)
			if err != nil && isBoat && !needsWake && strings.Contains(err.Error(), "Boat machine is asleep") {
				if err = call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: hostID}, &connected); err == nil {
					err = call(ctx, protocol.MethodGitCheckpoints, protocol.IDParams{ID: threadID}, &cps)
				}
			}
			if err != nil {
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
		return call(ctx, protocol.MethodThreadRollback, protocol.ThreadRollbackParams{
			ThreadID:     threadID,
			CheckpointID: resolvedCP,
		}, nil)
	}, func(err error) {
		if st.HubEpoch() != epoch {
			return
		}
		if connected.ID != "" {
			st.UpsertHost(connected)
		}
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
	if cs == nil || (st != nil && (st.IsCloudProviderHost(hostID) || st.BoatHostStatus(hostID).DeferReads)) {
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
		cs.BranchRev.Set(cs.BranchRev.Peek() + 1)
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
			st.Touch(state.DomainThreads)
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
	c := ui.Current()
	cs.initSignals()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}

	type footerSnapshot struct {
		th            *protocol.Thread
		wsLabel       string
		wsDisplay     string
		wsIcon        string
		hostID        string
		root          string
		branch        string
		branchDisplay string
		branchChoices []string
		additions     int
		deletions     int
		files         int
	}
	snapFn := func() footerSnapshot {
		if st != nil {
			st.Track(state.DomainData, state.DomainThreads)
		}
		cs.BranchRev.Get()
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
		var fetched protocol.GitBranchesResult
		hasFetched := false
		if key := branchCacheKey(hostID, root, threadID); key != "" && cs.BranchCache != nil {
			fetched, hasFetched = cs.BranchCache[key]
		}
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
			addBranch(branch)
			if len(branchChoices) == 0 {
				addBranch("main")
			}
		}

		additions, deletions, files := 0, 0, 0
		if diffStat != nil {
			additions = diffStat.Additions
			deletions = diffStat.Deletions
			files = diffStat.FilesChanged
		}
		return footerSnapshot{
			th:            th,
			wsLabel:       wsLabel,
			wsDisplay:     truncateLabel(wsLabel, 24),
			wsIcon:        wsIcon,
			hostID:        hostID,
			root:          root,
			branch:        branch,
			branchDisplay: truncateLabel(branch, 22),
			branchChoices: branchChoices,
			additions:     additions,
			deletions:     deletions,
			files:         files,
		}
	}

	// Trigger lazy git.branches hydration via c.Post on mount and via Watch on root/host changes.
	c.Post(func() {
		s := ui.Untrack(snapFn)
		ensureBranchesLoaded(st, cs, s.hostID, s.root, threadID)
	})
	type branchSyncKey struct {
		hostID   string
		root     string
		deferred bool
	}
	ui.Watch(func() branchSyncKey {
		s := snapFn()
		return branchSyncKey{hostID: s.hostID, root: s.root, deferred: st.BoatHostStatus(s.hostID).DeferReads}
	}, func(cur, _ branchSyncKey) {
		ensureBranchesLoaded(st, cs, cur.hostID, cur.root, threadID)
	})

	return ui.Row().Key("composer-footer-"+threadID).
		Style(style.Width(style.Fill), style.MinHeight(theme.SizeDefault.Height()), style.Padding(theme.Space8, theme.Space6, 0, theme.Space6), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(theme.Space8), style.NoShrink(true)).
		Children(func() {
			// Left: quiet ghost controls for host, workspace and branch.
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Overflow(style.Clip), style.Align(style.Center), style.Gap(theme.Space2)).Children(func() {
				ui.Show(func() bool {
					s := snapFn()
					return s.th != nil && st != nil && st.IsRemoteHost(s.th.HostID)
				}, func() {
					ui.DynamicOn(func() string {
						s := snapFn()
						if s.th == nil {
							return ""
						}
						return s.th.HostID
					}, func(hid string) {
						hostIcon := "laptopcomputer"
						if pid, ok := state.ParseCloudProviderHostID(hid); ok {
							hostIcon = state.SandboxProviderIcon(pid)
						} else if st != nil {
							if h, ok := st.HostByID(hid); ok && h.Kind == protocol.HostKindSandbox {
								if h.Sandbox != nil {
									hostIcon = state.SandboxProviderIcon(h.Sandbox.ProviderID)
								} else {
									hostIcon = "cloud"
								}
							}
						}
						hostNameFn := func() string {
							if st == nil {
								return hid
							}
							st.Track(state.DomainData)
							return st.HostDisplayName(hid)
						}
						envControl(
							"footer-host-"+threadID,
							hostIcon,
							func() string { return truncateLabel(hostNameFn(), 20) },
							func() string { return "Host: " + hostNameFn() },
							hostNameFn,
							false,
						)
						renderBoatStatus(st, hid)
					})
				})

				ui.DynamicOn(func() string { return snapFn().wsIcon }, func(wsIcon string) {
					wsBtn := envControl(
						"footer-ws-"+threadID,
						wsIcon,
						func() string { return snapFn().wsDisplay },
						func() string { return "Workspace " + snapFn().wsLabel },
						func() string { return "Workspace: " + snapFn().wsLabel },
						true,
					)
					wsBtn.PopoverMenuButton(func(m *ui.Menu) {
						s := ui.Untrack(snapFn)
						th := s.th
						if st != nil && len(st.Projects) > 0 {
							for _, pr := range st.Projects {
								proj := pr
								wts := st.WorktreesForProject(proj.ID)
								m.Submenu(proj.Name, func(sub *ui.Menu) {
									isNewWT := th != nil && th.ProjectID == proj.ID && th.WorktreeMode == "worktree"
									sub.Item("New worktree in " + proj.Name).
										Subtitle("Create an isolated git worktree").
										Radio(isNewWT).
										OnClick(func() {
											updateThreadWorkspace(st, cs, threadID, proj.ID, "worktree", "", proj.DefaultBranch)
										})
									isCheckout := th != nil && th.ProjectID == proj.ID && th.WorktreeMode == "checkout"
									sub.Item("Current checkout in " + proj.Name).
										Subtitle(proj.RootPath).
										Radio(isCheckout).
										OnClick(func() {
											updateThreadWorkspace(st, cs, threadID, proj.ID, "checkout", "", proj.DefaultBranch)
										})
									if len(wts) > 0 {
										sub.Separator()
										for _, wt := range wts {
											w := wt
											isCurWT := th != nil && th.WorktreePath != "" && th.WorktreePath == w.Path
											sub.Item(worktreeMenuLabel(w)).
												Subtitle(w.Path).
												Radio(isCurWT).
												OnClick(func() {
													updateThreadWorkspace(st, cs, threadID, proj.ID, "existing_worktree", w.Path, w.Branch)
												})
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
						m.Item(addFooterLabel).OnClick(func() {
							if st == nil {
								return
							}
							targetHostID := curHostID
							st.OpenAddProjectModal(targetHostID, "", func(proj protocol.Project) {
								if proj.ID == "" {
									return
								}
								updateThreadWorkspace(st, cs, threadID, proj.ID, "worktree", "", proj.DefaultBranch)
							})
						})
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
									sub.Item(name).Subtitle(subLabel).OnClick(func() {
										moveThreadToHost(st, threadID, dst.ID)
									})
								}
							})
						}
						if th == nil || th.Kind != protocol.ThreadKindCaptain {
							m.Separator()
							isScratch := th == nil || (th.ProjectID == "" && (th.WorktreeMode == "" || th.WorktreeMode == "scratch"))
							m.Item("Move to Scratch").Radio(isScratch).OnClick(func() {
								updateThreadWorkspace(st, cs, threadID, "", "scratch", "", "")
							})
						}
					}, ui.PopoverMenuButtonOptions{
						Placement: ui.Placement{Side: ui.SideTop, Align: style.Start},
					})
				})

				branchBtn := envControl(
					"footer-branch-"+threadID,
					"arrow.triangle.pull",
					func() string { return snapFn().branchDisplay },
					func() string { return "Branch " + snapFn().branch },
					func() string { return "Branch: " + snapFn().branch },
					true,
				)
				branchBtn.PopoverMenuButton(func(m *ui.Menu) {
					s := ui.Untrack(snapFn)
					for _, b := range s.branchChoices {
						br := b
						m.Item(br).Radio(br == s.branch).OnClick(func() {
							th := s.th
							if th == nil {
								return
							}
							prev := s.branch
							show := func(branch string) {
								st.UpdateThreadCopies(threadID, func(th *protocol.Thread) { th.Branch = branch })
								if cs != nil {
									if cur, ok := cs.BranchCache[branchCacheKey(s.hostID, s.root, threadID)]; ok {
										cur.Current = branch
										cs.BranchCache[branchCacheKey(s.hostID, s.root, threadID)] = cur
									}
									cs.BranchRev.Set(cs.BranchRev.Peek() + 1)
								}
								st.Touch(state.DomainThreads)
							}
							show(br)
							wp := th.WorktreePath
							if wp == "" {
								wp = s.root
							}
							runBackend(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodGitCheckout, protocol.GitCheckoutParams{
									WorktreePath: wp,
									ThreadID:     threadID,
									Branch:       br,
								}, nil)
							}, func(err error) {
								if err == nil {
									return
								}
								if cur, ok := st.FindThread(threadID); ok && cur.Branch == br {
									show(prev)
								}
								st.PushToast(state.ToastError, "Could not switch to "+br, err.Error())
							})
						})
					}
				}, ui.PopoverMenuButtonOptions{
					Placement: ui.Placement{Side: ui.SideTop, Align: style.Start},
				})
			})

			// Right: Bare clickable +N -M DiffStat chip opening Diffs pane
			diffChip := theme.ButtonFrame("footer-diffstat-"+threadID, theme.ButtonGhost, theme.SizeCompact, false).
				Style(style.Padding(0, theme.Space6)).
				Tooltip("Open Diffs pane (⌘D)").
				Label(func() string {
					s := snapFn()
					return fmt.Sprintf("Diff stat +%d -%d", s.additions, s.deletions)
				})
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
				theme.Icon("doc.on.doc", 12, ui.Untrack(pFn).TextMuted)
				theme.Tabular(theme.Small.Apply(ui.Text(func() string {
					return fmt.Sprintf("+%d", snapFn().additions)
				}))).Style(style.TextColor(func() style.Color { return pFn().DiffAdd }), style.SingleLine(true))
				theme.Tabular(theme.Small.Apply(ui.Text(func() string {
					return fmt.Sprintf("−%d", snapFn().deletions)
				}))).Style(style.TextColor(func() style.Color { return pFn().DiffDel }), style.SingleLine(true))
				ui.Show(func() bool { return snapFn().files > 0 }, func() {
					theme.Tabular(theme.Small.Apply(ui.Text(func() string {
						return fmt.Sprintf("%d files", snapFn().files)
					}))).Style(style.TextColor(func() style.Color { return pFn().TextMuted }), style.SingleLine(true))
				})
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

// applyChatQuotes drains the "Add to chat" quotes queued for threadID ("" for
// Home) into the composer: text quotes into the draft, browser annotations
// as attachments. It asks for the caret at the end and reports whether
// anything was added.
func applyChatQuotes(st *state.AppState, cs *composerState, threadID string) bool {
	quotes := st.TakeChatQuotes(threadID)
	if len(quotes) == 0 {
		return false
	}
	cs.initSignals()
	d, anns := quotesIntoDraft(cs.Draft.Peek(), quotes)
	attachAnnotations(st, cs, threadID, anns)
	cs.Draft.Set(d)
	cs.PendingCaretEnd = true
	return true
}

// captainAccessNote says what a Captain may do, which its composer doesn't show.
func captainAccessNote(mode protocol.PermissionMode) string {
	switch mode {
	case protocol.PermissionFullAccess:
		return "This Captain has full access."
	case protocol.PermissionAutoEdit:
		return "This Captain edits files by itself and asks before it runs commands."
	default:
		return "This Captain asks before it edits files or runs commands."
	}
}
