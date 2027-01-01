package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// registerMultiHostTools registers Nova MCP tools for cross-machine and
// BYOA/K sandbox discovery and lifecycle management. Every tool invokes only
// ScopeAgent-allowed daemon RPCs and strictly redacts credentials, tokens,
// network addresses, and internal URLs from responses.
func (s *Server) registerMultiHostTools() {
	s.registerTool(
		"host_list",
		"List available Nova hosts (local machine, paired remote machines, and managed sandboxes) with redacted status, platform, and capability summaries. `crewMachines` are the machines that a Captain and its crew can start crew on with crew_spawn and host_id; on a VM, other tools can't use them. One marked `notMadeForCrew` is a VM with a purpose of its own: name it only when the task calls for that VM.",
		objSchema(map[string]any{
			"kind": enumSchema("string", "Optional host kind filter.", "local", "machine", "sandbox"),
		}),
		s.handleHostList,
	)

	s.registerTool(
		"sandbox_providers",
		"List available BYOA/K sandbox providers with configuration status, capabilities, and compute sizes (credentials are never exposed).",
		objSchema(map[string]any{}),
		s.handleSandboxProviders,
	)

	s.registerTool(
		"sandbox_list",
		"List existing managed sandboxes with provider, status, and linked host ID.",
		objSchema(map[string]any{
			"provider_id": enumSchema("string", "Optional sandbox provider ID filter.", "boat", "instabox", "docker"),
			"providerId":  enumSchema("string", "Alias for provider_id.", "boat", "instabox", "docker"),
			"refresh":     boolSchema("Refresh live state from sandbox providers when true."),
		}),
		s.handleSandboxList,
	)

	s.registerTool(
		"sandbox_create",
		"Provision a new managed sandbox host on demand using a configured BYOA/K sandbox provider.",
		objSchema(map[string]any{
			"provider_id": enumSchema("string", "Sandbox provider ID.", "boat", "instabox", "docker"),
			"providerId":  enumSchema("string", "Alias for provider_id.", "boat", "instabox", "docker"),
			"name":        strSchema("Optional human-readable name for the sandbox."),
			"size":        strSchema("Optional compute size tier ID (e.g. 'small', 'default', 'large', 'xlarge')."),
			"image":       strSchema("Optional base container/VM image identifier."),
			"repo_url":    strSchema("Optional git repository URL to clone inside the sandbox."),
			"repoUrl":     strSchema("Alias for repo_url."),
			"snapshot_id": strSchema("Optional snapshot ID to boot from."),
			"snapshotId":  strSchema("Alias for snapshot_id."),
			"ephemeral":   boolSchema("Mark the sandbox as ephemeral when true."),
		}, "provider_id"),
		s.handleSandboxCreate,
	)

	s.registerTool(
		"sandbox_start",
		"Start or resume a stopped managed sandbox by sandbox ID or host ID.",
		objSchema(map[string]any{
			"sandbox_id":  strSchema("Target sandbox ID to start."),
			"sandboxId":   strSchema("Alias for sandbox_id."),
			"id":          strSchema("Alias for sandbox_id."),
			"host_id":     strSchema("Optional linked host ID for the sandbox."),
			"hostId":      strSchema("Alias for host_id."),
			"provider_id": enumSchema("string", "Optional sandbox provider ID.", "boat", "instabox", "docker"),
			"providerId":  enumSchema("string", "Alias for provider_id.", "boat", "instabox", "docker"),
		}),
		s.handleSandboxStart,
	)

	s.registerTool(
		"sandbox_stop",
		"Stop (pause) a running managed sandbox by sandbox ID or host ID.",
		objSchema(map[string]any{
			"sandbox_id":  strSchema("Target sandbox ID to stop."),
			"sandboxId":   strSchema("Alias for sandbox_id."),
			"id":          strSchema("Alias for sandbox_id."),
			"host_id":     strSchema("Optional linked host ID for the sandbox."),
			"hostId":      strSchema("Alias for host_id."),
			"provider_id": enumSchema("string", "Optional sandbox provider ID.", "boat", "instabox", "docker"),
			"providerId":  enumSchema("string", "Alias for provider_id.", "boat", "instabox", "docker"),
		}),
		s.handleSandboxStop,
	)
}

