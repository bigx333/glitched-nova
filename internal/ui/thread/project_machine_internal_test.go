package thread

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A picked model that the project's machine turns out not to have gives way once
// that machine's models are known. One that it has stays.
func TestProjectsMachineChecksThePickedModel(t *testing.T) {
	model := func(host, id string) []protocol.ProviderInfo {
		return []protocol.ProviderInfo{{ID: "codex", HostID: host, Available: true, Authenticated: true, DefaultModel: id, Models: []protocol.ModelInfo{{ID: id, Enabled: true}}}}
	}
	for _, has := range []string{"gpt-there", "gpt-here"} {
		st := state.NewAppState(nil)
		st.Hosts = []protocol.Host{{ID: "box", Kind: protocol.HostKindMachine, Enabled: true}}
		st.Projects = []protocol.Project{{ID: "far", HostID: "box", RootPath: "/far"}}
		st.Providers = model("", "gpt-here")
		cs := newHomeComposerState(st)
		cs.ProviderID.Set("codex")
		cs.ModelID.Set("gpt-here")
		cs.UserPickedModel = true
		cs.goToProject(st, "far")
		if cs.HostID.Peek() != "box" || cs.ProjectID.Peek() != "far" || cs.ModelID.Peek() != "gpt-here" {
			t.Fatalf("went to %q %q with %q", cs.HostID.Peek(), cs.ProjectID.Peek(), cs.ModelID.Peek())
		}
		st.SetHostProviders("box", model("box", has))
		resolveComposerDefaults(cs, st, "")
		if got := cs.ModelID.Peek(); got != has {
			t.Errorf("the machine has %q, the draft %q", has, got)
		}
	}
}
