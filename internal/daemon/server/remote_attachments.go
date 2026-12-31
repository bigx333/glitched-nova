package server

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"

	"glitched-nova/internal/client"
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

// haveAttachments fails unless all of the attachments can be read here. The
// agent would get a message without those that can't.
func (s *Server) haveAttachments(ctx context.Context, ids []string) error {
	for _, id := range ids {
		att, err := s.store.GetAttachment(ctx, id)
		if err == nil {
			_, err = s.attachmentData(att)
		}
		if err != nil {
			return fmt.Errorf("attachment %s: %w", cmp.Or(att.Filename, id), err)
		}
	}
	return nil
}

// forwardAttachments copies attachments uploaded to this hub to hostID, which
// knows neither their IDs nor their files, and returns the IDs they have
// there. The hub also records its own copy under each new ID: the message
// comes back with those, and clients load its previews from the hub, even
// while the host sleeps. An ID the hub doesn't know has to be the host's
// already. Any attachment that can't get there is an error: the host would
// drop it without a word, and the agent would answer a message missing it.
func (s *Server) forwardAttachments(ctx context.Context, hostID, threadID, method string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return ids, nil
	}
	leave, err := s.enterSandbox(ctx, hostID, method)
	if err != nil {
		return nil, err
	}
	defer leave()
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

// maxFetchedAttachments is how many files a sandbox can send with one message.
const maxFetchedAttachments = 20

// fetchAttachments copies attachments from the sandbox that names them to this
// hub, and returns the IDs they have here. The sandbox's own IDs are never
// looked up here: they could be those of files it may not have.
func (s *Server) fetchAttachments(ctx context.Context, hostID, threadID string, ids []string, files []protocol.Attachment) ([]string, error) {
	if !slices.EqualFunc(ids, files, func(id string, f protocol.Attachment) bool { return id == f.ID }) {
		return nil, refuse(protocol.ErrCodeUnsupported, "This VM runs an older version of Nova that can't send attachments to other machines. Update it first. Nothing was sent.")
	}
	if len(files) == 0 {
		return nil, nil
	}
	if len(files) > maxFetchedAttachments {
		return nil, refuse(protocol.ErrCodeInvalidRequest, "A message can have at most %d attachments.", maxFetchedAttachments)
	}
	cli, err := s.hosts.PeerClient(ctx, hostID)
	if err != nil {
		return nil, s.asUnreached(hostID, err)
	}
	if cli == nil {
		return nil, hosts.ErrLocalHost
	}
	var out []string
	for _, f := range files {
		id, err := s.fetchAttachment(ctx, cli, threadID, f)
		if err != nil {
			log.Printf("attachment %q from %s: %v", f.Filename, hostID, err)
			return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("The hub couldn't get the attachment %q from this machine. Nothing was sent.", f.Filename), true)
		}
		out = append(out, id)
	}
	return out, nil
}

func (s *Server) fetchAttachment(ctx context.Context, cli *client.Client, threadID string, f protocol.Attachment) (string, error) {
	body, _, err := cli.DownloadOwnAttachment(ctx, f.ID)
	if err != nil {
		return "", err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, MaxAttachmentUploadBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > MaxAttachmentUploadBytes {
		return "", errors.New("it is too large")
	}
	att, err := s.drive.SaveAttachment(threadID, f.Filename, f.MimeType, data)
	if err != nil {
		return "", err
	}
	att.URL = "/api/attachments/" + att.ID
	att, err = s.store.CreateAttachment(ctx, att)
	return att.ID, err
}

// proxyRemoteSend sends a message to a thread on hostID. An error that isn't
// the host's own answer doesn't say that the message didn't arrive.
func (s *Server) proxyRemoteSend(ctx context.Context, hostID, method, commandID string, p protocol.MessageSendParams, may func(context.Context) error) (any, error) {
	res, err := s.proxyRemoteThreadCommand(ctx, p.ThreadID, hostID, method, commandID, hosts.AtSend(func(ctx context.Context) (any, error) {
		if may != nil {
			if err := may(ctx); err != nil {
				return nil, err
			}
		}
		return p, nil
	}), true)
	if err == nil {
		s.noteSandboxUse(ctx, hostID)
	}
	var refused *protocol.RPCError
	if err != nil && !errors.As(err, &refused) {
		err = fmt.Errorf("%w. "+protocol.MayHaveArrived, err)
	}
	return res, err
}
