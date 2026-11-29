// Package thread implements Capy's Home (/new) hero composer, Thread Chat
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

	"github.com/egoist/mygo/ui"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

const maxAttachmentBytes = 16 << 20 // 16 MiB

// attachmentUploader is optionally implemented by state.Backend adapters that
// upload raw attachment bytes to capyd's /api/attachments endpoint.
type attachmentUploader interface {
	UploadAttachment(ctx context.Context, threadID, filename, mimeType string, data []byte) (protocol.Attachment, error)
}

type readerAttachmentUploader interface {
	UploadAttachment(ctx context.Context, threadID, filename, mimeType string, body io.Reader) (*protocol.Attachment, error)
}

// OnPickAttachmentFile is an optional native file-picker hook wired by the
// desktop host or tests. When set, clicking "Browse..." in the attachment bar
// invokes it and attaches the chosen file path.
var OnPickAttachmentFile func(cb func(path string))

// composerAttachment is a file or media item staged in the composer before sending.
type composerAttachment struct {
	ID       string
	Filename string
	Path     string
	MimeType string
	Size     int64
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
	Initialized     bool
	UserPickedModel bool
	Draft           string
	ProviderID      string
	ModelID         string
	Effort         protocol.ReasoningEffort
	PermissionMode protocol.PermissionMode
	Attachments    []composerAttachment
	EnvVars        []composerEnvDraft
	FolderID       string
	TagIDs         []string

	// HomeView-specific launch configuration
	ProjectID        string
	RunOn            string // "worktree" | "checkout" | "existing_worktree"
	WorktreePath     string
	Branch           string
	SkipProjectSetup bool
	NewProjectName   string
	NewProjectPath   string

	// Inline drawers / popovers
	ShowAttachBar       bool
	AttachPathText      string
	UploadingAttachment bool
	ShowEnvPanel        bool
	NewEnvKey           string
	NewEnvVal           string
	NewEnvSecret        bool
	ShowContextPop      bool
	ShowBranchMenu      bool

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

	// Non-transient MyGo handles
	InputHandle   ui.Handle
	AttachHandle  ui.Handle
	ContextHandle ui.Handle
}

type composerStateKey struct{}

// composerOptions configures how renderComposer behaves for HomeView vs ChatView.
type composerOptions struct {
	KeyPrefix   string
	ThreadID    string // empty for HomeView
	IsHome      bool
	IsRunning   bool
	SubmitLabel string
	Placeholder string
	OnSubmit    func(text string)
	OnStop      func()
	OnCompact   func()
	OnFork      func()
	OnRollback  func(checkpointID string)
}

