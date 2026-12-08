package visual

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDefaultWidgetExampleValidates(t *testing.T) {
	spec, err := ValidateWidgetRaw([]byte(DefaultWidgetExampleJSON()))
	if err != nil {
		t.Fatalf("DefaultWidgetExampleJSON failed validation: %v", err)
	}
	if spec.Version != 1 {
		t.Fatalf("version = %d, want 1", spec.Version)
	}
	if spec.Root.Type != NodeColumn {
		t.Fatalf("root.type = %q, want %q", spec.Root.Type, NodeColumn)
	}
	if len(spec.State) != 3 {
		t.Fatalf("state keys = %d, want 3", len(spec.State))
	}
}

func TestValidateWidgetAllNodeTypes(t *testing.T) {
	showLegend := true
	spec := WidgetSpec{
		State: map[string]any{
			"tab":     "overview",
			"enabled": true,
			"limit":   50,
			"region":  "us-east",
			"filter":  "",
			"sort":    "latency",
		},
		Root: Node{
			Type: NodeColumn,
			Gap:  12,
			Children: []Node{
				{
					Type:     NodeSection,
					Title:    "Overview ({{region}})",
					Subtitle: "Active tab: {{tab}}",
					Children: []Node{
						{Type: NodeText, Text: "Summary for {{region}}", Size: "md", Weight: "semibold"},
						{Type: NodeBadge, Text: "LIVE", Tone: "success"},
						{Type: NodeCallout, Title: "Heads up", Text: "Latency within budget", Tone: "accent"},
						{Type: NodeDivider},
						{Type: NodeSpacer, Grow: 1},
						{Type: NodeCode, Language: "sql", Text: "SELECT * FROM spans LIMIT 10;"},
						{Type: NodeKV, Items: []KVItem{{Key: "Region", Value: "{{region}}", Tone: "accent", Mono: true}}},
						{
							Type: NodeGrid, Columns: 2, Gap: 8,
							Children: []Node{
								{Type: NodeStat, Label: "Limit", Expr: &ScaleExpr{StateKey: "limit", Multiply: 2, Add: 10, Suffix: " req/s"}},
								{Type: NodeProgress, Label: "Budget", Percent: 64, Max: 100, Tone: "chart1"},
							},
						},
						{
							Type:           NodeTable,
							TableColumns:   []TableColumn{{Key: "svc", Label: "Service", Align: "start", Sortable: true}, {Key: "p95", Label: "P95", Align: "end", Numeric: true}},
							Rows:           []map[string]any{{"svc": "api", "p95": 42}},
							FilterStateKey: "filter",
							SortStateKey:   "sort",
						},
						{
							Type:       NodeChart,
							ChartKind:  "line",
							Categories: []string{"t1", "t2", "t3"},
							Series: []ChartSeries{
								{Name: "Prod", Tone: "chart1", Values: []float64{10, 20, 15}},
							},
							ShowLegend: &showLegend,
							Height:     240,
						},
					},
				},
				{
					Type: NodeRow, Gap: 8, Align: "center", Justify: "between", Wrap: true,
					Children: []Node{
						{Type: NodeTabs, StateKey: "tab", Options: []Option{{Value: "overview", Label: "Overview"}, {Value: "raw", Label: "Raw"}}},
						{Type: NodeSelect, StateKey: "region", Options: []Option{{Value: "us-east", Label: "US East"}, {Value: "eu-west", Label: "EU West"}}},
						{Type: NodeToggle, StateKey: "enabled", Label: "Enabled"},
						{Type: NodeSlider, StateKey: "limit", Label: "Limit", Min: 10, Max: 200, Step: 5, Unit: "req/s"},
					},
				},
				{
					Type: NodeRow, Gap: 8,
					Children: []Node{
						{Type: NodeButton, Label: "Reset", Action: &Action{Type: ActionSet, StateKey: "limit", Value: 50}},
						{Type: NodeButton, Label: "Ask", Action: &Action{Type: ActionSendPrompt, Prompt: "Inspect {{region}}"}},
						{Type: NodeButton, Label: "Open", Action: &Action{Type: ActionOpenFile, Path: "internal/visual/widget.go", Line: 12}},
						{Type: NodeButton, Label: "Docs", Action: &Action{Type: ActionOpenURL, URL: "https://example.com/docs"}},
						{Type: NodeButton, Label: "Copy", Action: &Action{Type: ActionCopy, Text: "{{region}}"}},
					},
				},
			},
		},
	}

	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got, err := ValidateWidgetRaw(raw)
	if err != nil {
		t.Fatalf("ValidateWidgetRaw failed: %v", err)
	}
	if got.Version != 1 {
		t.Fatalf("expected default version 1, got %d", got.Version)
	}
}

