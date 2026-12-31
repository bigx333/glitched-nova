package chat

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/toolview"
)

const (
	LoadFullOutput = "Load full output"
	NoOutputYet    = "(no preview captured yet)"
)

// ToolOutput returns what a tool call has printed, as far as the app has it.
func ToolOutput(st *state.AppState, threadID string, item protocol.TurnItem) string {
	// An app that wasn't connected all the time a command ran has only a part
	// of its output. The hub's preview shows more if it starts or ends with
	// that part; it may also be cut and lack the last lines.
	out, preview := st.CommandOutputs[state.ItemKey{ThreadID: threadID, ItemID: item.ID}], item.OutputPreview
	s := out.Text
	part := strings.TrimSpace(s)
	showsMore := !out.Full && part != "" && len(preview) > len(s) &&
		(strings.HasPrefix(preview, part) || strings.HasSuffix(preview, part))
	if s != "" && !showsMore {
		return s
	}
	return preview
}

// HasToolOutput reports whether there is anything to show of what a tool call
// gave: not if it only says that it went well.
func HasToolOutput(st *state.AppState, threadID string, item protocol.TurnItem) bool {
	if toolview.SaysNothing(item, ToolOutput(st, threadID, item)) {
		return false
	}
	return ToolOutput(st, threadID, item) != "" || item.Error != "" || item.JournalLength > 0
}

// ToolResult puts what a tool call gave into words, as toolview.Result does, and
// returns why it failed. Many agents give a failed call one text for both: then
// it is only the reason, all of it that there is.
func ToolResult(st *state.AppState, threadID string, item protocol.TurnItem, names toolview.Names) (fields []toolview.Field, text, failed string) {
	out := ToolOutput(st, threadID, item)
	if both := outputAndError(out, item); both != "" {
		return nil, "", both
	}
	fields, text = toolview.Result(out, names)
	return fields, text, item.Error
}

// outputAndError returns the text that is both what a call gave and why it
// failed, all of it that there is, or "". out is what the app has of the output.
func outputAndError(out string, item protocol.TurnItem) string {
	out, preview, failed := strings.TrimSpace(out), strings.TrimSpace(item.OutputPreview), strings.TrimSpace(item.Error)
	switch {
	case failed == "":
		return ""
	case out == failed:
		return out
	case item.Error == protocol.ToolStopped:
		return "" // The hub's own word, never a part of the output.
	// The hub cuts both in the same way, and the app may have more of it.
	case preview == failed && strings.HasPrefix(out, strings.TrimSuffix(failed, "...")):
		return out
	case out == preview && len(item.OutputPreview) >= maxPreview && strings.HasSuffix(failed, strings.TrimLeft(preview, "\uFFFD")):
		return failed // An older hub kept all of the error, and cut the output within a letter too.
	}
	return ""
}

// OffersFullOutput reports whether the output of a tool call can be loaded. Not
// while it runs: what is loaded would lack what comes meanwhile.
func OffersFullOutput(st *state.AppState, threadID string, item protocol.TurnItem) bool {
	out := st.CommandOutputs[state.ItemKey{ThreadID: threadID, ItemID: item.ID}]
	return toolEnded(item) && !out.Full && (out.Cut || outputCut(item, ToolOutput(st, threadID, item)))
}

func toolEnded(item protocol.TurnItem) bool {
	return item.Phase == protocol.TurnPhaseDone || item.Phase == protocol.TurnPhaseFailed
}

// The hub keeps this much of the end of an output with its call, and agents'
// adapters less of its beginning, with "..." after it.
const maxPreview = 4096

// outputCut reports whether shown isn't all that a call has printed. Only of
// what is in the hub's journal is there more to load.
func outputCut(item protocol.TurnItem, shown string) bool {
	if shown == item.OutputPreview {
		if item.JournalLength == 0 || shown == "" {
			return item.JournalLength > 0
		}
		return strings.HasSuffix(shown, "...") || len(shown) >= maxPreview
	}
	// It was printed live. If it begins as the output does, nothing is missing.
	text := strings.TrimSpace(shown)
	begins, _ := strings.CutSuffix(strings.TrimSpace(item.OutputPreview), "...")
	complete := strings.HasPrefix(text, begins) || len(item.OutputPreview) < maxPreview && strings.HasSuffix(text, begins)
	return begins != "" && !complete
}

// ToolInput returns the arguments of a call that LoadToolInput has loaded, or
// "". The call's summary has a part of them.
func ToolInput(st *state.AppState, threadID, itemID string) string {
	return st.ToolInputs[state.ItemKey{ThreadID: threadID, ItemID: itemID}].JSON
}

// LoadToolInput loads the arguments of a call that is opened. An older hub, or
// a machine that is away, doesn't give them: the call's summary shows then.
func LoadToolInput(st *state.AppState, run state.RunCall, threadID string, item protocol.TurnItem) {
	key := state.ItemKey{ThreadID: threadID, ItemID: item.ID}
	have, asked := st.ToolInputs[key]
	if item.ID == "" || item.Phase == protocol.TurnPhaseForming || asked && (have.Ended || !toolEnded(item)) {
		return
	}
	hub, epoch := st.PinHub(), st.HubEpoch()
	if hub == nil {
		return
	}
	ended := toolEnded(item)
	st.SetToolInput(key, state.ToolInput{JSON: have.JSON, Ended: ended})
	var res protocol.ThreadReadToolInputResult
	run(20*time.Second, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadReadToolInput, protocol.ThreadReadToolInputParams{ThreadID: threadID, ItemID: item.ID}, &res)
	}, func(err error) {
		if st.HubEpoch() != epoch || st.ToolInputs[key].Ended != ended {
			return // It was asked for again since, when the call ended.
		}
		if err != nil {
			delete(st.ToolInputs, key) // Opening it again tries again.
			return
		}
		if res.Input != "" {
			st.SetToolInput(key, state.ToolInput{JSON: res.Input, Ended: ended})
		}
	})
}