type providerModelGroup struct {
	ProviderID    string
	ProviderName  string
	DefaultModel  string
	Available     bool
	Authenticated bool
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
	if st == nil {
		return
	}
	if st.Window() == nil {
		err := work(context.Background())
		if apply != nil {
			apply(err)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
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
	byProv := make(map[string]*providerModelGroup)
	order := make([]string, 0, 4)

	ensureGroup := func(id, name, defModel string, avail, auth bool) *providerModelGroup {
		if g, ok := byProv[id]; ok {
			if name != "" {
				g.ProviderName = name
			}
			if defModel != "" && g.DefaultModel == "" {
				g.DefaultModel = defModel
			}
			return g
		}
		if name == "" {
			switch id {
			case "claude":
				name = "Claude Code"
			case "codex":
				name = "Codex"
			default:
				name = strings.ToUpper(id[:min(1, len(id))]) + id[min(1, len(id)):]
			}
		}
		g := &providerModelGroup{
			ProviderID:    id,
			ProviderName:  name,
			DefaultModel:  defModel,
			Available:     avail,
			Authenticated: auth,
		}
		byProv[id] = g
		order = append(order, id)
		return g
	}

	if st != nil {
		for _, pr := range st.Providers {
			g := ensureGroup(pr.ID, pr.Name, pr.DefaultModel, pr.Available, pr.Authenticated)
			for _, m := range pr.Models {
				if m.ID != "" && m.Enabled {
					g.Models = append(g.Models, m)
				}
			}
		}
		for _, m := range st.Models {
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
			} else if len(st.Projects) > 0 {
				cs.ProjectID = st.Projects[0].ID
				if st.Projects[0].DefaultBranch != "" {
					cs.Branch = st.Projects[0].DefaultBranch
				}
			}
		}
	}

	if cs.UserPickedModel || st == nil {
		return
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

	groups := groupedProviders(st)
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
	// a stale/legacy model ID that does not exist in the live CLI catalog.
	hasAnyModels := slices.ContainsFunc(groups, func(g providerModelGroup) bool { return len(g.Models) > 0 })
	needsAutoPick := cs.ModelID == "" || (threadID == "" && hasAnyModels && !modelExistsInGroups(groups, cs.ProviderID, cs.ModelID))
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
}

func modelDisplayName(st *state.AppState, providerID, modelID string) string {
	trimmed := strings.TrimSpace(modelID)
	groups := groupedProviders(st)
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

func refreshComposerModels(st *state.AppState) {
	if st == nil || st.Backend == nil {
		return
	}
	st.ProvidersLoading = true
	var res protocol.ProviderListResult
	runBackend(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProviderProbe, protocol.ProviderProbeParams{}, &res); err == nil {
			return nil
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
		st.SetProviders(res.Providers)
		st.PushToast(state.ToastSuccess, "Models refreshed", fmt.Sprintf("Loaded %d live CLI models", len(st.Models)))
	})
}

func effortLabel(e protocol.ReasoningEffort) string {
	switch e {
	case protocol.EffortLow:
		return "Low"
	case protocol.EffortMedium:
		return "Medium"
	case protocol.EffortHigh:
		return "High"
	case protocol.EffortMax:
		return "Max"
	case protocol.EffortInstant:
		return "Instant"
	case protocol.EffortMinimal:
		return "Minimal"
	case protocol.EffortXHigh:
		return "X-High"
	default:
		return "Medium"
	}
}

// renderMessageQueue renders queued follow-up messages waiting while an agent run is active.
func renderMessageQueue(c *ui.Context, st *state.AppState, threadID string) ui.Element {
	if st == nil || threadID == "" {
		return ui.Element{}
	}
	queued := st.QueuedMessages[threadID]
	if len(queued) == 0 {
		return ui.Element{}
	}
	p := theme.Current(c)

	box := ui.Column(c.Key("msg-queue-"+threadID)).
		FillWidth().
		Padding(8, 10).
		Gap(6).
		Radius(theme.ControlRadius + 2).
		Background(p.Surface).
		Border(1, p.Border).
		Shrink(0)

	box.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				theme.Icon(c, "tray.full", 12, p.Accent)
				ui.Text(c, fmt.Sprintf("Queued follow-ups (%d)", len(queued))).
					FontSize(11.5).
					Bold().
					TextColor(p.TextSecondary).
					SingleLine()
			})
			ui.Text(c, "Runs next when current turn settles").
				FontSize(11).
				TextColor(p.TextMuted).
				SingleLine()
		})

		for i, item := range queued {
			qm := item
			idx := i
			ui.Row(c.Key("qrow-"+qm.ID)).
				FillWidth().
				Padding(6, 8).
				Radius(theme.ControlRadius).
				Background(p.Panel).
				Border(1, p.BorderSubtle).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Children(func() {
					ui.Row(c).Grow(1).AlignItems(ui.Center).Gap(6).Children(func() {
						theme.Badge(c, fmt.Sprintf("#%d", idx+1), p.TextMuted, p.Surface)
						ui.Text(c, strings.TrimSpace(qm.Text)).
							FontSize(12.5).
							TextColor(p.Text).
							SingleLine()
					})

					ui.Row(c).AlignItems(ui.Center).Gap(4).Shrink(0).Children(func() {
						sendNowBtn := ui.ButtonBase(c.Key("qsend-"+qm.ID)).
							Height(24).
							Padding(0, 8).
							Radius(5).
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
							theme.Icon(c, "bolt", 11, p.Accent)
							ui.Text(c, "Send now").FontSize(11.5).Bold().TextColor(p.Accent).SingleLine()
						})

						cancelBtn := ui.ButtonBase(c.Key("qcancel-"+qm.ID)).
							Height(24).
							Padding(0, 7).
							Radius(5).
							Background(p.Surface).
							Border(1, p.BorderSubtle).
							AlignItems(ui.Center).
							Label("Cancel queued message")
						if cancelBtn.Hovered() {
							cancelBtn.Background(p.DangerSoft)
						}
						cancelBtn.OnClick(func() {
							cancelQueuedMessage(st, threadID, qm.ID)
						})
						cancelBtn.Children(func() {
							ui.Text(c, "Cancel").FontSize(11.5).TextColor(p.TextMuted).SingleLine()
						})
					})
				})
		}
	})
	return box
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

