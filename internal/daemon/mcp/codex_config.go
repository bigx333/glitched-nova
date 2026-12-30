package mcp

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"glitched-nova/internal/protocol"
)

// MCPServerSpec is the unified transport-agnostic MCP server configuration
// consumed by both Codex CLI (`-c mcp_servers.*`) and Claude Code (`--mcp-config`).
type MCPServerSpec struct {
	crewCoordination bool

	Transport protocol.MCPTransport `json:"transport,omitempty"`
	Command   string                `json:"command,omitempty"`
	Args      []string              `json:"args,omitempty"`
	Cwd       string                `json:"cwd,omitempty"`
	Env       map[string]string     `json:"env,omitempty"`
	URL       string                `json:"url,omitempty"`
	Headers   map[string]string     `json:"headers,omitempty"`
}

// BuiltinNovaServerSpec builds the stdio MCPServerSpec for Nova's built-in
// `nova mcp` server pinned to the given daemon dataDir, threadID, and projectID.
func BuiltinNovaServerSpec(novaBinary, dataDir, threadID, projectID string) MCPServerSpec {
	args := []string{"mcp"}
	if d := strings.TrimSpace(dataDir); d != "" {
		args = append(args, "--data-dir", d)
	}
	if t := strings.TrimSpace(threadID); t != "" {
		args = append(args, "--thread", t)
	}
	if p := strings.TrimSpace(projectID); p != "" {
		args = append(args, "--project", p)
	}
	return MCPServerSpec{
		Transport: protocol.MCPTransportStdio,
		Command:   strings.TrimSpace(novaBinary),
		Args:      args,
	}
}

// WithCrewCoordination lets a full-access Captain use the hub's scoped crew
// tools while Codex itself runs read-only. Never grant the generic dispatcher.
func (s MCPServerSpec) WithCrewCoordination() MCPServerSpec {
	s.crewCoordination = true
	return s
}

// BuiltinBrowserServerSpec builds the stdio MCPServerSpec for Nova's built-in
// `nova browser-mcp` bridge pinned to the given dataDir and threadID.
func BuiltinBrowserServerSpec(novaBinary, dataDir, threadID string) MCPServerSpec {
	args := []string{"browser-mcp"}
	if d := strings.TrimSpace(dataDir); d != "" {
		args = append(args, "-dir", d)
	}
	if t := strings.TrimSpace(threadID); t != "" {
		args = append(args, "-thread", t)
	}
	return MCPServerSpec{
		Transport: protocol.MCPTransportStdio,
		Command:   strings.TrimSpace(novaBinary),
		Args:      args,
	}
}

// SpecFromProtocol converts a stored protocol.MCPServer into a unified MCPServerSpec.
// It returns ok=false when the server has neither a valid command nor URL for its transport.
func SpecFromProtocol(srv protocol.MCPServer) (MCPServerSpec, bool) {
	spec := MCPServerSpec{
		Transport: srv.Transport,
		Command:   strings.TrimSpace(srv.Command),
		Args:      append([]string(nil), srv.Args...),
		Cwd:       strings.TrimSpace(srv.Cwd),
		URL:       strings.TrimSpace(srv.URL),
	}
	if len(srv.Env) > 0 {
		spec.Env = make(map[string]string, len(srv.Env))
		for k, v := range srv.Env {
			spec.Env[k] = v
		}
	}
	if len(srv.Headers) > 0 {
		spec.Headers = make(map[string]string, len(srv.Headers))
		for k, v := range srv.Headers {
			spec.Headers[k] = v
		}
	}
	if !spec.isValid() {
		return MCPServerSpec{}, false
	}
	return spec, true
}

func (s MCPServerSpec) effectiveTransport() protocol.MCPTransport {
	switch s.Transport {
	case protocol.MCPTransportHTTP, protocol.MCPTransportSSE:
		return s.Transport
	case protocol.MCPTransportStdio:
		return protocol.MCPTransportStdio
	default:
		if strings.TrimSpace(s.Command) == "" && strings.TrimSpace(s.URL) != "" {
			return protocol.MCPTransportHTTP
		}
		return protocol.MCPTransportStdio
	}
}

func (s MCPServerSpec) isValid() bool {
	switch s.effectiveTransport() {
	case protocol.MCPTransportHTTP, protocol.MCPTransportSSE:
		return strings.TrimSpace(s.URL) != ""
	default:
		return strings.TrimSpace(s.Command) != ""
	}
}

