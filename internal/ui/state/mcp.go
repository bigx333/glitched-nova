package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"glitched-nova/internal/protocol"
)

type MCPTemplate struct {
	Name        string
	Description string
	Transport   protocol.MCPTransport
	Command     string
	Args        []string
	URL         string
}

var MCPTemplates = []MCPTemplate{
	{Name: "Filesystem", Description: "Safe sandboxed read/write access to local project directories.", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-filesystem", "."}},
	{Name: "GitHub", Description: "Issues, pull requests, and repository search via local token.", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github"}},
	{Name: "Playwright", Description: "Headless browser inspection, screenshots, and UI verification.", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@playwright/mcp@latest"}},
	{Name: "PostgreSQL", Description: "Read-only schema inspection and local SQL queries.", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-postgres"}},
}

func (s *AppState) MCPServerByID(id string) (protocol.MCPServer, bool) {
	for _, srv := range s.MCPServers {
		if srv.ID == id {
			return srv, true
		}
	}
	return protocol.MCPServer{}, false
}

// Matches reports whether a template has the words looked for.
func (t MCPTemplate) Matches(query string) bool {
	return MatchesQuery(query, t.Name, t.Description, t.Command, strings.Join(t.Args, " "))
}

// MatchesMCPServer reports whether a server has the words looked for.
func MatchesMCPServer(query string, srv protocol.MCPServer) bool {
	fields := []string{srv.Name, srv.Command, strings.Join(srv.Args, " "), srv.URL, string(srv.Transport)}
	for _, t := range srv.Tools {
		fields = append(fields, t.Name)
	}
	return MatchesQuery(query, fields...)
}

func (s *AppState) upsertMCPServer(srv protocol.MCPServer) {
	for i := range s.MCPServers {
		if s.MCPServers[i].ID == srv.ID {
			s.MCPServers[i] = srv
			return
		}
	}
	s.MCPServers = append(s.MCPServers, srv)
}

func (s *AppState) ProbeMCPServer(sid string) {
	srvName := sid
	for i := range s.MCPServers {
		if s.MCPServers[i].ID == sid {
			s.MCPServers[i].Status = "connecting"
			s.MCPServers[i].LastError = ""
			if s.MCPServers[i].Name != "" {
				srvName = s.MCPServers[i].Name
			}
			break
		}
	}
	s.Touch(DomainData)
	var probed protocol.MCPServer
	s.askHub(func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodMCPProbe, protocol.IDParams{ID: sid}, &probed)
	}, func(err error) {
		if err != nil {
			for i := range s.MCPServers {
				if s.MCPServers[i].ID == sid {
					s.MCPServers[i].Status = "error"
					s.MCPServers[i].LastError = err.Error()
					break
				}
			}
			s.Touch(DomainData)
			s.PushToast(ToastError, "MCP probe failed", srvName+": "+err.Error())
			return
		}
		for i := range s.MCPServers {
			if s.MCPServers[i].ID == sid {
				if probed.Status != "" {
					s.MCPServers[i].Status = probed.Status
				} else if probed.LastError != "" {
					s.MCPServers[i].Status = "error"
				} else {
					s.MCPServers[i].Status = "disconnected"
				}
				s.MCPServers[i].LastError = probed.LastError
				s.MCPServers[i].Tools = probed.Tools
				if probed.Instructions != "" {
					s.MCPServers[i].Instructions = probed.Instructions
				}
				srvName = nonEmpty(s.MCPServers[i].Name, srvName)
				break
			}
		}
		s.Touch(DomainData)
		if probed.Status == "error" || probed.LastError != "" {
			s.PushToast(ToastError, "MCP probe error", srvName+": "+nonEmpty(probed.LastError, "server error"))
			return
		}
		s.PushToast(ToastSuccess, "MCP probed", fmt.Sprintf("%s: %s (%d tools)", srvName, nonEmpty(probed.Status, "disconnected"), len(probed.Tools)))
	})
}

// MCPStatus is the status of a server in a word. One that is off keeps the
// status of its last use.
func MCPStatus(srv protocol.MCPServer) string {
	if !srv.Enabled {
		return "off"
	}
	return nonEmpty(srv.Status, "disconnected")
}

// MCPToggling names the switching of a server among the calls under way.
func MCPToggling(id string) string { return "toggle-" + id }

// ToggleMCPServer switches a server on or off for agents, and back if the hub
// refuses. It does nothing while the last switch is under way.
func (s *AppState) ToggleMCPServer(sending *InFlight, id string) {
	find := func() *protocol.MCPServer {
		if i := slices.IndexFunc(s.MCPServers, func(x protocol.MCPServer) bool { return x.ID == id }); i >= 0 {
			return &s.MCPServers[i]
		}
		return nil
	}
	srv := find()
	if srv == nil || s.Backend == nil || sending.Has(MCPToggling(id))() {
		return
	}
	next := !srv.Enabled
	srv.Enabled = next
	s.Touch(DomainData)
	sending.RunOnHub(s, MCPToggling(id), func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodMCPToggle, protocol.MCPToggleParams{ID: id, Enabled: next}, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if srv := find(); srv != nil {
			Back(&srv.Enabled, next, !next)
			s.Touch(DomainData)
		}
		s.PushToast(ToastError, "MCP server not changed", err.Error())
	})
}

// DeleteMCPServer removes a server, and brings it back if the hub refuses.
func (s *AppState) DeleteMCPServer(id string) {
	idx := slices.IndexFunc(s.MCPServers, func(x protocol.MCPServer) bool { return x.ID == id })
	if idx < 0 {
		return
	}
	removed := s.MCPServers[idx]
	s.MCPServers = slices.Delete(slices.Clone(s.MCPServers), idx, idx+1)
	s.Touch(DomainData)
	s.askHub(func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodMCPDelete, protocol.IDParams{ID: id}, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if !slices.ContainsFunc(s.MCPServers, func(x protocol.MCPServer) bool { return x.ID == id }) {
			s.MCPServers = slices.Insert(slices.Clone(s.MCPServers), min(idx, len(s.MCPServers)), removed)
			s.Touch(DomainData)
		}
		s.PushToast(ToastError, "Delete failed", err.Error())
	})
}

