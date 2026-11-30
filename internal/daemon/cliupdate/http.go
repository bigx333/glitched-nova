package cliupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// HTTP is the default Lookup implementation: an unauthenticated GET request
// that decodes JSON and extracts a dotted field path with optional prefix trim.
type HTTP struct {
	// Client overrides http.DefaultClient when non-nil.
	Client *http.Client
}

const (
	lookupTimeout = 10 * time.Second
	maxBody       = 1 << 20 // 1 MiB
)

// Latest fetches s.URL, decodes the JSON response, walks s.Field (dot-separated),
// and trims s.Trim from the resulting version string.
func (h HTTP) Latest(ctx context.Context, s Source) (string, error) {
	if s.URL == "" || s.Field == "" {
		return "", fmt.Errorf("cliupdate: invalid source %+v", s)
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "glitched-nova")
	req.Header.Set("Accept", "application/json")

	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", s.URL, resp.Status)
	}

	var v any
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&v); err != nil {
		return "", fmt.Errorf("%s: %w", s.URL, err)
	}
	for _, key := range strings.Split(s.Field, ".") {
		m, _ := v.(map[string]any)
		v = m[key]
	}
	latest, ok := v.(string)
	if !ok || latest == "" {
		return "", fmt.Errorf("%s has no %s", s.URL, s.Field)
	}
	return strings.TrimPrefix(latest, s.Trim), nil
}
