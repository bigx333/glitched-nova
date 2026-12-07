package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/protocol"
)

func (s *Server) handleProviderCapabilities(ctx context.Context, req protocol.Request) (any, error) {
	var p protocol.ProviderCapabilitiesParams
	if len(req.Params) > 0 {
		var err error
		p, err = decodeParams[protocol.ProviderCapabilitiesParams](req.Params)
		if err != nil {
			return nil, err
		}
	}
	if s.isRemoteHost(p.HostID) {
		hostID := p.HostID
		p.HostID = ""
		var remote protocol.ProviderCapabilitiesResult
		if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProviderCapabilities, p, &remote); err != nil {
			return nil, err
		}
		for i := range remote.Providers {
			remote.Providers[i].Models = stampModelHostID(remote.Providers[i].Models, hostID)
		}
		return remote, nil
	}

	var (
		infos []protocol.ProviderInfo
		err   error
	)
	if p.Refresh {
		infos, err = s.registry.Refresh(ctx)
	} else {
		infos, err = s.registry.Providers(ctx)
	}
	if err != nil {
		return nil, err
	}

	summaries := make([]protocol.ProviderCapabilitySummary, 0, len(infos))
	for _, info := range infos {
		models := info.Models
		if p.Refresh || len(models) == 0 {
			if fetched, merr := s.registry.Models(ctx, info.ID); merr == nil && len(fetched) > 0 {
				models = fetched
			}
		}
		caps := info.Capabilities
		if ad, aerr := s.registry.Get(info.ID); aerr == nil {
			caps = ad.Capabilities()
		}
		summaries = append(summaries, protocol.ProviderCapabilitySummary{
			ID:            info.ID,
			Name:          info.Name,
			Available:     info.Available,
			Authenticated: info.Authenticated,
			DefaultModel:  info.DefaultModel,
			Models:        stampModelHostID(models, hosts.LocalHostIDAlias),
			Capabilities:  caps,
		})
	}
	if p.Refresh {
		s.engine.EmitHint(ctx, protocol.TableProviders, protocol.HintUpdate, "providers", protocol.HintScopes{})
	}
	return protocol.ProviderCapabilitiesResult{Providers: summaries}, nil
}

func (s *Server) handlePstackRPC(ctx context.Context, req protocol.Request) (any, error) {
	if s.pstack == nil {
		return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "pstack manager unavailable", false)
	}

	switch req.Method {
	case protocol.MethodPstackStatus:
		prefs, err := s.store.GetPreferences(ctx)
		if err != nil {
			return nil, err
		}
		return s.pstack.Status(prefs.PstackEnabled, prefs.PstackAutoUpdate, prefs.PstackRepo), nil

	case protocol.MethodPstackCheckUpdate:
		var p protocol.PstackCheckUpdateParams
		if len(req.Params) > 0 {
			var err error
			p, err = decodeParams[protocol.PstackCheckUpdateParams](req.Params)
			if err != nil {
				return nil, err
			}
		}
		prefs, err := s.store.GetPreferences(ctx)
		if err != nil {
			return nil, err
		}
		repo := strings.TrimSpace(p.Repo)
		if repo == "" {
			repo = prefs.PstackRepo
		}
		if _, err := s.pstack.CheckUpdate(ctx, repo, p.Force); err != nil {
			return nil, err
		}
		return s.pstack.Status(prefs.PstackEnabled, prefs.PstackAutoUpdate, repo), nil

	case protocol.MethodPstackInstall:
		var p protocol.PstackInstallParams
		if len(req.Params) > 0 {
			var err error
			p, err = decodeParams[protocol.PstackInstallParams](req.Params)
			if err != nil {
				return nil, err
			}
		}
		prefs, err := s.store.GetPreferences(ctx)
		if err != nil {
			return nil, err
		}
		repo := strings.TrimSpace(p.Repo)
		if repo == "" {
			repo = prefs.PstackRepo
		}
		st, err := s.pstack.InstallOrUpdate(ctx, prefs.PstackEnabled, prefs.PstackAutoUpdate, repo, p.Source)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableSkills, protocol.HintUpdate, "pstack", protocol.HintScopes{})
		s.engine.EmitHint(ctx, protocol.TablePreferences, protocol.HintUpdate, "pstack", protocol.HintScopes{})
		return st, nil

	case protocol.MethodPstackUninstall:
		var p protocol.PstackUninstallParams
		if len(req.Params) > 0 {
			var err error
			p, err = decodeParams[protocol.PstackUninstallParams](req.Params)
			if err != nil {
				return nil, err
			}
		}
		if err := s.pstack.Uninstall(p.RemoveModels); err != nil {
			return nil, err
		}
		prefs, err := s.store.GetPreferences(ctx)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableSkills, protocol.HintUpdate, "pstack", protocol.HintScopes{})
		s.engine.EmitHint(ctx, protocol.TablePreferences, protocol.HintUpdate, "pstack", protocol.HintScopes{})
		return s.pstack.Status(prefs.PstackEnabled, prefs.PstackAutoUpdate, prefs.PstackRepo), nil

	case protocol.MethodPstackSaveModels:
		p, err := decodeParams[protocol.PstackSaveModelsParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.pstack.SaveModelsSheet(p.Content); err != nil {
			return nil, err
		}
		prefs, err := s.store.GetPreferences(ctx)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TablePreferences, protocol.HintUpdate, "pstack", protocol.HintScopes{})
		return s.pstack.Status(prefs.PstackEnabled, prefs.PstackAutoUpdate, prefs.PstackRepo), nil

	case protocol.MethodPstackSetConfig:
		p, err := decodeParams[protocol.PstackSetConfigParams](req.Params)
		if err != nil {
			return nil, err
		}
		prevPrefs, err := s.store.GetPreferences(ctx)
		if err != nil {
			return nil, err
		}
		patchMap := make(map[string]any, 3)
		if p.Enabled != nil {
			patchMap["pstackEnabled"] = *p.Enabled
		}
		if p.AutoUpdate != nil {
			patchMap["pstackAutoUpdate"] = *p.AutoUpdate
		}
		if p.Repo != nil {
			patchMap["pstackRepo"] = strings.TrimSpace(*p.Repo)
		}
		prefs := prevPrefs
		if len(patchMap) > 0 {
			patchRaw, merr := json.Marshal(patchMap)
			if merr != nil {
				return nil, merr
			}
			prefs, err = s.store.UpdatePreferences(ctx, patchRaw)
			if err != nil {
				return nil, err
			}
			if prefs.PstackEnabled != prevPrefs.PstackEnabled {
				_ = skills.ClearOverlays(s.cfg.DataDir)
				s.engine.EmitHint(ctx, protocol.TableSkills, protocol.HintUpdate, "pstack", protocol.HintScopes{})
			}
			s.engine.EmitHint(ctx, protocol.TablePreferences, protocol.HintUpdate, "preferences", protocol.HintScopes{})
		}
		return s.pstack.Status(prefs.PstackEnabled, prefs.PstackAutoUpdate, prefs.PstackRepo), nil
	}

	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

