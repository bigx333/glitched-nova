package visuals_test

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

func TestWidgetViewInteractiveControlsAndNodes(t *testing.T) {
	specJSON := `{
		"version": 1,
		"state": {
			"env": "prod",
			"showBaseline": true,
			"budgetMs": 120,
			"region": "us"
		},
		"root": {
			"type": "column",
			"gap": 10,
			"children": [
				{
					"type": "row",
					"justify": "between",
					"align": "center",
					"gap": 8,
					"children": [
						{
							"type": "tabs",
							"stateKey": "env",
							"options": [
								{"value": "prod", "label": "Production"},
								{"value": "staging", "label": "Staging"}
							]
						},
						{
							"type": "toggle",
							"stateKey": "showBaseline",
							"label": "Show baseline"
						}
					]
				},
				{
					"type": "grid",
					"columns": 2,
					"gap": 10,
					"children": [
						{
							"type": "stat",
							"label": "Latency ({{env}})",
							"value": "84 ms",
							"delta": "-12%",
							"deltaTone": "success",
							"when": {"stateKey": "env", "equals": "prod"},
							"sparkline": [110, 98, 92, 84]
						},
						{
							"type": "stat",
							"label": "Latency ({{env}})",
							"value": "41 ms",
							"delta": "-4%",
							"deltaTone": "success",
							"when": {"stateKey": "env", "equals": "staging"},
							"sparkline": [50, 46, 44, 41]
						},
						{
							"type": "stat",
							"label": "SLO Budget",
							"tone": "accent",
							"expr": {"stateKey": "budgetMs", "multiply": 1, "suffix": " ms"}
						}
					]
				},
				{
					"type": "section",
					"title": "Section {{env}}",
					"subtitle": "Baseline visible",
					"when": {"stateKey": "showBaseline", "equals": true},
					"children": [
						{"type": "callout", "tone": "warning", "title": "Heads up", "text": "Running in {{env}}"},
						{"type": "badge", "tone": "success", "text": "Healthy {{env}}"},
						{"type": "progress", "label": "Budget usage", "tone": "accent", "max": 200, "expr": {"stateKey": "budgetMs", "multiply": 1, "suffix": " ms"}},
						{"type": "kv", "items": [{"key": "Region", "value": "{{region}}", "mono": true}]},
						{"type": "code", "language": "bash", "text": "echo {{env}}"},
						{"type": "divider"},
						{"type": "spacer", "gap": 4}
					]
				},
				{
					"type": "slider",
					"label": "Budget target",
					"stateKey": "budgetMs",
					"min": 50,
					"max": 250,
					"step": 10,
					"unit": "ms"
				},
				{
					"type": "select",
					"label": "Region",
					"stateKey": "region",
					"options": [
						{"value": "us", "label": "US East"},
						{"value": "eu", "label": "EU West"}
					]
				},
				{
					"type": "row",
					"gap": 8,
					"children": [
						{
							"type": "button",
							"label": "Raise budget",
							"tone": "accent",
							"action": {"type": "set", "stateKey": "budgetMs", "value": 180}
						},
						{
							"type": "button",
							"label": "Investigate",
							"action": {"type": "send_prompt", "prompt": "Check latency in {{env}}"}
						},
						{
							"type": "button",
							"label": "Confirm deploy",
							"action": {"type": "send_prompt", "prompt": "Deploy {{env}} now", "confirm": true}
						},
						{
							"type": "button",
							"label": "Open config",
							"action": {"type": "open_file", "path": "cmd/nova/main.go", "line": 12}
						},
						{
							"type": "button",
							"label": "Copy env",
							"action": {"type": "copy", "text": "env={{env}}"}
						}
					]
				}
			]
		}
	}`

	spec, err := visual.ValidateWidgetRaw([]byte(specJSON))
	if err != nil {
		t.Fatalf("ValidateWidgetRaw: %v", err)
	}

	var (
		sentPrompts []string
		openedPath  string
		openedLine  int
		copiedText  string
	)
	actions := visuals.HostActions{
		SendPrompt: func(_, prompt string) { sentPrompts = append(sentPrompts, prompt) },
		OpenFile:   func(_, path string, line int) { openedPath, openedLine = path, line },
		CopyText:   func(text string) { copiedText = text },
	}
	ws := visuals.NewWidgetState("vis-w1", 1, spec.State, "", nil)
	defer ws.Close()
	pal := theme.DarkPalette(style.Color{})

	tester := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			visuals.RenderWidget("w-test", spec, ws, pal, "thread-1", actions)
		})
	}, 760, 900)

	// Initial state renders prod metrics and visible baseline section.
	if !tester.HasText("84 ms") || tester.HasText("41 ms") {
		t.Fatalf("expected initial prod stat 84 ms, texts=%v", tester.Texts())
	}
	if !tester.HasText("120 ms") || !tester.HasText("Running in prod") {
		t.Fatalf("expected initial budget 120 ms and baseline callout, texts=%v", tester.Texts())
	}

	// Clicking Staging tab updates conditional nodes and interpolated text.
	if err := tester.Click("Staging"); err != nil {
		t.Fatalf("click Staging tab: %v", err)
	}
	tester.Frame()
	if !tester.HasText("41 ms") || tester.HasText("84 ms") {
		t.Fatalf("expected staging stat 41 ms after tab switch, texts=%v", tester.Texts())
	}
	if !tester.HasText("Running in staging") {
		t.Fatalf("expected interpolated staging callout, texts=%v", tester.Texts())
	}

	// Clicking toggle hides the baseline section cleanly.
	if err := tester.Click("Show baseline"); err != nil {
		t.Fatalf("click Show baseline toggle: %v", err)
	}
	tester.Frame()
	if tester.HasText("Running in staging") {
		t.Fatalf("expected baseline section hidden after toggle off, texts=%v", tester.Texts())
	}

	// Clicking ActionSet button updates state and ScaleExpr stat readout.
	if err := tester.Click("Raise budget"); err != nil {
		t.Fatalf("click Raise budget: %v", err)
	}
	tester.Frame()
	if !tester.HasText("180 ms") {
		t.Fatalf("expected ScaleExpr stat to update to 180 ms, texts=%v", tester.Texts())
	}

	// Direct send_prompt interpolates live state.
	if err := tester.Click("Investigate"); err != nil {
		t.Fatalf("click Investigate: %v", err)
	}
	tester.Frame()
	if len(sentPrompts) != 1 || sentPrompts[0] != "Check latency in staging" {
		t.Fatalf("sentPrompts = %v, want [Check latency in staging]", sentPrompts)
	}

	// Confirmed send_prompt shows inline confirm bar and waits for Send click.
	if err := tester.Click("Confirm deploy"); err != nil {
		t.Fatalf("click Confirm deploy: %v", err)
	}
	tester.Frame()
	if len(sentPrompts) != 1 || !tester.HasText("Deploy staging now") {
		t.Fatalf("expected confirm bar before sending, sent=%v texts=%v", sentPrompts, tester.Texts())
	}
	if err := tester.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	tester.Frame()
	if len(sentPrompts) != 2 || sentPrompts[1] != "Deploy staging now" {
		t.Fatalf("confirmed sentPrompts = %v", sentPrompts)
	}

	// Open file and copy actions fire with interpolated state.
	if err := tester.Click("Open config"); err != nil {
		t.Fatalf("click Open config: %v", err)
	}
	if err := tester.Click("Copy env"); err != nil {
		t.Fatalf("click Copy env: %v", err)
	}
	tester.Frame()
	if openedPath != "cmd/nova/main.go" || openedLine != 12 {
		t.Fatalf("open_file = (%q, %d), want (cmd/nova/main.go, 12)", openedPath, openedLine)
	}
	if copiedText != "env=staging" {
		t.Fatalf("copiedText = %q, want env=staging", copiedText)
	}

	// Keyboard step on slider updates both slider readout and reactive ScaleExpr stat.
	if err := tester.Focus("Budget target slider"); err != nil {
		t.Fatalf("focus Budget target slider: %v", err)
	}
	tester.Key(0, ui.KeyRight)
	tester.Frame()
	if !tester.HasText("190 ms") {
		t.Fatalf("expected slider KeyRight step from 180 to 190 ms, texts=%v", tester.Texts())
	}

	assertCleanTester(t, tester)
}

