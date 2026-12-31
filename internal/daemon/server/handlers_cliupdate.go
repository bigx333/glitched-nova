package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/cliupdate"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/protocol"
)

const (
	defaultCLIUpdateCheckInitialDelay = 20 * time.Second
	defaultCLIUpdateCheckInterval     = 6 * time.Hour
	cliUpdateFanoutTimeout            = 12 * time.Second
	cliUpdateBGCheckTimeout           = 30 * time.Second
)

// CLIChecker returns the Server's CLI update checker.
func (s *Server) CLIChecker() *cliupdate.Checker {
	s.cliUpdateMu.Lock()
	defer s.cliUpdateMu.Unlock()
	return s.cliChecker
}

// SetCLIChecker replaces the Server's CLI update checker (useful for tests or
// custom lookup wiring).
func (s *Server) SetCLIChecker(ch *cliupdate.Checker) {
	s.cliUpdateMu.Lock()
	s.cliChecker = ch
	s.cliUpdateMu.Unlock()
}

// SetCLIRunUpdate overrides the command runner invoked by provider.updateCLI
// (defaults to cliupdate.RunUpdate when nil).
func (s *Server) SetCLIRunUpdate(fn func(ctx context.Context, command, env []string) (string, error)) {
	s.cliUpdateMu.Lock()
	s.cliRunUpdate = fn
	s.cliUpdateMu.Unlock()
}

func (s *Server) cliUpdateRunner() func(ctx context.Context, command, env []string) (string, error) {
	s.cliUpdateMu.Lock()
	fn := s.cliRunUpdate
	s.cliUpdateMu.Unlock()
	if fn != nil {
		return fn
	}
	return cliupdate.RunUpdate
}

func (s *Server) cliHomeDir() string {
	if strings.TrimSpace(s.cfg.CLIHomeDir) != "" {
		return s.cfg.CLIHomeDir
	}
	home, _ := os.UserHomeDir()
	return home
}

func (s *Server) localCLIHostIdentity() (hostID, hostName string) {
	hostID = hosts.LocalHostIDAlias
	if s.hosts != nil {
		local := s.hosts.LocalHost()
		if strings.TrimSpace(local.ID) != "" {
			hostID = local.ID
		}
		hostName = strings.TrimSpace(local.Name)
	}
	if hostName == "" {
		hostName, _ = os.Hostname()
	}
	if hostName == "" {
		hostName = "This Computer"
	}
	return hostID, hostName
}

func isSupportedCLIProvider(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "claude", "codex", "antigravity":
		return true
	default:
		return false
	}
}

func defaultCLIBinary(providerID string) string {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "claude":
		return "claude"
	case "codex":
		return "codex"
	case "antigravity":
		return "agy"
	default:
		return providerID
	}
}

func cliProviderFolder(providerID string) string {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "claude":
		return strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	case "codex":
		return strings.TrimSpace(os.Getenv("CODEX_HOME"))
	default:
		return ""
	}
}

func cliProviderEnv(providerID string) []string {
	switch strings.ToLower(strings.TrimSpace(providerID)) {
	case "claude":
		if v := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); v != "" {
			return []string{"CLAUDE_CONFIG_DIR=" + v}
		}
	case "codex":
		if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
			return []string{"CODEX_HOME=" + v}
		}
	}
	return nil
}

// extractSemver extracts the first strict SemVer token from a CLI --version
// output line (e.g. "2.1.323 (Claude Code)" -> "2.1.323", "codex-cli 0.170.0" -> "0.170.0").
// If no valid SemVer token is found, the trimmed original string is returned.
func extractSemver(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if _, ok := cliupdate.Newer(trimmed, trimmed); ok {
		return trimmed
	}
	for _, field := range strings.Fields(trimmed) {
		cand := strings.Trim(field, "(),[]")
		if _, ok := cliupdate.Newer(cand, cand); ok {
			return cand
		}
	}
	return trimmed
}

func cliStatusToProtocol(st cliupdate.Status, errMsg string) protocol.CLIUpdateStatus {
	return protocol.CLIUpdateStatus{
		HostID:    st.HostID,
		HostName:  st.HostName,
		Provider:  st.Provider,
		Installed: st.Installed,
		Latest:    st.Latest,
		Checked:   st.Checked,
		Available: st.Available,
		Command:   st.Command,
		Manual:    st.Manual,
		Error:     errMsg,
	}
}

