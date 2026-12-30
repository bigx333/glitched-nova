package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"glitched-nova/internal/protocol"
)

const (
	defaultToolSearchLimit    = 10
	maxToolSearchLimit        = 50
	minToolSearchMaxChars     = 512
	defaultToolSearchMaxChars = 8000
	maxToolSearchMaxChars     = 24000

	minToolCallOutputChars     = 512
	defaultToolCallOutputChars = 16000
	maxToolCallOutputChars     = 64000
)

// eagerCoreTools are always returned by tools/list in deferred discovery mode.
var eagerCoreTools = map[string]bool{
	"tool_search":         true,
	"tool_call":           true,
	"todos_set":           true,
	"clarify_questions":   true,
	"request_credentials": true,
	"thread_read_item":    true,
	"thread_get":          true,
	"show_visual":         true,
	"html_preview":        true,
	"html_render":         true,
	"reply_actions":       true,
	"show_image":          true,
}

// eagerCaptainTools are additionally returned by tools/list when the calling
// thread is a Captain.
var eagerCaptainTools = map[string]bool{
	"todos_get":      true,
	"crew_read":      true,
	"crew_wait":      true,
	"crew_list":      true,
	"crew_spawn":     true,
	"message_agent":  true,
	"captain_status": true,
}

// eagerCrewTools are additionally returned by tools/list when the calling
// thread is a Crew worker or Subagent that reports upward.
var eagerCrewTools = map[string]bool{
	"message_agent": true,
}

type threadRole struct {
	kind   protocol.ThreadKind
	isCrew bool
}

var allToolCategories = []string{
	"automations",
	"captain",
	"crew",
	"drive",
	"git",
	"hosts",
	"issues",
	"mcp",
	"memory",
	"pulls",
	"sandbox",
	"secrets",
	"skills",
	"subagent",
	"threads",
	"visuals",
}

var toolCategories = map[string][]string{
	// MCP discovery
	"tool_search": {"mcp"},
	"tool_call":   {"mcp"},

	// Memory
	"memory_list":      {"memory"},
	"memory_get":       {"memory"},
	"memory_save":      {"memory"},
	"memory_forget":    {"memory"},
	"memory_supersede": {"memory"},

	// Issues
	"issue_list":    {"issues"},
	"issue_create":  {"issues"},
	"issue_update":  {"issues"},
	"issue_comment": {"issues"},

	// Drive
	"drive_volumes":       {"drive"},
	"drive_create_volume": {"drive"},
	"drive_tree":          {"drive"},
	"drive_read":          {"drive"},
	"drive_write":         {"drive"},

	// Todos & Threads
	"todos_get":         {"threads"},
	"todos_set":         {"threads"},
	"thread_list":       {"threads"},
	"thread_get":        {"threads"},
	"thread_read_item":  {"threads"},
	"thread_rename":     {"threads"},
	"thread_archive":    {"threads"},
	"clarify_questions": {"threads"},
	"reply_actions":     {"threads", "subagent"},
	"wait":              {"threads", "crew", "subagent"},

	// Captain / Crew / Subagents
	"captain_create":   {"captain"},
	"captain_list":     {"captain"},
	"captain_status":   {"captain", "crew"},
	"crew_list":        {"crew", "captain", "threads"},
	"crew_spawn":       {"crew", "captain", "subagent", "git"},
	"crew_message":     {"crew", "captain"},
	"crew_read":        {"crew", "captain", "threads"},
	"crew_wait":        {"crew", "captain"},
	"crew_stop":        {"crew", "captain"},
	"crew_remove":      {"crew", "captain"},
	"message_agent":    {"crew", "captain", "subagent", "threads"},
	"subagent_list":    {"subagent", "threads"},
	"subagent_draft":   {"subagent", "threads", "hosts"},
	"subagent_start":   {"subagent", "git"},
	"subagent_create":  {"subagent", "git", "hosts"},
	"subagent_message": {"subagent", "threads"},
	"subagent_read":    {"subagent", "threads"},
	"subagent_diff":    {"subagent", "git"},
	"subagent_open_pr": {"subagent", "git", "pulls"},
	"subagent_stop":    {"subagent"},

	// Pull requests & Git
	"artifact_list":        {"threads", "pulls", "visuals"},
	"artifact_save":        {"threads", "visuals"},
	"artifact_attach_pr":   {"threads", "pulls"},
	"pr_autopilot_status":  {"pulls", "git"},
	"pr_autopilot_set":     {"pulls", "git"},
	"pr_autopilot_trigger": {"pulls", "git"},
	"pr_list":              {"pulls", "git"},
	"pr_overview":          {"pulls", "git"},
	"pr_checks":            {"pulls", "git"},
	"pr_comments":          {"pulls", "git"},
	"pr_comment":           {"pulls", "git"},

	// Automations
	"automation_list":    {"automations"},
	"automation_create":  {"automations"},
	"automation_update":  {"automations"},
	"automation_trigger": {"automations"},

	// Hosts, Sandboxes, Workspace & Skills
	"ports_list":            {"hosts", "threads"},
	"skills_list":           {"skills"},
	"host_list":             {"hosts", "sandbox"},
	"sandbox_providers":     {"sandbox", "hosts"},
	"sandbox_list":          {"sandbox", "hosts"},
	"sandbox_create":        {"sandbox", "hosts", "git"},
	"sandbox_start":         {"sandbox", "hosts"},
	"sandbox_stop":          {"sandbox", "hosts"},
	"provider_capabilities": {"hosts", "skills", "subagent"},

	// Secrets & Visuals
	"request_credentials": {"secrets"},
	"show_visual":         {"visuals"},
	"html_preview":        {"visuals"},
	"html_render":         {"visuals"},
	"show_image":          {"visuals"},
}

