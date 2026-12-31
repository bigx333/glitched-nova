package panes

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
)

// OpenAttachmentImages opens image attachments in the lightbox, at
// atts[index]. The LocalPath of a message's attachment is on the thread's
// host; stillHere says that these haven't left this computer.
func OpenAttachmentImages(st *state.AppState, threadID string, atts []protocol.Attachment, index int, stillHere bool) {
	backend := st.Backend
	readLocal := !stillHere && st.IsLocalMacHost(resolveThreadHostID(st, threadID))
	items := make([]visuals.ImageItem, len(atts))
	for i, a := range atts {
		tab := state.PaneTab{Kind: state.PaneAttachment, Title: a.Filename, ResourceID: a.ID, Path: a.LocalPath}
		items[i] = visuals.ImageItem{
			ID:    "attachment-" + a.ID,
			Title: attachmentName(tab),
			Load: func() visuals.ImageLoader {
				load := attachmentImageLoader(backend, tab, readLocal)
				if !stillHere {
					return load
				}
				return func(ctx context.Context) (visuals.LoadedImage, error) {
					// The hub may not have it yet, or be out of reach. But what it
					// has is sent, also if the file was changed since.
					if raw, err := readAttachmentFile(tab.Path); err == nil && (a.SHA256 == "" || fmt.Sprintf("%x", sha256.Sum256(raw)) == strings.ToLower(a.SHA256)) {
						return visuals.LoadedImage{Data: raw, LocalPath: tab.Path}, nil
					}
					return load(ctx)
				}
			},
		}
	}
	st.VisualRuntime.OpenImages(items, index)
}

// OpenImageFile opens tab's workspace or drive file in the lightbox and
// reports true if it is an image. It opens no pane tab.
func OpenImageFile(st *state.AppState, threadID string, tab state.PaneTab) bool {
	if st == nil || st.VisualRuntime == nil || !isImagePath(tab.Path) && !strings.EqualFold(filepath.Ext(tab.Path), ".svg") {
		return false
	}
	// The file pane can offer Wake. The lightbox can only show a load error.
	if tab.Kind == state.PaneFile && st.MachineAsleep(resolveThreadHostID(st, threadID)) {
		return false
	}
	st.VisualRuntime.OpenImages([]visuals.ImageItem{{
		ID:      fmt.Sprintf("file-%s-%s-%s", threadID, tab.ResourceID, tab.Path),
		Title:   filepath.Base(tab.Path),
		Load:    func() visuals.ImageLoader { return fileImageLoader(st, threadID, tab) },
		Reloads: true,
	}}, 0)
	return true
}

func attachmentImageLoader(backend state.Backend, tab state.PaneTab, readLocal bool) visuals.ImageLoader {
	return func(ctx context.Context) (visuals.LoadedImage, error) {
		_, raw, err := loadAttachmentContent(ctx, backend, tab, readLocal)
		if err != nil {
			return visuals.LoadedImage{}, imageLoadError(err)
		}
		res := visuals.LoadedImage{Data: raw}
		if readLocal && filepath.IsAbs(tab.Path) {
			res.LocalPath = tab.Path
		}
		return res, nil
	}
}

func fileImageLoader(st *state.AppState, threadID string, tab state.PaneTab) visuals.ImageLoader {
	hostID, rootPath := resolveThreadHostID(st, threadID), workspaceRootForThread(st, threadID)
	read := newPaneFileReader(st, threadID, tab, hostID, rootPath)
	inWorkspace := tab.Kind == state.PaneFile
	local := inWorkspace && st.IsLocalMacHost(hostID)
	machine := st.SandboxStatus(hostID)
	return func(ctx context.Context) (visuals.LoadedImage, error) {
		var res visuals.LoadedImage
		if inWorkspace && machine.DeferReads {
			return res, errors.New(cmp.Or(machine.Detail, machine.Label))
		}
		file := read(ctx)
		if file.err != nil {
			return res, imageLoadError(file.err)
		}
		if local {
			res.LocalPath = tab.Path
			if !filepath.IsAbs(tab.Path) {
				res.LocalPath = filepath.Join(file.root, filepath.FromSlash(tab.Path))
			}
		}
		if file.fc.Truncated {
			return res, errors.New(imageTooLarge)
		}
		res.Data = file.raw
		if res.Data == nil && file.fc.Base64 != "" {
			res.Data, _ = base64.StdEncoding.DecodeString(file.fc.Base64)
		} else if res.Data == nil {
			res.Data = []byte(file.fc.Content) // an SVG
		}
		if file.fc == (protocol.FileContent{}) {
			return res, imageLoadError(state.ErrBackendUnavailable)
		}
		return res, nil
	}
}

// OpenFileFromChat opens a workspace file that the chat names: an image in the
// lightbox, and any other in a pane tab, at a 1-based line if not 0.
func OpenFileFromChat(st *state.AppState, threadID, path string, line int) {
	if parsed, ok := state.ParseFileLink(path); ok {
		path = parsed
	}
	// The hub reads files by their path in the thread's folder only.
	if _, root := ThreadFolder(st, threadID); root != "" {
		path = strings.TrimPrefix(path, strings.TrimSuffix(root, "/")+"/")
	}
	if !OpenImageFile(st, threadID, state.PaneTab{Kind: state.PaneFile, Path: path}) {
		st.OpenWorkspaceFile(threadID, path, line)
	}
}

const (
	imageTooLarge  = "The file is too large to show here."
	attachmentGone = "The hub no longer has this file."
)

// imageLoadError says in the user's words why an image could not be read.
func imageLoadError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, protocol.ErrAttachmentTooLarge):
		return errors.New(imageTooLarge)
	case errors.Is(err, protocol.ErrAttachmentUnavailable):
		return errors.New(attachmentGone)
	}
	return errors.New(fileErrText(err))
}
