package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/protocol"
)

const (
	maxCredentialFields        = 12
	maxCredentialReasonLen     = 2000
	maxCredentialLabelLen      = 120
	defaultCredentialsTimeout  = 300
	maxCredentialsTimeout      = 600
	credentialsPollInterval    = 100 * time.Millisecond
)

func (s *Server) registerSecretsTools() {
	s.registerTool(
		"request_credentials",
		"Ask the user for secrets (API keys, tokens, passwords) via a private masked takeover card instead of asking in chat. "+
			"Batch every value you know you need into one call. The call waits until the user answers. "+
			"Don't use it for GitHub access: in a managed sandbox git and gh use the hub's gh login, and missing access is a setup problem to report. "+
			"You never see raw secret values: each is saved in a private file and exported by an env script (plus an optional git-ignored dotenv file). "+
			"Never put a secret value in a command line, a file you write, a log, or a reply, and never print the secret files or the environment.",
		objSchema(map[string]any{
			"reason": map[string]any{
				"type":        "string",
				"minLength":   1,
				"maxLength":   maxCredentialReasonLen,
				"description": "What the credentials are needed for and where the user can obtain them, in a sentence or two.",
			},
			"fields": map[string]any{
				"type":        "array",
				"minItems":    1,
				"maxItems":    maxCredentialFields,
				"description": "Ordered list of secret environment variables to request in one takeover card (1..12).",
				"items": objSchema(map[string]any{
					"name": map[string]any{
						"type":        "string",
						"pattern":     "^[A-Za-z_][A-Za-z0-9_]*$",
						"description": "Environment variable name for the secret, such as OPENAI_API_KEY.",
					},
					"label": map[string]any{
						"type":        "string",
						"maxLength":   maxCredentialLabelLen,
						"description": "Human-readable label shown on the takeover card, such as \"OpenAI API key\".",
					},
					"url":      strSchema("Optional https URL where the user can create or copy the secret."),
					"required": boolSchema("Whether this credential is required (defaults to true)."),
				}, "name"),
			},
			"env_file":        strSchema("Optional relative path inside the thread workspace (such as .env.local) to also write the secrets to. Must be ignored by git."),
			"envFile":         strSchema("Alias for env_file."),
			"scope":           enumSchema("string", "Scope where the credentials apply. Defaults to 'thread'.", "thread", "project", "global"),
			"timeout_seconds": intRangeSchema("Maximum seconds to wait for user response (default 300, max 600).", 1, maxCredentialsTimeout),
			"timeoutSeconds":  intRangeSchema("Alias for timeout_seconds.", 1, maxCredentialsTimeout),
		}, "reason", "fields"),
		s.handleRequestCredentials,
	)
}

type credentialFieldInput struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	URL      string `json:"url"`
	Required *bool  `json:"required"`
}

type credentialsFieldSummary struct {
	Name     string `json:"name"`
	Label    string `json:"label,omitempty"`
	URL      string `json:"url,omitempty"`
	Required bool   `json:"required"`
}

type credentialsRequestPayload struct {
	EnvFile string                    `json:"envFile,omitempty"`
	Scope   protocol.EnvVarScope      `json:"scope,omitempty"`
	Fields  []credentialsFieldSummary `json:"fields,omitempty"`
}

// credentialsResponse is the strictly non-secret confirmation returned to the
// calling agent. Raw secret values are never placed in this struct.
type credentialsResponse struct {
	Status        string               `json:"status"`
	RequestID     string               `json:"requestId"`
	SavedKeys     []string             `json:"savedKeys,omitempty"`
	EnvScriptPath string               `json:"envScriptPath,omitempty"`
	SecretFiles   map[string]string    `json:"secretFiles,omitempty"`
	EnvFile       string               `json:"envFile,omitempty"`
	EnvFilePath   string               `json:"envFilePath,omitempty"`
	Scope         protocol.EnvVarScope `json:"scope,omitempty"`
	Note          string               `json:"note"`
}

