package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestSpeedHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SPEED_HELPER") != "1" {
		return
	}
	mode := os.Getenv("SPEED_HELPER_MODE")
	args := extractHelperArgs(os.Args)
	switch mode {
	case "claude-args":
		outPath := os.Getenv("SPEED_ARGS_FILE")
		if outPath != "" {
			raw, _ := json.Marshal(args)
			_ = os.WriteFile(outPath, raw, 0o600)
		}
		// Keep stdin open briefly until closed so StartSession succeeds cleanly.
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
		}
	case "codex-tier":
		outPath := os.Getenv("SPEED_TIERS_FILE")
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		var recorded []map[string]any
		flush := func() {
			if outPath != "" {
				raw, _ := json.Marshal(recorded)
				_ = os.WriteFile(outPath, raw, 0o600)
			}
		}
		writeResp := func(id json.RawMessage, result any) {
			b, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result":  result,
			})
			fmt.Println(string(b))
		}
		for sc.Scan() {
			var frame struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			switch frame.Method {
			case "initialize":
				writeResp(frame.ID, map[string]any{"userAgent": "codex-test"})
			case "thread/start":
				writeResp(frame.ID, map[string]any{"thread": map[string]any{"id": "thr_codex_speed", "model": "gpt-5.4"}})
			case "turn/start":
				recorded = append(recorded, frame.Params)
				flush()
				writeResp(frame.ID, map[string]any{"turn": map[string]any{"id": fmt.Sprintf("turn_%d", len(recorded))}})
			}
		}
	}
	os.Exit(0)
}

