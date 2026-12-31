package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"glitched-nova/internal/protocol"

	"github.com/google/uuid"
)

// ImporterOptions configures local Claude Code and Codex session discovery.
type ImporterOptions struct {
	ClaudeRoot  string          // defaults to ~/.claude/projects
	CodexRoot   string          // defaults to ~/.codex/sessions
	Sources     []string        // optional filter: ["claude", "codex"]; empty scans all
	ImportedIDs map[string]bool // candidate IDs or source paths already imported
	Limit       int             // optional max candidates returned
}

// ImportedSession holds a fully normalized local CLI session ready to persist
// into Nova's local SQLite store.
type ImportedSession struct {
	Candidate         protocol.ImportCandidate `json:"candidate"`
	ProviderSessionID string                   `json:"providerSessionId"`
	Thread            protocol.Thread          `json:"thread"`
	Messages          []protocol.Message       `json:"messages"`
	TurnItems         []protocol.TurnItem      `json:"turnItems"`
}

// Importer discovers and parses local Claude Code (~/.claude/projects) and
// Codex (~/.codex/sessions) JSONL transcripts.
type Importer struct{}

// NewImporter returns a new local session Importer.
func NewImporter() *Importer {
	return &Importer{}
}

// DiscoverSessions is a package-level helper calling Importer.Discover.
func DiscoverSessions(ctx context.Context, opts ImporterOptions) ([]protocol.ImportCandidate, error) {
	return NewImporter().Discover(ctx, opts)
}

// ParseSession is a package-level helper calling Importer.ParseSession.
func ParseSession(ctx context.Context, candidate protocol.ImportCandidate) (*ImportedSession, error) {
	return NewImporter().ParseSession(ctx, candidate)
}

// Discover scans local Claude Code and Codex session JSONL roots and returns
// import candidates sorted newest-first.
func (imp *Importer) Discover(ctx context.Context, opts ImporterOptions) ([]protocol.ImportCandidate, error) {
	wantClaude, wantCodex := selectImportSources(opts.Sources)

	homeDir, _ := os.UserHomeDir()
	claudeRoot := strings.TrimSpace(opts.ClaudeRoot)
	if claudeRoot == "" && homeDir != "" {
		claudeRoot = filepath.Join(homeDir, ".claude", "projects")
	}
	codexRoot := strings.TrimSpace(opts.CodexRoot)
	if codexRoot == "" && homeDir != "" {
		codexRoot = filepath.Join(homeDir, ".codex", "sessions")
	}

	var candidates []protocol.ImportCandidate

	if wantClaude && claudeRoot != "" {
		found, err := imp.discoverRoot(ctx, ClaudeDriverID, claudeRoot, opts.ImportedIDs)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, found...)
	}

	if wantCodex && codexRoot != "" {
		found, err := imp.discoverRoot(ctx, CodexDriverID, codexRoot, opts.ImportedIDs)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, found...)
	}

	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].UpdatedAt.Equal(candidates[j].UpdatedAt) {
			return candidates[i].UpdatedAt.After(candidates[j].UpdatedAt)
		}
		return candidates[i].ID < candidates[j].ID
	})

	if opts.Limit > 0 && len(candidates) > opts.Limit {
		candidates = candidates[:opts.Limit]
	}
	return candidates, nil
}

func (imp *Importer) discoverRoot(ctx context.Context, source, root string, importedIDs map[string]bool) ([]protocol.ImportCandidate, error) {
	info, err := os.Stat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat %s root %s: %w", source, root, err)
	}
	if !info.IsDir() {
		return nil, nil
	}

	var out []protocol.ImportCandidate
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".jsonl") {
			return nil
		}
		fi, err := d.Info()
		if err != nil || fi.Size() == 0 {
			return nil
		}

		cand, ok, err := imp.inspectFile(ctx, source, path, fi.ModTime().UTC())
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		if importedIDs != nil {
			if importedIDs[cand.ID] || importedIDs[cand.SourcePath] {
				cand.AlreadyImport = true
			}
		}
		out = append(out, cand)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (imp *Importer) inspectFile(ctx context.Context, source, path string, modTime time.Time) (protocol.ImportCandidate, bool, error) {
	parsed, err := imp.parseFile(ctx, source, path, modTime)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return protocol.ImportCandidate{}, false, err
		}
		return protocol.ImportCandidate{}, false, nil
	}
	if parsed == nil || len(parsed.Messages) == 0 {
		return protocol.ImportCandidate{}, false, nil
	}
	return parsed.Candidate, true, nil
}