// renderComposer builds Capy's rich composer card (shared by HomeView and ChatView).
func renderComposer(c *ui.Context, st *state.AppState, cs *composerState, opts composerOptions) ui.Element {
	p := theme.Current(c)
	resolveComposerDefaults(cs, st, opts.ThreadID)

	// Cmd+. stops an active run in a thread.
	if opts.IsRunning && opts.OnStop != nil {
		c.OnWindowShortcut(ui.Cmd, ui.KeyPeriod, opts.OnStop)
	}

	submitNow := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" && len(cs.Attachments) == 0 {
			return
		}
		if handled := tryExecuteSlashCommand(trimmed, st, cs, opts); handled {
			cs.Draft = ""
			return
		}
		if opts.OnSubmit != nil {
			opts.OnSubmit(trimmed)
		}
		cs.Draft = ""
		cs.Attachments = nil
	}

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

		// Main bordered composer surface
		card := ui.Column(c.Key(opts.KeyPrefix+"-composer-card")).
			FillWidth().
			Padding(10, 12, 8, 12).
			Gap(8).
			Radius(theme.PanelRadius + 2).
			Background(p.SurfaceElevated).
			Border(1, p.Border)

		if cs.InputHandle.Focused(c) {
			card.Border(1.5, p.Accent.Alpha(0.65))
		}

		card.Children(func() {
			// Staged attachments / metadata chip strip
			if len(cs.Attachments) > 0 || len(cs.EnvVars) > 0 || cs.FolderID != "" || len(cs.TagIDs) > 0 {
				ui.Row(c.Key(opts.KeyPrefix+"-chips")).
					FillWidth().
					Wrap().
					Gap(6).
					AlignItems(ui.Center).
					Children(func() {
						for i, att := range cs.Attachments {
							a := att
							idx := i
							ui.Row(c.Key(opts.KeyPrefix+"-att-"+a.ID)).
								AlignItems(ui.Center).
								Gap(5).
								Padding(3, 7).
								Radius(theme.PillRadius).
								Background(p.Surface).
								Border(1, p.BorderSubtle).
								Children(func() {
									theme.Icon(c, "doc.text", 11, p.Accent)
									ui.Text(c, a.Filename).FontSize(11.5).TextColor(p.Text).SingleLine()
									rm := ui.ButtonBase(c.Key(opts.KeyPrefix+"-rmatt-"+a.ID)).
										Size(16, 16).
										Center().
										Radius(8).
										Label("Remove " + a.Filename)
									if rm.Hovered() {
										rm.Background(p.SurfaceHover)
									}
									rm.OnClick(func() {
										if idx >= 0 && idx < len(cs.Attachments) {
											cs.Attachments = slices.Delete(cs.Attachments, idx, idx+1)
										}
									})
									rm.Children(func() {
										theme.Icon(c, "xmark", 9, p.TextMuted)
									})
								})
						}
						if len(cs.EnvVars) > 0 {
							theme.Pill(c, "bolt", fmt.Sprintf("%d env", len(cs.EnvVars)), p.Info, p.InfoSoft)
						}
						if cs.FolderID != "" && st != nil {
							for _, f := range st.Folders {
								if f.ID == cs.FolderID {
									theme.Pill(c, "folder", f.Name, p.TextSecondary, p.Surface)
									break
								}
							}
						}
						if len(cs.TagIDs) > 0 && st != nil {
							for _, tid := range cs.TagIDs {
								for _, tag := range st.Tags {
									if tag.ID == tid {
										theme.Pill(c, "pin", tag.Name, p.Accent, p.AccentSoft)
										break
									}
								}
							}
						}
					})
			}

			// Multiline TextArea (2..10 lines)
			placeholder := opts.Placeholder
			if placeholder == "" {
				if opts.IsRunning {
					placeholder = "Queue a follow-up message... (@ mention, / commands)"
				} else {
					placeholder = "Ask Capy to build, review, or debug... (@ mention, / commands)"
				}
			}

			ta := ui.TextArea(c.Key(opts.KeyPrefix+"-textarea"), &cs.Draft).
				Bind(&cs.InputHandle).
				FillWidth().
				Lines(2, 10).
				Placeholder(placeholder).
				Background(ui.Transparent).
				Border(0, ui.Transparent).
				Padding(2, 0).
				FontSize(13.5).
				Label(placeholder)

			cmdEnterMode := st != nil && st.Preferences.SubmitBehavior == "cmd_enter"
			ta.OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyEscape {
					if cs.ShowAttachBar || cs.ShowEnvPanel || cs.ShowContextPop {
						cs.ShowAttachBar = false
						cs.ShowEnvPanel = false
						cs.ShowContextPop = false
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
				if cmdEnterMode {
					if k.Mods&ui.Cmd != 0 {
						text := k.Text()
						k.SetText("")
						submitNow(text)
						return true
					}
					return false
				}
				// Default: Enter submits, Shift+Enter inserts a newline.
				if k.Mods == 0 {
					text := k.Text()
					if strings.TrimSpace(text) == "" && len(cs.Attachments) == 0 {
						return true
					}
					k.SetText("")
					submitNow(text)
					return true
				}
				return false
			})

			// Bottom composer toolbar: + menu | ModelPicker + Effort | ContextMeter | Send / Stop
			ui.Row(c.Key(opts.KeyPrefix+"-toolbar")).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Children(func() {
					// Left controls: +, ModelPicker, Effort
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						renderPlusMenuButton(c, st, cs, opts)
						renderModelPickerButton(c, st, cs, opts.KeyPrefix, opts.ThreadID)
						renderEffortPickerButton(c, st, cs, opts.KeyPrefix, opts.ThreadID)
					})

					// Right controls: ContextMeter (thread only), Queue / Stop / Send
					ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
						if !opts.IsHome && opts.ThreadID != "" {
							renderContextMeter(c, st, cs, opts.ThreadID, opts.OnCompact)
						}

						hasContent := strings.TrimSpace(cs.Draft) != "" || len(cs.Attachments) > 0
						if opts.IsRunning {
							if hasContent {
								qBtn := ui.ButtonBase(c.Key(opts.KeyPrefix+"-queue-btn")).
									Height(28).
									Padding(0, 10).
									Radius(theme.ControlRadius).
									Background(p.AccentSoft).
									AlignItems(ui.Center).
									Gap(5).
									Label("Queue message")
								if qBtn.Hovered() {
									qBtn.Background(p.Accent.Alpha(0.22))
								}
								qBtn.OnClick(func() {
									submitNow(cs.Draft)
								})
								qBtn.Children(func() {
									theme.Icon(c, "plus", 11, p.Accent)
									ui.Text(c, "Queue").FontSize(12).Bold().TextColor(p.Accent).SingleLine()
								})
							}
							stopBtn := ui.ButtonBase(c.Key(opts.KeyPrefix+"-stop-btn")).
								Height(28).
								Padding(0, 10).
								Radius(theme.ControlRadius).
								Background(p.DangerSoft).
								Border(1, p.Danger.Alpha(0.35)).
								AlignItems(ui.Center).
								Gap(5).
								Tooltip("Stop run (⌘.)").
								Label("Stop")
							if stopBtn.Hovered() {
								stopBtn.Background(p.Danger.Alpha(0.22))
							}
							stopBtn.OnClick(func() {
								if opts.OnStop != nil {
									opts.OnStop()
								}
							})
							stopBtn.Children(func() {
								ui.Box(c).Size(8, 8).Radius(2).Background(p.Danger)
								ui.Text(c, "Stop").FontSize(12).Bold().TextColor(p.Danger).SingleLine()
							})
						} else {
							submitLabel := opts.SubmitLabel
							if submitLabel == "" {
								submitLabel = "Send"
							}
							sendBtn := ui.PrimaryButton(c.Key(opts.KeyPrefix+"-send-btn"), submitLabel).
								Height(28).
								Padding(0, 12).
								Radius(theme.ControlRadius).
								FontSize(12.5).
								Disabled(!hasContent)
							sendBtn.OnClick(func() {
								submitNow(cs.Draft)
							})
						}
					})
				})
		})
	})

	return outer
}

