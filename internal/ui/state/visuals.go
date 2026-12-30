package state

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// ApplyVisualArtifacts merges thread visual artifact metadata into AppState and
// notifies reactive data listeners so inline visuals pick up v1->v2 updates and
// persisted UIStateJSON immediately.
func (s *AppState) ApplyVisualArtifacts(_ string, list []protocol.VisualArtifact) {
	if s == nil {
		return
	}
	if s.VisualArtifacts == nil {
		s.VisualArtifacts = make(map[string]protocol.VisualArtifact)
	}
	changed := false
	for _, art := range list {
		id := strings.TrimSpace(art.ID)
		if id == "" {
			continue
		}
		prev, exists := s.VisualArtifacts[id]
		if !exists || prev != art {
			s.VisualArtifacts[id] = art
			changed = true
		}
	}
	if changed {
		s.Touch(DomainData)
	}
}

// LatestVisualMeta returns the latest hydrated VisualArtifact metadata for id.
func (s *AppState) LatestVisualMeta(id string) (protocol.VisualArtifact, bool) {
	if s == nil || len(s.VisualArtifacts) == 0 {
		return protocol.VisualArtifact{}, false
	}
	art, ok := s.VisualArtifacts[strings.TrimSpace(id)]
	return art, ok
}

// HydrateThreadVisuals fetches all persisted visual artifact metadata for
// threadID from the daemon and merges them into AppState.
func (s *AppState) HydrateThreadVisuals(ctx context.Context, threadID string) error {
	if s == nil || s.Backend == nil || strings.TrimSpace(threadID) == "" {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
	}
	res, err := s.Backend.VisualList(ctx, protocol.VisualListParams{ThreadID: strings.TrimSpace(threadID)})
	if err != nil {
		if errors.Is(err, ErrBackendUnavailable) {
			return nil
		}
		return err
	}
	if res == nil {
		return nil
	}
	visuals := res.Visuals
	if s.Window() != nil {
		s.Dispatch(func() {
			s.ApplyVisualArtifacts(threadID, visuals)
		})
	} else {
		s.ApplyVisualArtifacts(threadID, visuals)
	}
	return nil
}

// RefreshVisualHint fetches updated visual metadata after a CDC
// TableVisualArtifacts hint and projects it into AppState.
func (s *AppState) RefreshVisualHint(ctx context.Context, h protocol.HintEvent) error {
	if s == nil || s.Backend == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
	}
	if tid := strings.TrimSpace(h.Scopes.ThreadID); tid != "" {
		return s.HydrateThreadVisuals(ctx, tid)
	}
	if id := strings.TrimSpace(h.EntityID); id != "" {
		res, err := s.Backend.VisualGet(ctx, protocol.VisualGetParams{ID: id})
		if err != nil {
			if errors.Is(err, ErrBackendUnavailable) {
				return nil
			}
			return err
		}
		if res != nil && res.Artifact.ID != "" {
			art := res.Artifact
			if s.Window() != nil {
				s.Dispatch(func() {
					s.ApplyVisualArtifacts(art.ThreadID, []protocol.VisualArtifact{art})
				})
			} else {
				s.ApplyVisualArtifacts(art.ThreadID, []protocol.VisualArtifact{art})
			}
		}
	}
	return nil
}