func TestWidgetDefaultExampleAndZeroShiftChartHover(t *testing.T) {
	spec, err := visual.ValidateWidgetRaw([]byte(visual.DefaultWidgetExampleJSON()))
	if err != nil {
		t.Fatalf("DefaultWidgetExampleJSON failed validation: %v", err)
	}
	ws := visuals.NewWidgetState("example", 1, spec.State, "", nil)
	defer ws.Close()
	pal := theme.DarkPalette(style.Color{})

	tester := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			visuals.RenderWidget("example-widget", spec, ws, pal, "thread-ex", visuals.HostActions{})
		})
	}, 760, 900)
	assertCleanTester(t, tester)

	// Verify chart keyboard selection updates fixed readout without shifting plot Y position.
	chartSpec := visual.WidgetSpec{
		Version: 1,
		Root: visual.Node{
			Type:       visual.NodeChart,
			Title:      "Throughput",
			ChartKind:  "line",
			Categories: []string{"Jan", "Feb", "Mar"},
			Unit:       "req/s",
			Height:     180,
			Series: []visual.ChartSeries{
				{Name: "API", Values: []float64{120, 240, 180}},
			},
		},
	}
	tChart := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderWidget("hover-chart", chartSpec, nil, pal, "t1", visuals.HostActions{})
	}, 720, 320)

	rectBefore, ok := tChart.Find("Throughput plot")
	if !ok {
		t.Fatal("expected Throughput chart plot area")
	}
	if err := tChart.Focus("Throughput plot"); err != nil {
		t.Fatalf("focus Throughput chart: %v", err)
	}
	tChart.Key(0, ui.KeyRight)
	tChart.Frame()
	if !tChart.HasText("120 req/s") {
		t.Fatalf("expected hover/select readout to display 120 req/s, texts=%v", tChart.Texts())
	}
	rectAfter, ok := tChart.Find("Jan: API 120 req/s")
	if !ok || rectBefore.Y != rectAfter.Y || rectBefore.H != rectAfter.H {
		t.Fatalf("chart shifted vertically on readout update: before=%+v after=%+v", rectBefore, rectAfter)
	}
	assertCleanTester(t, tChart)
}

