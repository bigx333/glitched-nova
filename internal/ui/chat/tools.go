package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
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
// gave.
func HasToolOutput(st *state.AppState, threadID string, item protocol.TurnItem) bool {
	return ToolOutput(st, threadID, item) != "" || item.Error != "" || item.JournalLength > 0
}

// OffersFullOutput reports whether the output of a tool call can be loaded. Not
// while it runs: what is loaded would lack what comes meanwhile.
func OffersFullOutput(st *state.AppState, threadID string, item protocol.TurnItem) bool {
	ended := item.Phase == protocol.TurnPhaseDone || item.Phase == protocol.TurnPhaseFailed
	return ended && !st.CommandOutputs[state.ItemKey{ThreadID: threadID, ItemID: item.ID}].Full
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
