package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

type backendVisualFetcher struct {
	backend        state.Backend
	allowLocalFile bool
	localRoots     []string
	catchUp        *visualCatchUp
}

// visualCatchUp reads the visuals of a thread again when one of them turns out
// to be replaced, or loads after its machine was away: the app knows the
// versions of before that.
type visualCatchUp struct {
	backend state.Backend
	apply   func(threadID string, list []protocol.VisualArtifact)

	mu     sync.Mutex
	failed map[string]bool
}

// loaded takes note of how loading the visual id went.
func (u *visualCatchUp) loaded(id string, err error) {
	if u == nil || errors.Is(err, context.Canceled) {
		return
	}
	u.mu.Lock()
	wasFailed := u.failed[id]
	if err != nil {
		u.failed[id] = true
	} else {
		delete(u.failed, id)
	}
	u.mu.Unlock()
	var httpErr *client.HubHTTPError
	gone := errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound
	if gone || err == nil && wasFailed {
		go u.refresh(id)
	}
}

func (u *visualCatchUp) refresh(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := u.backend.VisualGet(ctx, protocol.VisualGetParams{ID: id})
	if err != nil || got == nil {
		return
	}
	threadID := got.Artifact.ThreadID
	if res, err := u.backend.VisualList(ctx, protocol.VisualListParams{ThreadID: threadID}); err == nil && res != nil {
		u.apply(threadID, res.Visuals)
	}
}

func (f backendVisualFetcher) FetchContent(ctx context.Context, id string, version int, fallbackPath string) ([]byte, string, error) {
	var dlErr error
	if f.backend != nil && strings.TrimSpace(id) != "" {
		data, ct, err := f.backend.VisualDownload(ctx, id, version)
		f.catchUp.loaded(id, err)
		if err == nil {
			return data, ct, nil
		}
		dlErr = err
	}
	if f.allowLocalFile && len(f.localRoots) > 0 && strings.TrimSpace(fallbackPath) != "" {
		if data, ct, err := readLocalVisualFallback(fallbackPath, f.localRoots); err == nil {
			return data, ct, nil
		} else if dlErr == nil {
			return nil, "", err
		}
	}
	if dlErr != nil {
		return nil, "", dlErr
	}
	return nil, "", os.ErrNotExist
}

func (f backendVisualFetcher) SaveUIState(ctx context.Context, id string, uiStateJSON string) error {
	if f.backend == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	_, err := f.backend.VisualUpdateState(ctx, protocol.VisualUpdateStateParams{
		ID:          id,
		UIStateJSON: uiStateJSON,
	})
	return err
}

func readLocalVisualFallback(rawPath string, allowedRoots []string) ([]byte, string, error) {
	clean := strings.TrimSpace(rawPath)
	if u, err := url.Parse(clean); err == nil && strings.EqualFold(u.Scheme, "file") {
		clean = filepath.FromSlash(u.Path)
	}
	clean = filepath.Clean(clean)
	if !filepath.IsAbs(clean) || len(allowedRoots) == 0 {
		return nil, "", os.ErrNotExist
	}
	realTarget, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return nil, "", err
	}
	confined := false
	for _, root := range allowedRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		realRoot, rerr := filepath.EvalSymlinks(root)
		if rerr != nil {
			realRoot = filepath.Clean(root)
		}
		rel, rerr := filepath.Rel(realRoot, realTarget)
		if rerr == nil && rel != "." && rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			confined = true
			break
		}
	}
	if !confined {
		return nil, "", os.ErrPermission
	}
	info, err := os.Stat(realTarget)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() || info.Size() > visual.MaxImageBytes {
		return nil, "", errors.New("unsupported local visual artifact")
	}
	f, err := os.Open(realTarget)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, int64(visual.MaxImageBytes)+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > visual.MaxImageBytes {
		return nil, "", errors.New("visual artifact exceeds size limit")
	}
	return data, visualContentTypeByExt(realTarget), nil
}

func visualContentTypeByExt(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	default:
		return "application/octet-stream"
	}
}

func isSafeExternalHTTPURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Host != ""
}

func newVisualRuntime(
	st *state.AppState,
	backend state.Backend,
	allowLocalFile bool,
	dataDir string,
	openSidePane func(threadID, visualID, title, rawURL string),
) *visuals.Runtime {
	var localRoots []string
	if allowLocalFile && strings.TrimSpace(dataDir) != "" {
		localRoots = []string{
			filepath.Join(dataDir, "visuals"),
			filepath.Join(dataDir, "html-artifacts"),
		}
	}
	fetcher := backendVisualFetcher{
		backend:        backend,
		allowLocalFile: allowLocalFile,
		localRoots:     localRoots,
	}
	if st != nil && backend != nil {
		fetcher.catchUp = &visualCatchUp{backend: backend, failed: make(map[string]bool), apply: func(threadID string, list []protocol.VisualArtifact) {
			st.Dispatch(func() { st.ApplyVisualArtifacts(threadID, list) })
		}}
	}
	actions := visuals.HostActions{
		SendPrompt: func(threadID, prompt string) {
			prompt = strings.TrimSpace(prompt)
			if prompt == "" || strings.TrimSpace(threadID) == "" || backend == nil {
				return
			}
			timeout := st.MessageTimeout(threadID, 15*time.Second)
			send := func(hub state.Backend) {
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				res, err := hub.SendMessage(ctx, protocol.MessageSendParams{
					ThreadID: threadID,
					Text:     prompt,
					Delivery: "auto",
				})
				st.Dispatch(func() {
					switch {
					case err != nil:
						st.PushToast(state.ToastError, "Prompt failed", err.Error())
					case res.Queued != nil:
						st.PushToast(state.ToastInfo, "Prompt queued", "Sends when the agent is free and its machine is awake.")
						st.Touch(state.DomainMessages, state.DomainThreads)
					default:
						st.Touch(state.DomainMessages, state.DomainThreads)
					}
				})
			}
			st.AfterAccessPick(threadID, func(hub state.Backend) { go send(hub) })
		},
		OpenFile: func(threadID, path string, line int) {
			if strings.TrimSpace(path) == "" {
				return
			}
			st.Dispatch(func() {
				panes.OpenFileFromChat(st, threadID, path, line)
			})
		},
		OpenURL: func(rawURL string) {
			if !isSafeExternalHTTPURL(rawURL) {
				return
			}
			go func() {
				_ = mygo.Shell.OpenExternal(rawURL)
			}()
		},
		CopyText: func(text string) {
			if text == "" || st.Window() == nil {
				return
			}
			mygo.Clipboard.WriteText(text)
		},
		NotifyToast: func(title, body string) {
			st.Dispatch(func() {
				st.PushToast(state.ToastInfo, title, body)
			})
		},
	}
	if openSidePane != nil {
		actions.OpenSidePane = func(threadID, visualID, title, rawURL string) {
			st.Dispatch(func() {
				openSidePane(threadID, visualID, title, rawURL)
			})
		}
	}
	initialDark := true
	var initialOverrides theme.Overrides
	if st != nil {
		initialDark = st.DarkMode || !strings.EqualFold(strings.TrimSpace(st.ThemeMode), "light")
		initialOverrides = st.ResolvedThemeOverrides()
	}
	return visuals.NewRuntime(visuals.RuntimeConfig{
		Fetcher:        fetcher,
		Actions:        actions,
		InitialPalette: theme.PaletteFor(initialDark, initialOverrides),
	})
}