func TestWidgetTabsAdaptiveSegmentedVsDropdown(t *testing.T) {
	// Case 1: 3 short labels (<= 14 chars) -> renders inline segmented control (all visible).
	shortSpec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"tab": "a"},
		Root: visual.Node{
			Type:     visual.NodeTabs,
			StateKey: "tab",
			Options: []visual.Option{
				{Value: "a", Label: "Overview"},
				{Value: "b", Label: "Metrics"},
				{Value: "c", Label: "Logs"},
			},
		},
	}
	pal := theme.DarkPalette(style.Color{})
	tShort := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderWidget("tabs-short", shortSpec, nil, pal, "t1", visuals.HostActions{})
	}, 600, 200)
	if !tShort.HasText("Overview") || !tShort.HasText("Metrics") || !tShort.HasText("Logs") {
		t.Fatalf("expected all 3 segmented labels visible inline, texts=%v", tShort.Texts())
	}
	assertCleanTester(t, tShort)

	// Case 2: 5 options (> 4) -> auto-switches to dropdown select (only selected label shown until opened).
	manySpec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"tab": "o1"},
		Root: visual.Node{
			Type:     visual.NodeTabs,
			StateKey: "tab",
			Label:    "View",
			Options: []visual.Option{
				{Value: "o1", Label: "One"},
				{Value: "o2", Label: "Two"},
				{Value: "o3", Label: "Three"},
				{Value: "o4", Label: "Four"},
				{Value: "o5", Label: "Five"},
			},
		},
	}
	wsMany := visuals.NewWidgetState("tabs-many", 1, manySpec.State, "", nil)
	defer wsMany.Close()
	tMany := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderWidget("tabs-many", manySpec, wsMany, pal, "t1", visuals.HostActions{})
	}, 600, 300)
	if !tMany.HasText("One") || tMany.HasText("Five") {
		t.Fatalf("expected dropdown mode with only active label shown before open, texts=%v", tMany.Texts())
	}
	if err := tMany.Click("View"); err != nil {
		t.Fatalf("open dropdown: %v", err)
	}
	tMany.Frame()
	if !tMany.HasText("Five") {
		t.Fatalf("expected popup options after clicking dropdown trigger, texts=%v", tMany.Texts())
	}
	if err := tMany.Click("Five"); err != nil {
		t.Fatalf("select Five: %v", err)
	}
	tMany.Frame()
	if wsMany.PeekString("tab") != "o5" {
		t.Fatalf("selected state = %q, want o5", wsMany.PeekString("tab"))
	}
	assertCleanTester(t, tMany)

	// Case 3: 2 options where one label exceeds 14 runes -> auto-switches to dropdown select.
	longLabelSpec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"tab": "a"},
		Root: visual.Node{
			Type:     visual.NodeTabs,
			StateKey: "tab",
			Options: []visual.Option{
				{Value: "a", Label: "Short"},
				{Value: "b", Label: "Very Long Tab Label Exceeding Fourteen"},
			},
		},
	}
	tLong := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderWidget("tabs-long", longLabelSpec, nil, pal, "t1", visuals.HostActions{})
	}, 600, 200)
	if tLong.HasText("Very Long Tab Label Exceeding Fourteen") {
		t.Fatalf("expected long-label tabs to switch to dropdown, texts=%v", tLong.Texts())
	}
	assertCleanTester(t, tLong)
}