func (s *Server) handleRequestCredentials(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Reason       string                 `json:"reason"`
		Fields       []credentialFieldInput `json:"fields"`
		EnvFileSnake string                 `json:"env_file"`
		EnvFileCamel string                 `json:"envFile"`
		Scope        string                 `json:"scope"`
		TimeoutSnake *int                   `json:"timeout_seconds"`
		TimeoutCamel *int                   `json:"timeoutSeconds"`
	}](raw)
	if err != nil {
		return nil, err
	}

	reason := strings.TrimSpace(args.Reason)
	if reason == "" {
		return nil, errInvalidArgs("reason is required")
	}
	if len(reason) > maxCredentialReasonLen {
		return nil, errInvalidArgs("reason must be at most %d characters", maxCredentialReasonLen)
	}
	if len(args.Fields) < 1 || len(args.Fields) > maxCredentialFields {
		return nil, errInvalidArgs("fields must contain between 1 and %d entries", maxCredentialFields)
	}

	envFields := make([]protocol.EnvRequestField, 0, len(args.Fields))
	fieldSummaries := make([]credentialsFieldSummary, 0, len(args.Fields))
	requestedOrder := make([]string, 0, len(args.Fields))
	seenNames := make(map[string]bool, len(args.Fields))

	for i, f := range args.Fields {
		name := strings.TrimSpace(f.Name)
		if !secrets.ValidEnvName(name) {
			return nil, errInvalidArgs("fields[%d].name %q is not a valid environment variable name", i, f.Name)
		}
		lower := strings.ToLower(name)
		if seenNames[lower] {
			return nil, errInvalidArgs("fields[%d].name %q duplicates an earlier credential field", i, name)
		}
		seenNames[lower] = true

		label := strings.TrimSpace(f.Label)
		if len(label) > maxCredentialLabelLen {
			return nil, errInvalidArgs("fields[%d].label must be at most %d characters", i, maxCredentialLabelLen)
		}

		rawURL := strings.TrimSpace(f.URL)
		if rawURL != "" {
			u, uerr := url.Parse(rawURL)
			if uerr != nil || u.Scheme != "https" || u.Host == "" {
				return nil, errInvalidArgs("fields[%d].url %q must be a valid https URL", i, f.URL)
			}
		}

		required := true
		if f.Required != nil {
			required = *f.Required
		}

		desc := formatCredentialFieldDescription(label, rawURL)
		envFields = append(envFields, protocol.EnvRequestField{
			Key:         name,
			Description: desc,
			URL:         rawURL,
			Secret:      true,
			Required:    required,
		})
		fieldSummaries = append(fieldSummaries, credentialsFieldSummary{
			Name:     name,
			Label:    label,
			URL:      rawURL,
			Required: required,
		})
		requestedOrder = append(requestedOrder, name)
	}

	envFile := firstNonEmptyStr(args.EnvFileSnake, args.EnvFileCamel)
	if envFile != "" {
		if envFile == "." || filepath.IsAbs(envFile) || !filepath.IsLocal(envFile) {
			return nil, errInvalidArgs("env_file %q must be a relative path inside the thread workspace", envFile)
		}
	}

	scope, err := parseEnvVarScope(args.Scope)
	if err != nil {
		return nil, err
	}

	timeoutSec := defaultCredentialsTimeout
	if args.TimeoutSnake != nil {
		timeoutSec = *args.TimeoutSnake
	} else if args.TimeoutCamel != nil {
		timeoutSec = *args.TimeoutCamel
	}
	if timeoutSec < 1 || timeoutSec > maxCredentialsTimeout {
		return nil, errInvalidArgs("timeout_seconds must be between 1 and %d", maxCredentialsTimeout)
	}

	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	// Child-thread guard: subagent / child threads must escalate credential requests
	// to their parent thread rather than prompting the user directly.
	thread, err := s.client.ThreadGet(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(thread.ParentThreadID) != "" || thread.Kind == protocol.ThreadKindSubagent {
		return nil, errors.New("request_credentials: child threads cannot request credentials directly from the user. Report the needed secret names and reason up to your parent thread so it can vet the request, ask the user, and share the approved secret file paths with you")
	}

	description := reason
	if envFile != "" {
		description += "\n\nDotenv file (must be git-ignored): " + envFile
	}

	payloadRaw, _ := json.Marshal(&credentialsRequestPayload{
		EnvFile: envFile,
		Scope:   scope,
		Fields:  fieldSummaries,
	})

	createParams := protocol.RequestCreateParams{
		ThreadID:    threadID,
		Kind:        protocol.RequestKindEnvRequest,
		Title:       "Credentials requested",
		Description: description,
		ToolName:    "request_credentials",
		EnvFile:     envFile,
		EnvFields:   envFields,
		Payload:     payloadRaw,
		Awaited:     true,
	}

	var created protocol.RuntimeRequest
	if err := s.client.Call(ctx, protocol.MethodRequestCreate, createParams, &created); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	latest := created
	timedOut := false
	for latest.Status == protocol.RequestStatusPending {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			timedOut = true
			break
		}
		sleepDur := credentialsPollInterval
		if remaining < sleepDur {
			sleepDur = remaining
		}
		timer := time.NewTimer(sleepDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			s.stopAwaiting(created.ID)
			return nil, ctx.Err()
		case <-timer.C:
		}

		updated, err := s.pollRuntimeRequest(ctx, threadID, created.ID)
		if err != nil {
			return nil, err
		}
		latest = updated
	}
	if timedOut {
		s.stopAwaiting(created.ID)
	} else {
		got, err := s.client.RequestCollect(ctx, protocol.RequestCollectParams{ID: created.ID})
		if err != nil {
			s.stopAwaiting(created.ID) // It may have been collected, but not come back.
		} else {
			latest = got.Request
		}
		if err != nil || !got.Collected {
			return credentialsResponse{Status: string(latest.Status), RequestID: latest.ID, Scope: scope, Note: answerComesAsMessage}, nil
		}
	}

	effectiveScope := scope
	if latest.Resolution != nil && latest.Resolution.EnvScope != "" {
		effectiveScope = latest.Resolution.EnvScope
	}

	status := classifyCredentialsStatus(latest, timedOut)
	resp := credentialsResponse{
		Status:    status,
		RequestID: latest.ID,
		Scope:     effectiveScope,
	}

	if status == string(protocol.RequestStatusResolved) {
		savedKeys := extractSavedCredentialKeys(latest.Resolution, requestedOrder)
		resp.SavedKeys = savedKeys
		if envFile != "" {
			resp.EnvFile = envFile
		}

		if latest.Resolution != nil {
			if latest.Resolution.EnvScriptPath != "" {
				resp.EnvScriptPath = latest.Resolution.EnvScriptPath
			}
			if len(latest.Resolution.SecretFiles) > 0 {
				files := make(map[string]string, len(latest.Resolution.SecretFiles))
				for k, p := range latest.Resolution.SecretFiles {
					if secrets.ValidEnvName(k) && p != "" {
						files[k] = p
					}
				}
				if len(files) > 0 {
					resp.SecretFiles = files
				}
			}
			if latest.Resolution.EnvFilePath != "" {
				resp.EnvFilePath = latest.Resolution.EnvFilePath
			}
		}

		if resp.EnvScriptPath == "" || (len(savedKeys) > 0 && len(resp.SecretFiles) == 0) {
			dataDir := s.dataDir
			if dataDir == "" {
				dataDir = strings.TrimSpace(os.Getenv(lifecycle.EnvDataDir))
			}
			if dataDir != "" {
				vault := secrets.New(secrets.Under(dataDir))
				if resp.EnvScriptPath == "" {
					resp.EnvScriptPath = vault.EnvScriptPath(threadID)
				}
				if len(savedKeys) > 0 && len(resp.SecretFiles) == 0 {
					files := make(map[string]string, len(savedKeys))
					for _, k := range savedKeys {
						if p := vault.FilePath(threadID, k); p != "" {
							files[k] = p
						}
					}
					if len(files) > 0 {
						resp.SecretFiles = files
					}
				}
			}
		}
	}

	resp.Note = credentialsNote(resp)
	return resp, nil
}

