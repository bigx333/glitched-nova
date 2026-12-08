package visual

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	maxWidgetNodes           = 1000
	maxWidgetDepth           = 24
	maxWidgetStateKeys       = 32
	maxWidgetTableRows       = 500
	maxWidgetChartCategories = 2000
	maxWidgetChartValues     = 20000
	maxWidgetTextChars       = 8000
	maxRawScanDepth          = 64
)

var forbiddenStyleKeys = map[string]struct{}{
	"background":      {},
	"bg":              {},
	"backgroundcolor": {},
	"css":             {},
	"style":           {},
	"color":           {},
	"hex":             {},
	"font":            {},
	"fontsize":        {},
	"shadow":          {},
	"boxshadow":       {},
	"border":          {},
	"borderradius":    {},
	"radius":          {},
	"padding":         {},
	"margin":          {},
	"opacity":         {},
	"blur":            {},
}

var validNodeTypes = map[NodeType]struct{}{
	NodeColumn:   {},
	NodeRow:      {},
	NodeGrid:     {},
	NodeSection:  {},
	NodeDivider:  {},
	NodeSpacer:   {},
	NodeText:     {},
	NodeBadge:    {},
	NodeCallout:  {},
	NodeStat:     {},
	NodeProgress: {},
	NodeCode:     {},
	NodeKV:       {},
	NodeTable:    {},
	NodeChart:    {},
	NodeTabs:     {},
	NodeToggle:   {},
	NodeSlider:   {},
	NodeSelect:   {},
	NodeButton:   {},
}

var validAlignValues = map[string]struct{}{
	"start":   {},
	"center":  {},
	"end":     {},
	"stretch": {},
}

var validTableAlignValues = map[string]struct{}{
	"start":  {},
	"center": {},
	"end":    {},
}

var validJustifyValues = map[string]struct{}{
	"start":   {},
	"center":  {},
	"end":     {},
	"between": {},
}

var validSizeValues = map[string]struct{}{
	"xs": {},
	"sm": {},
	"md": {},
	"lg": {},
	"xl": {},
}

var validWeightValues = map[string]struct{}{
	"normal":   {},
	"medium":   {},
	"semibold": {},
	"bold":     {},
}

var validChartKinds = map[string]struct{}{
	"bar":     {},
	"hbar":    {},
	"stacked": {},
	"line":    {},
	"area":    {},
	"donut":   {},
}

// ValidateWidgetRaw parses and strictly validates a raw JSON declarative widget
// specification, enforcing frameless styling rules, bounds, and state references.
func ValidateWidgetRaw(raw []byte) (WidgetSpec, error) {
	if len(raw) == 0 {
		return WidgetSpec{}, fmt.Errorf("widget spec is empty")
	}
	if len(raw) > MaxWidgetBytes {
		return WidgetSpec{}, fmt.Errorf("widget spec size %d bytes exceeds limit of %d bytes", len(raw), MaxWidgetBytes)
	}

	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return WidgetSpec{}, fmt.Errorf("invalid widget JSON: %w", err)
	}
	if _, ok := generic.(map[string]any); !ok {
		return WidgetSpec{}, fmt.Errorf("widget spec must be a JSON object")
	}
	if err := scanForbiddenStyleProps(generic, "$", 0); err != nil {
		return WidgetSpec{}, err
	}

	var spec WidgetSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return WidgetSpec{}, fmt.Errorf("decode widget spec: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return WidgetSpec{}, fmt.Errorf("unexpected trailing data after widget JSON")
	}

	if spec.Version == 0 {
		spec.Version = 1
	} else if spec.Version != 1 {
		return WidgetSpec{}, fmt.Errorf("unsupported widget spec version %d (expected 1)", spec.Version)
	}

	if err := validateStateMap(spec.State); err != nil {
		return WidgetSpec{}, err
	}

	v := &widgetValidator{state: spec.State}
	if err := v.validateNode(&spec.Root, "$.root", 1); err != nil {
		return WidgetSpec{}, err
	}
	return spec, nil
}