// --- Redacted Host & Sandbox Response Types ---

type hostSandboxSummary struct {
	ProviderID   protocol.SandboxProviderID `json:"providerId"`
	SandboxID    string                     `json:"sandboxId"`
	SandboxState string                     `json:"sandboxState,omitempty"`
	Size         string                     `json:"size,omitempty"`
	Image        string                     `json:"image,omitempty"`
	Ephemeral    bool                       `json:"ephemeral,omitempty"`
	SettingUp    bool                       `json:"settingUp,omitempty"` // takes no other work yet
}

type hostSummary struct {
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	Kind            protocol.HostKind   `json:"kind"`
	Status          protocol.HostStatus `json:"status"`
	IsLocal         bool                `json:"isLocal,omitempty"`
	NotMadeForCrew  bool                `json:"notMadeForCrew,omitempty"`
	Platform        string              `json:"platform,omitempty"`
	Arch            string              `json:"arch,omitempty"`
	Version         string              `json:"version,omitempty"`
	Capabilities    []string            `json:"capabilities,omitempty"`
	Providers       []string            `json:"providers,omitempty"`
	Models          []string            `json:"models,omitempty"`
	ActiveRuns      int                 `json:"activeRuns,omitempty"`
	ActiveTerminals int                 `json:"activeTerminals,omitempty"`
	LatencyMs       int64               `json:"latencyMs,omitempty"`
	Sandbox         *hostSandboxSummary `json:"sandbox,omitempty"`
}

type hostListResponse struct {
	Hosts []hostSummary `json:"hosts"`
	// Of the hub, which can be another machine.
	CrewMachines      []hostSummary `json:"crewMachines,omitempty"`
	CrewMachinesError string        `json:"crewMachinesError,omitempty"`
}

type sandboxProviderSummary struct {
	ID           protocol.SandboxProviderID   `json:"id"`
	Name         string                       `json:"name"`
	Description  string                       `json:"description,omitempty"`
	Available    bool                         `json:"available"`
	Configured   bool                         `json:"configured"`
	Capabilities protocol.SandboxCapabilities `json:"capabilities"`
	Sizes        []protocol.SandboxSizeSpec   `json:"sizes,omitempty"`
}

type sandboxProvidersResponse struct {
	Providers []sandboxProviderSummary `json:"providers"`
}

type sandboxSummary struct {
	ID         string                     `json:"id"`
	ProviderID protocol.SandboxProviderID `json:"providerId"`
	HostID     string                     `json:"hostId,omitempty"`
	Name       string                     `json:"name,omitempty"`
	Status     string                     `json:"status"`
	Size       string                     `json:"size,omitempty"`
	Image      string                     `json:"image,omitempty"`
	Platform   string                     `json:"platform,omitempty"`
	Arch       string                     `json:"arch,omitempty"`
	WorkDir    string                     `json:"workDir,omitempty"`
	CreatedAt  time.Time                  `json:"createdAt,omitempty"`
	UpdatedAt  time.Time                  `json:"updatedAt,omitempty"`
}

type sandboxListResponse struct {
	Sandboxes []sandboxSummary `json:"sandboxes"`
}

type sandboxCreateResponse struct {
	Sandbox sandboxSummary `json:"sandbox"`
	Host    *hostSummary   `json:"host,omitempty"`
}

type sandboxStopResponse struct {
	OK        bool   `json:"ok"`
	SandboxID string `json:"sandboxId,omitempty"`
	HostID    string `json:"hostId,omitempty"`
}