func stampCLIUpdateHost(updates []protocol.CLIUpdateStatus, hostID, hostName string) []protocol.CLIUpdateStatus {
	out := make([]protocol.CLIUpdateStatus, len(updates))
	for i, u := range updates {
		u.HostID = hostID
		if hostName != "" {
			u.HostName = hostName
		}
		out[i] = u
	}
	return out
}

// --- RPC Handlers ---

func (s *Server) handleProviderCheckUpdates(ctx context.Context, req protocol.Request) (any, error) {
	var p protocol.ProviderCheckUpdatesParams
	if len(req.Params) > 0 {
		var err error
		p, err = decodeParams[protocol.ProviderCheckUpdatesParams](req.Params)
		if err != nil {
			return nil, err
		}
	}
	return s.checkCLIUpdates(ctx, p)
}

func (s *Server) checkCLIUpdates(ctx context.Context, p protocol.ProviderCheckUpdatesParams) (protocol.ProviderCheckUpdatesResult, error) {
	targetHost := strings.TrimSpace(p.HostID)

	// Explicit remote host target: forward directly to that peer daemon.
	if s.isRemoteHost(targetHost) {
		var remote protocol.ProviderCheckUpdatesResult
		forward := protocol.ProviderCheckUpdatesParams{
			HostID: hosts.LocalHostIDAlias,
			Force:  p.Force,
		}
		if err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodProviderCheckUpdates, forward, &remote); err != nil {
			return protocol.ProviderCheckUpdatesResult{}, err
		}
		hostName := ""
		if s.hosts != nil {
			if h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: targetHost}); err == nil {
				hostName = h.Name
			}
		}
		remote.Updates = stampCLIUpdateHost(remote.Updates, targetHost, hostName)
		if remote.Updates == nil {
			remote.Updates = []protocol.CLIUpdateStatus{}
		}
		return remote, nil
	}

	// Local-only request (e.g. HostID == "local" or local host UUID): do NOT fan out.
	if targetHost != "" {
		localUpdates := s.checkLocalCLIUpdates(ctx, p.Force)
		if localUpdates == nil {
			localUpdates = []protocol.CLIUpdateStatus{}
		}
		return protocol.ProviderCheckUpdatesResult{Updates: localUpdates}, nil
	}

	// Default Hub fan-out (HostID == ""): check local AND all online remote hosts concurrently.
	remotes := s.onlineRemoteHosts(ctx)
	if len(remotes) == 0 {
		localUpdates := s.checkLocalCLIUpdates(ctx, p.Force)
		if localUpdates == nil {
			localUpdates = []protocol.CLIUpdateStatus{}
		}
		return protocol.ProviderCheckUpdatesResult{Updates: localUpdates}, nil
	}

	fanCtx, cancel := context.WithTimeout(ctx, cliUpdateFanoutTimeout)
	defer cancel()

	var (
		localUpdates []protocol.CLIUpdateStatus
		remoteSlices = make([][]protocol.CLIUpdateStatus, len(remotes))
		wg           sync.WaitGroup
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		localUpdates = s.checkLocalCLIUpdates(fanCtx, p.Force)
	}()

	for i, h := range remotes {
		if !p.Force && h.Sandbox != nil && !managedSandbox(h) {
			continue
		}
		wg.Add(1)
		go func(idx int, host protocol.Host) {
			defer wg.Done()
			var remote protocol.ProviderCheckUpdatesResult
			forward := protocol.ProviderCheckUpdatesParams{
				HostID: hosts.LocalHostIDAlias,
				Force:  p.Force,
			}
			if err := s.proxyTypedRPC(fanCtx, host.ID, protocol.MethodProviderCheckUpdates, forward, &remote); err == nil {
				remoteSlices[idx] = stampCLIUpdateHost(remote.Updates, host.ID, host.Name)
			}
		}(i, h)
	}
	wg.Wait()

	all := make([]protocol.CLIUpdateStatus, 0, len(localUpdates))
	all = append(all, localUpdates...)
	for _, rs := range remoteSlices {
		all = append(all, rs...)
	}
	return protocol.ProviderCheckUpdatesResult{Updates: all}, nil
}

