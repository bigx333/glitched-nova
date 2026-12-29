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
// while the host sleeps. An ID the hub doesn't know has to be the host's
// already. Any attachment that can't get there is an error: the host would
// drop it without a word, and the agent would answer a message missing it.
func (s *Server) forwardAttachments(ctx context.Context, hostID, threadID string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return ids, nil
	}
	if err := s.enterSandbox(ctx, hostID, protocol.MethodThreadCreate); err != nil {
		return nil, err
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
			body, _, err := cli.DownloadAttachment(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("attachment %s is neither here nor on the thread's host: %w", id, err)
			}
			_ = body.Close()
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

// proxyRemoteSend sends a message to a thread on hostID. An error that isn't
// the host's own answer doesn't say that the message didn't arrive.
func (s *Server) proxyRemoteSend(ctx context.Context, hostID, method string, p protocol.MessageSendParams) (any, error) {
	res, err := s.proxyRemoteThreadRPC(ctx, p.ThreadID, hostID, method, p, true)
	var refused *protocol.RPCError
	if err != nil && !errors.As(err, &refused) {
		err = fmt.Errorf("%w. It may have arrived all the same, so look before you send it again.", err)
	}
	return res, err
}