func summarizeHost(h protocol.Host) hostSummary {
	var caps []string
	var providers []string
	var models []string
	seenProv := make(map[string]bool)
	seenModel := make(map[string]bool)

	for _, rawCap := range h.Capabilities {
		c := strings.TrimSpace(rawCap)
		if c == "" {
			continue
		}
		caps = append(caps, c)
		if prov, ok := strings.CutPrefix(c, "provider:"); ok {
			prov = strings.TrimSpace(prov)
			if prov != "" && !seenProv[prov] {
				seenProv[prov] = true
				providers = append(providers, prov)
			}
		} else if model, ok := strings.CutPrefix(c, "model:"); ok {
			model = strings.TrimSpace(model)
			if model != "" && !seenModel[model] {
				seenModel[model] = true
				models = append(models, model)
			}
		}
	}

	var sbx *hostSandboxSummary
	if h.Sandbox != nil {
		sbx = &hostSandboxSummary{
			ProviderID:   h.Sandbox.ProviderID,
			SandboxID:    h.Sandbox.SandboxID,
			SandboxState: h.Sandbox.SandboxState,
			Size:         h.Sandbox.Size,
			Image:        h.Sandbox.Image,
			Ephemeral:    h.Sandbox.Ephemeral,
			SettingUp:    h.Sandbox.SettingUp,
		}
	}

	return hostSummary{
		ID:              h.ID,
		Name:            h.Name,
		Kind:            h.Kind,
		Status:          h.Status,
		IsLocal:         h.IsLocal,
		NotMadeForCrew:  h.NotMadeForCrew,
		Platform:        h.Platform,
		Arch:            h.Arch,
		Version:         h.Version,
		Capabilities:    caps,
		Providers:       providers,
		Models:          models,
		ActiveRuns:      h.ActiveRuns,
		ActiveTerminals: h.ActiveTerminals,
		LatencyMs:       h.LatencyMs,
		Sandbox:         sbx,
	}
}

func summarizeSandboxProvider(p protocol.SandboxProviderInfo) sandboxProviderSummary {
	var sizes []protocol.SandboxSizeSpec
	if len(p.Capabilities.Sizes) > 0 {
		sizes = append([]protocol.SandboxSizeSpec(nil), p.Capabilities.Sizes...)
	}
	caps := p.Capabilities
	if len(p.Capabilities.PreinstalledAgents) > 0 {
		caps.PreinstalledAgents = append([]string(nil), p.Capabilities.PreinstalledAgents...)
	}
	caps.Sizes = sizes

	return sandboxProviderSummary{
		ID:           p.ID,
		Name:         p.Name,
		Description:  p.Description,
		Available:    p.Available,
		Configured:   p.Credentials.Configured,
		Capabilities: caps,
		Sizes:        sizes,
	}
}

func summarizeSandbox(inst protocol.SandboxInstance) sandboxSummary {
	return sandboxSummary{
		ID:         inst.ID,
		ProviderID: inst.ProviderID,
		HostID:     inst.HostID,
		Name:       inst.Name,
		Status:     inst.State,
		Size:       inst.Size,
		Image:      inst.Image,
		Platform:   inst.Platform,
		Arch:       inst.Arch,
		WorkDir:    inst.WorkDir,
		CreatedAt:  inst.CreatedAt,
		UpdatedAt:  inst.UpdatedAt,
	}
}

func parseHostKind(raw string) (protocol.HostKind, error) {
	k := strings.TrimSpace(raw)
	if k == "" {
		return "", nil
	}
	switch protocol.HostKind(k) {
	case protocol.HostKindLocal, protocol.HostKindMachine, protocol.HostKindSandbox:
		return protocol.HostKind(k), nil
	default:
		return "", errInvalidArgs("kind %q must be one of local, machine, sandbox", k)
	}
}

func parseSandboxProviderID(raw string, allowEmpty bool) (protocol.SandboxProviderID, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		if allowEmpty {
			return "", nil
		}
		return "", errInvalidArgs("provider_id is required")
	}
	switch protocol.SandboxProviderID(p) {
	case protocol.SandboxProviderBoat,
		protocol.SandboxProviderInstaBox,
		protocol.SandboxProviderDocker:
		return protocol.SandboxProviderID(p), nil
	default:
		return "", errInvalidArgs("provider_id %q must be one of boat, instabox, docker", p)
	}
}