var toolCategoryAliases = map[string]string{
	"automation":   "automations",
	"captains":     "captain",
	"chart":        "visuals",
	"charts":       "visuals",
	"credential":   "secrets",
	"credentials":  "secrets",
	"diagram":      "visuals",
	"diagrams":     "visuals",
	"discovery":    "mcp",
	"host":         "hosts",
	"html":         "visuals",
	"image":        "visuals",
	"images":       "visuals",
	"issue":        "issues",
	"memories":     "memory",
	"pr":           "pulls",
	"preview":      "visuals",
	"prs":          "pulls",
	"provider":     "hosts",
	"providers":    "hosts",
	"pull":         "pulls",
	"pull_request": "pulls",
	"sandboxes":    "sandbox",
	"secret":       "secrets",
	"skill":        "skills",
	"subagents":    "subagent",
	"thread":       "threads",
	"tool":         "mcp",
	"tools":        "mcp",
	"visual":       "visuals",
	"widget":       "visuals",
	"widgets":      "visuals",
}

func normalizeToolCategory(raw string) string {
	cat := strings.ToLower(strings.TrimSpace(raw))
	if cat == "" {
		return ""
	}
	if canonical, ok := toolCategoryAliases[cat]; ok {
		return canonical
	}
	return cat
}

func categoriesForTool(name string) []string {
	if cats, ok := toolCategories[name]; ok && len(cats) > 0 {
		out := make([]string, len(cats))
		copy(out, cats)
		return out
	}
	return []string{"mcp"}
}

func (s *Server) isToolEagerForRole(name string, role threadRole) bool {
	if s.exposeAllTools {
		return true
	}
	if eagerCoreTools[name] {
		return true
	}
	if role.kind == protocol.ThreadKindCaptain && eagerCaptainTools[name] {
		return true
	}
	if (role.isCrew || role.kind == protocol.ThreadKindSubagent) && eagerCrewTools[name] {
		return true
	}
	return false
}