// SplitArguments splits a line into arguments as a shell does: quotes and
// backslashes keep a space in one.
func SplitArguments(line string) ([]string, error) {
	var out []string
	var cur strings.Builder
	var quote rune
	inWord, escaped := false, false
	for _, r := range line {
		switch {
		case escaped:
			if quote == '"' && r != '"' && r != '\\' {
				cur.WriteRune('\\')
			}
			cur.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			inWord, escaped = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			inWord, quote = true, r
		case unicode.IsSpace(r):
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			inWord = true
			cur.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("a quote (%c) is not closed", quote)
	}
	if escaped {
		cur.WriteRune('\\')
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}

// MCPDraft is an MCP server as it is typed. Transport is 0 for stdio, 1 for
// HTTP and 2 for SSE.
type MCPDraft struct {
	Name, Command, Args, URL string
	Transport                int
}

// MCPAdding names the adding of a server among the calls under way. Typed or
// from a template, one of a name is added at a time.
func MCPAdding(name string) string { return "add-" + strings.ToLower(strings.TrimSpace(name)) }

// AddMCPServer has the hub keep a server. done is told why it did not, or nil.
func (s *AppState) AddMCPServer(sending *InFlight, d MCPDraft, done func(err error)) {
	name := strings.TrimSpace(d.Name)
	if name == "" {
		return
	}
	transports := []protocol.MCPTransport{protocol.MCPTransportStdio, protocol.MCPTransportHTTP, protocol.MCPTransportSSE}
	tIdx := d.Transport
	if tIdx < 0 || tIdx >= len(transports) {
		tIdx = 0
	}
	req := protocol.MCPServer{Name: name, Scope: "global", Transport: transports[tIdx], Enabled: true, Status: "disconnected"}
	// Only what the transport needs: the other fields may still
	// hold what was typed before it was changed.
	if req.Transport == protocol.MCPTransportStdio {
		args, err := SplitArguments(d.Args)
		if err != nil {
			s.PushToast(ToastWarning, "Check the arguments", err.Error())
			done(err)
			return
		}
		req.Command, req.Args = strings.TrimSpace(d.Command), args
	} else {
		req.URL = strings.TrimSpace(d.URL)
	}
	var saved protocol.MCPServer
	sending.RunOnHub(s, MCPAdding(name), func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodMCPUpsert, req, &saved)
	}, func(err error) {
		if err == nil && saved.ID == "" {
			err = errors.New("daemon returned empty MCP server ID")
		}
		if err != nil {
			s.PushToast(ToastError, "Save MCP server failed", err.Error())
			done(err)
			return
		}
		s.upsertMCPServer(saved)
		done(nil)
		s.Touch(DomainData)
		s.PushToast(ToastSuccess, "MCP server saved", saved.Name)
	})
}

// AddMCPTemplate adds a server made from t and tries it.
func (s *AppState) AddMCPTemplate(sending *InFlight, t MCPTemplate) {
	req := protocol.MCPServer{
		Name:      t.Name,
		Scope:     "global",
		Transport: t.Transport,
		Command:   t.Command,
		Args:      t.Args,
		URL:       t.URL,
		Enabled:   true,
	}
	var saved protocol.MCPServer
	var probed protocol.MCPServer
	var probeErr error
	sending.RunOnHub(s, MCPAdding(t.Name), func(ctx context.Context, hub Backend) error {
		if err := hub.Call(ctx, protocol.MethodMCPUpsert, req, &saved); err != nil {
			return err
		}
		if saved.ID == "" {
			return fmt.Errorf("daemon returned empty MCP server ID")
		}
		probeErr = hub.Call(ctx, protocol.MethodMCPProbe, protocol.IDParams{ID: saved.ID}, &probed)
		return nil
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Add MCP server failed", err.Error())
			return
		}
		result := saved
		if probeErr != nil {
			result.Status = "error"
			result.LastError = probeErr.Error()
		} else if probed.ID != "" || probed.Status != "" || probed.LastError != "" || len(probed.Tools) > 0 {
			if probed.ID == "" {
				probed.ID = saved.ID
			}
			if probed.Name == "" {
				probed.Name = saved.Name
			}
			result = probed
		}
		s.upsertMCPServer(result)
		s.Touch(DomainData)
		if result.Status == "error" || result.LastError != "" {
			s.PushToast(ToastError, "MCP probe failed", nonEmpty(result.LastError, result.Name))
		} else {
			s.PushToast(ToastSuccess, "MCP server ready", fmt.Sprintf("%s (%d tools)", result.Name, len(result.Tools)))
		}
	})
}
