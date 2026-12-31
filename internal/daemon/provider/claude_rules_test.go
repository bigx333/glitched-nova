package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// Claude Code asks about an allowed tool only because of a rule or a check, and
// often doesn't say which. So Nova passes on what the user always allows, and
// answers nothing itself.
func TestClaudeAsksDespiteAlwaysAllow(t *testing.T) {
	out := &bufferWriteCloser{}
	events := make(chan AgentEvent, 8)
	s := &claudeSession{stdin: out, events: events, allowedTools: map[string]bool{}, pendingRequests: map[string]*claudePendingRequest{}}
	ask := func(id, more string) protocol.RuntimeRequest {
		t.Helper()
		s.handleLine([]byte(`{"type":"control_request","request_id":"` + id + `","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"x"}` + more + `}}`))
		if len(events) != 1 {
			t.Fatalf("%s wasn't asked; wrote %s", id, out)
		}
		return (<-events).RuntimeRequest.Request
	}
	ask("first", `,"permission_suggestions":[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"x *"}],"behavior":"allow","destination":"localSettings"}]`)
	if err := s.RespondRequest(context.Background(), "first", map[string]any{"decision": "always", "rulePattern": "Bash"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ruleContent":"x *"`, `"rules":[{"toolName":"Bash"}]`, `"destination":"session"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("Claude Code isn't told %s: %s", want, out)
		}
	}
	out.Reset()
	// As Claude Code 2.1.358 asks for a rule on "git push": alone, in a longer
	// command, after a cd, and for a rule on all of Bash.
	for id, more := range map[string]string{
		"alone": `,"decision_reason_type":"rule","decision_reason_rule_source":"flagSettings"`,
		"part":  `,"decision_reason_type":"subcommandResults"`,
		"cd":    `,"decision_reason_type":"other","decision_reason":"This command changes directory first."`,
		"bare":  ``,
	} {
		if r := ask(id, more); r.OnceOnly != (id == "alone") {
			t.Errorf("%s: OnceOnly is %v", id, r.OnceOnly)
		}
	}
	if out.Len() > 0 {
		t.Errorf("Nova answered itself: %s", out)
	}
}

func TestAllowToolsKeepsTheRules(t *testing.T) {
	rules := map[string]any{"deny": []string{"Read(./.env)"}}
	settings := map[string]any{"permissions": rules}
	allowTools(settings, []string{"Bash"})
	got, _ := json.Marshal(settings)
	if want := `{"permissions":{"allow":["Bash"],"deny":["Read(./.env)"]}}`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if rules["allow"] != nil {
		t.Error("the hub's own rules were changed")
	}
}

func TestClaudeSaysWhenTheHubsRulesDontApply(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	testscript.Write(t, bin, `#!/bin/sh
start() { echo '{"type":"system","subtype":"init","session_id":"s"}'; }
if [ "$EARLY" = yes ]; then start; fi
IFS= read -r first
case "$first" in *'"subtype":"initialize"'*) ;; *) exit 1 ;; esac
asked=no
while IFS= read -r line; do
  case "$line" in
    *'"subtype":"list_permission_rules"'*)
      [ -n "$REPLY" ] && [ "$asked" = no ] || exit 2
      asked=yes
      [ "$REPLY" = silent ] && continue
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo '{"type":"control_response","response":{"subtype":"success","request_id":"other","response":{"state":{"managedOnly":true}}}}'
      printf '{"type":"control_response","response":{"request_id":"%s",%s}}\n' "$id" "$REPLY" "$id" "$REPLY"
      ;;
    *'"type":"user"'*)
      [ -z "$REPLY" ] || [ "$asked" = yes ] || exit 3
      start
      start
      echo '{"type":"result","subtype":"success","session_id":"s","result":"done"}'
      exit ;;
  esac
done
`)
	deny := &ClaudeRules{Deny: []string{"WebFetch"}}
	ask := &ClaudeRules{Ask: []string{"Bash(git push *)"}}
	const on = `"subtype":"success","response":{"state":{"managedOnly":true}}`
	for name, tc := range map[string]struct {
		rules *ClaudeRules
		req   SessionRequest
		reply string // Empty if the CLI shouldn't be asked.
		want  int
	}{
		"deny":           {deny, SessionRequest{}, on, 1},
		"ask":            {ask, SessionRequest{}, on, 1},
		"early init":     {ask, SessionRequest{Env: map[string]string{"EARLY": "yes"}}, on, 1},
		"off":            {deny, SessionRequest{}, `"subtype":"success","response":{"state":{"managedOnly":false}}`, 0},
		"unknown":        {deny, SessionRequest{}, `"subtype":"success","response":{"state":{}}`, 0},
		"not a boolean":  {ask, SessionRequest{}, `"subtype":"success","response":{"state":{"managedOnly":"true"}}`, 0},
		"older CLI":      {deny, SessionRequest{}, `"subtype":"error","error":"unsupported"`, 0},
		"no answer":      {deny, SessionRequest{}, "silent", 0},
		"no hub":         {nil, SessionRequest{}, "", 0},
		"no rules":       {&ClaudeRules{}, SessionRequest{}, "", 0},
		"no full access": {&ClaudeRules{NoFullAccess: true}, SessionRequest{}, "", 0},
		"without tools":  {deny, SessionRequest{DisableTools: true}, "", 0},
		"one question":   {deny, SessionRequest{OneQuestion: true}, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.Hub.Rules = tc.rules
			cfg := ClaudeConfig{BinaryPath: bin, Env: map[string]string{"REPLY": tc.reply}}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			s, err := NewClaudeAdapter(cfg).StartSession(ctx, tc.req, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SendTurn(ctx, TurnInput{Text: "go"}); err != nil {
				t.Fatal(err)
			}
			started, finished := false, false
			told := 0
			for ev := range s.Events() {
				switch ev.Kind {
				case EventSessionStarted:
					started = true
				case EventNotice:
					if !started || ev.Notice != HubRulesOff {
						t.Errorf("unexpected notice %q (started %v)", ev.Notice, started)
					}
					told++
				case EventTurnCompleted:
					finished = ev.TurnCompleted.Outcome == "settled" && ev.TurnCompleted.StopReason == "success"
				}
			}
			if !finished {
				t.Error("the first turn didn't finish successfully")
			}
			if told != tc.want {
				t.Errorf("told %d times, want %d", told, tc.want)
			}
		})
	}
}