func (s *Server) exposedToolsForRole(role threadRole) []ToolDefinition {
	defs := make([]ToolDefinition, 0, len(s.toolOrder))
	for _, name := range s.toolOrder {
		if s.isToolEagerForRole(name, role) {
			defs = append(defs, s.tools[name].def)
		}
	}
	return defs
}

// registerDiscoveryTools wires tool_search and tool_call so agents
// can discover and invoke deferred Nova MCP tools without loading all schemas
// into every turn.
func (s *Server) registerDiscoveryTools() {
	s.registerTool(
		"tool_search",
		"Search available Nova MCP tools (including deferred tools not listed in tools/list) by keyword or category, returning matching descriptions and inputSchemas within a character budget.",
		objSchema(map[string]any{
			"query":          strSchema("Optional keyword search across tool names, descriptions, categories, and parameter names."),
			"category":       strSchema("Optional category filter (captain, crew, subagent, drive, memory, issues, pulls, automations, sandbox, hosts, skills, mcp, git, threads, secrets, visuals)."),
			"deferred_only":  boolSchema("When true, return only deferred tools omitted from tools/list (default false)."),
			"deferredOnly":   boolSchema("Alias for deferred_only."),
			"include_schema": boolSchema("Include full inputSchema for each matched tool (default true). Set false for a compact catalog listing."),
			"includeSchema":  boolSchema("Alias for include_schema."),
			"offset":         intMinSchema("Pagination offset into matched tools (default 0).", 0),
			"limit":          intRangeSchema("Maximum number of matched tools to return per page (default 10, max 50).", 1, maxToolSearchLimit),
			"max_chars":      intRangeSchema("Maximum character budget for the serialized response (default 8000, min 512, max 24000).", minToolSearchMaxChars, maxToolSearchMaxChars),
			"maxChars":       intRangeSchema("Alias for max_chars.", minToolSearchMaxChars, maxToolSearchMaxChars),
		}),
		s.handleToolSearch,
	)

	s.registerTool(
		"tool_call",
		"Invoke any registered Nova MCP tool (deferred or eager) by exact name and JSON arguments, enforcing a bounded response output budget.",
		objSchema(map[string]any{
			"name": strSchema("Exact Nova tool name to invoke (for example 'issue_list'). Use tool_search to discover tool names and schemas."),
			"arguments": map[string]any{
				"type":        "object",
				"description": "JSON object of arguments for the target tool. Alternatively pass a JSON-encoded object string in arguments_json.",
			},
			"arguments_json":   strSchema("JSON-encoded object string of arguments for the target tool (for clients preferring stringified JSON over free-form objects)."),
			"argumentsJson":    strSchema("Alias for arguments_json."),
			"max_output_chars": intRangeSchema("Maximum characters of serialized tool output to return (default 16000, min 512, max 64000).", minToolCallOutputChars, maxToolCallOutputChars),
			"maxOutputChars":   intRangeSchema("Alias for max_output_chars.", minToolCallOutputChars, maxToolCallOutputChars),
		}, "name"),
		s.handleToolCall,
	)
}

type toolSearchEntry struct {
	Name                   string          `json:"name"`
	Description            string          `json:"description"`
	Categories             []string        `json:"categories,omitempty"`
	Deferred               bool            `json:"deferred"`
	InputSchema            json.RawMessage `json:"inputSchema,omitempty"`
	SchemaOmittedForBudget bool            `json:"schemaOmittedForBudget,omitempty"`
}

type toolSearchResponse struct {
	Query               string            `json:"query,omitempty"`
	Category            string            `json:"category,omitempty"`
	TotalMatches        int               `json:"totalMatches"`
	Offset              int               `json:"offset"`
	Returned            int               `json:"returned"`
	HasMore             bool              `json:"hasMore"`
	NextOffset          int               `json:"nextOffset,omitempty"`
	MaxChars            int               `json:"maxChars"`
	BudgetTruncated     bool              `json:"budgetTruncated,omitempty"`
	AvailableCategories []string          `json:"availableCategories,omitempty"`
	Tools               []toolSearchEntry `json:"tools"`
}