func (s *Server) checkLocalCLIUpdates(ctx context.Context, force bool) []protocol.CLIUpdateStatus {
	if s.registry == nil {
		return nil
	}
	drivers := s.registry.Drivers()
	supported := make([]string, 0, len(drivers))
	for _, id := range drivers {
		if isSupportedCLIProvider(id) {
			supported = append(supported, id)
		}
	}
	if len(supported) == 0 {
		return nil
	}

	// Gather provider probe info (cached when !force, freshly probed when force).
	probeByID := make(map[string]protocol.ProviderInfo, len(supported))
	if !force {
		if cached, err := s.registry.Providers(ctx); err == nil {
			for _, info := range cached {
				probeByID[info.ID] = info
			}
		}
	}

	hostID, hostName := s.localCLIHostIdentity()
	home := s.cliHomeDir()
	checker := s.CLIChecker()
	if checker == nil {
		checker = cliupdate.NewChecker(nil, "")
	}

	results := make([]*protocol.CLIUpdateStatus, len(supported))
	var wg sync.WaitGroup
	for i, id := range supported {
		wg.Add(1)
		go func(idx int, providerID string) {
			defer wg.Done()
			info, ok := probeByID[providerID]
			if force || !ok {
				if probed, err := s.registry.ProbeOne(ctx, providerID); err == nil || probed.ID != "" {
					info = probed
				}
			}
			binPath := strings.TrimSpace(info.BinaryPath)
			if binPath == "" && info.Available {
				if resolved, err := exec.LookPath(defaultCLIBinary(providerID)); err == nil {
					binPath = resolved
				}
			}
			if binPath == "" {
				return
			}
			install := cliupdate.Detect(providerID, binPath, home, cliProviderFolder(providerID), runtime.GOOS, runtime.GOARCH)
			installed := extractSemver(info.Version)
			st := checker.CheckHost(ctx, hostID, hostName, providerID, installed, install, force)
			protoSt := cliStatusToProtocol(st, info.Error)
			results[idx] = &protoSt
		}(i, id)
	}
	wg.Wait()

	out := make([]protocol.CLIUpdateStatus, 0, len(supported))
	for _, st := range results {
		if st != nil {
			out = append(out, *st)
		}
	}
	return out
}