// --- Host & Sandbox Tool Handlers ---

func (s *Server) handleHostList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Kind string `json:"kind"`
	}](raw)
	if err != nil {
		return nil, err
	}
	kind, err := parseHostKind(args.Kind)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	res, err := s.client.HostList(ctx, protocol.HostListParams{
		Kind:            kind,
		IncludeDisabled: false,
	})
	if err != nil {
		return nil, err
	}

	hosts := make([]hostSummary, 0)
	if res != nil {
		for _, h := range res.Hosts {
			if !h.Enabled && !h.IsLocal {
				continue
			}
			hosts = append(hosts, summarizeHost(h))
		}
	}
	out := hostListResponse{Hosts: hosts}
	if crew, err := s.client.HostList(ctx, protocol.HostListParams{Kind: kind, ForCrew: true}); err != nil {
		out.CrewMachinesError = err.Error()
	} else if crew != nil {
		for _, h := range crew.Hosts {
			out.CrewMachines = append(out.CrewMachines, summarizeHost(h))
		}
	}
	return out, nil
}

func (s *Server) handleSandboxProviders(ctx context.Context, _ json.RawMessage) (any, error) {
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	res, err := s.client.SandboxProviders(ctx)
	if err != nil {
		return nil, err
	}
	providers := make([]sandboxProviderSummary, 0)
	if res != nil {
		for _, p := range res.Providers {
			providers = append(providers, summarizeSandboxProvider(p))
		}
	}
	return sandboxProvidersResponse{Providers: providers}, nil
}

func (s *Server) handleSandboxList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ProviderSnake string `json:"provider_id"`
		ProviderCamel string `json:"providerId"`
		Refresh       bool   `json:"refresh"`
	}](raw)
	if err != nil {
		return nil, err
	}
	providerID, err := parseSandboxProviderID(firstNonEmptyStr(args.ProviderSnake, args.ProviderCamel), true)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	res, err := s.client.SandboxList(ctx, protocol.SandboxListParams{
		ProviderID: providerID,
		Refresh:    args.Refresh,
	})
	if err != nil {
		return nil, err
	}

	sandboxes := make([]sandboxSummary, 0)
	if res != nil {
		for _, inst := range res.Sandboxes {
			sandboxes = append(sandboxes, summarizeSandbox(inst))
		}
	}
	return sandboxListResponse{Sandboxes: sandboxes}, nil
}

func (s *Server) handleSandboxCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ProviderSnake string `json:"provider_id"`
		ProviderCamel string `json:"providerId"`
		Name          string `json:"name"`
		Size          string `json:"size"`
		Image         string `json:"image"`
		RepoSnake     string `json:"repo_url"`
		RepoCamel     string `json:"repoUrl"`
		SnapSnake     string `json:"snapshot_id"`
		SnapCamel     string `json:"snapshotId"`
		Ephemeral     bool   `json:"ephemeral"`
	}](raw)
	if err != nil {
		return nil, err
	}
	providerID, err := parseSandboxProviderID(firstNonEmptyStr(args.ProviderSnake, args.ProviderCamel), false)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	res, err := s.client.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID: providerID,
		Name:       strings.TrimSpace(args.Name),
		Size:       strings.TrimSpace(args.Size),
		Image:      strings.TrimSpace(args.Image),
		RepoURL:    firstNonEmptyStr(args.RepoSnake, args.RepoCamel),
		SnapshotID: firstNonEmptyStr(args.SnapSnake, args.SnapCamel),
		Ephemeral:  args.Ephemeral,
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return sandboxCreateResponse{}, nil
	}

	out := sandboxCreateResponse{
		Sandbox: summarizeSandbox(res.Sandbox),
	}
	if res.Host != nil {
		hs := summarizeHost(*res.Host)
		out.Host = &hs
	}
	return out, nil
}

