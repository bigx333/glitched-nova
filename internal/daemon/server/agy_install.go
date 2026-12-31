package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

const (
	agyInstallerURL     = "https://antigravity.google/cli/install.sh"
	agyInstallerLimit   = 1 << 20
	agyInstallTimeout   = 10 * time.Minute
	agyInstallFirstWait = time.Minute
	agyInstallMaxWait   = time.Hour
)

// installMissingAgy installs Antigravity's CLI on a sandbox whose image has
// none, and tries again while that fails, such as without a network. It only
// runs where the hub started novad in a sandbox that it made: never on the hub
// or on a machine that the user paired.
func (s *Server) installMissingAgy(ctx context.Context) {
	install := s.cfg.InstallAgy
	if install == nil {
		if testing.Testing() {
			return
		}
		install = func(ctx context.Context) error {
			return runAgyInstaller(ctx, http.DefaultTransport, agyInstallerURL, s.cliUpdateRunner())
		}
	}
	for wait := agyInstallFirstWait; ; wait = min(2*wait, agyInstallMaxWait) {
		done, err := s.installAgyOnce(ctx, install)
		if done || ctx.Err() != nil {
			return
		}
		slog.Warn("install Antigravity's CLI", "err", err, "retry", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (s *Server) installAgyOnce(ctx context.Context, install func(context.Context) error) (done bool, err error) {
	release, err := s.acquireCLIUpdateLock(ctx, provider.AntigravityDriverID)
	if err != nil {
		return false, err
	}
	defer release()
	find := s.cfg.FindAgy
	if find == nil {
		find = func() error { _, err := provider.ResolveTool("agy"); return err }
	}
	if find() == nil {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, agyInstallTimeout)
	defer cancel()
	if err := install(ctx); err != nil {
		return false, err
	}
	if err := find(); err != nil {
		return false, err
	}
	if s.registry != nil {
		_, _ = s.registry.ProbeOne(ctx, provider.AntigravityDriverID)
		s.engine.EmitHint(ctx, protocol.TableProviders, protocol.HintUpdate, provider.AntigravityDriverID, protocol.HintScopes{})
	}
	return true, nil
}

// runAgyInstaller runs Google's installer, which checks what it downloads and
// installs to ~/.local/bin. The script is only run once all of it has come,
// and only from that address: a redirect is an error.
func runAgyInstaller(ctx context.Context, transport http.RoundTripper, url string, run func(ctx context.Context, command, env []string) (string, error)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the installer's address answered HTTP %d", resp.StatusCode)
	}
	script, err := io.ReadAll(io.LimitReader(resp.Body, agyInstallerLimit+1))
	if err != nil {
		return err
	}
	if len(script) > agyInstallerLimit || !bytes.HasPrefix(script, []byte("#!")) {
		return errors.New("the installer's address answered with something else than a script")
	}
	file, err := os.CreateTemp("", "nova-agy-*.sh")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(script)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if out, err := run(ctx, []string{"bash", file.Name()}, nil); err != nil {
		return fmt.Errorf("the installer failed: %w: %s", err, strings.TrimSpace(out))
	}
	return nil
}
