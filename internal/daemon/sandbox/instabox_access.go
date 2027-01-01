package sandbox

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// Desktop streams are bearer links. Keep them out of host records, logs and browser history.
func (a *InstaBoxAdapter) StreamURL(ctx context.Context, creds map[string]string, id, surface string) (string, error) {
	if !instaBoxID.MatchString(id) {
		return "", errors.New("invalid InstaBox machine ID")
	}
	if surface != "" && surface != "desktop" && surface != "browser" {
		return "", errors.New("InstaBox does not support this desktop surface")
	}
	path := "/machines/" + id + "/desktop"
	var desktop struct{ Installed, Running bool }
	if err := a.request(ctx, creds, http.MethodPost, path, nil, map[string]string{"action": "start"}, &desktop); err != nil {
		return "", err
	}
	if !desktop.Installed {
		return "", errors.New("install the desktop in InstaBox or use an agent-browser machine")
	}
	if !desktop.Running {
		return "", errors.New("InstaBox desktop is not running")
	}
	if surface == "browser" {
		// The desktop template exports DISPLAY to machine commands. Avoid starting
		// a second profile or leaving a shell attached to the agent session.
		res, err := a.Exec(ctx, creds, id, protocol.SandboxExecParams{
			Command: `test -n "$DISPLAY" && command -v chromium >/dev/null || exit 1
nohup chromium --no-first-run --new-window about:blank </dev/null >/dev/null 2>&1 &`, TimeoutSeconds: 10,
		})
		if err != nil {
			return "", err
		}
		if res.ExitCode != 0 || res.TimedOut {
			return "", errors.New("Chromium is unavailable on this InstaBox desktop")
		}
	}
	var stream struct {
		URL       string
		ExpiresAt time.Time
	}
	body := map[string]any{"ttlSeconds": 60, "viewOnly": false}
	if err := a.request(ctx, creds, http.MethodPost, path+"/stream", nil, body, &stream); err != nil {
		return "", err
	}
	u, err := url.Parse(stream.URL)
	if err != nil || u.Scheme != "https" || u.Host != "dashboard.instabox.sh" || u.User != nil || u.EscapedPath() != "/desktop/"+id || u.RawQuery != "" || !time.Now().Before(stream.ExpiresAt) {
		return "", errors.New("invalid or expired InstaBox desktop link")
	}
	frag, err := url.ParseQuery(u.Fragment)
	if err != nil || len(frag) != 1 || len(frag["token"]) != 1 || frag.Get("token") == "" {
		return "", errors.New("invalid InstaBox desktop token")
	}
	return stream.URL, nil
}

// Fork implements Forker.
func (a *InstaBoxAdapter) Fork(ctx context.Context, creds map[string]string, id, name string) (protocol.SandboxInstance, error) {
	if !instaBoxID.MatchString(id) {
		return protocol.SandboxInstance{}, errors.New("invalid InstaBox machine ID")
	}
	name = strings.Trim(instaBoxNameSeparator.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(name) > 63 {
		return protocol.SandboxInstance{}, errors.New("InstaBox fork name exceeds 63 characters")
	}
	labels := mergeLabels(nil)
	body := map[string]any{"metadata": labels}
	if name != "" {
		body["name"] = name
	}
	inst, err := a.createMachine(ctx, creds, "/machines/"+id+"/fork", uuid.NewString(), body)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	if inst.ID == id {
		return protocol.SandboxInstance{}, errors.New("InstaBox returned source machine as fork")
	}
	inst.Name, inst.Labels = name, labels
	return inst, nil
}