type rankedToolMatch struct {
	orderIdx int
	score    int
	deferred bool
	entry    toolSearchEntry
}

func (s *Server) handleToolSearch(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Query              string `json:"query"`
		Category           string `json:"category"`
		DeferredOnlySnake  *bool  `json:"deferred_only"`
		DeferredOnlyCamel  *bool  `json:"deferredOnly"`
		IncludeSchemaSnake *bool  `json:"include_schema"`
		IncludeSchemaCamel *bool  `json:"includeSchema"`
		Offset             *int   `json:"offset"`
		Limit              *int   `json:"limit"`
		MaxCharsSnake      *int   `json:"max_chars"`
		MaxCharsCamel      *int   `json:"maxChars"`
	}](raw)
	if err != nil {
		return nil, err
	}

	offset := 0
	if args.Offset != nil {
		offset = *args.Offset
	}
	if offset < 0 {
		return nil, errInvalidArgs("offset must be >= 0")
	}

	limit := defaultToolSearchLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < 1 || limit > maxToolSearchLimit {
		return nil, errInvalidArgs("limit must be between 1 and %d", maxToolSearchLimit)
	}

	maxChars := defaultToolSearchMaxChars
	if args.MaxCharsSnake != nil {
		maxChars = *args.MaxCharsSnake
	} else if args.MaxCharsCamel != nil {
		maxChars = *args.MaxCharsCamel
	}
	if maxChars < minToolSearchMaxChars || maxChars > maxToolSearchMaxChars {
		return nil, errInvalidArgs("max_chars must be between %d and %d", minToolSearchMaxChars, maxToolSearchMaxChars)
	}

	deferredOnly := false
	if args.DeferredOnlySnake != nil {
		deferredOnly = *args.DeferredOnlySnake
	} else if args.DeferredOnlyCamel != nil {
		deferredOnly = *args.DeferredOnlyCamel
	}

	includeSchema := true
	if args.IncludeSchemaSnake != nil {
		includeSchema = *args.IncludeSchemaSnake
	} else if args.IncludeSchemaCamel != nil {
		includeSchema = *args.IncludeSchemaCamel
	}

	query := strings.TrimSpace(args.Query)
	category := normalizeToolCategory(args.Category)
	tokens := tokenizeSearchQuery(query)
	role := s.resolveThreadRole(ctx)

	matches := make([]rankedToolMatch, 0, len(s.toolOrder))
	for idx, name := range s.toolOrder {
		reg := s.tools[name]
		deferred := !s.isToolEagerForRole(name, role)
		if deferredOnly && !deferred {
			continue
		}
		cats := categoriesForTool(name)
		if category != "" && !slices.Contains(cats, category) {
			continue
		}

		score, ok := scoreToolMatch(reg.def, cats, query, tokens)
		if !ok {
			continue
		}

		entry := toolSearchEntry{
			Name:        reg.def.Name,
			Description: reg.def.Description,
			Categories:  cats,
			Deferred:    deferred,
		}
		if includeSchema {
			entry.InputSchema = reg.def.InputSchema
		}
		matches = append(matches, rankedToolMatch{
			orderIdx: idx,
			score:    score,
			deferred: deferred,
			entry:    entry,
		})
	}

	sort.Slice(matches, func(i, j int) bool {
		if len(tokens) > 0 && matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if len(tokens) == 0 && matches[i].deferred != matches[j].deferred {
			return matches[i].deferred
		}
		return matches[i].orderIdx < matches[j].orderIdx
	})

	totalMatches := len(matches)
	resp := toolSearchResponse{
		Query:        query,
		Category:     category,
		TotalMatches: totalMatches,
		Offset:       offset,
		MaxChars:     maxChars,
		Tools:        []toolSearchEntry{},
	}
	if totalMatches == 0 || (query == "" && category == "" && offset == 0) {
		resp.AvailableCategories = append([]string(nil), allToolCategories...)
		if marshaledRuneLen(resp) > maxChars && totalMatches > 0 {
			resp.AvailableCategories = nil
		}
	}

	if offset >= totalMatches {
		return resp, nil
	}

	end := offset + limit
	if end > totalMatches {
		end = totalMatches
	}

	for i := offset; i < end; i++ {
		candidate := matches[i].entry
		trial := resp
		trial.Tools = append(append([]toolSearchEntry(nil), resp.Tools...), candidate)
		trial.Returned = len(trial.Tools)
		trial.HasMore = (offset + len(trial.Tools)) < totalMatches
		if trial.HasMore {
			trial.NextOffset = offset + len(trial.Tools)
		} else {
			trial.NextOffset = 0
		}

		if marshaledRuneLen(trial) <= maxChars {
			resp = trial
			continue
		}

		// If even the first item exceeds max_chars, omit inputSchema (when present)
		// and truncate description if needed so pagination always makes forward
		// progress inside max_chars.
		if len(resp.Tools) == 0 {
			compact := candidate
			if includeSchema && len(compact.InputSchema) > 0 {
				compact.InputSchema = nil
				compact.SchemaOmittedForBudget = true
			}
			trialCompact := resp
			trialCompact.Tools = []toolSearchEntry{compact}
			trialCompact.Returned = 1
			trialCompact.BudgetTruncated = true
			trialCompact.HasMore = (offset + 1) < totalMatches
			if trialCompact.HasMore {
				trialCompact.NextOffset = offset + 1
			}
			if marshaledRuneLen(trialCompact) > maxChars {
				trialCompact.Tools[0].Description = ""
				overhead := marshaledRuneLen(trialCompact)
				budget := maxChars - overhead - 8
				if budget < 0 {
					budget = 0
				}
				fullDescRunes := utf8.RuneCountInString(candidate.Description)
				descLimit := min(budget, fullDescRunes)
				fitDesc := func(limit int) string {
					if limit <= 0 {
						return ""
					}
					if limit < fullDescRunes && limit > 3 {
						return sliceRunes(candidate.Description, 0, limit-3) + "..."
					}
					return sliceRunes(candidate.Description, 0, limit)
				}
				trialCompact.Tools[0].Description = fitDesc(descLimit)
				for descLimit > 0 && marshaledRuneLen(trialCompact) > maxChars {
					excess := marshaledRuneLen(trialCompact) - maxChars
					step := max(excess, 16)
					descLimit = max(descLimit-step, 0)
					trialCompact.Tools[0].Description = fitDesc(descLimit)
				}
			}
			resp = trialCompact
			break
		}

		resp.BudgetTruncated = true
		resp.HasMore = true
		resp.NextOffset = offset + len(resp.Tools)
		for len(resp.Tools) > 1 && marshaledRuneLen(resp) > maxChars {
			resp.Tools = resp.Tools[:len(resp.Tools)-1]
			resp.Returned = len(resp.Tools)
			resp.NextOffset = offset + len(resp.Tools)
		}
		break
	}

	if !resp.BudgetTruncated {
		resp.Returned = len(resp.Tools)
		resp.HasMore = (offset + len(resp.Tools)) < totalMatches
		if resp.HasMore {
			resp.NextOffset = offset + len(resp.Tools)
		} else {
			resp.NextOffset = 0
		}
	}

	return resp, nil
}

