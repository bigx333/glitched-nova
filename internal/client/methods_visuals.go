package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

const maxVisualDownloadBytes = visual.MaxImageBytes

// VisualPublish creates or updates a visual artifact on the daemon.
func (c *Client) VisualPublish(ctx context.Context, p protocol.VisualPublishParams) (*protocol.VisualPublishResult, error) {
	var out protocol.VisualPublishResult
	if err := c.Call(ctx, protocol.MethodVisualPublish, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// VisualGet fetches visual artifact metadata and optionally its base64 payload.
func (c *Client) VisualGet(ctx context.Context, p protocol.VisualGetParams) (*protocol.VisualGetResult, error) {
	var out protocol.VisualGetResult
	if err := c.Call(ctx, protocol.MethodVisualGet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// VisualList lists all visual artifacts attached to a thread.
func (c *Client) VisualList(ctx context.Context, p protocol.VisualListParams) (*protocol.VisualListResult, error) {
	var out protocol.VisualListResult
	if err := c.Call(ctx, protocol.MethodVisualList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// VisualUpdateState persists interactive UI state JSON for one visual artifact.
func (c *Client) VisualUpdateState(ctx context.Context, p protocol.VisualUpdateStateParams) (*protocol.VisualUpdateStateResult, error) {
	var out protocol.VisualUpdateStateResult
	if err := c.Call(ctx, protocol.MethodVisualUpdateState, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// VisualDownload fetches a visual artifact's raw bytes and Content-Type from
// GET <httpURL>/api/visuals/<id>?v=<version> with the client's auth headers.
func (c *Client) VisualDownload(ctx context.Context, id string, version int) ([]byte, string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, "", errors.New("visual id is required")
	}
	cfg, err := c.ensureHTTPBootstrap(ctx)
	if err != nil {
		return nil, "", err
	}
	if cfg.HTTPURL == "" {
		return nil, "", errors.New("daemon httpUrl is empty")
	}

	endpoint, err := appendHubURLPath(cfg.HTTPURL, "/api/visuals/"+url.PathEscape(id))
	if err != nil {
		return nil, "", err
	}
	if version > 0 {
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, "", err
		}
		q := u.Query()
		q.Set("v", strconv.Itoa(version))
		u.RawQuery = q.Encode()
		endpoint = u.String()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	c.applyAuthHeaders(req.Header, cfg)

	resp, err := c.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, "", c.unreached(HubRequestError(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, "", &HubHTTPError{
			Op:         "download visual " + id,
			StatusCode: resp.StatusCode,
			Message:    strings.TrimSpace(string(errBody)),
		}
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxVisualDownloadBytes)+1))
	if err != nil {
		return nil, "", fmt.Errorf("read visual %s body: %w", id, err)
	}
	if len(data) > maxVisualDownloadBytes {
		return nil, "", fmt.Errorf("visual %s exceeds max download size of %d bytes", id, maxVisualDownloadBytes)
	}
	return data, resp.Header.Get("Content-Type"), nil
}