func scanForbiddenStyleProps(val any, path string, depth int) error {
	if depth > maxRawScanDepth {
		return fmt.Errorf("%s: JSON nesting exceeds limit of %d", path, maxRawScanDepth)
	}
	switch x := val.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			childPath := path + "." + k
			if _, forbidden := forbiddenStyleKeys[strings.ToLower(k)]; forbidden {
				return fmt.Errorf(
					"%s: forbidden web-styling property %q; Nova visuals are frameless and use semantic tone tokens (%s) instead",
					childPath, k, strings.Join(TokenNames, ", "),
				)
			}
			if err := scanForbiddenStyleProps(x[k], childPath, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range x {
			childPath := fmt.Sprintf("%s[%d]", path, i)
			if err := scanForbiddenStyleProps(item, childPath, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateStateMap(state map[string]any) error {
	if len(state) > maxWidgetStateKeys {
		return fmt.Errorf("$.state: %d state keys exceeds limit of %d", len(state), maxWidgetStateKeys)
	}
	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("$.state: state key cannot be empty")
		}
		if err := validatePrimitiveStateValue("$.state."+k, state[k]); err != nil {
			return err
		}
	}
	return nil
}

func validatePrimitiveStateValue(path string, v any) error {
	switch x := v.(type) {
	case string:
		if utf8.RuneCountInString(x) > maxWidgetTextChars {
			return fmt.Errorf("%s: string exceeds %d characters", path, maxWidgetTextChars)
		}
		return nil
	case bool:
		return nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Errorf("%s: numeric state value must be finite", path)
		}
		return nil
	case int:
		return nil
	default:
		return fmt.Errorf("%s: state value must be string, number, or boolean", path)
	}
}

type widgetValidator struct {
	state       map[string]any
	nodeCount   int
	chartValues int
}

func (v *widgetValidator) validateNode(n *Node, path string, depth int) error {
	if depth > maxWidgetDepth {
		return fmt.Errorf("%s: nesting depth exceeds limit of %d", path, maxWidgetDepth)
	}
	v.nodeCount++
	if v.nodeCount > maxWidgetNodes {
		return fmt.Errorf("%s: node count exceeds limit of %d", path, maxWidgetNodes)
	}
	if _, ok := validNodeTypes[n.Type]; !ok {
		return fmt.Errorf("%s: unsupported node type %q", path, n.Type)
	}

	if err := v.validateCommonFields(n, path); err != nil {
		return err
	}

	isContainer := n.Type == NodeColumn || n.Type == NodeRow || n.Type == NodeGrid || n.Type == NodeSection
	if !isContainer && len(n.Children) > 0 {
		return fmt.Errorf("%s: node type %q does not accept children", path, n.Type)
	}

	switch n.Type {
	case NodeColumn, NodeRow, NodeSection:
		return v.validateChildren(n.Children, path, depth)
	case NodeGrid:
		if n.Columns < 1 || n.Columns > 6 {
			return fmt.Errorf("%s.columns: grid columns must be between 1 and 6 (got %d)", path, n.Columns)
		}
		return v.validateChildren(n.Children, path, depth)
	case NodeDivider, NodeSpacer:
		return nil
	case NodeText, NodeBadge, NodeCode:
		if strings.TrimSpace(n.Text) == "" {
			return fmt.Errorf("%s.text: required for node type %q", path, n.Type)
		}
		return nil
	case NodeCallout:
		if strings.TrimSpace(n.Text) == "" && strings.TrimSpace(n.Title) == "" {
			return fmt.Errorf("%s: callout requires title or text", path)
		}
		return nil
	case NodeStat:
		return v.validateStat(n, path)
	case NodeProgress:
		return v.validateProgress(n, path)
	case NodeKV:
		return v.validateKV(n, path)
	case NodeTable:
		return v.validateTable(n, path)
	case NodeChart:
		return v.validateChart(n, path)
	case NodeTabs, NodeSelect:
		return v.validateChoiceControl(n, path)
	case NodeToggle:
		return v.validateToggle(n, path)
	case NodeSlider:
		return v.validateSlider(n, path)
	case NodeButton:
		return v.validateButton(n, path)
	default:
		return fmt.Errorf("%s: unsupported node type %q", path, n.Type)
	}
}

func (v *widgetValidator) validateCommonFields(n *Node, path string) error {
	if n.Tone != "" && !ValidTone(n.Tone) {
		return fmt.Errorf("%s.tone: invalid tone %q (expected one of: %s)", path, n.Tone, strings.Join(TokenNames, ", "))
	}
	if n.DeltaTone != "" && !ValidTone(n.DeltaTone) {
		return fmt.Errorf("%s.deltaTone: invalid tone %q (expected one of: %s)", path, n.DeltaTone, strings.Join(TokenNames, ", "))
	}
	if n.Gap < 0 || n.Gap > 32 {
		return fmt.Errorf("%s.gap: must be between 0 and 32 (got %d)", path, n.Gap)
	}
	if n.Grow < 0 || n.Grow > 4 {
		return fmt.Errorf("%s.grow: must be between 0 and 4 (got %d)", path, n.Grow)
	}
	if n.Align != "" {
		if _, ok := validAlignValues[n.Align]; !ok {
			return fmt.Errorf("%s.align: invalid value %q", path, n.Align)
		}
	}
	if n.Justify != "" {
		if _, ok := validJustifyValues[n.Justify]; !ok {
			return fmt.Errorf("%s.justify: invalid value %q", path, n.Justify)
		}
	}
	if n.Size != "" {
		if _, ok := validSizeValues[n.Size]; !ok {
			return fmt.Errorf("%s.size: invalid value %q", path, n.Size)
		}
	}
	if n.Weight != "" {
		if _, ok := validWeightValues[n.Weight]; !ok {
			return fmt.Errorf("%s.weight: invalid value %q", path, n.Weight)
		}
	}
	if n.When != nil {
		if err := v.validateCondition(n.When, path+".when"); err != nil {
			return err
		}
	}

	textFields := []struct {
		name string
		val  string
	}{
		{"title", n.Title},
		{"subtitle", n.Subtitle},
		{"text", n.Text},
		{"label", n.Label},
		{"value", n.Value},
		{"delta", n.Delta},
		{"unit", n.Unit},
		{"prefix", n.Prefix},
		{"language", n.Language},
		{"icon", n.Icon},
	}
	for _, tf := range textFields {
		if err := v.validateTextField(path+"."+tf.name, tf.val); err != nil {
			return err
		}
	}
	return nil
}

func (v *widgetValidator) validateChildren(children []Node, path string, depth int) error {
	for i := range children {
		childPath := fmt.Sprintf("%s.children[%d]", path, i)
		if err := v.validateNode(&children[i], childPath, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (v *widgetValidator) validateStat(n *Node, path string) error {
	if strings.TrimSpace(n.Label) == "" {
		return fmt.Errorf("%s.label: required for stat node", path)
	}
	if strings.TrimSpace(n.Value) == "" && n.Expr == nil {
		return fmt.Errorf("%s: stat requires value or expr", path)
	}
	if n.Expr != nil {
		if err := v.validateScaleExpr(n.Expr, path+".expr"); err != nil {
			return err
		}
	}
	if len(n.Sparkline) > maxWidgetChartCategories {
		return fmt.Errorf("%s.sparkline: %d points exceeds limit of %d", path, len(n.Sparkline), maxWidgetChartCategories)
	}
	for i, pt := range n.Sparkline {
		if math.IsNaN(pt) || math.IsInf(pt, 0) {
			return fmt.Errorf("%s.sparkline[%d]: value must be finite", path, i)
		}
	}
	return nil
}

func (v *widgetValidator) validateProgress(n *Node, path string) error {
	if math.IsNaN(n.Percent) || math.IsInf(n.Percent, 0) {
		return fmt.Errorf("%s.percent: must be finite", path)
	}
	if math.IsNaN(n.Max) || math.IsInf(n.Max, 0) || n.Max < 0 {
		return fmt.Errorf("%s.max: must be finite and non-negative", path)
	}
	if n.Expr != nil {
		if err := v.validateScaleExpr(n.Expr, path+".expr"); err != nil {
			return err
		}
	}
	return nil
}

func (v *widgetValidator) validateKV(n *Node, path string) error {
	if len(n.Items) == 0 {
		return fmt.Errorf("%s.items: kv node requires at least one item", path)
	}
	for i, item := range n.Items {
		itemPath := fmt.Sprintf("%s.items[%d]", path, i)
		if strings.TrimSpace(item.Key) == "" {
			return fmt.Errorf("%s.key: required", itemPath)
		}
		if item.Tone != "" && !ValidTone(item.Tone) {
			return fmt.Errorf("%s.tone: invalid tone %q", itemPath, item.Tone)
		}
		if err := v.validateTextField(itemPath+".key", item.Key); err != nil {
			return err
		}
		if err := v.validateTextField(itemPath+".value", item.Value); err != nil {
			return err
		}
	}
	return nil
}

func (v *widgetValidator) validateTable(n *Node, path string) error {
	if len(n.TableColumns) == 0 {
		return fmt.Errorf("%s.tableColumns: table requires at least one column", path)
	}
	seenCols := make(map[string]struct{}, len(n.TableColumns))
	for i, col := range n.TableColumns {
		colPath := fmt.Sprintf("%s.tableColumns[%d]", path, i)
		if strings.TrimSpace(col.Key) == "" {
			return fmt.Errorf("%s.key: required", colPath)
		}
		if strings.TrimSpace(col.Label) == "" {
			return fmt.Errorf("%s.label: required", colPath)
		}
		if _, dup := seenCols[col.Key]; dup {
			return fmt.Errorf("%s.key: duplicate column key %q", colPath, col.Key)
		}
		seenCols[col.Key] = struct{}{}
		if col.Align != "" {
			if _, ok := validTableAlignValues[col.Align]; !ok {
				return fmt.Errorf("%s.align: invalid value %q", colPath, col.Align)
			}
		}
		if err := v.validateTextField(colPath+".label", col.Label); err != nil {
			return err
		}
	}
	if len(n.Rows) > maxWidgetTableRows {
		return fmt.Errorf("%s.rows: %d rows exceeds limit of %d", path, len(n.Rows), maxWidgetTableRows)
	}
	for i, row := range n.Rows {
		keys := make([]string, 0, len(row))
		for k := range row {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if s, ok := row[k].(string); ok {
				if utf8.RuneCountInString(s) > maxWidgetTextChars {
					return fmt.Errorf("%s.rows[%d].%s: string exceeds %d characters", path, i, k, maxWidgetTextChars)
				}
			}
		}
	}
	if n.FilterStateKey != "" {
		if err := v.requireStateKey(path+".filterStateKey", n.FilterStateKey); err != nil {
			return err
		}
	}
	if n.SortStateKey != "" {
		if err := v.requireStateKey(path+".sortStateKey", n.SortStateKey); err != nil {
			return err
		}
	}
	return nil
}

func (v *widgetValidator) validateChart(n *Node, path string) error {
	if _, ok := validChartKinds[n.ChartKind]; !ok {
		return fmt.Errorf("%s.chartKind: invalid chart kind %q", path, n.ChartKind)
	}
	if len(n.Categories) == 0 {
		return fmt.Errorf("%s.categories: chart requires at least one category", path)
	}
	if len(n.Categories) > maxWidgetChartCategories {
		return fmt.Errorf("%s.categories: %d categories exceeds limit of %d", path, len(n.Categories), maxWidgetChartCategories)
	}
	for i, cat := range n.Categories {
		if err := v.validateTextField(fmt.Sprintf("%s.categories[%d]", path, i), cat); err != nil {
			return err
		}
	}
	if len(n.Series) == 0 {
		return fmt.Errorf("%s.series: chart requires at least one series", path)
	}
	if n.Height != 0 && (n.Height < 120 || n.Height > 480) {
		return fmt.Errorf("%s.height: must be between 120 and 480 (got %d)", path, n.Height)
	}
	if n.Decimals < 0 || n.Decimals > 6 {
		return fmt.Errorf("%s.decimals: must be between 0 and 6 (got %d)", path, n.Decimals)
	}

	for i, s := range n.Series {
		sPath := fmt.Sprintf("%s.series[%d]", path, i)
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("%s.name: required", sPath)
		}
		if err := v.validateTextField(sPath+".name", s.Name); err != nil {
			return err
		}
		if s.Tone != "" && !ValidTone(s.Tone) {
			return fmt.Errorf("%s.tone: invalid tone %q", sPath, s.Tone)
		}
		if s.VisibleWhen != nil {
			if err := v.validateCondition(s.VisibleWhen, sPath+".visibleWhen"); err != nil {
				return err
			}
		}
		if len(s.Values) != len(n.Categories) {
			return fmt.Errorf(
				"%s.values: length %d does not match categories length %d",
				sPath, len(s.Values), len(n.Categories),
			)
		}
		v.chartValues += len(s.Values)
		if v.chartValues > maxWidgetChartValues {
			return fmt.Errorf("%s.values: total chart values exceed limit of %d", sPath, maxWidgetChartValues)
		}
		for j, val := range s.Values {
			if math.IsNaN(val) || math.IsInf(val, 0) {
				return fmt.Errorf("%s.values[%d]: value must be finite", sPath, j)
			}
		}
	}
	return nil
}

func (v *widgetValidator) validateChoiceControl(n *Node, path string) error {
	if err := v.requireStateKey(path+".stateKey", n.StateKey); err != nil {
		return err
	}
	if len(n.Options) == 0 {
		return fmt.Errorf("%s.options: %s requires at least one option", path, n.Type)
	}
	seen := make(map[string]struct{}, len(n.Options))
	for i, opt := range n.Options {
		optPath := fmt.Sprintf("%s.options[%d]", path, i)
		if strings.TrimSpace(opt.Value) == "" {
			return fmt.Errorf("%s.value: required", optPath)
		}
		if strings.TrimSpace(opt.Label) == "" {
			return fmt.Errorf("%s.label: required", optPath)
		}
		if _, dup := seen[opt.Value]; dup {
			return fmt.Errorf("%s.value: duplicate option value %q", optPath, opt.Value)
		}
		seen[opt.Value] = struct{}{}
		if err := v.validateTextField(optPath+".label", opt.Label); err != nil {
			return err
		}
		if utf8.RuneCountInString(opt.Value) > maxWidgetTextChars {
			return fmt.Errorf("%s.value: exceeds %d characters", optPath, maxWidgetTextChars)
		}
	}
	return nil
}

func (v *widgetValidator) validateToggle(n *Node, path string) error {
	if err := v.requireStateKey(path+".stateKey", n.StateKey); err != nil {
		return err
	}
	if _, ok := v.state[n.StateKey].(bool); !ok {
		return fmt.Errorf("%s.stateKey: state[%q] must be a boolean for toggle", path, n.StateKey)
	}
	if strings.TrimSpace(n.Label) == "" && strings.TrimSpace(n.Text) == "" {
		return fmt.Errorf("%s: toggle requires label or text", path)
	}
	return nil
}

func (v *widgetValidator) validateSlider(n *Node, path string) error {
	if err := v.requireStateKey(path+".stateKey", n.StateKey); err != nil {
		return err
	}
	if _, ok := toFiniteFloat(v.state[n.StateKey]); !ok {
		return fmt.Errorf("%s.stateKey: state[%q] must be numeric for slider", path, n.StateKey)
	}
	if math.IsNaN(n.Min) || math.IsInf(n.Min, 0) || math.IsNaN(n.Max) || math.IsInf(n.Max, 0) {
		return fmt.Errorf("%s: slider min and max must be finite", path)
	}
	if !(n.Min < n.Max) {
		return fmt.Errorf("%s: slider min (%v) must be less than max (%v)", path, n.Min, n.Max)
	}
	if math.IsNaN(n.Step) || math.IsInf(n.Step, 0) || n.Step < 0 {
		return fmt.Errorf("%s.step: slider step must be finite and >= 0 (got %v)", path, n.Step)
	}
	return nil
}

func (v *widgetValidator) validateButton(n *Node, path string) error {
	if strings.TrimSpace(n.Label) == "" && strings.TrimSpace(n.Text) == "" {
		return fmt.Errorf("%s: button requires label or text", path)
	}
	if n.Action == nil {
		return fmt.Errorf("%s.action: required for button", path)
	}
	return v.validateAction(n.Action, path+".action")
}

func (v *widgetValidator) validateAction(a *Action, path string) error {
	switch a.Type {
	case ActionSet:
		if err := v.requireStateKey(path+".stateKey", a.StateKey); err != nil {
			return err
		}
		return validatePrimitiveStateValue(path+".value", a.Value)
	case ActionSendPrompt:
		if strings.TrimSpace(a.Prompt) == "" {
			return fmt.Errorf("%s.prompt: required for send_prompt action", path)
		}
		return v.validateTextField(path+".prompt", a.Prompt)
	case ActionOpenFile:
		if strings.TrimSpace(a.Path) == "" {
			return fmt.Errorf("%s.path: required for open_file action", path)
		}
		if a.Line < 0 {
			return fmt.Errorf("%s.line: must be >= 0 (got %d)", path, a.Line)
		}
		return v.validateTextField(path+".path", a.Path)
	case ActionOpenURL:
		rawURL := strings.TrimSpace(a.URL)
		if rawURL == "" {
			return fmt.Errorf("%s.url: required for open_url action", path)
		}
		if err := v.validateTextField(path+".url", a.URL); err != nil {
			return err
		}
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return fmt.Errorf("%s.url: invalid URL: %w", path, err)
		}
		scheme := strings.ToLower(parsed.Scheme)
		if (scheme != "http" && scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("%s.url: open_url only allows http:// or https:// URLs with a host", path)
		}
		return nil
	case ActionCopy:
		if a.Text == "" {
			return fmt.Errorf("%s.text: required for copy action", path)
		}
		return v.validateTextField(path+".text", a.Text)
	default:
		return fmt.Errorf("%s.type: unsupported action type %q", path, a.Type)
	}
}

func (v *widgetValidator) validateCondition(c *Condition, path string) error {
	if err := v.requireStateKey(path+".stateKey", c.StateKey); err != nil {
		return err
	}
	if c.GT != nil && (math.IsNaN(*c.GT) || math.IsInf(*c.GT, 0)) {
		return fmt.Errorf("%s.gt: must be finite", path)
	}
	if c.LT != nil && (math.IsNaN(*c.LT) || math.IsInf(*c.LT, 0)) {
		return fmt.Errorf("%s.lt: must be finite", path)
	}
	return nil
}

func (v *widgetValidator) validateScaleExpr(e *ScaleExpr, path string) error {
	if err := v.requireStateKey(path+".stateKey", e.StateKey); err != nil {
		return err
	}
	if _, ok := toFiniteFloat(v.state[e.StateKey]); !ok {
		return fmt.Errorf("%s.stateKey: state[%q] must be numeric for expr", path, e.StateKey)
	}
	if math.IsNaN(e.Multiply) || math.IsInf(e.Multiply, 0) {
		return fmt.Errorf("%s.multiply: must be finite", path)
	}
	if math.IsNaN(e.Add) || math.IsInf(e.Add, 0) {
		return fmt.Errorf("%s.add: must be finite", path)
	}
	if e.Decimals < 0 || e.Decimals > 6 {
		return fmt.Errorf("%s.decimals: must be between 0 and 6 (got %d)", path, e.Decimals)
	}
	if err := v.validateTextField(path+".prefix", e.Prefix); err != nil {
		return err
	}
	return v.validateTextField(path+".suffix", e.Suffix)
}

func (v *widgetValidator) requireStateKey(path, key string) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("%s: stateKey is required", path)
	}
	if _, ok := v.state[key]; !ok {
		return fmt.Errorf("%s: references undefined state key %q", path, key)
	}
	return nil
}