// ParseSession parses a discovered Claude Code or Codex JSONL session file into
// a normalized Thread, Messages, and TurnItems ready for local SQLite persistence.
func (imp *Importer) ParseSession(ctx context.Context, candidate protocol.ImportCandidate) (*ImportedSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	source := strings.ToLower(strings.TrimSpace(candidate.Source))
	if source == "" {
		if strings.HasPrefix(candidate.ID, "claude:") {
			source = ClaudeDriverID
		} else if strings.HasPrefix(candidate.ID, "codex:") {
			source = CodexDriverID
		}
	}
	if source != ClaudeDriverID && source != CodexDriverID {
		return nil, fmt.Errorf("unsupported import source %q", candidate.Source)
	}
	fi, err := os.Stat(candidate.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("stat session %s: %w", candidate.SourcePath, err)
	}
	modTime := fi.ModTime().UTC()
	if !candidate.UpdatedAt.IsZero() {
		modTime = candidate.UpdatedAt.UTC()
	}

	parsed, err := imp.parseFile(ctx, source, candidate.SourcePath, modTime)
	if err != nil {
		return nil, err
	}
	if candidate.ID != "" {
		parsed.Candidate.ID = candidate.ID
	}
	parsed.Candidate.AlreadyImport = candidate.AlreadyImport
	return parsed, nil
}

func (imp *Importer) parseFile(ctx context.Context, source, path string, fallbackTime time.Time) (*ImportedSession, error) {
	switch source {
	case ClaudeDriverID:
		return parseClaudeSessionFile(ctx, path, fallbackTime)
	case CodexDriverID:
		return parseCodexSessionFile(ctx, path, fallbackTime)
	default:
		return nil, fmt.Errorf("unsupported source %q", source)
	}
}

func selectImportSources(sources []string) (claude, codex bool) {
	if len(sources) == 0 {
		return true, true
	}
	for _, s := range sources {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case ClaudeDriverID:
			claude = true
		case CodexDriverID:
			codex = true
		}
	}
	return claude, codex
}

// --- Claude Code JSONL Parser ---