// OpenVisualSidePane opens (or focuses) a PanePreview side-pane tab for a visual.
// When visualID is non-empty and VisualRuntime is attached, it binds a hardened
// novavisual:// side-pane URL (Inline: false) with live theme sync and window.nova.
func (s *AppState) OpenVisualSidePane(threadID, visualID, rawURL, title string) string {
	if s == nil || strings.TrimSpace(threadID) == "" {
		return ""
	}
	visID := strings.TrimSpace(visualID)
	extURL := NormalizeVisualURL(rawURL)
	if strings.HasPrefix(strings.ToLower(extURL), "novavisual://") {
		extURL = ""
	}
	if strings.TrimSpace(visualID) != "" {
		// Its page comes from the hub; the file is only for opening it elsewhere.
		var err error
		if extURL, err = s.placeVisualFile(threadID, extURL); err != nil {
			extURL = ""
		}
	}

	version := 1
	uiState := ""
	fallbackPath := localPathFromVisualURL(extURL)
	cleanTitle := strings.TrimSpace(title)
	if visID != "" {
		if meta, ok := s.LatestVisualMeta(visID); ok {
			if meta.Version > 0 {
				version = meta.Version
			}
			uiState = meta.UIStateJSON
			if cleanTitle == "" && strings.TrimSpace(meta.Title) != "" {
				cleanTitle = strings.TrimSpace(meta.Title)
			}
			if fallbackPath == "" && meta.FileURL != "" {
				fallbackPath = localPathFromVisualURL(meta.FileURL)
				if extURL == "" {
					extURL = NormalizeVisualURL(meta.FileURL)
				}
			}
		}
	}
	if cleanTitle == "" {
		cleanTitle = "Interactive Visual"
	}

	// Reuse an existing side-pane tab for the same visualID when already open.
	if visID != "" && len(s.VisualSidePaneIDs) > 0 {
		l := s.LayoutForThread(threadID)
		if leaf, _ := findVisualPreviewTab(l.HiddenSide, s.VisualSidePaneIDs, visID); leaf != nil && l.Root.LeafCount() == 1 {
			s.ToggleRightPane(threadID)
		}
		if leaf, existing := findVisualPreviewTab(l.Root, s.VisualSidePaneIDs, visID); leaf != nil && existing != nil {
			existing.Title = cleanTitle
			if extURL != "" {
				if s.VisualSidePaneExternalURLs == nil {
					s.VisualSidePaneExternalURLs = make(map[string]string)
				}
				s.VisualSidePaneExternalURLs[existing.ID] = extURL
			}
			leaf.ActiveTabID = existing.ID
			l.ActivePaneID = leaf.ID
			l.ExpandedPaneID = ""
			s.Touch(DomainTiles, DomainData)
			return existing.ID
		}
	}

	targetURL := ""
	if visID != "" && s.VisualRuntime != nil {
		_, targetURL = s.VisualRuntime.OpenSidePaneView(threadID, visID, version, uiState, fallbackPath)
	}
	if targetURL == "" {
		targetURL = NormalizeVisualURL(rawURL)
	}
	if targetURL == "" {
		return ""
	}
	targetURL, err := s.placeVisualFile(threadID, targetURL)
	if err != nil {
		s.PushToast(ToastError, "Visual not opened", err.Error())
		return ""
	}

	if s.PreviewURLs == nil {
		s.PreviewURLs = make(map[string]string)
	}
	s.PreviewURLs[threadID] = targetURL
	s.Touch(DomainData)

	tabID := s.OpenPaneTab(threadID, "", PaneTab{
		Kind:       PanePreview,
		Title:      cleanTitle,
		Icon:       "sparkles",
		ResourceID: "visual",
		Path:       targetURL,
		Closable:   true,
	})
	if tabID != "" {
		if visID != "" {
			if s.VisualSidePaneIDs == nil {
				s.VisualSidePaneIDs = make(map[string]string)
			}
			s.VisualSidePaneIDs[tabID] = visID
		}
		if extURL != "" {
			if s.VisualSidePaneExternalURLs == nil {
				s.VisualSidePaneExternalURLs = make(map[string]string)
			}
			s.VisualSidePaneExternalURLs[tabID] = extURL
		}
	}
	return tabID
}

// VisualSidePaneID returns the visual artifact ID bound to a PanePreview tab, if any.
func (s *AppState) VisualSidePaneID(tabID string) string {
	if s == nil || len(s.VisualSidePaneIDs) == 0 {
		return ""
	}
	return s.VisualSidePaneIDs[tabID]
}

// VisualSidePaneExternalURL returns an external file:// or http(s):// URL
// associated with a PanePreview visual tab, if one exists.
func (s *AppState) VisualSidePaneExternalURL(tabID string) string {
	if s == nil || len(s.VisualSidePaneExternalURLs) == 0 {
		return ""
	}
	return s.VisualSidePaneExternalURLs[tabID]
}

// OpenWorkspaceFile opens path (with optional 1-based line number) in a PaneFile
// tab inside threadID's workspace layout.
func (s *AppState) OpenWorkspaceFile(threadID, path string, line int) string {
	if s == nil || strings.TrimSpace(threadID) == "" {
		return ""
	}
	clean := strings.TrimSpace(path)
	if parsed, ok := ParseFileLink(clean); ok {
		clean = parsed
	} else {
		clean = filepath.ToSlash(clean)
	}
	if clean == "" {
		return ""
	}
	if s.OnOpenWorkspaceFile != nil {
		return s.OnOpenWorkspaceFile(threadID, clean, line)
	}
	tabID := s.OpenPaneTab(threadID, "", PaneTab{
		Kind:     PaneFile,
		Title:    filepath.Base(clean),
		Path:     clean,
		Closable: true,
	})
	if tabID != "" && line > 0 {
		if s.PendingFileLines == nil {
			s.PendingFileLines = make(map[string]int)
		}
		s.PendingFileLines[threadID+":"+tabID] = line
	}
	return tabID
}

