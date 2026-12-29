package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// attachmentData reads the bytes of an attachment stored here.
func (s *Server) attachmentData(att protocol.Attachment) ([]byte, error) {
	data, err := s.drive.GetBlob(att.SHA256)
	if err != nil && att.LocalPath != "" {
		return os.ReadFile(att.LocalPath)
	}
	return data, err
}

// forwardAttachments copies attachments uploaded to this hub to hostID, which
// knows neither their IDs nor their files, and returns the IDs they have
// there. The hub also records its own copy under each new ID: the message
// comes back with those, and clients load its previews from the hub, even
// while the host sleeps. IDs the hub doesn't know are the host's already.
func (s *Server) forwardAttachments(ctx context.Context, hostID, threadID string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return ids, nil
	}
	cli, err := s.hosts.PeerClient(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if cli == nil {
		return nil, hosts.ErrLocalHost
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		att, err := s.store.GetAttachment(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			out = append(out, id)
			continue
		}
		if err != nil {
			return nil, err
		}
		data, err := s.attachmentData(att)
		if err != nil {
			return nil, fmt.Errorf("read attachment %s: %w", att.Filename, err)
		}
		sent, err := cli.UploadAttachment(ctx, threadID, att.Filename, att.MimeType, bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("copy attachment %s to the thread's host: %w", att.Filename, err)
		}
		if sent.ID == "" {
			return nil, fmt.Errorf("copy attachment %s to the thread's host: it returned no ID", att.Filename)
		}
		att.ID, att.ThreadID, att.URL = sent.ID, threadID, "/api/attachments/"+sent.ID
		if _, err := s.store.CreateAttachment(ctx, att); err != nil {
			return nil, fmt.Errorf("record attachment %s: %w", att.Filename, err)
		}
		out = append(out, sent.ID)
	}
	return out, nil
}