func parseClaudeSessionFile(ctx context.Context, path string, fallbackTime time.Time) (*ImportedSession, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	threadID := "thr_" + uuid.NewString()
	runID := "run_" + uuid.NewString()

	var (
		sessionID string
		cwd       string
		branch    string
		modelID   string
		title     string
		firstUser string
		firstTime time.Time
		lastTime  time.Time
		messages  []protocol.Message
		turnItems []protocol.TurnItem
		itemByID  = make(map[string]int)
		nonSide   int
	)

	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var rec struct {
				Type        string          `json:"type"`
				UUID        string          `json:"uuid"`
				SessionID   string          `json:"sessionId"`
				Cwd         string          `json:"cwd"`
				GitBranch   string          `json:"gitBranch"`
				Timestamp   string          `json:"timestamp"`
				Summary     string          `json:"summary"`
				IsSidechain bool            `json:"isSidechain"`
				IsMeta      bool            `json:"isMeta"`
				Message     json.RawMessage `json:"message"`
			}
			// A sidechain is what a subagent was told and said, not this session.
			if json.Unmarshal(trimmed, &rec) == nil && !rec.IsSidechain {
				if rec.SessionID != "" && sessionID == "" {
					sessionID = rec.SessionID
				}
				if rec.Cwd != "" && cwd == "" {
					cwd = rec.Cwd
				}
				if rec.GitBranch != "" && branch == "" {
					branch = rec.GitBranch
				}
				ts := parseFlexibleTimestamp(rec.Timestamp, fallbackTime)
				if !ts.IsZero() {
					if firstTime.IsZero() || ts.Before(firstTime) {
						firstTime = ts
					}
					if ts.After(lastTime) {
						lastTime = ts
					}
				}

				switch rec.Type {
				case "summary":
					if strings.TrimSpace(rec.Summary) != "" && title == "" {
						title = cleanTitle(rec.Summary)
					}
				case "user":
					nonSide++
					text, toolResults := parseClaudeUserMessage(rec.Message)
					for _, tr := range toolResults {
						if idx, ok := itemByID[tr.ToolUseID]; ok {
							turnItems[idx].OutputPreview = truncatePreview(tr.Output, 500)
							turnItems[idx].UpdatedAt = ts
							if tr.IsError {
								turnItems[idx].Phase = protocol.TurnPhaseFailed
								turnItems[idx].Error = truncatePreview(tr.Output, 500)
							} else {
								turnItems[idx].Phase = protocol.TurnPhaseDone
							}
						}
					}
					// A meta text is Claude Code's own, in the user's name.
					if strings.TrimSpace(text) != "" && !rec.IsMeta {
						if firstUser == "" {
							firstUser = text
						}
						msgID := rec.UUID
						if msgID == "" {
							msgID = "msg_" + uuid.NewString()
						}
						messages = append(messages, protocol.Message{
							ID:        msgID,
							ThreadID:  threadID,
							RunID:     runID,
							Role:      protocol.RoleUser,
							Status:    "complete",
							Text:      text,
							CreatedAt: ts,
							UpdatedAt: ts,
						})
					}
				case "assistant":
					nonSide++
					text, reasoning, msgModel, usage, tools := parseClaudeAssistantMessage(rec.Message)
					if msgModel != "" {
						modelID = msgModel
					}
					msgID := rec.UUID
					if msgID == "" {
						msgID = "msg_" + uuid.NewString()
					}
					for _, tu := range tools {
						itemID := tu.ID
						if itemID == "" {
							itemID = "item_" + uuid.NewString()
						}
						item := protocol.TurnItem{
							ID:           itemID,
							ThreadID:     threadID,
							RunID:        runID,
							MessageID:    msgID,
							Ordinal:      len(turnItems),
							Kind:         classifyToolKind(tu.Name),
							Phase:        protocol.TurnPhaseDone,
							ToolCallID:   itemID,
							ToolName:     tu.Name,
							Title:        tu.Name,
							InputSummary: tu.InputSummary,
							TouchedPaths: tu.TouchedPaths,
							CreatedAt:    ts,
							UpdatedAt:    ts,
						}
						itemByID[itemID] = len(turnItems)
						turnItems = append(turnItems, item)
					}
					if strings.TrimSpace(text) != "" || strings.TrimSpace(reasoning) != "" {
						messages = append(messages, protocol.Message{
							ID:        msgID,
							ThreadID:  threadID,
							RunID:     runID,
							Role:      protocol.RoleAssistant,
							Status:    "complete",
							Text:      text,
							Reasoning: reasoning,
							ModelID:   msgModel,
							Usage:     usage,
							CreatedAt: ts,
							UpdatedAt: ts,
						})
					}
				}
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}

	if len(messages) == 0 || (nonSide == 0 && len(messages) > 0 && strings.HasPrefix(filepath.Base(path), "agent-")) {
		return nil, nil
	}

	if sessionID == "" {
		sessionID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if cwd == "" {
		cwd = decodeClaudeProjectDir(filepath.Base(filepath.Dir(path)))
	}
	if title == "" {
		title = cleanTitle(firstUser)
	}
	if title == "" {
		title = sessionID
	}
	if firstTime.IsZero() {
		firstTime = fallbackTime
	}
	if lastTime.IsZero() {
		lastTime = fallbackTime
	}

	lastMsgAt := lastTime
	cand := protocol.ImportCandidate{
		ID:           ClaudeDriverID + ":" + sessionID,
		Source:       ClaudeDriverID,
		SourcePath:   path,
		Title:        title,
		ProjectPath:  cwd,
		MessageCount: len(messages),
		UpdatedAt:    lastTime,
	}
	thread := protocol.Thread{
		ID:            threadID,
		Kind:          protocol.ThreadKindThread,
		Title:         title,
		Status:        protocol.ThreadStatusIdle,
		ProviderID:    ClaudeDriverID,
		ModelID:       modelID,
		WorktreePath:  cwd,
		Branch:        branch,
		LastMessageAt: &lastMsgAt,
		CreatedAt:     firstTime,
		UpdatedAt:     lastTime,
	}

	return &ImportedSession{
		Candidate:         cand,
		ProviderSessionID: sessionID,
		Thread:            thread,
		Messages:          messages,
		TurnItems:         turnItems,
	}, nil
}

type parsedToolResult struct {
	ToolUseID string
	Output    string
	IsError   bool
}

type parsedToolUse struct {
	ID           string
	Name         string
	InputSummary string
	TouchedPaths []string
}

func parseClaudeUserMessage(raw json.RawMessage) (string, []parsedToolResult) {
	if len(raw) == 0 {
		return "", nil
	}
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return "", nil
	}
	var plain string
	if err := json.Unmarshal(msg.Content, &plain); err == nil {
		return plain, nil
	}

	var blocks []struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		return "", nil
	}

	var textParts []string
	var results []parsedToolResult
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				textParts = append(textParts, b.Text)
			}
		case "tool_result":
			results = append(results, parsedToolResult{
				ToolUseID: b.ToolUseID,
				Output:    extractClaudeContentText(b.Content),
				IsError:   b.IsError,
			})
		}
	}
	return strings.Join(textParts, "\n"), results
}

