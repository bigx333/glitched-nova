package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"glitched-nova/internal/protocol"
)

// Desktop streams are bearer links. Keep them out of host records, logs and browser history.
func (a *InstaBoxAdapter) StreamURL(ctx context.Context, creds map[string]string, id, surface string) (string, error) {
	if !instaBoxID.MatchString(id) {
		return "", errors.New("invalid InstaBox machine ID")
	}
	if surface != "" && surface != "desktop" && surface != "watch" && surface != "browser" {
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
	body := map[string]any{"ttlSeconds": 60, "viewOnly": surface == "watch"}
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

var ibSSHUser = regexp.MustCompile(`^ibssh_[a-z2-7]{26}$`)

// SSHCommand mints a short-lived SSH username on explicit user request.
// Never execute or return a provider-supplied shell command.
func (a *InstaBoxAdapter) SSHCommand(ctx context.Context, creds map[string]string, id string) (string, error) {
	if !instaBoxID.MatchString(id) {
		return "", errors.New("invalid InstaBox machine ID")
	}
	var token struct {
		MachineID, Host, Token string
		Port                   int
		ExpiresAt              time.Time
	}
	if err := a.request(ctx, creds, http.MethodPost, "/machines/"+id+"/ssh-tokens", nil, map[string]any{"name": "Nova", "ttlSeconds": 300}, &token); err != nil {
		return "", err
	}
	if token.MachineID != id || token.Host != "ssh.instabox.sh" || token.Port < 1 || token.Port > 65535 || !ibSSHUser.MatchString(token.Token) || !time.Now().Before(token.ExpiresAt) || token.ExpiresAt.After(time.Now().Add(6*time.Minute)) {
		return "", errors.New("invalid InstaBox SSH connection details")
	}
	return fmt.Sprintf("ssh -p %d %s@%s", token.Port, token.Token, token.Host), nil
}

func (r *Registry) SSHCommand(ctx context.Context, providerID protocol.SandboxProviderID, id string) (string, error) {
	a, creds, err := r.forSandbox(ctx, providerID, id)
	if err != nil {
		return "", err
	}
	ssh, ok := a.(interface {
		SSHCommand(context.Context, map[string]string, string) (string, error)
	})
	if !ok {
		return "", ErrNotSupported
	}
	return ssh.SSHCommand(ctx, creds, id)
}
