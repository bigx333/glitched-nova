package timeline

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestClusterLine(t *testing.T) {
	item := func(kind protocol.TurnItemKind, paths ...string) protocol.TurnItem {
		return protocol.TurnItem{Kind: kind, TouchedPaths: paths, Phase: protocol.TurnPhaseDone}
	}
	const (
		command, read, edit = protocol.TurnItemCommand, protocol.TurnItemFileRead, protocol.TurnItemFileEdit
		search, tool, web   = protocol.TurnItemSearch, protocol.TurnItemMCPTool, protocol.TurnItemWebSearch
	)
	for _, tc := range []struct {
		items       []protocol.TurnItem
		what, short string
	}{
		{nil, "", ""},
		{[]protocol.TurnItem{item(tool)}, "Used a tool", "Used a tool"},
		{[]protocol.TurnItem{item(edit, "a"), item(edit, "a"), item(edit, "b")}, "Edited 2 files", "Edited 2 files"},
		{[]protocol.TurnItem{item(read, "a"), item(search), item(edit, "a"), item(command), item(command), item(tool), item(web), item(tool)},
			"Read a file, searched once, edited a file, ran 2 commands, 3 other actions", "Edited a file, ran 2 commands, read a file, 4 other actions"},
		{[]protocol.TurnItem{item(tool), item(web), item(command)}, "Used a tool, searched the web, ran a command", "Used a tool, searched the web, ran a command"},
	} {
		if s := Stats(tc.items); s.What != tc.what || s.Short != tc.short {
			t.Errorf("got  %q, short %q\nwant %q, short %q", s.What, s.Short, tc.what, tc.short)
		}
	}
	quick, slow := item(command), item(command)
	quick.DurationMs, slow.DurationMs, slow.Phase = 999, 1000, protocol.TurnPhaseFailed
	if a, b := Stats([]protocol.TurnItem{quick}).Label(), Stats([]protocol.TurnItem{slow}).Label(); a != "Ran a command" || b != "Ran a command · 1 failed · 1.0s" {
		t.Errorf("%q, %q", a, b)
	}
}