func parseClaudeAssistantMessage(raw json.RawMessage) (text, reasoning, model string, usage *protocol.TokenUsage, tools []parsedToolUse) {
	if len(raw) == 0 {
		return "", "", "", nil, nil
	}
	var msg struct {
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return "", "", "", nil, nil
	}
	model = msg.Model
	if u, ok := parseClaudeUsage(msg.Usage, 0); ok {
		usage = &u
	}

	var plain string
	if err := json.Unmarshal(msg.Content, &plain); err == nil {
		return plain, "", model, usage, nil
	}

	var blocks []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Input    json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		return "", "", model, usage, nil
	}

	var textParts, thinkParts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				textParts = append(textParts, b.Text)
			}
		case "thinking":
			if b.Thinking != "" {
				thinkParts = append(thinkParts, b.Thinking)
			}
		case "tool_use":
			var inputMap map[string]any
			_ = json.Unmarshal(b.Input, &inputMap)
			tools = append(tools, parsedToolUse{
				ID:           b.ID,
				Name:         b.Name,
				InputSummary: summarizeToolInput(b.Name, inputMap, string(b.Input)),
				TouchedPaths: extractTouchedPaths(inputMap),
			})
		}
	}
	return joinParagraphs(textParts), joinParagraphs(thinkParts), model, usage, tools
}

// joinParagraphs joins blocks of an agent's text as a live turn does.
func joinParagraphs(blocks []string) string {
	var text string
	for _, b := range blocks {
		text += protocol.ParagraphGap(text, b) + b
	}
	return text
}

func decodeClaudeProjectDir(dirName string) string {
	// Claude encodes "/Users/alice/repo" as "-Users-alice-repo".
	if !strings.HasPrefix(dirName, "-") {
		return ""
	}
	decoded := strings.ReplaceAll(dirName, "-", string(os.PathSeparator))
	if fi, err := os.Stat(decoded); err == nil && fi.IsDir() {
		return decoded
	}
	return decoded
}

// --- Codex JSONL Parser ---