func (s *Server) handleProviderUpdateCLI(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.ProviderUpdateCLIParams](req.Params)
	if err != nil {
		return nil, err
	}
	providerID := strings.ToLower(strings.TrimSpace(p.Provider))
	if providerID == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "provider is required", false)
	}

	targetHost := strings.TrimSpace(p.HostID)
	if s.isRemoteHost(targetHost) {
		var remote protocol.ProviderUpdateCLIResult
		forward := protocol.ProviderUpdateCLIParams{
			HostID:   hosts.LocalHostIDAlias,
			Provider: providerID,
			WhenIdle: p.WhenIdle,
		}
		if err := s.proxyTypedRPC(ctx, targetHost, protocol.MethodProviderUpdateCLI, forward, &remote); err != nil {
			return nil, err
		}
		remote.Status.HostID = targetHost
		if s.hosts != nil {
			if h, herr := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: targetHost}); herr == nil && h.Name != "" {
				remote.Status.HostName = h.Name
			}
		}
		return remote, nil
	}

	if s.registry == nil {
		return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "provider registry unavailable", false)
	}
	if _, err := s.registry.Get(providerID); err != nil {
		return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf("unknown provider %q", providerID), false)
	}

	release, err := s.acquireCLIUpdateLock(ctx, providerID)
	if err != nil {
		return nil, err
	}
	defer release()

	// Refuse immediately if this provider has an active turn unless whenIdle was requested.
	if s.engine != nil && s.engine.ActiveRunCountForProvider(providerID) > 0 {
		if !p.WhenIdle {
			curStatus := s.inspectSingleCLIStatus(ctx, providerID, false)
			return protocol.ProviderUpdateCLIResult{
				Status: curStatus,
				Busy:   true,
				Error:  fmt.Sprintf("%s has an active turn running on this host, so Glitched Nova won't update it right now. Retry with whenIdle to wait for the turn to finish.", cliupdate.Name(providerID)),
			}, nil
		}
		if err := s.waitProviderIdle(ctx, providerID); err != nil {
			return nil, err
		}
	}

	// Re-probe and re-detect install right before running so plans are never stale.
	info, _ := s.registry.ProbeOne(ctx, providerID)
	binPath := strings.TrimSpace(info.BinaryPath)
	if binPath == "" && info.Available {
		if resolved, lookErr := exec.LookPath(defaultCLIBinary(providerID)); lookErr == nil {
			binPath = resolved
		}
	}
	hostID, hostName := s.localCLIHostIdentity()
	if binPath == "" {
		errMsg := fmt.Sprintf("%s is not installed on this host.", cliupdate.Name(providerID))
		return protocol.ProviderUpdateCLIResult{
			Status: protocol.CLIUpdateStatus{
				HostID:   hostID,
				HostName: hostName,
				Provider: providerID,
				Error:    errMsg,
			},
			Error: errMsg,
		}, nil
	}

	home := s.cliHomeDir()
	folder := cliProviderFolder(providerID)
	install := cliupdate.Detect(providerID, binPath, home, folder, runtime.GOOS, runtime.GOARCH)
	installed := extractSemver(info.Version)
	checker := s.CLIChecker()
	if checker == nil {
		checker = cliupdate.NewChecker(nil, "")
	}
	st := checker.CheckHost(ctx, hostID, hostName, providerID, installed, install, false)
	protoSt := cliStatusToProtocol(st, info.Error)

	// NEVER run sudo or unsupported/manual updates automatically.
	if install.Manual != "" {
		return protocol.ProviderUpdateCLIResult{
			Status: protoSt,
			Error:  install.Manual,
		}, nil
	}
	if len(install.Command) == 0 {
		errMsg := fmt.Sprintf("Glitched Nova has no update command for %s.", cliupdate.Name(providerID))
		return protocol.ProviderUpdateCLIResult{
			Status: protoSt,
			Error:  errMsg,
		}, nil
	}

	// If already at or ahead of the known latest version, skip running the updater.
	if _, known := cliupdate.Newer(installed, st.Latest); known && !st.Available && st.Latest != "" {
		return protocol.ProviderUpdateCLIResult{
			Status: protoSt,
			Output: fmt.Sprintf("%s is already at %s.", cliupdate.Name(providerID), installed),
		}, nil
	}

	// Execute the detected updater command. No session may start meanwhile: it
	// would run a half-replaced program.
	resume := func() {}
	for idle := s.engine == nil; !idle; {
		if resume, idle = s.engine.HoldStarts(providerID); idle {
			break
		}
		if !p.WhenIdle {
			return protocol.ProviderUpdateCLIResult{Status: protoSt, Busy: true, Error: cliupdate.Name(providerID) + " has just started a turn on this host. Try again when it is done."}, nil
		}
		if err := s.waitProviderIdle(ctx, providerID); err != nil {
			return nil, err
		}
	}
	output, runErr := func() (string, error) {
		defer resume()
		return s.cliUpdateRunner()(ctx, install.Command, cliProviderEnv(providerID))
	}()

	// Re-probe to pick up the newly installed CLI version.
	afterInfo, _ := s.registry.ProbeOne(ctx, providerID)
	afterBin := strings.TrimSpace(afterInfo.BinaryPath)
	if afterBin == "" {
		afterBin = binPath
	}
	afterInstall := cliupdate.Detect(providerID, afterBin, home, folder, runtime.GOOS, runtime.GOARCH)
	afterInstalled := extractSemver(afterInfo.Version)
	afterSt := checker.CheckHost(ctx, hostID, hostName, providerID, afterInstalled, afterInstall, false)
	afterProto := cliStatusToProtocol(afterSt, afterInfo.Error)

	if s.engine != nil {
		s.engine.EmitHint(ctx, protocol.TableProviders, protocol.HintUpdate, providerID, protocol.HintScopes{HostID: hostID})
	}

	res := protocol.ProviderUpdateCLIResult{
		Status: afterProto,
		Output: output,
	}
	if runErr != nil {
		res.Error = runErr.Error()
	}
	return res, nil
}