// TakePendingFileLine consumes and returns any pending 1-based jump line for a PaneFile tab.
func (s *AppState) TakePendingFileLine(threadID, tabID string) int {
	if s == nil || len(s.PendingFileLines) == 0 {
		return 0
	}
	key := threadID + ":" + tabID
	line := s.PendingFileLines[key]
	if line > 0 {
		delete(s.PendingFileLines, key)
	}
	return line
}

// DiffRequest asks a Diffs pane to show a file. Each has its own number, as the
// same file may be asked for again.
type DiffRequest struct {
	File string
	n    int
}

// OpenDiffs opens the Diffs pane of a thread at file, as Changes.Path takes it,
// or where it is if file is "".
func (s *AppState) OpenDiffs(threadID, file string) {
	tabID := s.OpenPaneTab(threadID, "", PaneTab{Kind: PaneDiffs, Title: "Diffs", Closable: true})
	if file == "" {
		return
	}
	if s.pendingDiffFiles == nil {
		s.pendingDiffFiles = make(map[string]DiffRequest)
	}
	s.diffRequests++
	s.pendingDiffFiles[threadID+":"+tabID] = DiffRequest{file, s.diffRequests}
	s.Touch(DomainTiles)
}

// PendingDiffFile returns what a Diffs pane is asked to show, until
// DropPendingDiffFile.
func (s *AppState) PendingDiffFile(threadID, tabID string) DiffRequest {
	_ = s.Track(DomainTiles)
	return s.pendingDiffFiles[threadID+":"+tabID]
}

func (s *AppState) DropPendingDiffFile(threadID, tabID string) {
	delete(s.pendingDiffFiles, threadID+":"+tabID)
}

func findVisualPreviewTab(n *TileNode, byTab map[string]string, visualID string) (*TileNode, *PaneTab) {
	if n == nil || visualID == "" {
		return nil, nil
	}
	if n.IsSplit {
		if l, t := findVisualPreviewTab(n.First, byTab, visualID); l != nil {
			return l, t
		}
		return findVisualPreviewTab(n.Second, byTab, visualID)
	}
	for i := range n.Tabs {
		if n.Tabs[i].Kind == PanePreview && byTab[n.Tabs[i].ID] == visualID {
			return n, &n.Tabs[i]
		}
	}
	return nil, nil
}

// placeVisualFile returns the address to open for a visual at rawURL. An agent
// names the file of a visual, so with its links resolved it must be in the
// folders for visuals, the thread's scratch folder or its workspace. Addresses
// that aren't files stay as they are.
func (s *AppState) placeVisualFile(threadID, rawURL string) (string, error) {
	if !strings.HasPrefix(strings.ToLower(rawURL), "file:") {
		return rawURL, nil
	}
	path := localPathFromVisualURL(rawURL)
	th, ok := s.FindThread(threadID)
	if !ok || th == nil {
		th = &protocol.Thread{}
	}
	workspace, hostID := strings.TrimSpace(th.WorktreePath), strings.TrimSpace(th.HostID)
	for _, pr := range s.Projects {
		if pr.ID == th.ProjectID && th.ProjectID != "" {
			workspace, hostID = firstNonEmptyString(workspace, pr.RootPath), firstNonEmptyString(hostID, pr.HostID)
		}
	}
	if !s.IsLocalMacHost(hostID) {
		return "", fmt.Errorf("%s is on another machine.", path)
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not a file.", rawURL)
	}
	file, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("%s doesn't exist.", path)
	}
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file.", path)
	}
	place := &url.URL{Scheme: "file", Path: filepath.ToSlash(file)}
	dataDir := realFolder(s.LocalDataDir)
	if dataDir != "" {
		for _, dir := range []string{"visuals", "html-artifacts", filepath.Join("scratch", threadID)} {
			if isInsideFolder(file, realFolder(filepath.Join(dataDir, dir))) {
				return place.String(), nil
			}
		}
	}
	// A workspace around the data folder doesn't open that one's files.
	work := realFolder(workspace)
	if isInsideFolder(file, work) && (dataDir == "" || !isInsideFolder(file, dataDir) || isInsideFolder(work, dataDir)) {
		return place.String(), nil
	}
	return "", fmt.Errorf("%s is outside the thread's folders.", path)
}

// realFolder is dir with its links resolved, or "" if it isn't a full path.
func realFolder(dir string) string {
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		return ""
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return filepath.Clean(dir)
}

// isInsideFolder compares paths with their links resolved. The file systems of
// macOS and Windows ignore case.
func isInsideFolder(path, dir string) bool {
	if dir == "" {
		return false
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		path, dir = strings.ToLower(path), strings.ToLower(dir)
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func localPathFromVisualURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err == nil && strings.EqualFold(u.Scheme, "file") {
		return filepath.FromSlash(u.Path)
	}
	if filepath.IsAbs(raw) {
		return raw
	}
	return ""
}
