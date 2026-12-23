package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

type driveBase struct {
	VolumeID string `json:"volumeId"`
	SHA256   string `json:"sha256"`
	Version  int    `json:"version"`
}

type driveScope struct {
	kind     protocol.DriveVolumeScope
	owner    string
	volume   protocol.DriveVolume
	readOnly bool
}

type driveMount struct {
	engine          *Engine
	thread          protocol.Thread
	scopes          []driveScope
	state           map[string]driveBase
	conflicted      map[string]bool
	conflictedScope map[protocol.DriveVolumeScope]bool
	result          protocol.DriveSyncMountResult
}

func (m *driveMount) warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Printf("Drive mount for %s: %s", m.thread.ID, msg)
	m.result.Warnings = append(m.result.Warnings, msg)
}

// Scope ownership is always derived from the thread, never .state.json.
// Crew receive a private, read-only copy of their Captain's files. The daemon
// never imports crew writes, additions or deletions from that scope.
func (e *Engine) driveScopes(ctx context.Context, th protocol.Thread) ([]driveScope, error) {
	scopes := []driveScope{{kind: protocol.DriveScopeUser}}
	if th.ProjectID != "" {
		scopes = append(scopes, driveScope{kind: protocol.DriveScopeProject, owner: th.ProjectID})
	}
	var captain protocol.Thread
	if th.Kind == protocol.ThreadKindCaptain {
		captain = th
	} else if th.CaptainID != "" && th.CaptainID != th.ID {
		var err error
		captain, err = e.store.GetThread(ctx, th.CaptainID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	if captain.Kind == protocol.ThreadKindCaptain {
		scopes = append(scopes, driveScope{kind: protocol.DriveScopeCaptain, owner: captain.ID, readOnly: captain.ID != th.ID})
	}
	scopes = append(scopes, driveScope{kind: protocol.DriveScopeThread, owner: th.ID})
	for i := range scopes {
		scope := &scopes[i]
		vols, err := e.drive.ListVolumes(ctx, scope.kind, scope.owner)
		if err != nil {
			return nil, err
		}
		if len(vols) > 0 {
			scope.volume = vols[0]
		}
		if scope.kind == protocol.DriveScopeCaptain && captain.CaptainMeta != nil {
			for _, v := range vols {
				if v.ID == captain.CaptainMeta.VolumeID {
					scope.volume = v
					break
				}
			}
		}
	}
	return scopes, nil
}

func (e *Engine) driveWorkspace(ctx context.Context, th protocol.Thread) string {
	if th.ID == "" || (th.WorktreePath == "" && th.ProjectID == "") {
		return ""
	}
	cwd := e.resolveThreadCwd(ctx, th)
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) == filepath.Clean(e.store.DataDir()) {
		return ""
	}
	return cwd
}

// MountForThread refreshes a thread's private checkout from Drive. Previously
// mounted writable scopes flush conditionally first so retained or between-turn
// local edits are never silently overwritten.
func (e *Engine) MountForThread(ctx context.Context, thread protocol.Thread) (protocol.DriveSyncMountResult, error) {
	return e.DriveSyncMount(ctx, thread, "sync", "")
}

// SyncFromThread commits local changes against the last checkout's hashes.
func (e *Engine) SyncFromThread(ctx context.Context, thread protocol.Thread, runID string) (protocol.DriveSyncMountResult, error) {
	return e.DriveSyncMount(ctx, thread, "flush", runID)
}

// DriveSyncMount serializes turn hooks and explicit syncs for one checkout.
// Inspect returns the prospective path without creating files or volumes.
func (e *Engine) DriveSyncMount(ctx context.Context, thread protocol.Thread, action, runID string) (protocol.DriveSyncMountResult, error) {
	var result protocol.DriveSyncMountResult
	switch action {
	case "", "inspect", "mount", "sync", "flush":
	default:
		return result, fmt.Errorf("%w: unknown Drive mount action %q", store.ErrInvalidInput, action)
	}
	cwd := e.driveWorkspace(ctx, thread)
	if cwd == "" {
		return result, nil
	}
	if stat, err := os.Stat(cwd); err != nil || !stat.IsDir() {
		return result, fmt.Errorf("Drive worktree unavailable: %s", cwd)
	}
	id := driveMountID(thread.ID)
	unlock := e.driveLocks.Lock(id)
	defer unlock()
	scopes, err := e.driveScopes(ctx, thread)
	if err != nil {
		return result, err
	}
	result.Path = filepath.Join(cwd, ".nova", "drive", id)
	for _, sc := range scopes {
		if sc.kind != protocol.DriveScopeThread || sc.volume.ID != "" {
			result.Scopes = append(result.Scopes, sc.kind)
		}
	}
	pull := action == "mount" || action == "sync"
	root, err := openDriveMount(cwd, id, pull, pull || action == "flush")
	if !pull && errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer root.Close()
	m := driveMount{
		engine:          e,
		thread:          thread,
		scopes:          scopes,
		state:           make(map[string]driveBase),
		conflicted:      make(map[string]bool),
		conflictedScope: make(map[protocol.DriveVolumeScope]bool),
		result:          result,
	}
	raw, err := readDriveFile(root, driveStateFile)
	if err == nil {
		if err := json.Unmarshal(raw, &m.state); err != nil || m.state == nil {
			return result, fmt.Errorf("invalid Drive mount state for %s", thread.ID)
		}
		m.result.Mounted = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return result, err
	}
	if !pull && (action != "flush" || !m.result.Mounted) {
		return m.result, nil
	}

	if m.result.Mounted && (action == "flush" || action == "sync") {
		m.flush(ctx, root, runID)
	}
	if pull {
		if err := m.mount(ctx, root); err != nil {
			return m.result, err
		}
	}
	data, err := json.Marshal(m.state)
	if err != nil {
		return m.result, err
	}
	if len(data) > driveFileLimit {
		return m.result, fmt.Errorf("Drive mount state exceeds 10 MiB")
	}
	if !bytes.Equal(raw, data) {
		if err := writeDriveFile(root, driveStateFile, data); err != nil {
			return m.result, err
		}
	}
	m.result.Mounted = true
	return m.result, nil
}

func (m *driveMount) hasScopeConflict(kind protocol.DriveVolumeScope) bool {
	if m.conflictedScope[kind] {
		return true
	}
	prefix := string(kind) + "/"
	for key := range m.conflicted {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func (m *driveMount) mount(ctx context.Context, root *os.Root) error {
	for _, kind := range []protocol.DriveVolumeScope{protocol.DriveScopeProject, protocol.DriveScopeCaptain, protocol.DriveScopeThread} {
		if !slices.Contains(m.result.Scopes, kind) {
			if kind == protocol.DriveScopeThread && m.hasScopeConflict(kind) {
				continue
			}
			if err := root.RemoveAll(string(kind)); err != nil {
				return err
			}
		}
	}
	for _, scope := range m.scopes {
		name := string(scope.kind)
		if !slices.Contains(m.result.Scopes, scope.kind) || m.conflictedScope[scope.kind] {
			continue
		}
		dir, err := driveSubdir(root, name, true)
		if err != nil {
			return err
		}
		err = m.pullScope(ctx, dir, scope)
		dir.Close()
		if err != nil {
			return err
		}
	}
	for key := range m.state {
		name, rel, _ := strings.Cut(key, "/")
		kind := protocol.DriveVolumeScope(name)
		if kind == protocol.DriveScopeThread && m.hasScopeConflict(kind) {
			continue
		}
		if !slices.Contains(m.result.Scopes, kind) || !validDriveFile(rel) {
			delete(m.state, key)
		}
	}
	return nil
}

func (m *driveMount) pullScope(ctx context.Context, dir *os.Root, sc driveScope) error {
	prefix := string(sc.kind) + "/"
	var entries []protocol.DriveEntry
	var err error
	if sc.volume.ID != "" {
		entries, err = m.engine.drive.Tree(ctx, sc.volume.ID, "")
		if err != nil {
			return err
		}
	}
	remote := make(map[string]bool, len(entries))
	for _, ent := range entries {
		if validDriveFile(ent.Path) && !ent.IsDir {
			remote[ent.Path] = true
		}
	}
	for key := range m.state {
		rel, ok := strings.CutPrefix(key, prefix)
		if !ok || !validDriveFile(rel) || remote[rel] || m.conflicted[key] {
			continue
		}
		if err := removeDriveFile(dir, rel); err != nil {
			m.warn("%s: %v", key, err)
			continue
		}
		delete(m.state, key)
	}
	if sc.readOnly {
		// Drop even untracked additions in a crew copy on the next checkout.
		if err := fs.WalkDir(dir.FS(), ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && !remote[name] {
				return removeDriveFile(dir, name)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	var total int64
	for _, ent := range entries {
		key := prefix + ent.Path
		if m.conflicted[key] {
			continue
		}
		if !validDriveFile(ent.Path) {
			m.warn("skipping invalid or reserved path %q", key)
			continue
		}
		if ent.IsDir {
			continue
		}
		if ent.Size < 0 || ent.Size > driveFileLimit || total+ent.Size > driveVolumeLimit {
			m.warn("%s exceeds the 10 MiB file or 50 MiB volume limit", key)
			continue
		}
		total += ent.Size
		local, err := readDriveFile(dir, ent.Path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.warn("%s: %v", key, err)
			continue
		}
		if err != nil || mountDigest(local) != ent.SHA256 {
			data, err := m.engine.drive.ReadEntry(ctx, ent)
			if err != nil {
				m.warn("%s: %v", key, err)
				continue
			}
			if int64(len(data)) != ent.Size || mountDigest(data) != ent.SHA256 {
				m.warn("%s changed during mount", key)
				continue
			}
			if err := writeDriveFile(dir, ent.Path, data); err != nil {
				m.warn("%s: %v", key, err)
				continue
			}
		}
		m.state[key] = driveBase{sc.volume.ID, ent.SHA256, sc.volume.CurrentVersion}
	}
	return nil
}

func (m *driveMount) flush(ctx context.Context, root *os.Root, runID string) {
	message := "Drive sync from thread " + m.thread.ID
	if runID != "" {
		message += " turn " + runID
	}
	for i := range m.scopes {
		scope := &m.scopes[i]
		if scope.readOnly {
			continue
		}
		dir, err := driveSubdir(root, string(scope.kind), false)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			m.conflictedScope[scope.kind] = true
			m.warn("%s: %v", scope.kind, err)
			continue
		}
		m.flushScope(ctx, dir, scope, message)
		if dir != nil {
			dir.Close()
		}
	}
}

func (m *driveMount) flushScope(ctx context.Context, dir *os.Root, sc *driveScope, message string) {
	prefix := string(sc.kind) + "/"
	for key, base := range m.state {
		rel, ok := strings.CutPrefix(key, prefix)
		if !ok || !validDriveFile(rel) || base.VolumeID == "" || base.VolumeID != sc.volume.ID || base.SHA256 == "" {
			continue
		}
		if dir != nil {
			_, err := driveFileInfo(dir, rel)
			if !errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		ver, err := m.engine.drive.Delete(ctx, sc.volume.ID, rel, message, &store.DriveCondition{BaseSHA256: base.SHA256})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			m.conflicted[key] = true
			m.warn("%s: %v", key, err)
			continue
		}
		delete(m.state, key)
		if dir != nil {
			// Prune empty parent directories only — never delete a newly recreated leaf.
			pruneEmptyDriveDirs(dir, rel)
		}
		if err == nil {
			m.changed(ctx, ver, rel, protocol.HintDelete)
		}
	}
	if dir == nil {
		return
	}
	var total int64
	err := fs.WalkDir(dir.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if !validDriveFile(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		key := prefix + rel
		data, err := readDriveFile(dir, rel)
		if err != nil {
			m.conflicted[key] = true
			m.warn("%s: %v", key, err)
			return nil
		}
		total += int64(len(data))
		if total > driveVolumeLimit {
			m.conflicted[key] = true
			m.conflictedScope[sc.kind] = true
			m.warn("%s exceeds 50 MiB volume limit", key)
			return fs.SkipAll
		}
		base := m.state[key]
		if base.VolumeID != "" && base.VolumeID != sc.volume.ID {
			m.conflicted[key] = true
			m.warn("%s: volume changed since mount", key)
			return nil
		}
		digest := mountDigest(data)
		if digest == base.SHA256 {
			return nil
		}
		if sc.volume.ID == "" {
			if err := m.ensureVolume(ctx, sc); err != nil {
				m.conflicted[key] = true
				m.conflictedScope[sc.kind] = true
				return err
			}
		}
		guard := &store.DriveCondition{BaseSHA256: base.SHA256, MaxBytes: driveVolumeLimit}
		_, ver, err := m.engine.drive.Write(ctx, sc.volume.ID, rel, data, message, guard)
		if err != nil {
			m.conflicted[key] = true
			m.warn("%s: %v", key, err)
			return nil
		}
		m.state[key] = driveBase{sc.volume.ID, digest, ver.Version}
		m.changed(ctx, ver, rel, protocol.HintUpdate)
		return nil
	})
	if err != nil {
		m.conflictedScope[sc.kind] = true
		m.warn("%s: %v", sc.kind, err)
	}
}

func (m *driveMount) ensureVolume(ctx context.Context, scope *driveScope) error {
	e := m.engine
	// Two first writes from different threads can share the same scope.
	unlock := e.driveLocks.Lock("volume:" + string(scope.kind) + ":" + scope.owner)
	defer unlock()
	vols, err := e.drive.ListVolumes(ctx, scope.kind, scope.owner)
	if err != nil {
		return err
	}
	if len(vols) > 0 {
		scope.volume = vols[0]
	} else {
		name := string(scope.kind)
		vol, err := e.drive.CreateVolume(ctx, scope.kind, scope.owner, strings.ToUpper(name[:1])+name[1:]+" Drive")
		if err != nil {
			return err
		}
		scope.volume = vol
		e.EmitHint(ctx, protocol.TableDriveVolumes, protocol.HintInsert, vol.ID, protocol.HintScopes{VolumeID: vol.ID})
	}
	if !slices.Contains(m.result.Scopes, scope.kind) {
		m.result.Scopes = append(m.result.Scopes, scope.kind)
	}
	return nil
}

func (m *driveMount) changed(ctx context.Context, ver protocol.DriveVersion, path string, op protocol.HintOp) {
	s := protocol.HintScopes{VolumeID: ver.VolumeID}
	m.engine.EmitHint(ctx, protocol.TableDriveEntries, op, path, s)
	m.engine.EmitHint(ctx, protocol.TableDriveVolumes, protocol.HintUpdate, ver.VolumeID, s)
	m.engine.EmitHint(ctx, protocol.TableDriveVersions, protocol.HintInsert, ver.ID, s)
}

func (e *Engine) drivePrompt(ctx context.Context, thread protocol.Thread) string {
	cwd := e.driveWorkspace(ctx, thread)
	if cwd == "" {
		return ""
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return ""
	}
	scopes, err := e.driveScopes(ctx, thread)
	if err != nil {
		return ""
	}
	var names []string
	for _, sc := range scopes {
		if sc.kind == protocol.DriveScopeThread && sc.volume.ID == "" {
			continue
		}
		name := string(sc.kind) + "/"
		if sc.readOnly {
			name += " (read-only for crew)"
		}
		names = append(names, name)
	}
	return fmt.Sprintf("## Nova Drive\nMounted at `.nova/drive/%s/` in this workspace (%s). Check applicable AGENTS.md files there. Changes sync automatically with Nova Drive after the turn. Drive MCP tools remain available.", driveMountID(thread.ID), strings.Join(names, ", "))
}

func (e *Engine) flushTurnDrive(ctx context.Context, thread protocol.Thread, runID string) {
	if _, err := e.SyncFromThread(context.WithoutCancel(ctx), thread, runID); err != nil {
		log.Printf("orchestrator: flush Drive for thread %s: %v", thread.ID, err)
	}
}