func (s *Server) inspectSingleCLIStatus(ctx context.Context, providerID string, force bool) protocol.CLIUpdateStatus {
	hostID, hostName := s.localCLIHostIdentity()
	info, _ := s.registry.ProbeOne(ctx, providerID)
	binPath := strings.TrimSpace(info.BinaryPath)
	if binPath == "" && info.Available {
		if resolved, err := exec.LookPath(defaultCLIBinary(providerID)); err == nil {
			binPath = resolved
		}
	}
	if binPath == "" {
		return protocol.CLIUpdateStatus{
			HostID:   hostID,
			HostName: hostName,
			Provider: providerID,
			Error:    info.Error,
		}
	}
	install := cliupdate.Detect(providerID, binPath, s.cliHomeDir(), cliProviderFolder(providerID), runtime.GOOS, runtime.GOARCH)
	checker := s.CLIChecker()
	if checker == nil {
		checker = cliupdate.NewChecker(nil, "")
	}
	st := checker.CheckHost(ctx, hostID, hostName, providerID, extractSemver(info.Version), install, force)
	return cliStatusToProtocol(st, info.Error)
}

func (s *Server) acquireCLIUpdateLock(ctx context.Context, providerID string) (func(), error) {
	s.cliUpdateMu.Lock()
	ch := s.cliUpdating[providerID]
	if ch == nil {
		ch = make(chan struct{}, 1)
		s.cliUpdating[providerID] = ch
	}
	s.cliUpdateMu.Unlock()

	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) waitProviderIdle(ctx context.Context, providerID string) error {
	if s.engine == nil || s.engine.ActiveRunCountForProvider(providerID) == 0 {
		return nil
	}

	var eventCh <-chan protocol.RealtimeEvent
	if hub := s.engine.Hub(); hub != nil {
		sub, err := hub.SubscribeBeforeSnapshot(ctx, orchestrator.EventFilter{
			DeltasOnly: true,
			Kinds: map[protocol.DeltaKind]bool{
				protocol.DeltaRunEnd:  true,
				protocol.DeltaTurnEnd: true,
			},
		}, nil)
		if err == nil {
			defer sub.Close()
			eventCh = sub.Events()
		}
	}

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		if s.engine.ActiveRunCountForProvider(providerID) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-eventCh:
		case <-ticker.C:
		}
	}
}

// --- Background Periodic CLI Update Checker (check-only, never auto-updates) ---

func (s *Server) runCLIUpdateChecker(ctx context.Context) {
	defer s.serveWG.Done()

	initDelay := s.cfg.CLIUpdateCheckInitialDelay
	if initDelay <= 0 {
		initDelay = defaultCLIUpdateCheckInitialDelay
	}
	interval := s.cfg.CLIUpdateCheckInterval
	if interval <= 0 {
		interval = defaultCLIUpdateCheckInterval
	}

	timer := time.NewTimer(initDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.runCLIUpdateCheckOnce(ctx)
			timer.Reset(interval)
		}
	}
}

func (s *Server) runCLIUpdateCheckOnce(ctx context.Context) {
	if s.store == nil || s.CLIChecker() == nil {
		return
	}
	prefs, err := s.store.GetPreferences(ctx)
	if err != nil || !prefs.CheckCLIUpdatesEnabled() {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, cliUpdateBGCheckTimeout)
	defer cancel()

	res, err := s.checkCLIUpdates(checkCtx, protocol.ProviderCheckUpdatesParams{Force: false})
	if err != nil || ctx.Err() != nil {
		return
	}
	hasAvailable := false
	for _, u := range res.Updates {
		if u.Available {
			hasAvailable = true
			break
		}
	}
	if !hasAvailable || s.engine == nil {
		return
	}
	payload, err := json.Marshal(res)
	if err != nil {
		return
	}
	s.engine.PublishRealtime(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:       protocol.EventCLIUpdatesAvailable,
			Timestamp:  time.Now().UTC(),
			Payload:    payload,
			CLIUpdates: &res,
		},
	})
}
