package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCopyClaudeLogin(t *testing.T) {
	const settings, local, account = "claude/settings.json", "claude/settings.local.json", "claude.json"
	for name, c := range map[string]struct {
		hub     map[string]string
		here    map[string]string // in the sandbox before
		want    map[string]string // "" is no such file
		wantErr bool
	}{
		"a key": {
			hub: map[string]string{settings: `{"env":{"ANTHROPIC_API_KEY":"k","https_proxy":"p","CLAUDE_CODE_AUTO_COMPACT_WINDOW":"400000","DISABLE_AUTO_COMPACT":"1"},
				"model":"opus","hooks":{"Stop":[]},"statusLine":{"command":"x"},"enabledPlugins":{"a":true},"autoCompactWindow":300000}`},
			want: map[string]string{".claude/settings.json": `{"env":{"ANTHROPIC_API_KEY":"k","https_proxy":"p"}}`},
		},
		"a command": {
			hub:  map[string]string{settings: `{"apiKeyHelper":"/opt/team-key","customHeadersHelper":"x","awsAuthRefresh":"y","awsCredentialExport":"z","forceLoginMethod":"console","env":{"TEAM_KEY":"k"}}`},
			want: map[string]string{".claude/settings.json": `{"apiKeyHelper":"/opt/team-key","customHeadersHelper":"x","awsAuthRefresh":"y","awsCredentialExport":"z","forceLoginMethod":"console","env":{"TEAM_KEY":"k"}}`},
		},
		"rules": {
			hub: map[string]string{
				settings: `{"permissions":{"allow":["Bash"],"deny":["Read(.env)"],"ask":["Bash(git push:*)"],"defaultMode":"bypassPermissions"}}`,
				local:    `{"env":{"ANTHROPIC_API_KEY":"never used"},"permissions":{"allow":["Edit"],"deny":["Read(.env)","WebFetch"]}}`},
			want: map[string]string{
				".claude/settings.json":       `{"permissions":{"deny":["Read(.env)","WebFetch"],"ask":["Bash(git push:*)"]}}`,
				".claude/settings.local.json": ""},
		},
		"rules in the local file only": {
			hub:  map[string]string{local: `{"permissions":{"deny":["WebFetch"]}}`},
			want: map[string]string{".claude/settings.json": `{"permissions":{"deny":["WebFetch"]}}`},
		},
		"nothing for a sandbox": {
			hub:  map[string]string{settings: `{"model":"opus","env":{"DISABLE_AUTO_COMPACT":"1"},"permissions":{"allow":["Bash"]}}`},
			want: map[string]string{".claude/settings.json": "", ".claude.json": ""},
		},
		"the account": {
			hub: map[string]string{account: `{"oauthAccount":{"accountUuid":"a"},"primaryApiKey":"k","n":12345678901234567890,"mcpServers":{"x":{"command":"npx"}},
				"env":{"ANTHROPIC_BASE_URL":"u","DISABLE_AUTO_COMPACT":"1"},"projects":{"/w":{"allowedTools":["Bash"],"mcpServers":{"y":{"command":"/Users/u/y"}}}}}`},
			want: map[string]string{".claude.json": `{"oauthAccount":{"accountUuid":"a"},"primaryApiKey":"k","n":12345678901234567890,
				"env":{"ANTHROPIC_BASE_URL":"u"},"projects":{"/w":{"allowedTools":["Bash"]}}}`},
		},
		"files that are there": {
			hub:  map[string]string{settings: `{"env":{"ANTHROPIC_API_KEY":"new"}}`, account: `{"primaryApiKey":"new"}`},
			here: map[string]string{".claude/settings.json": `{"hooks":{}}`, ".claude.json": `{"mcpServers":{}}`},
			want: map[string]string{".claude/settings.json": `{"hooks":{}}`, ".claude.json": `{"mcpServers":{}}`},
		},
		"a broken file": {
			hub:     map[string]string{settings: `{"env":{"ANTHROPIC_API_KEY":"SECRET"`, account: `{"primaryApiKey":"k"}`},
			want:    map[string]string{".claude/settings.json": "", ".claude.json": `{"primaryApiKey":"k"}`},
			wantErr: true,
		},
		"a broken local file": {
			hub:     map[string]string{settings: `{"apiKeyHelper":"x"}`, local: `SECRET`},
			want:    map[string]string{".claude/settings.json": `{"apiKeyHelper":"x"}`},
			wantErr: true,
		},
		"not a Docker sandbox": {want: map[string]string{".claude/settings.json": "", ".claude.json": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			mount, home := t.TempDir(), t.TempDir()
			for dir, files := range map[string]map[string]string{mount: c.hub, home: c.here} {
				for path, body := range files {
					at := filepath.Join(dir, path)
					if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			err := copyClaudeLogin(mount, home)
			if (err != nil) != c.wantErr || err != nil && strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error: %v", err)
			}
			for path, want := range c.want {
				raw, err := os.ReadFile(filepath.Join(home, path))
				if want == "" {
					if !os.IsNotExist(err) {
						t.Errorf("%s: %s, %v, want none", path, raw, err)
					}
					continue
				}
				if err != nil {
					t.Errorf("%s: %v", path, err)
					continue
				}
				if !reflect.DeepEqual(parsed(t, string(raw)), parsed(t, want)) {
					t.Errorf("%s: %s\nwant %s", path, raw, want)
				}
				if info, err := os.Stat(filepath.Join(home, path)); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("%s: %v, %v", path, info, err)
				}
			}
		})
	}
}

func parsed(t *testing.T, raw string) (v any) {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		t.Fatalf("%v in %s", err, raw)
	}
	return v
}