func (s *Server) handleSandboxStart(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		SandboxSnake  string `json:"sandbox_id"`
		SandboxCamel  string `json:"sandboxId"`
		ID            string `json:"id"`
		HostSnake     string `json:"host_id"`
		HostCamel     string `json:"hostId"`
		ProviderSnake string `json:"provider_id"`
		ProviderCamel string `json:"providerId"`
	}](raw)
	if err != nil {
		return nil, err
	}
	sandboxID := firstNonEmptyStr(args.SandboxSnake, args.SandboxCamel, args.ID)
	hostID := firstNonEmptyStr(args.HostSnake, args.HostCamel)
	if sandboxID == "" && hostID == "" {
		return nil, errInvalidArgs("sandbox_id or host_id is required")
	}
	providerID, err := parseSandboxProviderID(firstNonEmptyStr(args.ProviderSnake, args.ProviderCamel), true)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	inst, err := s.client.SandboxStart(ctx, protocol.SandboxActionParams{
		ProviderID: providerID,
		SandboxID:  sandboxID,
		HostID:     hostID,
	})
	if err != nil {
		return nil, err
	}
	if inst == nil {
		return sandboxSummary{ID: sandboxID, HostID: hostID, ProviderID: providerID}, nil
	}
	return summarizeSandbox(*inst), nil
}

func (s *Server) handleSandboxStop(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		SandboxSnake  string `json:"sandbox_id"`
		SandboxCamel  string `json:"sandboxId"`
		ID            string `json:"id"`
		HostSnake     string `json:"host_id"`
		HostCamel     string `json:"hostId"`
		ProviderSnake string `json:"provider_id"`
		ProviderCamel string `json:"providerId"`
	}](raw)
	if err != nil {
		return nil, err
	}
	sandboxID := firstNonEmptyStr(args.SandboxSnake, args.SandboxCamel, args.ID)
	hostID := firstNonEmptyStr(args.HostSnake, args.HostCamel)
	if sandboxID == "" && hostID == "" {
		return nil, errInvalidArgs("sandbox_id or host_id is required")
	}
	providerID, err := parseSandboxProviderID(firstNonEmptyStr(args.ProviderSnake, args.ProviderCamel), true)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	res, err := s.client.SandboxStop(ctx, protocol.SandboxActionParams{
		ProviderID: providerID,
		SandboxID:  sandboxID,
		HostID:     hostID,
	})
	if err != nil {
		return nil, err
	}
	ok := true
	if res != nil {
		ok = res.OK
	}
	return sandboxStopResponse{
		OK:        ok,
		SandboxID: sandboxID,
		HostID:    hostID,
	}, nil
}

// --- Target Host Validation & Downward Permission Ceiling Helpers ---

// resolveTargetHost validates a requested host ID (or unique case-insensitive
// host display name / "local" alias) via host.list and ensures the host is
// enabled and reachable.
func (s *Server) resolveTargetHost(ctx context.Context, ref string) (*protocol.Host, error) {
	host, err := s.findHost(ctx, ref, false)
	if err != nil || host == nil {
		return nil, err
	}
	return host, checkReachable(*host)
}

func checkReachable(h protocol.Host) error {
	if !isHostReachable(h) {
		return fmt.Errorf("host %q (%s) is not reachable (status: %s)", h.Name, h.ID, h.Status)
	}
	return nil
}