func (s *Server) pollRuntimeRequest(ctx context.Context, threadID, requestID string) (protocol.RuntimeRequest, error) {
	list, err := s.client.RequestList(ctx, protocol.RequestListParams{
		ThreadID: threadID,
	})
	if err == nil && list != nil {
		for _, r := range list.Requests {
			if r.ID == requestID {
				return r, nil
			}
		}
	}
	got, gerr := s.client.RequestGet(ctx, requestID)
	if gerr != nil {
		if err != nil {
			return protocol.RuntimeRequest{}, err
		}
		return protocol.RuntimeRequest{}, gerr
	}
	return *got, nil
}

func parseEnvVarScope(raw string) (protocol.EnvVarScope, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return protocol.EnvScopeThread, nil
	}
	switch protocol.EnvVarScope(s) {
	case protocol.EnvScopeThread, protocol.EnvScopeProject, protocol.EnvScopeGlobal:
		return protocol.EnvVarScope(s), nil
	default:
		return "", errInvalidArgs("scope %q must be one of thread, project, global", raw)
	}
}

func formatCredentialFieldDescription(label, rawURL string) string {
	switch {
	case label != "" && rawURL != "":
		return fmt.Sprintf("%s (%s)", label, rawURL)
	case label != "":
		return label
	case rawURL != "":
		return rawURL
	default:
		return ""
	}
}