func tokenizeSearchQuery(query string) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	rawFields := strings.Fields(q)
	tokens := make([]string, 0, len(rawFields))
	for _, f := range rawFields {
		if f != "" {
			tokens = append(tokens, f)
		}
	}
	return tokens
}

func scoreToolMatch(def ToolDefinition, cats []string, rawQuery string, tokens []string) (int, bool) {
	if len(tokens) == 0 {
		return 0, true
	}

	nameLower := strings.ToLower(def.Name)
	descLower := strings.ToLower(def.Description)
	propNames := extractSchemaPropertyNames(def.InputSchema)
	queryLower := strings.ToLower(strings.TrimSpace(rawQuery))

	score := 0
	if nameLower == queryLower {
		score += 1000
	} else if strings.HasPrefix(nameLower, queryLower) {
		score += 400
	} else if strings.Contains(nameLower, queryLower) {
		score += 200
	}

	for _, tok := range tokens {
		tokNormCat := normalizeToolCategory(tok)
		tokMatched := false

		if slices.Contains(cats, tok) || (tokNormCat != "" && slices.Contains(cats, tokNormCat)) {
			score += 120
			tokMatched = true
		}
		if strings.Contains(nameLower, tok) {
			score += 100
			tokMatched = true
		}
		if strings.Contains(descLower, tok) {
			score += 50
			tokMatched = true
		}
		for _, prop := range propNames {
			if strings.Contains(prop, tok) {
				score += 30
				tokMatched = true
				break
			}
		}
		if !tokMatched {
			return 0, false
		}
	}
	return score, true
}