// CodexMCPConfigArgs formats unified stdio and HTTP/SSE MCP server specs into
// deterministic, TOML-safe `-c mcp_servers.<safeName>.<field>=<tomlValue>` CLI
// arguments for `codex app-server`.
func CodexMCPConfigArgs(servers map[string]MCPServerSpec) []string {
	if len(servers) == 0 {
		return nil
	}

	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)

	usedSafe := make(map[string]int, len(names))
	var out []string

	for _, rawName := range names {
		spec := servers[rawName]
		if !spec.isValid() {
			continue
		}
		safeName := sanitizeTOMLServerName(rawName)
		if safeName == "" {
			continue
		}
		if count := usedSafe[safeName]; count > 0 {
			usedSafe[safeName] = count + 1
			safeName = fmt.Sprintf("%s_%d", safeName, count+1)
		} else {
			usedSafe[safeName] = 1
		}

		prefix := "mcp_servers." + safeName + "."
		if spec.crewCoordination {
			for _, name := range []string{"captain_status", "crew_list", "crew_spawn", "crew_read", "crew_wait", "message_agent", "thread_get", "thread_read_item", "tool_search", "todos_get", "todos_set"} {
				out = append(out, "-c", prefix+"tools."+name+`.approval_mode="approve"`)
			}
		}
		switch spec.effectiveTransport() {
		case protocol.MCPTransportHTTP, protocol.MCPTransportSSE:
			out = append(out, "-c", prefix+"url="+formatTOMLString(strings.TrimSpace(spec.URL)))
			if len(spec.Headers) > 0 {
				out = append(out, "-c", prefix+"http_headers="+formatTOMLInlineTable(spec.Headers))
			}

		default:
			out = append(out, "-c", prefix+"command="+formatTOMLString(strings.TrimSpace(spec.Command)))
			if len(spec.Args) > 0 {
				out = append(out, "-c", prefix+"args="+formatTOMLStringArray(spec.Args))
			}
			if cwd := strings.TrimSpace(spec.Cwd); cwd != "" {
				out = append(out, "-c", prefix+"cwd="+formatTOMLString(cwd))
			}
			if len(spec.Env) > 0 {
				out = append(out, "-c", prefix+"env="+formatTOMLInlineTable(spec.Env))
			}
		}
	}
	return out
}

// ClaudeMCPConfigJSON formats the unified MCP server set into Claude Code's
// `--mcp-config` JSON format (`{"mcpServers": {...}}`).
func ClaudeMCPConfigJSON(servers map[string]MCPServerSpec) ([]byte, error) {
	mcpMap := make(map[string]map[string]any, len(servers))

	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, rawName := range names {
		name := strings.TrimSpace(rawName)
		if name == "" {
			continue
		}
		spec := servers[rawName]
		if !spec.isValid() {
			continue
		}

		switch spec.effectiveTransport() {
		case protocol.MCPTransportHTTP, protocol.MCPTransportSSE:
			entry := map[string]any{
				"type": string(spec.effectiveTransport()),
				"url":  strings.TrimSpace(spec.URL),
			}
			if len(spec.Headers) > 0 {
				entry["headers"] = spec.Headers
			}
			mcpMap[name] = entry

		default:
			entry := map[string]any{
				"command": strings.TrimSpace(spec.Command),
			}
			if len(spec.Args) > 0 {
				entry["args"] = spec.Args
			}
			if cwd := strings.TrimSpace(spec.Cwd); cwd != "" {
				entry["cwd"] = cwd
			}
			if len(spec.Env) > 0 {
				entry["env"] = spec.Env
			}
			mcpMap[name] = entry
		}
	}

	raw, err := json.MarshalIndent(map[string]any{"mcpServers": mcpMap}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal claude mcp config: %w", err)
	}
	raw = append(raw, '\n')
	return raw, nil
}

// sanitizeTOMLServerName converts an arbitrary MCP server name into a valid
// Codex MCP server identifier and TOML bare key matching ^[A-Za-z0-9_-]+$.
func sanitizeTOMLServerName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if isTOMLBareRune(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func isTOMLBareRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
}

func isTOMLBareKey(k string) bool {
	if k == "" {
		return false
	}
	for _, r := range k {
		if !isTOMLBareRune(r) {
			return false
		}
	}
	return true
}

func formatTOMLKey(k string) string {
	if isTOMLBareKey(k) {
		return k
	}
	return formatTOMLString(k)
}

// formatTOMLString encodes s as a TOML v1.0.0 basic string literal.
func formatTOMLString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func formatTOMLStringArray(items []string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(formatTOMLString(item))
	}
	b.WriteByte(']')
	return b.String()
}

func formatTOMLInlineTable(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(formatTOMLKey(k))
		b.WriteString(" = ")
		b.WriteString(formatTOMLString(m[k]))
	}
	b.WriteByte('}')
	return b.String()
}