func (s *Server) appendPstackSkills(
	ctx context.Context,
	p protocol.SkillListParams,
	projectRoot string,
	existing []protocol.Skill,
	seen map[string]bool,
) []protocol.Skill {
	if s.pstack == nil {
		return existing
	}
	prefs, err := s.store.GetPreferences(ctx)
	if err != nil || !prefs.PstackEnabled {
		return existing
	}
	pstackDir := s.pstack.SkillsDir()
	if pstackDir == "" {
		return existing
	}
	entries, err := os.ReadDir(pstackDir)
	if err != nil {
		return existing
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	shadowed := make(map[string]bool, len(existing))
	markShadowed := func(sk protocol.Skill) {
		if name := strings.ToLower(strings.TrimSpace(sk.Name)); name != "" {
			shadowed[name] = true
		}
		if sk.SourcePath != "" {
			if dirName := strings.ToLower(filepath.Base(filepath.Dir(sk.SourcePath))); dirName != "" && dirName != "." {
				shadowed[dirName] = true
			}
		}
	}
	for _, sk := range existing {
		markShadowed(sk)
	}
	if p.Scope == "pstack" {
		if discovered, derr := s.skills.Discover(projectRoot, p.ProjectID); derr == nil {
			for _, sk := range discovered {
				markShadowed(sk)
			}
		}
		if driveTarget, _, serr := s.skillRegistry.ScopePaths("drive", ""); serr == nil {
			if driveEntries, rerr := os.ReadDir(driveTarget); rerr == nil {
				for _, ent := range driveEntries {
					if !ent.IsDir() {
						continue
					}
					if sk, serr := workspace.ParseSkillFile(filepath.Join(driveTarget, ent.Name(), "SKILL.md"), "drive", ""); serr == nil {
						markShadowed(sk)
					}
				}
			}
		}
	}

	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		sk, serr := workspace.ParseSkillFile(filepath.Join(pstackDir, ent.Name(), "SKILL.md"), "pstack", "")
		if serr != nil {
			continue
		}
		nameKey := strings.ToLower(strings.TrimSpace(sk.Name))
		dirKey := strings.ToLower(ent.Name())
		if shadowed[nameKey] || shadowed[dirKey] || seen["pstack:"+sk.Name] {
			continue
		}
		seen["pstack:"+sk.Name] = true
		shadowed[nameKey] = true
		shadowed[dirKey] = true
		existing = append(existing, sk)
	}
	return existing
}
