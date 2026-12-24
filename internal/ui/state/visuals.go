package state

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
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