func (v *widgetValidator) validateTextField(path, s string) error {
	if s == "" {
		return nil
	}
	if utf8.RuneCountInString(s) > maxWidgetTextChars {
		return fmt.Errorf("%s: exceeds %d characters", path, maxWidgetTextChars)
	}
	for _, key := range extractTemplateKeys(s) {
		if _, ok := v.state[key]; !ok {
			return fmt.Errorf("%s: interpolation {{%s}} references undefined state key %q", path, key, key)
		}
	}
	return nil
}

// DefaultWidgetExampleJSON returns a validated, interactive WidgetSpec JSON
// example suitable for embedding in MCP tool descriptions and documentation.
func DefaultWidgetExampleJSON() string {
	return `{
  "version": 1,
  "state": {
    "env": "prod",
    "showBaseline": true,
    "budgetMs": 120
  },
  "root": {
    "type": "column",
    "gap": 12,
    "children": [
      {
        "type": "row",
        "justify": "between",
        "align": "center",
        "wrap": true,
        "gap": 8,
        "children": [
          {
            "type": "tabs",
            "stateKey": "env",
            "options": [
              { "value": "prod", "label": "Production" },
              { "value": "staging", "label": "Staging" }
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
        "columns": 3,
        "gap": 10,
        "children": [
          {
            "type": "stat",
            "label": "P95 Latency ({{env}})",
            "value": "84 ms",
            "delta": "-12%",
            "deltaTone": "success",
            "when": { "stateKey": "env", "equals": "prod" },
            "sparkline": [112, 104, 96, 91, 88, 84]
          },
          {
            "type": "stat",
            "label": "P95 Latency ({{env}})",
            "value": "62 ms",
            "delta": "-4%",
            "deltaTone": "success",
            "when": { "stateKey": "env", "equals": "staging" },
            "sparkline": [70, 68, 66, 65, 63, 62]
          },
          {
            "type": "stat",
            "label": "SLO Budget",
            "tone": "accent",
            "expr": {
              "stateKey": "budgetMs",
              "multiply": 1,
              "decimals": 0,
              "suffix": " ms"
            }
          },
          {
            "type": "stat",
            "label": "Error Rate",
            "value": "0.14%",
            "delta": "+0.02%",
            "deltaTone": "warning"
          }
        ]
      },
      {
        "type": "slider",
        "stateKey": "budgetMs",
        "label": "Latency budget target",
        "min": 50,
        "max": 250,
        "step": 10,
        "unit": "ms"
      },
      {
        "type": "chart",
        "chartKind": "bar",
        "title": "Latency by Endpoint ({{env}})",
        "categories": ["auth", "search", "checkout", "sync"],
        "unit": "ms",
        "height": 220,
        "series": [
          {
            "name": "Current",
            "tone": "chart1",
            "values": [42, 84, 108, 65]
          },
          {
            "name": "Baseline",
            "tone": "chart2",
            "values": [49, 96, 121, 74],
            "visibleWhen": { "stateKey": "showBaseline", "equals": true }
          }
        ]
      },
      {
        "type": "row",
        "gap": 8,
        "children": [
          {
            "type": "button",
            "label": "Investigate checkout in {{env}}",
            "tone": "accent",
            "action": {
              "type": "send_prompt",
              "prompt": "Profile the checkout endpoint latency regression in {{env}} against a {{budgetMs}}ms budget."
            }
          },
          {
            "type": "button",
            "label": "Copy summary",
            "action": {
              "type": "copy",
              "text": "Environment={{env}} Budget={{budgetMs}}ms"
            }
          }
        ]
      }
    ]
  }
}`
}