func renderPlusMenuButton(c *ui.Context, st *state.AppState, cs *composerState, opts composerOptions) {
	p := theme.Current(c)
	plusBtn := theme.IconButton(c.Key(opts.KeyPrefix+"-plus-menu"), "plus", "Attach, environment, organize", cs.ShowAttachBar || cs.ShowEnvPanel)
	plusBtn.Border(1, p.BorderSubtle).Background(p.Surface)
	plusBtn.PopoverMenuButton(func(m *ui.Menu) {
		if m.Item("Attach file...").Chosen() {
			cs.ShowAttachBar = !cs.ShowAttachBar
			cs.ShowEnvPanel = false
		}
		if m.Item("Environment variables...").Chosen() {
			cs.ShowEnvPanel = !cs.ShowEnvPanel
			cs.ShowAttachBar = false
		}
		m.Separator()
		if st != nil && len(st.Folders) > 0 {
			m.Submenu("Folder", func(sub *ui.Menu) {
				if sub.Item("None").Checked(cs.FolderID == "").Chosen() {
					cs.FolderID = ""
				}
				for _, f := range st.Folders {
					folder := f
					if sub.Item(folder.Name).Checked(cs.FolderID == folder.ID).Chosen() {
						cs.FolderID = folder.ID
					}
				}
			})
		}
		if st != nil && len(st.Tags) > 0 {
			m.Submenu("Tags", func(sub *ui.Menu) {
				for _, t := range st.Tags {
					tag := t
					has := slices.Contains(cs.TagIDs, tag.ID)
					if sub.Item(tag.Name).Checked(has).Chosen() {
						if has {
							cs.TagIDs = slices.DeleteFunc(cs.TagIDs, func(id string) bool { return id == tag.ID })
						} else {
							cs.TagIDs = append(cs.TagIDs, tag.ID)
						}
					}
				}
			})
		}
		if !opts.IsHome && opts.ThreadID != "" && st != nil {
			m.Separator()
			if m.Item("Open Side Thread").Chosen() {
				st.OpenPaneTab(opts.ThreadID, "", state.PaneTab{
					Kind:     state.PaneSideThread,
					Title:    "Side thread",
					Closable: true,
				})
			}
		}
	}, ui.PopoverMenuButtonOptions{
		At:   ui.AnchorTopStart,
		Self: ui.AnchorBottomStart,
	})
}