func extractSchemaPropertyNames(rawSchema json.RawMessage) []string {
	var parsed struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(rawSchema, &parsed); err != nil || len(parsed.Properties) == 0 {
		return nil
	}
	names := make([]string, 0, len(parsed.Properties))
	for k := range parsed.Properties {
		names = append(names, strings.ToLower(k))
	}
	return names
}

func marshaledRuneLen(v any) int {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return 0
	}
	return utf8.RuneCount(raw)
}

type toolCallResponse struct {
	Tool            string          `json:"tool"`
	Result          json.RawMessage `json:"result,omitempty"`
	Truncated       bool            `json:"truncated,omitempty"`
	TotalChars      int             `json:"totalChars"`
	ReturnedChars   int             `json:"returnedChars"`
	MaxOutputChars  int             `json:"maxOutputChars"`
	TruncatedResult string          `json:"truncatedResult,omitempty"`
	Hint            string          `json:"hint,omitempty"`
}

func (s *Server) handleToolCall(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Name                string          `json:"name"`
		Arguments           json.RawMessage `json:"arguments"`
		ArgumentsJSONSnake  string          `json:"arguments_json"`
		ArgumentsJSONCamel  string          `json:"argumentsJson"`
		MaxOutputCharsSnake *int            `json:"max_output_chars"`
		MaxOutputCharsCamel *int            `json:"maxOutputChars"`
	}](raw)
	if err != nil {
		return nil, err
	}

	targetName := strings.TrimSpace(args.Name)
	if targetName == "" {
		return nil, errInvalidArgs("name is required")
	}
	if targetName == "tool_call" {
		return nil, errInvalidArgs("tool_call cannot invoke itself recursively")
	}

	target, ok := s.tools[targetName]
	if !ok {
		return nil, errInvalidArgs("unknown tool %q; use tool_search to discover available tools", targetName)
	}

	maxOutputChars := defaultToolCallOutputChars
	if args.MaxOutputCharsSnake != nil {
		maxOutputChars = *args.MaxOutputCharsSnake
	} else if args.MaxOutputCharsCamel != nil {
		maxOutputChars = *args.MaxOutputCharsCamel
	}
	if maxOutputChars < minToolCallOutputChars || maxOutputChars > maxToolCallOutputChars {
		return nil, errInvalidArgs("max_output_chars must be between %d and %d", minToolCallOutputChars, maxToolCallOutputChars)
	}

	targetArgs, err := resolveToolCallArguments(args.Arguments, firstNonEmptyStr(args.ArgumentsJSONSnake, args.ArgumentsJSONCamel))
	if err != nil {
		return nil, err
	}

	res, err := target.call(ctx, targetArgs)
	if err != nil {
		return nil, err
	}
	if direct, ok := res.(*CallToolResult); ok && direct != nil {
		return direct, nil
	}
	if direct, ok := res.(CallToolResult); ok {
		return &direct, nil
	}

	encoded, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode %s result: %w", targetName, err)
	}
	totalChars := utf8.RuneCount(encoded)
	if totalChars <= maxOutputChars {
		return toolCallResponse{
			Tool:           targetName,
			Result:         json.RawMessage(encoded),
			TotalChars:     totalChars,
			ReturnedChars:  totalChars,
			MaxOutputChars: maxOutputChars,
		}, nil
	}

	hint := fmt.Sprintf(
		"Output truncated (%d chars exceeded max_output_chars=%d). Re-run with tighter filters, pagination, a higher max_output_chars (up to %d), or use thread_read_item for thread items.",
		totalChars, maxOutputChars, maxToolCallOutputChars,
	)

	// Size the truncated prefix rune-safely so the returned payload stays bounded
	// within maxOutputChars (leaving room for the envelope fields).
	envelope := toolCallResponse{
		Tool:           targetName,
		Truncated:      true,
		TotalChars:     totalChars,
		MaxOutputChars: maxOutputChars,
		Hint:           hint,
	}
	overhead := marshaledRuneLen(envelope) + 32
	prefixBudget := maxOutputChars - overhead
	if prefixBudget < 128 {
		prefixBudget = 128
	}
	if prefixBudget > maxOutputChars {
		prefixBudget = maxOutputChars
	}

	prefix := sliceRunes(string(encoded), 0, prefixBudget)
	return toolCallResponse{
		Tool:            targetName,
		Truncated:       true,
		TotalChars:      totalChars,
		ReturnedChars:   utf8.RuneCountInString(prefix),
		MaxOutputChars:  maxOutputChars,
		TruncatedResult: prefix,
		Hint:            hint,
	}, nil
}

