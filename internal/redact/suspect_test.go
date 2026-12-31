package redact_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/redact"
)

func TestSuspect(t *testing.T) {
	known := []string{"correct horse battery", "4817", "no"}
	for text, line := range map[string]int{
		"Log in with correct horse battery.":                         1,
		"One\nTwo\nPassword: hunter":                                 3,
		"The password is hunter22.":                                  1,
		"Use the PIN: 4711 for the door":                             1,
		"**API key:** `abc123def`":                                   1,
		"export DEPLOY_TOKEN=abcdefgh":                               1,
		"Clone https://me:pw@example.com/x.git":                      1,
		"Send Authorization: Bearer abcdefghijklmnopqrst":            1,
		"sk-" + strings.Repeat("abcd", 6):                            1,
		"ghp_abcdefghijklmnopqrst":                                   1,
		"-----BEGIN OPENSSH PRIVATE KEY-----":                        1,
		"The key is\n\n9f86d081884c7d659a2feaa0c55ad015a3bf4f1b":     3,
		"AKIAABCDEFGHIJKLMNOP":                                       1,
		"Header.\neyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl": 2,

		"One\nOpen the gate with 4817.":                                               2,
		"Password: #v7!x2@Q9":                                                         1,
		"The password is $v7!x2@Q9 here":                                              1,
		"Password: <v7!x2@Q9":                                                         1,
		"Password: \"violet river lantern\"":                                          1,
		"Password: 'violet river' for the door":                                       1,
		"Run curl -u 'deploy:q7!m2@z9' https://staging.example.test/health":           1,
		"Run curl --user=deploy:hunter https://staging.example.test/health":           1,
		"curl \"https://staging.example.test\" \\\n  -u \"$STAGING_USER:q7!m2@z9\"":   1,
		"Password: \"leave the lantern here\"":                                        1,
		"curl 'https://deploy:$q7!m2@staging.example.test/health'":                    1,
		"curl 'https://example.test/?a=1&b=2' -u me:hunter":                           1,
		"curl 'https://deploy:q7!m2@staging.example.test/health' -u \"deploy:$PASS\"": 1,
		"curl -u 'deploy:--winter-river' https://staging.example.test":                1,
		"curl 'https://deploy:$q7.@staging.example.test/health'":                      1,
		"curl -u 'deploy:$q7.' https://staging.example.test":                          1,
		"curl -u 'deploy:$q7. winter dusk' https://staging.example.test":              1,
		"curl -u \"$NAME\":\"hunter\" https://staging.example.test":                   1,
		"curl -u deploy:'hunter' https://staging.example.test":                        1,
		"Password: /k7p2a9":                                                           1,
		"Password: {v7!x2@Q9}":                                                        1,
		"The token is in the vault; API key: a1-b2-c3-d4-e5-f6":                       1,
		"Password: token: abc123def":                                                  1,
		"password: /x9!kQ2@z":                                                         1,
		"API key: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b":                           1,

		"": 0,
		"Replace `password: \"your password here\"` with a reference. Run curl -u \"$USER:$PASS\" or curl -u me:$PASS, or curl -u \"$USER\":\"$PASS\" x, or clone https://me:$PASS@example.com/x.git.": 0,
		"Run docker run -u 1000:1000 img, docker run --user app:app img, or curl -fsS https://example.test/health && docker run --user app:app img and git push -u origin main.":                       0,
		"Ports 48170 and 14817 are open.": 0,
		"Review commit 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b, then `sha: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b`.":                                                                 0,
		"https://github.com/a/b/commit/9f86d081884c7d659a2feaa0c55ad015a3bf4f1b":                                                                                                        0,
		"Password: ${DB_PASSWORD}\nToken: /run/secrets/token2\npassword: [redacted]\nsecret: --secret-file\npassword: <DB_PASSWORD_2>, secret: {{ secrets.X2 }}, token: {{secrets.X2}}": 0,
		protocol.DefaultCaptainRolePrompt:                                                 0,
		protocol.DefaultCrewRolePrompt:                                                    0,
		"Secrets: never commit them. Tokens: ask me first.":                               0,
		"The password is in the vault. The token is $TOKEN, the API key: <your key>.":     0,
		"Never print a token = value pair, or a password: it stays in the vault.":         0,
		"Write to me@example.com. Keep max tokens: 200000 and token limits: 400k.":        0,
		"See thr_3f81b795-00ed-411a-8feb-717c9943765f and claude-haiku-4-5-20251001.":     0,
		"Read /home/user/.glitched-nova/worktrees/glitched-nova/AGENTS.md, then go on.":   0,
		"Use skateboarding, ghostwriters and internationalizations. Be short.":            0,
		"https://github.com/bigx333/glitched-nova/pull/670 shows how. Basic rules apply.": 0,
	} {
		got, found := redact.Suspect(text, known)
		if found != (line > 0) || got.Line != line {
			t.Errorf("Suspect(%.60q) = %+v, %v, want line %d", text, got, found, line)
		}
		if found && got.Known != (strings.Contains(text, "horse") || strings.Contains(text, "4817")) {
			t.Errorf("Suspect(%.60q) = %+v: is it known?", text, got)
		}
	}
}