func renderModelPickerButton(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	p := theme.Current(c)
	groups := groupedProviders(st)
	label := modelDisplayName(st, cs.ProviderID, cs.ModelID)

	btn := ui.ButtonBase(c.Key(keyPrefix+"-model-picker")).
		Height(26).
		Padding(0, 8).
		Radius(theme.ControlRadius).
		Background(p.Surface).
		Border(1, p.BorderSubtle).
		AlignItems(ui.Center).
		Gap(5).
		Tooltip("Select provider & model (Claude Code / Codex)").
		Label("Model: " + label)
	if btn.Hovered() {
		btn.Background(p.SurfaceHover)
	}
	btn.Children(func() {
		theme.Icon(c, "sparkles", 11.5, p.Accent)
		ui.Text(c, label).FontSize(12).TextColor(p.Text).SingleLine()
		theme.Icon(c, "chevron.down", 10, p.TextMuted)
	})

	persistSelection := func(provID, modID string) {
		cs.UserPickedModel = true
		cs.ProviderID = provID
		cs.ModelID = modID
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok {
				th.ProviderID = provID
				th.ModelID = modID
			}
			pid, mid := provID, modID
			runBackend(st, func(ctx context.Context) error {
				_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
					ID:         threadID,
					ProviderID: &pid,
					ModelID:    &mid,
				})
				return err
			}, nil)
		}
	}

	btn.PopoverMenuButton(func(m *ui.Menu) {
		for idx, grp := range groups {
			g := grp
			if idx > 0 {
				m.Separator()
			}
			statusHint := "Ready"
			if !g.Available {
				statusHint = "Unavailable"
			} else if !g.Authenticated {
				statusHint = "Sign in required"
			}
			m.Item(g.ProviderName).Trailing(statusHint).Disabled(true)
			if len(g.Models) == 0 {
				if g.Available && g.Authenticated {
					selected := cs.ProviderID == g.ProviderID && cs.ModelID == ""
					if m.Item(g.ProviderName + " Default").
						Subtitle("Use " + g.ProviderName + "'s default model").
						Radio(selected).
						Chosen() {
						persistSelection(g.ProviderID, "")
					}
				} else {
					m.Item("No models available").Disabled(true)
				}
				continue
			}
			for _, model := range g.Models {
				mod := model
				name := mod.Name
				if name == "" {
					name = mod.ID
				}
				selected := cs.ModelID == mod.ID && (cs.ProviderID == "" || cs.ProviderID == g.ProviderID)
				it := m.Item(name).Radio(selected)
				if isDefaultProviderModel(g, mod) {
					it.Subtitle("Default")
				}
				if mod.ContextWindow > 0 {
					it.Trailing(formatCompactTokens(mod.ContextWindow))
				}
				if it.Chosen() {
					persistSelection(g.ProviderID, mod.ID)
				}
			}
		}
		if len(groups) == 0 {
			if st != nil && st.ProvidersLoading {
				m.Item("Loading CLI models…").Disabled(true)
			} else {
				m.Item("No CLI models found").Disabled(true)
			}
		}
		m.Separator()
		if m.Item("Refresh models").Subtitle("Re-probe installed Claude & Codex CLIs").Chosen() {
			refreshComposerModels(st)
		}
	}, ui.PopoverMenuButtonOptions{
		At:   ui.AnchorTopStart,
		Self: ui.AnchorBottomStart,
	})
}