func TestWidgetTableSortAndFilter(t *testing.T) {
	spec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"q": ""},
		Root: visual.Node{
			Type:           visual.NodeTable,
			FilterStateKey: "q",
			TableColumns: []visual.TableColumn{
				{Key: "service", Label: "Service", Sortable: true},
				{Key: "latency", Label: "Latency", Numeric: true, Sortable: true},
			},
			Rows: []map[string]any{
				{"service": "auth", "latency": 120},
				{"service": "search", "latency": 35},
				{"service": "billing", "latency": 80},
			},
		},
	}
	ws := visuals.NewWidgetState("tbl-1", 1, spec.State, "", nil)
	defer ws.Close()
	pal := theme.DarkPalette(style.Color{})

	tester := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		visuals.RenderWidget("tbl-test", spec, ws, pal, "t1", visuals.HostActions{})
	}, 720, 420)

	// Click Latency header -> ascending sort (35 before 80 before 120).
	if err := tester.Click("Latency"); err != nil {
		t.Fatalf("click Latency header: %v", err)
	}
	tester.Frame()
	if !tester.HasText("LATENCY ↑") {
		t.Fatalf("expected ascending arrow indicator, texts=%v", tester.Texts())
	}
	texts := tester.Texts()
	idx35, idx120 := indexOfText(texts, "35"), indexOfText(texts, "120")
	if idx35 < 0 || idx120 < 0 || idx35 >= idx120 {
		t.Fatalf("expected ascending numeric order 35 before 120, texts=%v", texts)
	}

	// Click Latency header again -> descending sort (120 before 35).
	if err := tester.Click("Latency"); err != nil {
		t.Fatalf("click Latency header second time: %v", err)
	}
	tester.Frame()
	if !tester.HasText("LATENCY ↓") {
		t.Fatalf("expected descending arrow indicator, texts=%v", tester.Texts())
	}
	texts = tester.Texts()
	idx35, idx120 = indexOfText(texts, "35"), indexOfText(texts, "120")
	if idx120 >= idx35 {
		t.Fatalf("expected descending numeric order 120 before 35, texts=%v", texts)
	}

	// Live filtering via FilterStateKey.
	ws.Set("q", "bill")
	tester.Frame()
	if !tester.HasText("billing") || tester.HasText("auth") || tester.HasText("search") {
		t.Fatalf("expected filtered rows containing only billing, texts=%v", tester.Texts())
	}

	ws.Set("q", "nonexistent")
	tester.Frame()
	if !tester.HasText("No matching rows") {
		t.Fatalf("expected empty filter message, texts=%v", tester.Texts())
	}
	assertCleanTester(t, tester)
}