func classifyCredentialsStatus(req protocol.RuntimeRequest, timedOut bool) string {
	if timedOut {
		return "timed_out"
	}
	switch req.Status {
	case protocol.RequestStatusDismissed:
		return string(protocol.RequestStatusDismissed)
	case protocol.RequestStatusCanceled:
		return string(protocol.RequestStatusCanceled)
	case protocol.RequestStatusResolved:
		if req.Resolution != nil {
			switch strings.ToLower(strings.TrimSpace(req.Resolution.Decision)) {
			case "deny", "later", "dismiss":
				return string(protocol.RequestStatusDismissed)
			}
		}
		return string(protocol.RequestStatusResolved)
	default:
		return string(req.Status)
	}
}

// extractSavedCredentialKeys collects only variable names (never values) from a
// resolved credential request, preserving requested field order for requested
// keys and sorting any additional keys alphabetically.
func extractSavedCredentialKeys(res *protocol.RuntimeRequestResolution, requestedOrder []string) []string {
	keySet := map[string]bool{}
	if res != nil {
		if len(res.SavedKeys) > 0 {
			for _, k := range res.SavedKeys {
				if secrets.ValidEnvName(k) {
					keySet[k] = true
				}
			}
		} else if len(res.EnvValues) > 0 {
			for k := range res.EnvValues {
				if secrets.ValidEnvName(k) {
					keySet[k] = true
				}
			}
		} else if len(res.Answers["savedKeys"]) > 0 {
			for _, k := range res.Answers["savedKeys"] {
				if secrets.ValidEnvName(k) {
					keySet[k] = true
				}
			}
		}
	}
	if len(keySet) == 0 {
		out := make([]string, len(requestedOrder))
		copy(out, requestedOrder)
		return out
	}

	out := make([]string, 0, len(keySet))
	emitted := map[string]bool{}
	for _, k := range requestedOrder {
		if keySet[k] {
			out = append(out, k)
			emitted[k] = true
		}
	}
	var extras []string
	for k := range keySet {
		if !emitted[k] {
			extras = append(extras, k)
		}
	}
	slices.Sort(extras)
	return append(out, extras...)
}

func credentialsNote(resp credentialsResponse) string {
	switch resp.Status {
	case string(protocol.RequestStatusResolved):
		var s string
		if resp.EnvScriptPath != "" {
			s = "Credentials were saved privately (raw values are never shown). Claude Code's Bash tool already exports them via CLAUDE_ENV_FILE. In any other shell, run `. " + resp.EnvScriptPath + " && <command>`, or read a single value inside a command with `$(cat <file>)`. Never print, log, or echo secret values."
		} else {
			s = "Credentials were saved privately (raw values are never shown). Never print, log, or echo secret values."
		}
		if resp.EnvFile != "" {
			s += " They are also written to " + resp.EnvFile + "; do not read it back into chat."
		}
		return s
	case string(protocol.RequestStatusDismissed):
		return "The user dismissed or declined the credentials request. Do not ask again in this turn; continue without them or explain what they would unlock."
	case string(protocol.RequestStatusCanceled):
		return "The credentials request was canceled before the user responded."
	default:
		return "The user did not respond before the timeout. The card stays open, and the answer will reach you as a message. Don't ask again."
	}
}
