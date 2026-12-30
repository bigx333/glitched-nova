package panes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// paneFileContent is a file as read for a pane or the image lightbox.
type paneFileContent struct {
	fc       protocol.FileContent
	raw      []byte // binary bytes, when read directly rather than as fc.Base64
	root     string // workspace root the file was found in
	fromCrew string // title of the crew thread whose worktree has it, if not this thread's
	err      error
}

// paneFileName is the name that says what type of file tab shows.
func paneFileName(tab state.PaneTab) string {
	if tab.Kind == state.PaneAttachment {
		return attachmentName(tab)
	}
	return tab.Path
}

// newPaneFileReader returns a function that reads tab's file: an attachment,
// a drive file, or a file of the workspace at rootPath on hostID. Call it on
// the UI thread, and the function it returns off it.
func newPaneFileReader(st *state.AppState, threadID string, tab state.PaneTab, hostID, rootPath string) func(context.Context) paneFileContent {
	backend := st.PinHub() // the file is one of this hub
	isRemote := st != nil && (st.IsRemoteHost(hostID) || st.IsRemoteHub())
	// Files a crew member created live only in its own worktree until merged,
	// so a relative path missing here may still open from a crew worktree.
	var crewRoots []crewWorktree
	var isCaptain bool
	var projectHostIDs map[string]string
	checkCrewFallback := tab.Kind == state.PaneFile && tab.Path != "" && !filepath.IsAbs(tab.Path)
	if checkCrewFallback {
		crewRoots = crewWorktreesFor(st, threadID, hostID, rootPath)
		if st != nil && threadID != "" {
			if th, ok := st.FindThread(threadID); ok && th != nil {
				isCaptain = th.Kind == protocol.ThreadKindCaptain || th.CaptainMeta != nil
			}
			if len(st.Projects) > 0 {
				projectHostIDs = make(map[string]string, len(st.Projects))
				for _, p := range st.Projects {
					projectHostIDs[p.ID] = strings.TrimSpace(p.HostID)
				}
			}
		}
	}

	return func(ctx context.Context) paneFileContent {
		var fc protocol.FileContent
		var raw []byte
		var loadErr, noHub error
		readRoot, fromCrew := rootPath, ""

		if tab.Kind == state.PaneAttachment && tab.ResourceID != "" {
			fc, raw, loadErr = loadAttachmentContent(ctx, backend, tab, !isRemote)
		} else if tab.Kind == state.PaneDriveFile && backend != nil && tab.ResourceID != "" {
			err := backend.Call(ctx, protocol.MethodDriveRead, protocol.DriveReadParams{
				VolumeID: tab.ResourceID,
				Path:     tab.Path,
			}, &fc)
			if err != nil {
				loadErr = err // An empty file instead could be saved over the real one.
			}
		} else if backend != nil && rootPath != "" && tab.Path != "" {
			err := backend.Call(ctx, protocol.MethodFSRead, protocol.FSReadParams{
				HostID:   hostID,
				RootPath: rootPath,
				RelPath:  tab.Path,
			}, &fc)
			if errors.Is(err, state.ErrBackendUnavailable) && !isRemote {
				noHub = err
			} else if err != nil {
				loadErr = err
				// Only a missing file falls back; other failures (permission,
				// symlink rejection) must surface rather than open a different file.
				if checkCrewFallback && isNotFoundErr(err) {
					triedRoots := map[string]bool{rootPath: true}
					tryCrewRoots := func(candidates []crewWorktree) bool {
						for _, cw := range candidates {
							if triedRoots[cw.root] {
								continue
							}
							triedRoots[cw.root] = true
							readCtx, readCancel := context.WithTimeout(ctx, 10*time.Second)
							var crewFC protocol.FileContent
							crewErr := backend.Call(readCtx, protocol.MethodFSRead, protocol.FSReadParams{
								HostID:   hostID,
								RootPath: cw.root,
								RelPath:  tab.Path,
							}, &crewFC)
							readCancel()
							if crewErr == nil {
								fc, loadErr, readRoot, fromCrew = crewFC, nil, cw.root, cw.title
								return true
							}
							// Only skip to an older worktree when this one lacks the file
							// too; any other failure surfaces instead of opening a stale copy.
							if !isNotFoundErr(crewErr) {
								loadErr = crewErr
								return true
							}
						}
						return false
					}
					if !tryCrewRoots(crewRoots) && threadID != "" {
						// Subagent crew/child threads are absent from desktop st.Threads;
						// query the live crew roster and child threads as a fallback.
						var fetched []protocol.Thread
						if isCaptain {
							crewCtx, crewCancel := context.WithTimeout(ctx, 5*time.Second)
							var crewRes protocol.ThreadListResult
							if cerr := backend.Call(crewCtx, protocol.MethodCaptainCrewList, protocol.IDParams{ID: threadID}, &crewRes); cerr == nil {
								fetched = append(fetched, crewRes.Threads...)
							}
							crewCancel()
						}
						childCtx, childCancel := context.WithTimeout(ctx, 5*time.Second)
						var childRes protocol.ThreadChildrenResult
						if cerr := backend.Call(childCtx, protocol.MethodThreadChildren, protocol.IDParams{ID: threadID}, &childRes); cerr == nil {
							fetched = append(fetched, childRes.Children...)
						}
						childCancel()
						resolveFetchedHost := func(th protocol.Thread) string {
							if hid := strings.TrimSpace(th.HostID); hid != "" {
								return hid
							}
							if th.ProjectID != "" {
								return projectHostIDs[th.ProjectID]
							}
							return ""
						}
						liveRoots := collectCrewWorktrees(fetched, threadID, hostID, rootPath, resolveFetchedHost, triedRoots)
						tryCrewRoots(liveRoots)
					}
				}
			}
		} else if isRemote && tab.Path != "" {
			loadErr = state.ErrBackendUnavailable
		}

		// Local disk fallback if backend is stubbed and local path exists (never for remote/sandbox hosts).
		if !isRemote && tab.Kind != state.PaneDriveFile && tab.Kind != state.PaneAttachment && fc.Content == "" && fc.Base64 == "" && loadErr == nil && rootPath != "" && tab.Path != "" {
			abs := filepath.Join(rootPath, filepath.FromSlash(tab.Path))
			if data, err := os.ReadFile(abs); err == nil {
				fc, raw = fileContentFromBytes(tab.Path, data), data
				// With it, saving notices that the file changed meanwhile.
				sum := sha256.Sum256(data)
				fc.SHA256 = hex.EncodeToString(sum[:])
			} else {
				loadErr = noHub // Unread, it isn't an empty file.
			}
		}
		return paneFileContent{fc: fc, raw: raw, root: readRoot, fromCrew: fromCrew, err: loadErr}
	}
}