func TestWidgetChartsAllSixKindsAndVisibility(t *testing.T) {
	kinds := []string{"bar", "hbar", "stacked", "line", "area", "donut"}
	children := make([]visual.Node, 0, len(kinds)+1)
	children = append(children, visual.Node{
		Type:     visual.NodeToggle,
		StateKey: "showSecond",
		Label:    "Show series B",
	})
	for _, kind := range kinds {
		children = append(children, visual.Node{
			Type:       visual.NodeChart,
			Title:      "Chart " + kind,
			ChartKind:  kind,
			Categories: []string{"Mon", "Tue", "Wed"},
			Unit:       "ms",
			Height:     160,
			Series: []visual.ChartSeries{
				{Name: "Series A", Values: []float64{20, 40, 30}},
				{
					Name:        "Series B",
					Values:      []float64{10, 15, 25},
					VisibleWhen: &visual.Condition{StateKey: "showSecond", Equals: true},
				},
			},
		})
	}
	spec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"showSecond": true},
		Root: visual.Node{
			Type:     visual.NodeColumn,
			Gap:      12,
			Children: children,
		},
	}

	ws := visuals.NewWidgetState("charts-1", 1, spec.State, "", nil)
	defer ws.Close()
	pal := theme.DarkPalette(style.Color{})

	tester := ui.NewTester(func() {
		theme.ApplyTheme(true, style.Color{})
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			visuals.RenderWidget("charts-test", spec, ws, pal, "t1", visuals.HostActions{})
		})
	}, 760, 1400)

	for _, kind := range kinds {
		if !tester.HasText("Chart " + kind) {
			t.Fatalf("missing chart title for kind %q", kind)
		}
	}
	if !tester.HasText("Series B") {
		t.Fatalf("expected Series B visible initially, texts=%v", tester.Texts())
	}

	// Toggling Show series B hides Series B dynamically across charts.
	if err := tester.Click("Show series B"); err != nil {
		t.Fatalf("click toggle: %v", err)
	}
	tester.Frame()
	if tester.HasText("Series B") {
		t.Fatalf("expected Series B hidden after toggle off, texts=%v", tester.Texts())
	}
	assertCleanTester(t, tester)
}

func TestWidgetControllerPreservesStateAndPersists(t *testing.T) {
	fetcher := newStubFetcher()
	ctrl := visuals.NewWidgetController(fetcher, 15*time.Millisecond)
	defer ctrl.Close()

	spec := visual.WidgetSpec{
		Version: 1,
		State:   map[string]any{"tab": "overview", "limit": 10},
		Root:    visual.Node{Type: visual.NodeText, Text: "Tab {{tab}} ({{limit}})"},
	}

	ws1 := ctrl.StateFor("vis-persist", 1, spec, `{"tab":"details","unknownKey":"ignored"}`)
	if ws1.PeekString("tab") != "details" {
		t.Fatalf("overlaid persisted tab = %q, want details", ws1.PeekString("tab"))
	}
	if _, ok := ws1.Peek("unknownKey"); ok {
		t.Fatal("unknown persisted keys must not be injected into widget state")
	}

	ws1.Set("tab", "traces")
	ws2 := ctrl.StateFor("vis-persist", 1, spec, "")
	if ws1 != ws2 || ws2.PeekString("tab") != "traces" {
		t.Fatal("expected WidgetController to preserve state across remounts")
	}

	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		if saved, ok := fetcher.savedState("vis-persist"); ok && strings.Contains(saved, `"traces"`) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if saved, ok := fetcher.savedState("vis-persist"); !ok || !strings.Contains(saved, `"traces"`) {
		t.Fatalf("persisted widget state = %q (%v), want traces", saved, ok)
	}
}