// Claude Code starts writing while Nova is still sending the first message.
// Both messages exceed a pipe buffer, so handling init must leave stdout draining.
func TestClaudeReadsInitDuringALargeFirstTurn(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	testscript.Write(t, bin, `#!/bin/sh
IFS= read -r first
case "$first" in *'"subtype":"initialize"'*) ;; *) exit 1 ;; esac
# Read past the small startup requests, leaving most of the turn in the pipe.
dd bs=1 count=1024 of=/dev/null 2>/dev/null
echo '{"type":"system","subtype":"init","session_id":"s"}'
printf '%1048576s\n' ''
IFS= read -r rest
echo '{"type":"result","subtype":"success","session_id":"s","result":"done"}'
`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := SessionRequest{Hub: AgentSettings{Rules: &ClaudeRules{Deny: []string{"WebFetch"}}}}
	s, err := NewClaudeAdapter(ClaudeConfig{BinaryPath: bin}).StartSession(ctx, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SendTurn(ctx, TurnInput{Text: strings.Repeat("x", 1<<20)}); err != nil {
		t.Fatal(err)
	}
	if ev := waitEvent(t, s.Events(), EventTurnCompleted, 5*time.Second); ev.TurnCompleted.StopReason != "success" {
		t.Fatalf("first turn: %+v", ev.TurnCompleted)
	}
}

// The user hears once in a session that Claude Code doesn't give full access.
func TestClaudeSaysThatFullAccessIsOff(t *testing.T) {
	for name, tc := range map[string]struct {
		req   SessionRequest
		modes []string // of each turn
		want  int
	}{
		"off":               {SessionRequest{PermissionMode: protocol.PermissionFullAccess}, []string{"default", "default"}, 1},
		"off, was planning": {SessionRequest{PermissionMode: protocol.PermissionFullAccess, Rights: SessionRights{Mode: "bypassPermissions"}}, []string{"default"}, 1},
		"on":                {SessionRequest{PermissionMode: protocol.PermissionFullAccess}, []string{"bypassPermissions"}, 0},
		"on, plans later":   {SessionRequest{PermissionMode: protocol.PermissionFullAccess}, []string{"bypassPermissions", "plan"}, 0},
		"not asked for":     {SessionRequest{PermissionMode: protocol.PermissionSupervised}, []string{"default"}, 0},
		"an older version":  {SessionRequest{PermissionMode: protocol.PermissionFullAccess}, []string{""}, 0},
		"without tools":     {SessionRequest{PermissionMode: protocol.PermissionFullAccess, DisableTools: true}, []string{"plan"}, 0},
	} {
		events := make(chan AgentEvent, 8)
		s := &claudeSession{events: events, req: tc.req}
		for _, mode := range tc.modes {
			raw, _ := json.Marshal(map[string]any{"type": "system", "subtype": "init", "permissionMode": mode})
			s.handleLine(raw)
		}
		close(events)
		told := 0
		for ev := range events {
			if ev.Kind == EventNotice && ev.Notice == FullAccessOff {
				told++
			}
		}
		if told != tc.want {
			t.Errorf("%s: told %d times, want %d", name, told, tc.want)
		}
	}
}

// The user hears it too if Claude Code refuses full access once a plan is allowed.
func TestClaudeSaysThatFullAccessIsOffAfterAPlan(t *testing.T) {
	for mode, want := range map[string]int{"default": 1, "bypassPermissions": 0} {
		s, _ := planSession(protocol.PermissionPlan)
		s.req.FullAfterPlan = true
		status := func(mode string) {
			s.handleLine([]byte(`{"type":"system","subtype":"status","status":null,"permissionMode":"` + mode + `"}`))
		}
		status("default") // It wasn't asked for anything yet.
		s.ask(t, "1", protocol.ToolExitPlan, planInput)
		if err := s.RespondRequest(t.Context(), "1", map[string]any{"decision": "allow", "afterPlan": string(protocol.PermissionFullAccess)}); err != nil {
			t.Fatal(err)
		}
		status("plan")
		status(mode)
		status("default")
		told := 0
		for len(s.events) > 0 {
			if ev := <-s.events; ev.Notice == FullAccessOff {
				told++
			}
		}
		if told != want {
			t.Errorf("%s: told %d times, want %d", mode, told, want)
		}
	}
}

func TestReadClaudeRules(t *testing.T) {
	defer func(dir string) { claudeManagedDir = dir }(claudeManagedDir)
	for name, tc := range map[string]struct {
		shared, local string
		managed       map[string]string
		want          ClaudeRules
		unread        bool
	}{
		"none": {},
		"both files": {
			shared: `{"permissions":{"allow":["Bash"],"deny":["Read(/Users/u/.env)",7,""],"ask":["Bash(git push *)"],"defaultMode":"bypassPermissions"}}`,
			local:  `{"permissions":{"deny":["Read(/Users/u/.env)","WebFetch"],"disableBypassPermissionsMode":"disable"}}`,
			want:   ClaudeRules{Deny: []string{"Read(/Users/u/.env)", "WebFetch"}, Ask: []string{"Bash(git push *)"}, NoFullAccess: true},
		},
		"another kind of value": {shared: `{"permissions":{"deny":"Bash","ask":{},"disableBypassPermissionsMode":true}}`},
		"exceptions of one file": {
			shared: `{"permissions":{"deny":["Read(*.env)","Read(!sample.env)"]}}`, local: `{"permissions":{"ask":["WebFetch"]}}`,
			want: ClaudeRules{Deny: []string{"Read(*.env)", "Read(!sample.env)"}, Ask: []string{"WebFetch"}},
		},
		"an exception to another file's rule": {
			shared: `{"permissions":{"deny":["Read(*.env)"]}}`, local: `{"permissions":{"deny":["Read(!sample.env)"]}}`,
			want: ClaudeRules{Deny: []string{"Read(*.env)"}},
		},
		"no exceptions, only like them": {
			shared: `{"permissions":{"deny":["Read(./docs/(!draft).txt)","Bash(! x)"]}}`, local: `{"permissions":{"deny":["WebFetch"]}}`,
			want: ClaudeRules{Deny: []string{"Read(./docs/(!draft).txt)", "Bash(! x)", "WebFetch"}},
		},
		"managed settings that can't be read": {managed: map[string]string{"managed-settings.d": "a file"}, unread: true},
		"a managed computer": {
			managed: map[string]string{"managed-settings.json": `{"permissions":{"disableBypassPermissionsMode":"disable"}}`, "managed-settings.d/10-net.json": `{"permissions":{"deny":["WebFetch"]}}`, "managed-settings.d/.old.json": `{`},
			want:    ClaudeRules{Deny: []string{"WebFetch"}, NoFullAccess: true},
		},
		"one is broken": {shared: `{"permissions":{"deny":["WebFetch"]}}`, local: `{`, want: ClaudeRules{Deny: []string{"WebFetch"}}, unread: true},
	} {
		dir := t.TempDir()
		claudeManagedDir = t.TempDir()
		for file, text := range tc.managed {
			writeFile(t, filepath.Join(claudeManagedDir, file), text)
		}
		for file, text := range map[string]string{"settings.json": tc.shared, "settings.local.json": tc.local} {
			if text != "" {
				writeFile(t, filepath.Join(dir, file), text)
			}
		}
		got := ReadAgentSettings(func(key string) string { return map[string]string{"CLAUDE_CONFIG_DIR": dir}[key] })
		if !reflect.DeepEqual(got.Rules, &tc.want) || got.RulesUnknown != tc.unread {
			t.Errorf("%s: %+v, unknown %v", name, got.Rules, got.RulesUnknown)
		}
	}
}

func TestTheHubsLastRulesHold(t *testing.T) {
	rules := func(deny ...string) *ClaudeRules { return &ClaudeRules{Deny: deny} }
	type known struct {
		rules   *ClaudeRules
		unknown bool
	}
	all, part, older := known{rules("b"), false}, known{rules("b"), true}, known{}
	for _, tc := range []struct{ before, news, want known }{
		{known{nil, true}, all, all}, // A new sandbox.
		{known{nil, true}, part, part},
		{known{nil, true}, older, known{nil, false}},
		{known{nil, false}, all, all}, // It has only heard from an older hub.
		{known{nil, false}, part, part},
		{known{nil, false}, older, known{nil, false}},
		{known{rules("a"), true}, all, all},
		{known{rules("a"), true}, part, known{rules("a", "b"), true}},
		{known{rules("a"), true}, older, known{rules("a"), true}},
		{known{rules("a"), false}, all, all},
		{known{rules("a"), false}, part, known{rules("a", "b"), false}},
		{known{rules("a"), false}, older, known{rules("a"), false}},
		{known{rules("b"), false}, part, all},                                    // the same
		{known{rules("a"), false}, known{rules(), false}, known{rules(), false}}, // none any more
	} {
		got := AgentSettings{Rules: tc.before.rules, RulesUnknown: tc.before.unknown}.Updated(AgentSettings{Rules: tc.news.rules, RulesUnknown: tc.news.unknown}, nil)
		if !reflect.DeepEqual(known{got.Rules, got.RulesUnknown}, tc.want) {
			t.Errorf("%+v, then %+v: %+v, unknown %v", tc.before, tc.news, got.Rules, got.RulesUnknown)
		}
	}
}

// The rules don't show in the process list, and their file goes with the session.
func TestClaudeGetsTheRulesInAFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	left := func() (files []string) {
		files, _ = filepath.Glob(filepath.Join(tmp, "nova-claude-*"))
		return files
	}
	cwd, bin := t.TempDir(), filepath.Join(t.TempDir(), "claude")
	testscript.Write(t, bin, `#!/bin/sh
printf '%s ' "$@" > args
while [ $# -gt 0 ]; do
  if [ "$1" = --settings ]; then ls -l "$2" > mode; cat "$2" > got; fi
  shift
done
echo '{"type":"system","subtype":"init","session_id":"s","permissionMode":"default"}'
cat > /dev/null
`)
	// A project can't take a rule away.
	writeFile(t, filepath.Join(cwd, ".claude", "settings.json"), `{"permissions":{"deny":[],"allow":["WebFetch"]}}`)
	req := SessionRequest{Cwd: cwd, Rights: SessionRights{Allowed: []string{"Bash"}}, Hub: AgentSettings{
		RulesUnknown: true,
		Rules:        &ClaudeRules{Deny: []string{"Read(/Users/u/private)"}, Ask: []string{"Bash(git push *)"}, NoFullAccess: true},
	}}
	s, err := NewClaudeAdapter(ClaudeConfig{BinaryPath: bin}).StartSession(t.Context(), req, NewTurnControl(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	if ev := waitEvent(t, s.Events(), EventNotice, 5*time.Second); ev.Notice != HubRulesUnknown {
		t.Errorf("the user is told %q", ev.Notice)
	}
	read := func(name string) string {
		raw, _ := os.ReadFile(filepath.Join(cwd, name))
		return string(raw)
	}
	const want = `{"fastMode":false,"permissions":{"allow":["Bash"],"ask":["Bash(git push *)"],"deny":["Read(/Users/u/private)"],"disableBypassPermissionsMode":"disable"}}`
	if got := read("got"); got != want {
		t.Errorf("Claude Code got %s", got)
	}
	if strings.Contains(read("args"), "private") || !strings.HasPrefix(read("mode"), "-rw------- ") || len(left()) != 1 {
		t.Errorf("arguments %s, file %s, %v", read("args"), read("mode"), left())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(left()) != 0 {
		t.Errorf("%v stays", left())
	}

	testscript.Write(t, bin+"-broken", "#!/nowhere/sh\n")
	if _, err := NewClaudeAdapter(ClaudeConfig{BinaryPath: bin + "-broken"}).StartSession(t.Context(), req, NewTurnControl(t.Context())); err == nil || len(left()) != 0 {
		t.Errorf("a start that failed: %v, %v stays", err, left())
	}
	t.Setenv("TMPDIR", filepath.Join(tmp, "missing"))
	if _, err := NewClaudeAdapter(ClaudeConfig{BinaryPath: bin}).StartSession(t.Context(), req, NewTurnControl(t.Context())); err == nil {
		t.Error("it started without the rules")
	}
}
