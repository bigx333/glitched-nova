package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"glitched-nova/internal/protocol"
)

func (a *InstaBoxAdapter) Exec(ctx context.Context, creds map[string]string, id string, p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	var empty protocol.SandboxExecResult
	if !instaBoxID.MatchString(id) {
		return empty, errors.New("invalid InstaBox machine ID")
	}
	if (strings.TrimSpace(p.Command) == "") == (len(p.Argv) == 0) {
		return empty, errors.New("specify either a command or argv")
	}
	body := map[string]any{"noHistory": true}
	if p.Detached {
		body["cmd"] = "nohup bash -c " + shellQuote(commandStringFromExecParams(p)) + " </dev/null >/dev/null 2>&1 &"
	} else if len(p.Argv) > 0 {
		body["argv"] = p.Argv
	} else {
		body["cmd"] = p.Command
	}
	if p.Cwd != "" {
		body["cwd"] = p.Cwd
	}
	if len(p.Env) > 0 {
		body["envs"] = p.Env
	}
	if p.TimeoutSeconds > 0 {
		body["timeoutSeconds"] = min(p.TimeoutSeconds, 600)
	}
	var result struct {
		ExitCode                         *int
		Stdout, Stderr                   string
		TimedOut, Truncated, InvalidUTF8 bool
	}
	if err := a.request(ctx, creds, http.MethodPost, "/machines/"+id+"/exec", nil, body, &result); err != nil {
		return empty, err
	}
	if result.ExitCode == nil {
		return empty, errors.New("missing InstaBox exec result")
	}
	out := protocol.SandboxExecResult{ExitCode: *result.ExitCode, Stdout: result.Stdout, Stderr: result.Stderr, TimedOut: result.TimedOut}
	if result.Truncated || result.InvalidUTF8 {
		return out, errors.New("InstaBox exec output was truncated or contained binary data")
	}
	return out, nil
}

func (a *InstaBoxAdapter) UploadFile(ctx context.Context, creds map[string]string, id, path string, data []byte) error {
	if !instaBoxID.MatchString(id) {
		return errors.New("invalid InstaBox machine ID")
	}
	if !strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") {
		return errors.New("InstaBox file path must be absolute")
	}
	key := strings.TrimSpace(creds[CredAPIKey])
	if key == "" {
		return ErrMissingCredentials
	}
	target := a.BaseURL + "/machines/" + id + "/files?mode=0600&parents=true&path=" + url.QueryEscape(path)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", key)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := a.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return &APIError{Provider: a.ID(), StatusCode: resp.StatusCode}
	}
	return nil
}

func (a *InstaBoxAdapter) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (EndpointInfo, error) {
	var empty EndpointInfo
	if !instaBoxID.MatchString(id) {
		return empty, errors.New("invalid InstaBox machine ID")
	}
	if port <= 0 {
		port = DefaultNovadPort
	}
	if port < 1024 || port > 65535 {
		return empty, errors.New("invalid InstaBox port")
	}
	// The token is only returned on creation or rotation. Nova saves it with
	// the host credentials and sends novad its token in a separate header.
	body := map[string]any{"port": port, "protocol": "http", "access": "private", "rotateToken": true, "name": "Glitched Nova"}
	var published struct {
		MachineID, URL, Access, Token string
		Port                          int
	}
	if err := a.request(ctx, creds, http.MethodPost, "/machines/"+id+"/ports", nil, body, &published); err != nil {
		return empty, err
	}
	expected := fmt.Sprintf("https://%d-%s.instabox.tech", port, strings.TrimPrefix(id, "m_"))
	cookie := http.Cookie{Name: "__Host-instabox_port_auth", Value: published.Token}
	if published.Access != "private" || published.MachineID != id || published.Port != port || strings.TrimSuffix(published.URL, "/") != expected || published.Token == "" || cookie.Valid() != nil {
		return empty, errors.New("invalid private InstaBox port response")
	}
	return EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: expected, WSURL: httpToWSURL(expected), TLSRequired: true, TokenHeader: "X-Nova-Token", Headers: map[string]string{"Cookie": cookie.String()}}, nil
}