func resolveToolCallArguments(rawObj json.RawMessage, rawJSONStr string) (json.RawMessage, error) {
	var objBytes []byte
	trimmedObj := bytes.TrimSpace(rawObj)
	if len(trimmedObj) > 0 && !bytes.Equal(trimmedObj, []byte("null")) {
		switch trimmedObj[0] {
		case '{':
			if !json.Valid(trimmedObj) {
				return nil, errInvalidArgs("arguments must be a valid JSON object")
			}
			objBytes = trimmedObj
		case '"':
			var s string
			if err := json.Unmarshal(trimmedObj, &s); err != nil {
				return nil, errInvalidArgs("arguments string is invalid JSON: %v", err)
			}
			s = strings.TrimSpace(s)
			if s != "" {
				b := []byte(s)
				if b[0] != '{' || !json.Valid(b) {
					return nil, errInvalidArgs("arguments must decode to a JSON object")
				}
				objBytes = b
			}
		default:
			return nil, errInvalidArgs("arguments must be a JSON object")
		}
	}

	var strBytes []byte
	if s := strings.TrimSpace(rawJSONStr); s != "" {
		b := []byte(s)
		if b[0] != '{' || !json.Valid(b) {
			return nil, errInvalidArgs("arguments_json must be a valid JSON object string")
		}
		strBytes = b
	}

	objIsEmpty := len(objBytes) == 0 || isEmptyJSONObject(objBytes)
	strIsEmpty := len(strBytes) == 0 || isEmptyJSONObject(strBytes)
	if !objIsEmpty && !strIsEmpty {
		return nil, errInvalidArgs("provide either arguments or arguments_json, not both")
	}
	if !strIsEmpty {
		return json.RawMessage(strBytes), nil
	}
	if len(objBytes) > 0 {
		return json.RawMessage(objBytes), nil
	}
	if len(strBytes) > 0 {
		return json.RawMessage(strBytes), nil
	}
	return json.RawMessage("{}"), nil
}

func isEmptyJSONObject(raw []byte) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	return len(m) == 0
}

func sliceRunes(s string, offset, maxChars int) string {
	if maxChars <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if offset < 0 {
		offset = 0
	}
	if offset >= len(runes) {
		return ""
	}
	end := offset + maxChars
	if end > len(runes) {
		end = len(runes)
	}
	return string(runes[offset:end])
}