func parseCodexSessionFile(ctx context.Context, path string, fallbackTime time.Time) (*ImportedSession, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	threadID := "thr_" + uuid.NewString()
	runID := "run_" + uuid.NewString()

	var (
		sessionID     string
		cwd           string
		branch        string
		modelID       string
		firstUser     string
		firstTime     time.Time
		lastTime      time.Time
		respMessages  []protocol.Message
		eventMessages []protocol.Message
		turnItems     []protocol.TurnItem
		itemByCallID  = make(map[string]int)
		pendingReason strings.Builder
	)

	recordTime := func(ts time.Time) {
		if ts.IsZero() {
			return
		}
		if firstTime.IsZero() || ts.Before(firstTime) {
			firstTime = ts
		}
		if ts.After(lastTime) {
			lastTime = ts
		}
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var rec struct {
				Timestamp string          `json:"timestamp"`
				Type      string          `json:"type"`
				Role      string          `json:"role"`
				Content   json.RawMessage `json:"content"`
				Payload   json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(trimmed, &rec) == nil {
				ts := parseFlexibleTimestamp(rec.Timestamp, fallbackTime)
				recordTime(ts)

				switch rec.Type {
				case "session_meta":
					var meta struct {
						ID        string `json:"id"`
						Timestamp string `json:"timestamp"`
						Cwd       string `json:"cwd"`
						Model     string `json:"model"`
						Git       struct {
							Branch string `json:"branch"`
						} `json:"git"`
					}
					if json.Unmarshal(rec.Payload, &meta) == nil {
						if meta.ID != "" {
							sessionID = meta.ID
						}
						if meta.Cwd != "" {
							cwd = meta.Cwd
						}
						if meta.Model != "" {
							modelID = meta.Model
						}
						if meta.Git.Branch != "" {
							branch = meta.Git.Branch
						}
						recordTime(parseFlexibleTimestamp(meta.Timestamp, ts))
					}

				case "turn_context":
					var tc struct {
						Cwd   string `json:"cwd"`
						Model string `json:"model"`
					}
					if json.Unmarshal(rec.Payload, &tc) == nil {
						if tc.Cwd != "" && cwd == "" {
							cwd = tc.Cwd
						}
						if tc.Model != "" {
							modelID = tc.Model
						}
					}

				case "response_item":
					var item struct {
						Type    string          `json:"type"`
						ID      string          `json:"id"`
						Role    string          `json:"role"`
						Content json.RawMessage `json:"content"`
						Summary []struct {
							Type string `json:"type"`
							Text string `json:"text"`
						} `json:"summary"`
						Name      string `json:"name"`
						CallID    string `json:"call_id"`
						Arguments string `json:"arguments"`
						Input     string `json:"input"`
						Output    string `json:"output"`
					}
					if json.Unmarshal(rec.Payload, &item) == nil {
						switch item.Type {
						case "message":
							text := extractCodexMessageContent(item.Content, strings.EqualFold(item.Role, "user"))
							if strings.EqualFold(item.Role, "user") {
								text = withoutInstructions(text)
							}
							if strings.TrimSpace(text) == "" {
								break
							}
							role := protocol.RoleAssistant
							if strings.EqualFold(item.Role, "user") {
								role = protocol.RoleUser
								if firstUser == "" {
									firstUser = text
								}
							} else if strings.EqualFold(item.Role, "system") || strings.EqualFold(item.Role, "developer") {
								// Skip injected system/developer instruction blocks.
								break
							}
							msgID := item.ID
							if msgID == "" {
								msgID = "msg_" + uuid.NewString()
							}
							m := protocol.Message{
								ID:        msgID,
								ThreadID:  threadID,
								RunID:     runID,
								Role:      role,
								Status:    "complete",
								Text:      text,
								ModelID:   modelID,
								CreatedAt: ts,
								UpdatedAt: ts,
							}
							if role == protocol.RoleAssistant && pendingReason.Len() > 0 {
								m.Reasoning = pendingReason.String()
								pendingReason.Reset()
							}
							respMessages = append(respMessages, m)

						case "reasoning":
							for _, s := range item.Summary {
								if s.Text != "" {
									pendingReason.WriteString(protocol.ParagraphGap(pendingReason.String(), s.Text) + s.Text)
								}
							}

						case "function_call", "custom_tool_call":
							callID := item.CallID
							if callID == "" {
								callID = item.ID
							}
							if callID == "" {
								callID = "item_" + uuid.NewString()
							}
							rawArgs := item.Arguments
							if rawArgs == "" {
								rawArgs = item.Input
							}
							var argMap map[string]any
							_ = json.Unmarshal([]byte(rawArgs), &argMap)
							ti := protocol.TurnItem{
								ID:           callID,
								ThreadID:     threadID,
								RunID:        runID,
								Ordinal:      len(turnItems),
								Kind:         classifyToolKind(item.Name),
								Phase:        protocol.TurnPhaseDone,
								ToolCallID:   callID,
								ToolName:     item.Name,
								Title:        item.Name,
								InputSummary: summarizeToolInput(item.Name, argMap, rawArgs),
								TouchedPaths: extractTouchedPaths(argMap),
								CreatedAt:    ts,
								UpdatedAt:    ts,
							}
							itemByCallID[callID] = len(turnItems)
							turnItems = append(turnItems, ti)

						case "function_call_output", "custom_tool_call_output":
							if idx, ok := itemByCallID[item.CallID]; ok {
								turnItems[idx].OutputPreview = truncatePreview(item.Output, 500)
								turnItems[idx].UpdatedAt = ts
								turnItems[idx].Phase = protocol.TurnPhaseDone
							}
						}
					}

				case "event_msg":
					var ev struct {
						Type    string `json:"type"`
						Message string `json:"message"`
						Text    string `json:"text"`
					}
					if json.Unmarshal(rec.Payload, &ev) == nil {
						body := ev.Message
						if body == "" {
							body = ev.Text
						}
						switch ev.Type {
						case "user_message":
							body = withoutInstructions(body)
							if strings.TrimSpace(body) != "" {
								if firstUser == "" {
									firstUser = body
								}
								eventMessages = append(eventMessages, protocol.Message{
									ID:        "msg_" + uuid.NewString(),
									ThreadID:  threadID,
									RunID:     runID,
									Role:      protocol.RoleUser,
									Status:    "complete",
									Text:      body,
									CreatedAt: ts,
									UpdatedAt: ts,
								})
							}
						case "agent_message":
							if strings.TrimSpace(body) != "" {
								eventMessages = append(eventMessages, protocol.Message{
									ID:        "msg_" + uuid.NewString(),
									ThreadID:  threadID,
									RunID:     runID,
									Role:      protocol.RoleAssistant,
									Status:    "complete",
									Text:      body,
									ModelID:   modelID,
									CreatedAt: ts,
									UpdatedAt: ts,
								})
							}
						case "agent_reasoning":
							if strings.TrimSpace(body) != "" {
								pendingReason.WriteString(protocol.ParagraphGap(pendingReason.String(), body) + body)
							}
						}
					}

				default:
					// Fallback for flat legacy Codex JSONL records with direct role/content.
					if rec.Role == "user" || rec.Role == "assistant" {
						text := extractCodexMessageContent(rec.Content, rec.Role == "user")
						if strings.TrimSpace(text) != "" {
							role := protocol.RoleAssistant
							if rec.Role == "user" {
								role = protocol.RoleUser
								if firstUser == "" {
									firstUser = text
								}
							}
							respMessages = append(respMessages, protocol.Message{
								ID:        "msg_" + uuid.NewString(),
								ThreadID:  threadID,
								RunID:     runID,
								Role:      role,
								Status:    "complete",
								Text:      text,
								ModelID:   modelID,
								CreatedAt: ts,
								UpdatedAt: ts,
							})
						}
					}
				}
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}

	messages := respMessages
	if len(messages) == 0 {
		messages = eventMessages
	}
	if len(messages) == 0 {
		return nil, nil
	}

	if sessionID == "" {
		sessionID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	title := cleanTitle(firstUser)
	if title == "" {
		title = sessionID
	}
	if firstTime.IsZero() {
		firstTime = fallbackTime
	}
	if lastTime.IsZero() {
		lastTime = fallbackTime
	}

	lastMsgAt := lastTime
	cand := protocol.ImportCandidate{
		ID:           CodexDriverID + ":" + sessionID,
		Source:       CodexDriverID,
		SourcePath:   path,
		Title:        title,
		ProjectPath:  cwd,
		MessageCount: len(messages),
		UpdatedAt:    lastTime,
	}
	thread := protocol.Thread{
		ID:            threadID,
		Kind:          protocol.ThreadKindThread,
		Title:         title,
		Status:        protocol.ThreadStatusIdle,
		ProviderID:    CodexDriverID,
		ModelID:       modelID,
		WorktreePath:  cwd,
		Branch:        branch,
		LastMessageAt: &lastMsgAt,
		CreatedAt:     firstTime,
		UpdatedAt:     lastTime,
	}

	return &ImportedSession{
		Candidate:         cand,
		ProviderSessionID: sessionID,
		Thread:            thread,
		Messages:          messages,
		TurnItems:         turnItems,
	}, nil
}

func extractCodexMessageContent(raw json.RawMessage, user bool) string {
	if len(raw) == 0 {
		return ""
	}
	var plain string
	if err := json.Unmarshal(raw, &plain); err == nil {
		return plain
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var sb strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				if !user {
					sb.WriteString(protocol.ParagraphGap(sb.String(), p.Text))
				} else if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(p.Text)
			}
		}
		return sb.String()
	}
	return ""
}

func parseFlexibleTimestamp(s string, fallback time.Time) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return fallback
}

func cleanTitle(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.Join(strings.Fields(s), " ")
	return truncatePreview(s, 80)
}