func TestWidgetControllerLateHydrationAndDirtyProtection(t *testing.T) {
	spec := visual.WidgetSpec{
		Version: 1,
		State: map[string]any{
			"tab":     "overview",
			"enabled": false,
			"limit":   10,
		},
		Root: visual.Node{
			Type: visual.NodeColumn,
			Children: []visual.Node{
				{Type: visual.NodeText, Text: "Tab={{tab}} Limit={{limit}}"},
				{Type: visual.NodeToggle, StateKey: "enabled", Label: "Enable alerts"},
			},
		},
	}

	t.Run("hydrates clean widget state when persisted metadata arrives late", func(t *testing.T) {
		ctrl := visuals.NewWidgetController(nil, 20*time.Millisecond)
		defer ctrl.Close()

		persistedSig := ui.NewSignal("")
		pal := theme.DarkPalette(style.Color{})
		var ws *visuals.WidgetState
		tester := ui.NewTester(func() {
			theme.ApplyTheme(true, style.Color{})
			ui.Dynamic(func() {
				ws = ctrl.StateFor("vis-late", 1, spec, persistedSig.Get())
				visuals.RenderWidget("late-widget", spec, ws, pal, "t1", visuals.HostActions{})
			})
		}, 600, 260)

		if !tester.HasText("Tab=overview Limit=10") {
			t.Fatalf("expected initial defaults before metadata arrives, texts=%v", tester.Texts())
		}
		if ws.BoolSignal("enabled").Peek() {
			t.Fatal("expected initial enabled=false")
		}

		// Metadata arrives asynchronously after mount: clean state hydrates once.
		persistedSig.Set(`{"tab":"details","enabled":true,"limit":42,"unknown":"ignored"}`)
		tester.Frame()

		if !tester.HasText("Tab=details Limit=42") {
			t.Fatalf("expected late persisted state rendered, texts=%v", tester.Texts())
		}
		if !ws.BoolSignal("enabled").Peek() || ws.StringSignal("tab").Peek() != "details" || ws.FloatSignal("limit").Peek() != 42 {
			t.Fatalf("signals did not hydrate: tab=%q enabled=%v limit=%v", ws.StringSignal("tab").Peek(), ws.BoolSignal("enabled").Peek(), ws.FloatSignal("limit").Peek())
		}
		if _, ok := ws.Peek("unknown"); ok {
			t.Fatal("unknown persisted keys must not be injected during late hydration")
		}

		// Subsequent metadata payloads must not re-overwrite already-hydrated state.
		persistedSig.Set(`{"tab":"stale","enabled":false,"limit":99}`)
		tester.Frame()
		if ws.PeekString("tab") != "details" {
			t.Fatalf("tab = %q, want details (must hydrate at most once)", ws.PeekString("tab"))
		}
		assertCleanTester(t, tester)
	})

	t.Run("never overwrites user edits after Set or UI toggle", func(t *testing.T) {
		ctrl := visuals.NewWidgetController(nil, 20*time.Millisecond)
		defer ctrl.Close()

		// Direct ws.Set marks dirty before late metadata arrives.
		wsSet := ctrl.StateFor("vis-dirty-set", 1, spec, "")
		wsSet.Set("tab", "custom")
		ctrl.StateFor("vis-dirty-set", 1, spec, `{"tab":"persisted","limit":99}`)
		if wsSet.PeekString("tab") != "custom" {
			t.Fatalf("late hydration overwrote Set() edit: got %q, want custom", wsSet.PeekString("tab"))
		}
		if v, _ := wsSet.Peek("limit"); v != float64(10) {
			t.Fatalf("late hydration modified dirty widget limit: got %v, want 10", v)
		}

		// Native UI toggle click (syncFromSignal) also marks dirty before late metadata arrives.
		persistedSig := ui.NewSignal("")
		pal := theme.DarkPalette(style.Color{})
		var wsToggle *visuals.WidgetState
		tester := ui.NewTester(func() {
			theme.ApplyTheme(true, style.Color{})
			ui.Dynamic(func() {
				wsToggle = ctrl.StateFor("vis-dirty-toggle", 1, spec, persistedSig.Get())
				visuals.RenderWidget("dirty-toggle-widget", spec, wsToggle, pal, "t1", visuals.HostActions{})
			})
		}, 600, 260)

		if err := tester.Click("Enable alerts"); err != nil {
			t.Fatalf("click Enable alerts: %v", err)
		}
		tester.Frame()
		if !wsToggle.BoolSignal("enabled").Peek() {
			t.Fatal("expected toggle enabled=true after click")
		}

		persistedSig.Set(`{"tab":"persisted","enabled":false}`)
		tester.Frame()
		if !wsToggle.BoolSignal("enabled").Peek() || wsToggle.PeekString("tab") != "overview" {
			t.Fatalf("late hydration overwrote UI interaction: enabled=%v tab=%q", wsToggle.BoolSignal("enabled").Peek(), wsToggle.PeekString("tab"))
		}
		assertCleanTester(t, tester)
	})
}

func indexOfText(list []string, target string) int {
	for i, item := range list {
		if item == target {
			return i
		}
	}
	return -1
}
