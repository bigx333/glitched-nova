package poolcli

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"glitched-nova/internal/protocol"
)

func formatEpochMS(v *int64) string {
	if v == nil {
		return "-"
	}
	return time.UnixMilli(*v).UTC().Format(time.RFC3339)
}

func formatUtil(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%d%%", int(math.Round(*v*100)))
}

func windowLabel(w protocol.PoolLimitWindow) string {
	if w.WindowMinutes == nil {
		return string(w.Slot)
	}
	m := *w.WindowMinutes
	switch {
	case m%1440 == 0:
		return fmt.Sprintf("%dd", m/1440)
	case m%60 == 0:
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dm", m)
}

func formatWindows(ws []protocol.PoolLimitWindow) string {
	if len(ws) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		parts = append(parts, fmt.Sprintf("%s=%s %s", windowLabel(w), formatUtil(w.Utilization), formatEpochMS(w.ResetAt)))
	}
	return strings.Join(parts, "; ")
}

func formatFamily(q *protocol.PoolFamilyQuota) string {
	if q == nil {
		return "-"
	}
	status := q.Status
	if status == "" {
		status = "-"
	}
	return strings.Join([]string{formatUtil(q.Utilization), status, formatEpochMS(q.ResetAt), string(q.Source)}, " ")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// formatAccounts renders accounts as a tab-aligned table. Family weekly
// columns appear only for families some account has observed.
func formatAccounts(accounts []protocol.PoolAccountSummary) string {
	if len(accounts) == 0 {
		return "No accounts configured.\n"
	}
	var families []protocol.PoolModelFamily
	for _, f := range protocol.AllPoolModelFamilies() {
		for _, a := range accounts {
			if a.FamilyWeekly.Get(f) != nil {
				families = append(families, f)
				break
			}
		}
	}
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	header := []string{"ID", "LABEL", "EMAIL", "PROVIDER", "KIND", "ENABLED", "PRIORITY", "5H", "5H RESET", "7D", "7D RESET", "WINDOWS"}
	for _, f := range families {
		header = append(header, strings.ToUpper(string(f)))
	}
	header = append(header, "STATUS")
	fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, a := range accounts {
		row := []string{
			a.ID, a.Label, orDash(a.Email), string(a.Provider), string(a.Kind),
			strconv.FormatBool(a.Enabled), strconv.Itoa(a.Priority),
			formatUtil(a.FiveHourUtilization), formatEpochMS(a.FiveHourResetAt),
			formatUtil(a.SevenDayUtilization), formatEpochMS(a.SevenDayResetAt),
			formatWindows(a.LimitWindows),
		}
		for _, f := range families {
			row = append(row, formatFamily(a.FamilyWeekly.Get(f)))
		}
		status := string(a.Status)
		if a.Error != "" {
			status += ": " + a.Error
		}
		row = append(row, status)
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	_ = tw.Flush()
	return b.String()
}

// formatConfig renders the pool config as key: value lines.
func formatConfig(c protocol.PoolConfig) string {
	return fmt.Sprintf("routingMode: %s\nswitchThreshold: %v\nanthropicUpstreamBaseUrl: %s\ncodexUpstreamBaseUrl: %s\nparentMode: %s\n",
		c.RoutingMode, c.SwitchThreshold, c.AnthropicUpstreamBaseURL, c.CodexUpstreamBaseURL, c.ParentMode)
}

// formatStatus renders the pool status summary, tokens, and accounts.
func formatStatus(s *protocol.PoolStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Route: %s\n", orDash(s.Route))
	fmt.Fprintf(&b, "Accepting: %t\n", s.Accepting)
	fmt.Fprintf(&b, "Routing mode: %s\n", s.Config.RoutingMode)
	fmt.Fprintf(&b, "Routing: claude=%s codex=%s\n", onOff(s.Routing.Claude), onOff(s.Routing.Codex))
	fmt.Fprintf(&b, "Enabled accounts: %d\n", s.EnabledAccountCount)
	fmt.Fprintf(&b, "In flight: %d\n", s.InFlight)
	if p := s.Parent; p != nil {
		fmt.Fprintf(&b, "Parent: %s (mode=%s, serves claude=%t codex=%t)\n", p.BaseURL, p.Mode, p.Availability.Claude, p.Availability.Codex)
	}
	b.WriteString("\nMachine tokens:\n")
	if len(s.Hosts) == 0 {
		b.WriteString("None minted.\n")
	}
	for _, h := range s.Hosts {
		name := h.HostName
		if name == "" {
			name = h.HostID
		}
		last := "never"
		if h.LastUsedAt != nil {
			last = formatEpochMS(h.LastUsedAt)
		}
		minted := h.MintedAt
		fmt.Fprintf(&b, "%s\tminted %s\tlast used %s\n", name, formatEpochMS(&minted), last)
	}
	b.WriteString("\n")
	b.WriteString(formatAccounts(s.Accounts))
	return b.String()
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}