// findHost finds a machine by ID or unique name. With forCrew, a thread on a
// VM looks among the hub's machines, where 'local' is the hub itself.
func (s *Server) findHost(ctx context.Context, ref string, forCrew bool) (*protocol.Host, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, nil
	}
	var res *protocol.HostListResult
	var err error
	if forCrew {
		res, err = s.client.HostList(ctx, protocol.HostListParams{ForCrew: true})
	}
	var hosts []protocol.Host
	if err == nil {
		if res != nil {
			hosts = res.Hosts
		}
		res, err = s.client.HostList(ctx, protocol.HostListParams{IncludeDisabled: false})
	}
	if err != nil {
		return nil, fmt.Errorf("list hosts to validate %q: %w", ref, err)
	}
	if res != nil {
		known := hosts
		for _, h := range res.Hosts {
			// The local one of a VM isn't the hub's. The hub says why crew can't use the others.
			if len(known) == 0 || (!h.IsLocal && !slices.ContainsFunc(known, func(k protocol.Host) bool { return k.ID == h.ID })) {
				hosts = append(hosts, h)
			}
		}
	}

	var matched *protocol.Host
	for i := range hosts {
		if hosts[i].ID == ref {
			matched = &hosts[i]
			break
		}
	}
	if matched == nil && strings.EqualFold(ref, "local") {
		for i := range hosts {
			if hosts[i].IsLocal || hosts[i].Kind == protocol.HostKindLocal || strings.EqualFold(hosts[i].ID, "local") {
				matched = &hosts[i]
				break
			}
		}
	}
	if matched == nil {
		var nameMatches []protocol.Host
		for _, h := range hosts {
			if strings.EqualFold(strings.TrimSpace(h.Name), ref) {
				nameMatches = append(nameMatches, h)
			}
		}
		switch len(nameMatches) {
		case 1:
			m := nameMatches[0]
			matched = &m
		case 0:
		default:
			ids := make([]string, 0, len(nameMatches))
			for _, m := range nameMatches {
				ids = append(ids, m.ID)
			}
			return nil, fmt.Errorf("ambiguous host name %q matches multiple hosts (%s); specify an exact host_id", ref, strings.Join(ids, ", "))
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("host %q not found", ref)
	}
	if !matched.Enabled && !matched.IsLocal {
		return nil, fmt.Errorf("host %q (%s) is disabled", matched.Name, matched.ID)
	}
	return matched, nil
}

func isHostReachable(h protocol.Host) bool {
	switch h.Status {
	case protocol.HostStatusOnline:
		return true
	case "":
		return h.IsLocal || h.Kind == protocol.HostKindLocal
	case protocol.HostStatusStopped:
		// Managed sandboxes support transparent wake-on-demand via the Hub.
		return h.Kind == protocol.HostKindSandbox
	default:
		return false
	}
}

func isSameHost(currentHostID string, target protocol.Host) bool {
	cur := strings.TrimSpace(currentHostID)
	if cur == "" || strings.EqualFold(cur, "local") {
		return target.IsLocal || target.Kind == protocol.HostKindLocal || target.ID == "" || strings.EqualFold(target.ID, "local")
	}
	return cur == target.ID
}

// permissionModeRank orders Nova permission modes from least privileged (0)
// to most privileged (3) for downward-only ceiling enforcement:
//
//	plan (0) < supervised/ask (1) < auto_edit (2) < full_access (3)
func permissionModeRank(mode protocol.PermissionMode) (int, protocol.PermissionMode, bool) {
	switch strings.ToLower(strings.TrimSpace(string(mode))) {
	case string(protocol.PermissionPlan):
		return 0, protocol.PermissionPlan, true
	case "", string(protocol.PermissionSupervised), "ask":
		return 1, protocol.PermissionSupervised, true
	case string(protocol.PermissionAutoEdit):
		return 2, protocol.PermissionAutoEdit, true
	case string(protocol.PermissionFullAccess):
		return 3, protocol.PermissionFullAccess, true
	default:
		return 0, mode, false
	}
}

// enforcePermissionCeiling ensures a child subagent or crew member cannot
// escalate above the calling parent thread's effective PermissionMode.
func enforcePermissionCeiling(parentMode, requestedMode protocol.PermissionMode) error {
	if strings.TrimSpace(string(requestedMode)) == "" {
		return nil
	}
	parentRank, normParent, parentOK := permissionModeRank(parentMode)
	reqRank, normReq, reqOK := permissionModeRank(requestedMode)
	if !reqOK {
		return errInvalidArgs("permission_mode %q is invalid", requestedMode)
	}
	if !parentOK {
		return fmt.Errorf("permission escalation denied: unrecognized parent thread permission_mode %q", parentMode)
	}
	if reqRank > parentRank {
		return fmt.Errorf("permission escalation denied: requested permission_mode %q exceeds parent thread ceiling %q", normReq, normParent)
	}
	return nil
}