func TestValidateWidgetRejectsForbiddenStyleProps(t *testing.T) {
	props := []string{
		"background", "bg", "backgroundColor", "css", "style", "color", "hex",
		"font", "fontSize", "shadow", "boxShadow", "border", "borderRadius",
		"radius", "padding", "margin", "opacity", "blur",
	}
	for _, prop := range props {
		raw := `{"root":{"type":"column","children":[{"type":"text","text":"hi","` + prop + `":"#fff"}]}}`
		_, err := ValidateWidgetRaw([]byte(raw))
		if err == nil {
			t.Errorf("expected forbidden property %q to be rejected", prop)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, "$.root.children[0]."+prop) {
			t.Errorf("error for %q missing JSON path: %v", prop, msg)
		}
		if !strings.Contains(strings.ToLower(msg), "frameless") || !strings.Contains(msg, "tone") {
			t.Errorf("error for %q should explain frameless semantic tone tokens: %v", prop, msg)
		}
	}
}

func TestValidateWidgetRejectsInvalidSpecs(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantSub string
	}{
		{
			name:    "empty",
			raw:     ``,
			wantSub: "empty",
		},
		{
			name:    "invalid tone",
			raw:     `{"root":{"type":"badge","text":"ok","tone":"neon-pink"}}`,
			wantSub: "invalid tone",
		},
		{
			name:    "missing stateKey in when",
			raw:     `{"state":{"a":1},"root":{"type":"text","text":"hi","when":{"stateKey":"missing","equals":1}}}`,
			wantSub: "undefined state key",
		},
		{
			name:    "missing stateKey in template interpolation",
			raw:     `{"state":{"env":"prod"},"root":{"type":"text","text":"Running in {{region}}"}}`,
			wantSub: "interpolation {{region}}",
		},
		{
			name:    "missing stateKey in slider",
			raw:     `{"state":{},"root":{"type":"slider","stateKey":"rate","min":0,"max":10,"step":1}}`,
			wantSub: "undefined state key",
		},
		{
			name:    "missing stateKey in tabs",
			raw:     `{"state":{},"root":{"type":"tabs","stateKey":"view","options":[{"value":"a","label":"A"}]}}`,
			wantSub: "undefined state key",
		},
		{
			name:    "slider min >= max",
			raw:     `{"state":{"x":5},"root":{"type":"slider","stateKey":"x","min":10,"max":10,"step":1}}`,
			wantSub: "must be less than max",
		},
		{
			name:    "slider negative step",
			raw:     `{"state":{"x":5},"root":{"type":"slider","stateKey":"x","min":0,"max":10,"step":-1}}`,
			wantSub: "step",
		},
		{
			name:    "chart series length mismatch",
			raw:     `{"root":{"type":"chart","chartKind":"bar","categories":["a","b"],"series":[{"name":"s","values":[1]}]}}`,
			wantSub: "does not match categories length",
		},
		{
			name:    "javascript url rejected in open_url",
			raw:     `{"root":{"type":"button","label":"go","action":{"type":"open_url","url":"javascript:alert(1)"}}}`,
			wantSub: "http:// or https://",
		},
		{
			name:    "file url rejected in open_url",
			raw:     `{"root":{"type":"button","label":"go","action":{"type":"open_url","url":"file:///etc/passwd"}}}`,
			wantSub: "http:// or https://",
		},
		{
			name:    "empty open_file path rejected",
			raw:     `{"root":{"type":"button","label":"go","action":{"type":"open_file","path":"   "}}}`,
			wantSub: "path: required",
		},
		{
			name:    "empty send_prompt rejected",
			raw:     `{"root":{"type":"button","label":"go","action":{"type":"send_prompt","prompt":""}}}`,
			wantSub: "prompt: required",
		},
		{
			name:    "non-primitive state value rejected",
			raw:     `{"state":{"arr":[1,2,3]},"root":{"type":"text","text":"hi"}}`,
			wantSub: "string, number, or boolean",
		},
		{
			name:    "toggle with non-bool state rejected",
			raw:     `{"state":{"flag":"yes"},"root":{"type":"toggle","stateKey":"flag","label":"Flag"}}`,
			wantSub: "boolean",
		},
		{
			name:    "unknown field rejected",
			raw:     `{"root":{"type":"text","text":"hi","mysteryProp":true}}`,
			wantSub: "unknown field",
		},
		{
			name:    "missing table filterStateKey",
			raw:     `{"root":{"type":"table","tableColumns":[{"key":"a","label":"A"}],"filterStateKey":"q"}}`,
			wantSub: "undefined state key",
		},
		{
			name:    "missing chart series visibleWhen stateKey",
			raw:     `{"root":{"type":"chart","chartKind":"bar","categories":["a"],"series":[{"name":"s","values":[1],"visibleWhen":{"stateKey":"show"}}]}}`,
			wantSub: "undefined state key",
		},
		{
			name:    "chart height out of range",
			raw:     `{"root":{"type":"chart","chartKind":"bar","categories":["a"],"series":[{"name":"s","values":[1]}],"height":80}}`,
			wantSub: "120 and 480",
		},
		{
			name:    "action set undefined stateKey",
			raw:     `{"root":{"type":"button","label":"Set","action":{"type":"set","stateKey":"missing","value":1}}}`,
			wantSub: "undefined state key",
		},
		{
			name:    "action copy empty text",
			raw:     `{"root":{"type":"button","label":"Copy","action":{"type":"copy","text":""}}}`,
			wantSub: "text: required",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateWidgetRaw([]byte(tc.raw))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestValidateWidgetCaps(t *testing.T) {
	t.Run("max bytes", func(t *testing.T) {
		big := make([]byte, MaxWidgetBytes+1)
		for i := range big {
			big[i] = ' '
		}
		if _, err := ValidateWidgetRaw(big); err == nil {
			t.Fatal("expected error for oversized widget bytes")
		}
	})

	t.Run("max depth 24", func(t *testing.T) {
		leaf := Node{Type: NodeText, Text: "deep"}
		cur := leaf
		for i := 0; i < 24; i++ {
			cur = Node{Type: NodeColumn, Children: []Node{cur}}
		}
		raw, _ := json.Marshal(WidgetSpec{Root: cur})
		if _, err := ValidateWidgetRaw(raw); err == nil || !strings.Contains(err.Error(), "depth") {
			t.Fatalf("expected depth cap error, got %v", err)
		}
	})

	t.Run("max nodes 1000", func(t *testing.T) {
		children := make([]Node, 1000)
		for i := range children {
			children[i] = Node{Type: NodeDivider}
		}
		raw, _ := json.Marshal(WidgetSpec{Root: Node{Type: NodeColumn, Children: children}})
		if _, err := ValidateWidgetRaw(raw); err == nil || !strings.Contains(err.Error(), "node count") {
			t.Fatalf("expected node count cap error, got %v", err)
		}
	})

	t.Run("max table rows 500", func(t *testing.T) {
		rows := make([]map[string]any, 501)
		for i := range rows {
			rows[i] = map[string]any{"k": i}
		}
		raw, _ := json.Marshal(WidgetSpec{Root: Node{
			Type:         NodeTable,
			TableColumns: []TableColumn{{Key: "k", Label: "K"}},
			Rows:         rows,
		}})
		if _, err := ValidateWidgetRaw(raw); err == nil || !strings.Contains(err.Error(), "rows") {
			t.Fatalf("expected table row cap error, got %v", err)
		}
	})

	t.Run("max state keys 32", func(t *testing.T) {
		st := make(map[string]any, 33)
		for i := 0; i < 33; i++ {
			st[string(rune('a'+i%26))+strings.Repeat("x", i/26)] = i
		}
		raw, _ := json.Marshal(WidgetSpec{State: st, Root: Node{Type: NodeDivider}})
		if _, err := ValidateWidgetRaw(raw); err == nil || !strings.Contains(err.Error(), "state keys") {
			t.Fatalf("expected state key cap error, got %v", err)
		}
	})

	t.Run("max chart categories 2000", func(t *testing.T) {
		cats := make([]string, 2001)
		vals := make([]float64, 2001)
		for i := range cats {
			cats[i] = "c"
		}
		raw, _ := json.Marshal(WidgetSpec{Root: Node{
			Type:       NodeChart,
			ChartKind:  "line",
			Categories: cats,
			Series:     []ChartSeries{{Name: "s", Values: vals}},
		}})
		if _, err := ValidateWidgetRaw(raw); err == nil || !strings.Contains(err.Error(), "categories") {
			t.Fatalf("expected chart categories cap error, got %v", err)
		}
	})

	t.Run("max chart values 20000", func(t *testing.T) {
		cats := make([]string, 1000)
		vals := make([]float64, 1000)
		for i := range cats {
			cats[i] = "c"
		}
		series := make([]ChartSeries, 21)
		for i := range series {
			series[i] = ChartSeries{Name: "s", Values: vals}
		}
		raw, _ := json.Marshal(WidgetSpec{Root: Node{
			Type:       NodeChart,
			ChartKind:  "line",
			Categories: cats,
			Series:     series,
		}})
		if _, err := ValidateWidgetRaw(raw); err == nil || !strings.Contains(err.Error(), "total chart values") {
			t.Fatalf("expected total chart values cap error, got %v", err)
		}
	})

	t.Run("max text field 8000 chars", func(t *testing.T) {
		raw, _ := json.Marshal(WidgetSpec{Root: Node{Type: NodeText, Text: strings.Repeat("a", 8001)}})
		if _, err := ValidateWidgetRaw(raw); err == nil || !strings.Contains(err.Error(), "8000 characters") {
			t.Fatalf("expected text char cap error, got %v", err)
		}
	})
}

func TestEvalCondition(t *testing.T) {
	state := map[string]any{
		"env":   "prod",
		"count": float64(10),
		"zero":  float64(0),
		"flag":  true,
		"off":   false,
		"empty": "",
	}
	gt5 := 5.0
	lt20 := 20.0
	tr := true
	fa := false

	if !EvalCondition(nil, state) {
		t.Fatal("nil condition must evaluate true")
	}
	if !EvalCondition(&Condition{StateKey: "env", Equals: "prod"}, state) {
		t.Fatal("equals string failed")
	}
	if !EvalCondition(&Condition{StateKey: "count", Equals: 10}, state) {
		t.Fatal("equals numeric int vs float64 failed")
	}
	if !EvalCondition(&Condition{StateKey: "env", NotEquals: "staging"}, state) {
		t.Fatal("notEquals failed")
	}
	if !EvalCondition(&Condition{StateKey: "count", GT: &gt5, LT: &lt20}, state) {
		t.Fatal("combined gt+lt failed")
	}
	if EvalCondition(&Condition{StateKey: "zero", GT: &gt5}, state) {
		t.Fatal("zero > 5 should be false")
	}
	if !EvalCondition(&Condition{StateKey: "flag", Truthy: &tr}, state) {
		t.Fatal("truthy true failed")
	}
	if !EvalCondition(&Condition{StateKey: "empty", Truthy: &fa}, state) {
		t.Fatal("truthy false on empty string failed")
	}
	if EvalCondition(&Condition{StateKey: "off"}, state) {
		t.Fatal("default truthiness on false should be false")
	}
	if EvalCondition(&Condition{StateKey: "missing", Equals: "x"}, state) {
		t.Fatal("missing key equals should be false")
	}
}

func TestEvalScaleExpr(t *testing.T) {
	state := map[string]any{"users": float64(25), "name": "nova"}

	val, formatted, ok := EvalScaleExpr(&ScaleExpr{
		StateKey: "users",
		Multiply: 1.5,
		Add:      2.5,
		Decimals: 2,
		Prefix:   "$",
		Suffix:   "/mo",
	}, state)
	if !ok || val != 40 || formatted != "$40.00/mo" {
		t.Fatalf("got (%v, %q, %v), want (40, $40.00/mo, true)", val, formatted, ok)
	}

	val, formatted, ok = EvalScaleExpr(&ScaleExpr{StateKey: "users", Suffix: " seats"}, state)
	if !ok || val != 25 || formatted != "25 seats" {
		t.Fatalf("default multiply=1: got (%v, %q, %v), want (25, 25 seats, true)", val, formatted, ok)
	}

	if _, _, ok := EvalScaleExpr(&ScaleExpr{StateKey: "name"}, state); ok {
		t.Fatal("non-numeric state key must return ok=false")
	}
	if _, _, ok := EvalScaleExpr(nil, state); ok {
		t.Fatal("nil expr must return ok=false")
	}
}

func TestInterpolateText(t *testing.T) {
	state := map[string]any{
		"env":   "prod",
		"count": float64(42),
		"ratio": 0.75,
		"ok":    true,
		"trick": "{{env}}",
	}
	got := InterpolateText("Env={{env}} Count={{ count }} Ratio={{ratio}} OK={{ok}} Unknown={{missing}}", state)
	want := "Env=prod Count=42 Ratio=0.75 OK=true Unknown={{missing}}"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// Non-recursive: value containing {{env}} must not be re-expanded.
	if got := InterpolateText("Literal={{trick}}", state); got != "Literal={{env}}" {
		t.Fatalf("non-recursive interpolation failed: got %q", got)
	}

	// Unclosed outer braces before real token still interpolate inner token safely.
	if got := InterpolateText("prefix {{notclosed {{env}} suffix", state); got != "prefix {{notclosed prod suffix" {
		t.Fatalf("nested open braces failed: got %q", got)
	}
}