func renderEffortPickerButton(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	p := theme.Current(c)
	lbl := effortLabel(cs.Effort)

	btn := ui.ButtonBase(c.Key(keyPrefix+"-effort-picker")).
		Height(26).
		Padding(0, 8).
		Radius(theme.ControlRadius).
		Background(p.Surface).
		Border(1, p.BorderSubtle).
		AlignItems(ui.Center).
		Gap(4).
		Tooltip("Reasoning effort").
		Label("Effort: " + lbl)
	if btn.Hovered() {
		btn.Background(p.SurfaceHover)
	}
	btn.Children(func() {
		theme.Icon(c, "bolt", 11, p.TextMuted)
		ui.Text(c, lbl).FontSize(11.5).TextColor(p.TextSecondary).SingleLine()
		theme.Icon(c, "chevron.down", 9.5, p.TextMuted)
	})

	efforts := []struct {
		val  protocol.ReasoningEffort
		name string
		sub  string
	}{
		{protocol.EffortLow, "Low", "Fastest, concise reasoning"},
		{protocol.EffortMedium, "Medium", "Balanced speed and depth"},
		{protocol.EffortHigh, "High", "Thorough multi-step analysis"},
		{protocol.EffortMax, "Max", "Deepest reasoning budget"},
	}

	btn.PopoverMenuButton(func(m *ui.Menu) {
		for _, ef := range efforts {
			e := ef
			if m.Item(e.name).Subtitle(e.sub).Radio(cs.Effort == e.val).Chosen() {
				cs.Effort = e.val
				if st != nil && threadID != "" {
					if th, ok := st.FindThread(threadID); ok {
						th.Effort = e.val
					}
					ev := e.val
					runBackend(st, func(ctx context.Context) error {
						_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
							ID:     threadID,
							Effort: &ev,
						})
						return err
					}, nil)
				}
			}
		}
	}, ui.PopoverMenuButtonOptions{
		At:   ui.AnchorTopStart,
		Self: ui.AnchorBottomStart,
	})
}