func TestClaudeFastModeSettingsFlagAndModelSpeeds(t *testing.T) {
	// 1. Discovered Claude models advertise Speeds: [fast].
	models, _, _ := parseClaudeInitializeModels([]claudeWireModel{
		{
			Value:          "default",
			ResolvedModel:  "claude-opus-4-6",
			DisplayName:    "Claude Opus 4.6",
			SupportsEffort: new(true),
		},
	})
	if len(models) != 1 || !slices.Equal(models[0].Speeds, []protocol.ModelSpeed{protocol.ModelSpeedFast}) {
		t.Fatalf("expected Claude model speeds [fast], got %+v", models)
	}

	// 2. StartSession passes --settings {"fastMode":true} for fast/ultrafast and {"fastMode":false} for standard.
	cases := []struct {
		name     string
		speed    protocol.ModelSpeed
		expected string
	}{
		{"standard", protocol.ModelSpeedStandard, `{"fastMode":false}`},
		{"fast", protocol.ModelSpeedFast, `{"fastMode":true}`},
		{"ultrafast", protocol.ModelSpeedUltrafast, `{"fastMode":true}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argsFile := filepath.Join(t.TempDir(), "args.json")
			ad := NewClaudeAdapter(ClaudeConfig{
				BinaryPath: os.Args[0],
				ExtraArgs:  []string{"-test.run=TestSpeedHelperProcess", "--"},
				Env: map[string]string{
					"GO_WANT_SPEED_HELPER": "1",
					"SPEED_HELPER_MODE":    "claude-args",
					"SPEED_ARGS_FILE":      argsFile,
				},
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			sess, err := ad.StartSession(ctx, SessionRequest{
				ThreadID: "thr_1",
				Model:    "claude-opus-4-6",
				Speed:    tc.speed,
			}, nil)
			if err != nil {
				t.Fatalf("StartSession: %v", err)
			}

			var gotArgs []string
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if raw, rerr := os.ReadFile(argsFile); rerr == nil && len(raw) > 0 {
					_ = json.Unmarshal(raw, &gotArgs)
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			_ = sess.Close()

			found := false
			for i := 0; i < len(gotArgs)-1; i++ {
				if gotArgs[i] == "--settings" && gotArgs[i+1] == tc.expected {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected --settings %s in claude argv, got %q", tc.expected, strings.Join(gotArgs, " "))
			}
		})
	}
}

func TestCodexModelSpeedsAndServiceTierTurnStart(t *testing.T) {
	// 1. parseCodexModelListPage parses serviceTiers / additionalSpeedTiers / defaults to [fast].
	rawPage := json.RawMessage(`{
		"data": [
			{
				"id": "gpt-5.4",
				"displayName": "GPT-5.4",
				"isDefault": true,
				"serviceTiers": [{"id": "priority"}, {"id": "ultrafast"}]
			},
			{
				"id": "gpt-5.3-codex",
				"displayName": "GPT-5.3 Codex",
				"additionalSpeedTiers": ["fast"]
			},
			{
				"id": "gpt-5.2-legacy",
				"displayName": "GPT-5.2 Legacy"
			}
		]
	}`)
	models, defModel, _, err := parseCodexModelListPage(rawPage)
	if err != nil {
		t.Fatalf("parseCodexModelListPage: %v", err)
	}
	if defModel != "gpt-5.4" || len(models) != 3 {
		t.Fatalf("unexpected parsed models: def=%q len=%d", defModel, len(models))
	}
	if !slices.Equal(models[0].Speeds, []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast}) {
		t.Fatalf("gpt-5.4 speeds = %+v, want [fast ultrafast]", models[0].Speeds)
	}
	if !slices.Equal(models[1].Speeds, []protocol.ModelSpeed{protocol.ModelSpeedFast}) {
		t.Fatalf("gpt-5.3-codex speeds = %+v, want [fast]", models[1].Speeds)
	}
	if !slices.Equal(models[2].Speeds, []protocol.ModelSpeed{protocol.ModelSpeedFast}) {
		t.Fatalf("gpt-5.2-legacy default speeds = %+v, want [fast]", models[2].Speeds)
	}

	// 2. SendTurn transmits serviceTier: "fast", "ultrafast", and null on turn/start.
	tiersFile := filepath.Join(t.TempDir(), "tiers.json")
	ad := NewCodexAdapter(CodexConfig{
		BinaryPath: os.Args[0],
		ExtraArgs:  []string{"-test.run=TestSpeedHelperProcess", "--"},
		Env: map[string]string{
			"GO_WANT_SPEED_HELPER": "1",
			"SPEED_HELPER_MODE":    "codex-tier",
			"SPEED_TIERS_FILE":     tiersFile,
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := ad.StartSession(ctx, SessionRequest{
		ThreadID: "thr_codex",
		Model:    "gpt-5.4",
	}, nil)
	if err != nil {
		t.Fatalf("StartSession codex: %v", err)
	}
	defer sess.Close()

	if err := sess.SendTurn(ctx, TurnInput{Text: "turn 1", Speed: protocol.ModelSpeedFast}); err != nil {
		t.Fatalf("SendTurn fast: %v", err)
	}
	if err := sess.SendTurn(ctx, TurnInput{Text: "turn 2", Speed: protocol.ModelSpeedUltrafast}); err != nil {
		t.Fatalf("SendTurn ultrafast: %v", err)
	}
	if err := sess.SendTurn(ctx, TurnInput{Text: "turn 3", Speed: protocol.ModelSpeedStandard}); err != nil {
		t.Fatalf("SendTurn standard: %v", err)
	}

	var recorded []map[string]any
	raw, err := os.ReadFile(tiersFile)
	if err != nil {
		t.Fatalf("read tiers file: %v", err)
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatalf("unmarshal tiers: %v", err)
	}
	if len(recorded) != 3 {
		t.Fatalf("expected 3 turn/start calls, got %d", len(recorded))
	}
	if recorded[0]["serviceTier"] != "fast" {
		t.Fatalf("turn 1 serviceTier = %#v, want \"fast\"", recorded[0]["serviceTier"])
	}
	if recorded[1]["serviceTier"] != "ultrafast" {
		t.Fatalf("turn 2 serviceTier = %#v, want \"ultrafast\"", recorded[1]["serviceTier"])
	}
	if v, ok := recorded[2]["serviceTier"]; ok && v != nil {
		t.Fatalf("turn 3 serviceTier = %#v, want nil/omitted", v)
	}
}

// A CLI that says of some models that they have effort levels has none for the
// others; one that says it of no model is older than that.
func TestClaudeModelsWithoutEffort(t *testing.T) {
	for _, tc := range []struct {
		opus, haiku string
		want        [2]bool
	}{
		{`,"supportsEffort":true`, ``, [2]bool{true, false}},
		{`,"supportsEffort":false`, `,"supportsEffort":false`, [2]bool{false, false}},
		{``, ``, [2]bool{true, true}}, // an older CLI
	} {
		var entries []claudeWireModel
		if err := json.Unmarshal([]byte(`[{"value":"claude-opus-4-6"`+tc.opus+`},{"value":"claude-haiku-4-5"`+tc.haiku+`}]`), &entries); err != nil {
			t.Fatal(err)
		}
		models, _, _ := parseClaudeInitializeModels(entries)
		if len(models) != 2 || models[0].SupportsEffort != tc.want[0] || models[1].SupportsEffort != tc.want[1] {
			t.Errorf("%q, %q: %+v", tc.opus, tc.haiku, models)
		}
	}
}
