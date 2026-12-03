package panes

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// attachmentDownloader is optionally implemented by state.Backend adapters
// that fetch attachment bytes from novad's GET /api/attachments/{id}.
type attachmentDownloader interface {
	DownloadAttachment(ctx context.Context, attachmentID string) ([]byte, error)
}

// loadAttachmentContent loads a message attachment pane: tab.ResourceID is
// the attachment ID and tab.Path its absolute path on the hub. It downloads
// the blob from the hub, and reads tab.Path directly when the hub is local
// (readLocal) and the download is unavailable or fails.
func loadAttachmentContent(backend state.Backend, tab state.PaneTab, readLocal bool) (protocol.FileContent, error) {
	name := tab.Path
	if name == "" {
		name = tab.Title
	}
	var raw []byte
	err := state.ErrBackendUnavailable
	if d, ok := backend.(attachmentDownloader); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		raw, err = d.DownloadAttachment(ctx, tab.ResourceID)
		cancel()
	}
	if err != nil && readLocal && filepath.IsAbs(tab.Path) {
		data, localErr := readAttachmentFile(tab.Path)
		if localErr == nil {
			raw, err = data, nil
		} else if _, ok := backend.(attachmentDownloader); !ok {
			err = localErr
		}
	}
	if err != nil {
		return protocol.FileContent{}, err
	}
	return fileContentFromBytes(name, raw), nil
}

func readAttachmentFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > protocol.MaxAttachmentBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", filepath.Base(path), protocol.MaxAttachmentBytes)
	}
	return os.ReadFile(path)
}

// fileContentFromBytes shapes raw file bytes as an FSRead result would:
// images and binaries as base64, everything else as text.
func fileContentFromBytes(path string, raw []byte) protocol.FileContent {
	if isImagePath(path) || isLikelyBinary(raw) {
		return protocol.FileContent{
			Path:   path,
			Kind:   "binary",
			Base64: base64.StdEncoding.EncodeToString(raw),
			Size:   int64(len(raw)),
		}
	}
	return protocol.FileContent{
		Path:    path,
		Kind:    "text",
		Content: string(raw),
		Size:    int64(len(raw)),
	}
}
