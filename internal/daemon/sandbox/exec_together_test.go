package sandbox

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// shellBox is an InstaBox machine whose commands run here, below its own home.
type shellBox struct {
	*mockBootstrapAdapter
	home string
}

func (*shellBox) ID() protocol.SandboxProviderID { return protocol.SandboxProviderInstaBox }

func (b *shellBox) Exec(_ context.Context, _ map[string]string, _ string, p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	b.execCalls = append(b.execCalls, p)
	cmd := exec.Command("bash", "-lc", p.Command) // as InstaBox does
	cmd.Env = []string{"HOME=" + b.home, "PATH=" + os.Getenv("PATH")}
	for k, v := range p.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	_ = cmd.Run()
	return protocol.SandboxExecResult{ExitCode: cmd.ProcessState.ExitCode(), Stdout: out.String(), Stderr: errOut.String()}, nil
}

func TestInstaBoxSetupIsOneCommand(t *testing.T) {
	origInterval := BootstrapPollInterval
	BootstrapPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { BootstrapPollInterval = origInterval })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !givesTicket(w, r) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	const id = "6c1fc9f0-7f0a-4b53-9a5e-0d6b6a1f2f11"
	bin := writeFakeNovad(t)
	version, err := computeBundleFingerprintFiles(bin, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, result string
		break_       func(t *testing.T, home string)
		want         string // in the error
	}{
		{name: "novad stays", result: "kept"},
		{name: "novad says why not", result: "failed: the port is taken", want: "start novad inside sandbox: failed: the port is taken"},
		{name: "no token", result: "kept", want: "write novad's token inside sandbox: not confirmed (exit 1)", break_: func(t *testing.T, home string) {
			if err := os.WriteFile(filepath.Join(home, ".glitched-nova", "novad-starts"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			novad := filepath.Join(home, ".local", "bin", "novad")
			data := filepath.Join(home, ".glitched-nova")
			for _, dir := range []string{filepath.Dir(novad), data} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for name, text := range map[string]string{filepath.Join(filepath.Dir(novad), ".novad-version"): version, filepath.Join(data, "host-id"): id} {
				if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			testscript.Write(t, novad, `#!/bin/sh
while [ "$1" != --take-over ]; do shift; done
echo "token=$(cat "$2") env=$NOVA_REMOTE_TOKEN setting=$NOVA_MADE_UP" > "$HOME/seen"
printf '%s' '`+tt.result+`' > "$2.tmp" && mv "$2.tmp" "$2.result"
`)
			if tt.break_ != nil {
				tt.break_(t, home)
			}
			box := &shellBox{&mockBootstrapAdapter{endpoint: EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: srv.URL}}, home}
			inst := protocol.SandboxInstance{ID: "m_1", ProviderID: protocol.SandboxProviderInstaBox, Arch: "amd64"}
			ep, err := BootstrapNovadWithEnv(t.Context(), box, nil, inst, bin, "tok", DefaultNovadPort, map[string]string{"NOVA_MADE_UP": "yes"})
			if len(box.execCalls) != 1 || box.uploadCount != 0 {
				t.Errorf("%d commands and %d uploads", len(box.execCalls), box.uploadCount)
			}
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("%v, want %q", err, tt.want)
				}
				return
			}
			if err != nil || ep.NovadID != id {
				t.Fatalf("novad %q, %v", ep.NovadID, err)
			}
			// The token is only for the step that writes it.
			if seen, _ := os.ReadFile(filepath.Join(home, "seen")); string(seen) != "token=tok env= setting=yes\n" {
				t.Errorf("novad saw %q", seen)
			}
		})
	}
}

func TestExecTogetherEndsWithTheFirstFailure(t *testing.T) {
	box := &shellBox{&mockBootstrapAdapter{}, t.TempDir()}
	if err := os.WriteFile(filepath.Join(box.home, ".bash_logout"), []byte("echo bye\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
		return box.Exec(t.Context(), nil, "m_1", p)
	}
	steps := []protocol.SandboxExecParams{{Command: "printf one"}, {Command: "echo two; exit 3"}, {Command: "touch ~/three"}}
	got, err := execTogether(run, steps)
	if err != nil || len(got) != 2 || got[0].Stdout != "one" || got[0].ExitCode != 0 || got[1].Stdout != "two\n" || got[1].ExitCode != 3 {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(box.home, "three")); err == nil {
		t.Error("the third step ran")
	}
	// A command whose time is up has the output from before.
	got, err = execTogether(func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
		mark, _, _ := strings.Cut(strings.TrimPrefix(p.Command, "echo "), "\n")
		return protocol.SandboxExecResult{Stdout: mark + "\none" + mark + " 0\n" + mark + "\n", ExitCode: 124, TimedOut: true}, nil
	}, steps)
	if err != nil || len(got) != 2 || got[0].TimedOut || got[0].Stdout != "one" || !got[1].TimedOut {
		t.Fatalf("%+v, %v", got, err)
	}
}