// LoadToolOutput loads all that a tool call has printed.
func LoadToolOutput(st *state.AppState, run state.RunCall, key state.ItemKey, loading *ui.Signal[bool]) {
	loading.Set(true)
	hub, epoch := st.PinHub(), st.HubEpoch()
	var out string
	run(2*time.Minute, func(ctx context.Context) error {
		var err error
		out, err = ReadToolOutput(ctx, hub, key.ThreadID, key.ItemID)
		return err
	}, func(err error) {
		loading.Set(false)
		if st.HubEpoch() != epoch {
			return
		}
		if err != nil {
			st.PushToast(state.ToastError, "The output couldn't be loaded", err.Error())
			return
		}
		st.SetFullOutput(key, out)
	})
}

// A very long output shows its start and its end, where the result is.
const (
	fullOutputStart = 32 << 10
	fullOutputEnd   = 96 << 10
)

// ReadToolOutput reads all that a tool call has printed, which the hub gives a
// part at a time.
func ReadToolOutput(ctx context.Context, backend state.Backend, threadID, itemID string) (string, error) {
	var start, end strings.Builder
	left := 0 // bytes between the two
	for offset := int64(0); ; {
		var res protocol.ThreadReadToolOutputResult
		if err := backend.Call(ctx, protocol.MethodThreadReadToolOutput, protocol.ThreadReadToolOutputParams{
			ThreadID: threadID, ItemID: itemID, Offset: offset,
		}, &res); err != nil {
			return "", err
		}
		part := res.Content
		if room := fullOutputStart - start.Len(); left == 0 && end.Len() == 0 && room > 0 {
			n := min(room, len(part))
			start.WriteString(part[:n])
			part = part[n:]
		}
		end.WriteString(part)
		if over := end.Len() - fullOutputEnd; over > fullOutputEnd || res.EOF && over > 0 {
			tail := end.String()[over:]
			end.Reset()
			end.WriteString(tail)
			left += over
		}
		if res.EOF || res.NextOffset <= offset {
			break
		}
		offset = res.NextOffset
	}
	if left == 0 {
		return start.String() + end.String(), nil
	}
	return strings.ToValidUTF8(fmt.Sprintf("%s\n\n… %d KB left out …\n\n%s", start.String(), (left+1023)/1024, end.String()), ""), nil
}

// RawLabel names the button that switches an opened call between the way the
// hub has it and the readable one.
func RawLabel(raw bool) string {
	if raw {
		return "Readable"
	}
	return "Raw"
}

// RawTool returns a call as the hub has it: its name, arguments, output and
// error.
func RawTool(st *state.AppState, threadID string, item protocol.TurnItem) []string {
	return slices.DeleteFunc([]string{
		cmp.Or(item.ToolName, item.Title), cmp.Or(ToolInput(st, threadID, item.ID), item.InputSummary), ToolOutput(st, threadID, item), item.Error,
	}, func(s string) bool { return s == "" })
}

// TodoSign returns the sign of a to-do, with its color and that of the text.
func TodoSign(s toolview.TodoState) (sign string, tint, ink theme.Role) {
	switch s {
	case toolview.TodoDone:
		return "checkmark.circle", theme.ToneInk(theme.ToneSuccess), theme.Roles.TextMuted
	case toolview.TodoActive:
		return "circle.inset.filled", theme.Roles.AccentInk, theme.Roles.Text
	case toolview.TodoCanceled:
		return "xmark", theme.Roles.TextMuted, theme.Roles.TextMuted
	}
	return "circle", theme.Roles.TextMuted, theme.Roles.Text
}

// TodoLabel is a to-do for a screen reader.
func TodoLabel(t toolview.Todo) string {
	return t.Text + ", " + [...]string{"to do", "in progress", "done", "canceled"}[t.State]
}

// CutTitle writes the title of a call on one line. Where there is no room for a
// path, its folders are cut and the name of the file stays.
func CutTitle(v toolview.View, label func(string) ui.Element) {
	label(v.Head).Style(style.SingleLine(true), style.MinWidth(0))
	if v.Tail != "" {
		label(v.Tail).Style(style.SingleLine(true), style.MaxWidth(style.Fill), style.NoShrink(true))
	}
}

// EarlierItemsButton is the row that takes the place of older steps. The
// interval behind the same row can shrink several times while it is on screen.
func EarlierItemsButton(st *state.AppState, threadID, id string, height float32, hold func(ui.Element)) {
	loading := ui.NewSignal(false).OwnedWrite()
	var btn ui.Element
	ui.DynamicOn(loading.Get, func(busy bool) {
		btn = theme.Button("earlier-items-"+id, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Load earlier steps", Loading: busy, Disabled: busy}).
			Style(style.MinHeight(height))
		btn.OnClick(func() {
			items := st.ActiveTurnItems[threadID]
			i := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == id })
			if i < 0 || items[i].Earlier == nil || loading.Peek() {
				return
			}
			loading.Set(true)
			st.LoadEarlierItems(threadID, *items[i].Earlier, func(added bool) {
				loading.Set(false)
				if added && hold != nil {
					hold(btn)
				}
			})
		})
	})
}