// renderContextMeter renders the token-usage pill and breakdown popover with Compact button.
func renderContextMeter(c *ui.Context, st *state.AppState, cs *composerState, threadID string, onCompact func()) {
	p := theme.Current(c)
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

	pct := usage.PercentUsed
	if pct <= 0 && usage.LimitTokens > 0 {
		pct = float64(usage.UsedTokens) / float64(usage.LimitTokens) * 100
	}
	fg, bg := p.TextMuted, p.Surface
	if pct >= 85 {
		fg, bg = p.Danger, p.DangerSoft
	} else if pct >= 65 {
		fg, bg = p.Warning, p.WarningSoft
	}

	label := fmt.Sprintf("%s / %s (%.0f%%)", formatCompactTokens(usage.UsedTokens), formatCompactTokens(usage.LimitTokens), pct)

	anchor := ui.ButtonBase(c.Key("ctx-meter-"+threadID)).
		Bind(&cs.ContextHandle).
		Height(26).
		Padding(0, 8).
		Radius(theme.PillRadius).
		Background(bg).
		Border(1, fg.Alpha(0.22)).
		AlignItems(ui.Center).
		Gap(5).
		Tooltip("Context window usage").
		Label("Context " + label)
	if anchor.Hovered() {
		anchor.Background(p.SurfaceHover)
	}
	anchor.OnClick(func() {
		cs.ShowContextPop = !cs.ShowContextPop
	})
	anchor.Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(fg)
		ui.Text(c, fmt.Sprintf("%.0f%%", pct)).
			FontSize(11).
			Bold().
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

			// Progress track
			barPct := float32(pct)
			if barPct > 100 {
				barPct = 100
			}
			if barPct < 2 && usage.UsedTokens > 0 {
				barPct = 2
			}
			ui.Row(c).FillWidth().Height(6).Radius(3).Background(p.Surface).Clip().Children(func() {
				ui.Box(c).Width(236 * barPct / 100).FillHeight().Background(fg)
			})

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
	if st != nil && cs != nil && cs.ProjectID != "" {
		for _, pr := range st.Projects {
			if pr.ID == cs.ProjectID && strings.TrimSpace(pr.RootPath) != "" {
				return strings.TrimSpace(pr.RootPath)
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

func attachLocalFile(st *state.AppState, cs *composerState, threadID, rawPath string) {
	if cs == nil {
		return
	}
	fullPath, filename, mimeType, data, err := readAttachmentFile(st, cs, threadID, rawPath)
	if err != nil {
		if st != nil {
			st.PushToast(state.ToastError, "Attachment read failed", err.Error())
		}
		return
	}

	var backend state.Backend
	if st != nil {
		backend = st.Backend
	}

	if uploader, ok := backend.(attachmentUploader); ok {
		cs.UploadingAttachment = true
		var uploaded protocol.Attachment
		runBackend(st, func(ctx context.Context) error {
			att, uerr := uploader.UploadAttachment(ctx, threadID, filename, mimeType, data)
			if uerr != nil {
				return uerr
			}
			uploaded = att
			return nil
		}, func(uerr error) {
			cs.UploadingAttachment = false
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
			})
			cs.AttachPathText = ""
			cs.ShowAttachBar = false
		})
		return
	}

	if uploader, ok := backend.(readerAttachmentUploader); ok {
		cs.UploadingAttachment = true
		var uploaded *protocol.Attachment
		runBackend(st, func(ctx context.Context) error {
			att, uerr := uploader.UploadAttachment(ctx, threadID, filename, mimeType, bytes.NewReader(data))
			if uerr != nil {
				return uerr
			}
			uploaded = att
			return nil
		}, func(uerr error) {
			cs.UploadingAttachment = false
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
	})
	cs.AttachPathText = ""
	cs.ShowAttachBar = false
}

func renderAttachBar(c *ui.Context, st *state.AppState, cs *composerState, opts composerOptions) {
	p := theme.Current(c)
	keyPrefix := opts.KeyPrefix
	submitAttach := func() {
		attachLocalFile(st, cs, opts.ThreadID, cs.AttachPathText)
	}
	ui.Row(c.Key(keyPrefix+"-attach-bar")).
		FillWidth().
		Padding(6, 10).
		Radius(theme.ControlRadius).
		Background(p.Surface).
		Border(1, p.Border).
		AlignItems(ui.Center).
		Gap(8).
		Children(func() {
			theme.Icon(c, "doc.text", 13, p.Accent)
			inp := ui.TextInput(c.Key(keyPrefix+"-attach-input"), &cs.AttachPathText).
				Bind(&cs.AttachHandle).
				Grow(1).
				Placeholder("Enter file path to attach (e.g. internal/app/main.go)").
				FontSize(12)
			inp.OnSubmit(submitAttach)

			if OnPickAttachmentFile != nil {
				browseBtn := ui.Button(c.Key(keyPrefix+"-attach-browse"), "Browse...").
					Height(26).
					FontSize(12).
					Disabled(cs.UploadingAttachment)
				browseBtn.OnClick(func() {
					picker := OnPickAttachmentFile
					if picker == nil {
						return
					}
					picker(func(chosen string) {
						if strings.TrimSpace(chosen) == "" {
							return
						}
						if st != nil {
							st.Dispatch(func() {
								attachLocalFile(st, cs, opts.ThreadID, chosen)
							})
						} else {
							attachLocalFile(nil, cs, opts.ThreadID, chosen)
						}
					})
				})
			}

			addLbl := "Attach"
			if cs.UploadingAttachment {
				addLbl = "Uploading..."
			}
			addBtn := ui.Button(c.Key(keyPrefix+"-attach-add"), addLbl).
				Height(26).
				FontSize(12).
				Disabled(cs.UploadingAttachment)
			addBtn.OnClick(submitAttach)
			theme.IconButton(c.Key(keyPrefix+"-attach-close"), "xmark", "Close", false).
				OnClick(func() { cs.ShowAttachBar = false })
		})
}

func renderEnvDraftPanel(c *ui.Context, st *state.AppState, cs *composerState, keyPrefix, threadID string) {
	p := theme.Current(c)
	ui.Column(c.Key(keyPrefix+"-env-panel")).
		FillWidth().
		Padding(8, 10).
		Gap(6).
		Radius(theme.ControlRadius).
		Background(p.Surface).
		Border(1, p.Border).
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
	ui.Column(c.Key(keyPrefix+"-mention-pop")).
		FillWidth().
		Padding(6).
		Gap(2).
		Radius(theme.ControlRadius + 2).
		Background(p.SurfaceElevated).
		Border(1, p.Border).
		Children(func() {
			ui.Row(c).Padding(2, 6, 4, 6).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Text(c, "Mention file or symbol").FontSize(11).Bold().TextColor(p.TextMuted)
				ui.Text(c, "@"+query).Font("monospace").FontSize(11).TextColor(p.Accent)
			})
			for i, item := range items {
				cand := item
				row := ui.ButtonBase(c.Key(fmt.Sprintf("%s-ment-%d", keyPrefix, i))).
					FillWidth().
					Padding(5, 8).
					Radius(5).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(8).
					Label("Mention " + cand.Label)
				if row.Hovered() {
					row.Background(p.SurfaceHover)
				}
				row.OnClick(func() {
					replaceTrailingToken(&cs.Draft, "@"+cand.Value+" ")
					cs.InputHandle.Focus(c)
				})
				row.Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).Children(func() {
						theme.Icon(c, cand.Icon, 12, p.Accent)
						ui.Text(c, cand.Label).FontSize(12.5).TextColor(p.Text).SingleLine()
					})
					theme.Badge(c, cand.Kind, p.TextMuted, p.Surface)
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
	ui.Column(c.Key(opts.KeyPrefix+"-slash-pop")).
		FillWidth().
		Padding(6).
		Gap(2).
		Radius(theme.ControlRadius + 2).
		Background(p.SurfaceElevated).
		Border(1, p.Border).
		Children(func() {
			ui.Text(c, "Slash commands").FontSize(11).Bold().TextColor(p.TextMuted).Padding(2, 6, 4, 6)
			for _, cmd := range matches {
				sc := cmd
				row := ui.ButtonBase(c.Key(opts.KeyPrefix+"-slash-"+sc.Command)).
					FillWidth().
					Padding(5, 8).
					Radius(5).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(8).
					Label(sc.Command + " " + sc.Label)
				if row.Hovered() {
					row.Background(p.SurfaceHover)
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
					if tryExecuteSlashCommand(sc.Command, st, cs, opts) {
						cs.Draft = ""
					}
				})
				row.Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(7).Grow(1).Children(func() {
						theme.Icon(c, sc.Icon, 12, p.Accent)
						ui.Text(c, sc.Command).Font("monospace").FontSize(12).Bold().TextColor(p.Text).SingleLine()
						ui.Text(c, sc.Description).FontSize(11.5).TextColor(p.TextMuted).SingleLine()
					})
					if sc.IsSkill {
						theme.Badge(c, "skill", p.Accent, p.AccentSoft)
					}
				})
			}
		})
}

func tryExecuteSlashCommand(trimmed string, st *state.AppState, cs *composerState, opts composerOptions) bool {
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))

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
	default:
		// Check discovered enabled skills matching /<skill.Name>.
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

func ensureBranchesLoaded(st *state.AppState, cs *composerState, root, threadID string) (protocol.GitBranchesResult, bool) {
	if cs == nil {
		return protocol.GitBranchesResult{}, false
	}
	key := strings.TrimSpace(root)
	if key == "" && threadID != "" {
		key = "thread:" + threadID
	}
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

// renderComposerFooter renders the compact workspace/worktree, branch switcher,
// and clickable +N -M DiffStat strip beneath the Thread Chat composer.
func renderComposerFooter(c *ui.Context, st *state.AppState, cs *composerState, threadID string) ui.Element {
	p := theme.Current(c)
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
		case "worktree":
			wsLabel = "Worktree"
		case "checkout":
			wsLabel = "Checkout"
		case "scratch":
			wsLabel = "Scratch"
		default:
			wsLabel = "Local"
		}
		if th.WorktreePath != "" {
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
	fetched, hasFetched := ensureBranchesLoaded(st, cs, root, threadID)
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

	return ui.Row(c.Key("composer-footer-"+threadID)).
		FillWidth().
		MinHeight(30).
		Padding(2, 4, 0, 4).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Shrink(0).
		Children(func() {
			// Left: Workspace/Worktree badge + Branch switcher
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(5).Children(func() {
					theme.Icon(c, wsIcon, 11.5, p.TextMuted)
					ui.Text(c, wsLabel).FontSize(11.5).TextColor(p.TextMuted).SingleLine()
				})

				branchBtn := ui.ButtonBase(c.Key("footer-branch-"+threadID)).
					Height(22).
					Padding(0, 7).
					Radius(5).
					AlignItems(ui.Center).
					Gap(4).
					Tooltip("Switch git branch").
					Label("Branch " + branch)
				if branchBtn.Hovered() {
					branchBtn.Background(p.SurfaceHover)
				}
				branchBtn.Children(func() {
					theme.Icon(c, "arrow.triangle.pull", 11, p.TextMuted)
					ui.Text(c, branch).Font("monospace").FontSize(11).TextColor(p.TextSecondary).SingleLine()
					theme.Icon(c, "chevron.down", 9, p.TextMuted)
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

			// Right: Clickable +N -M DiffStat chip opening Diffs pane
			additions, deletions, files := 0, 0, 0
			if diffStat != nil {
				additions = diffStat.Additions
				deletions = diffStat.Deletions
				files = diffStat.FilesChanged
			}
			diffChip := ui.ButtonBase(c.Key("footer-diffstat-"+threadID)).
				Height(22).
				Padding(0, 8).
				Radius(theme.PillRadius).
				Background(p.Surface).
				Border(1, p.BorderSubtle).
				AlignItems(ui.Center).
				Gap(5).
				Tooltip("Open Diffs pane (⌘D)").
				Label(fmt.Sprintf("Diff stat +%d -%d", additions, deletions))
			if diffChip.Hovered() {
				diffChip.Background(p.SurfaceHover).Border(1, p.Border)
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
				theme.Icon(c, "doc.on.doc", 11, p.TextMuted)
				ui.Text(c, fmt.Sprintf("+%d", additions)).
					Font("monospace").
					FontSize(11).
					Bold().
					TextColor(p.DiffAdd).
					SingleLine()
				ui.Text(c, fmt.Sprintf("-%d", deletions)).
					Font("monospace").
					FontSize(11).
					Bold().
					TextColor(p.DiffDel).
					SingleLine()
				if files > 0 {
					ui.Text(c, fmt.Sprintf("(%d)", files)).
						FontSize(10.5).
						TextColor(p.TextMuted).
						SingleLine()
				}
			})
		})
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
