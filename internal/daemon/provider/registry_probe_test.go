package provider

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
)

// slowProbe answers each probe with the next answer that is sent.
type slowProbe struct {
	ProviderAdapter
	began chan chan protocol.ProviderInfo
}

func (p slowProbe) Probe(context.Context) (protocol.ProviderInfo, error) {
	answer := make(chan protocol.ProviderInfo)
	p.began <- answer
	return <-answer, nil
}

// The sweep at the start of novad looks for a CLI before it is installed, and
// may end after the probe that follows the install.
func TestSweepKeepsANewerProbe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adapter := slowProbe{NewMockAdapter(), make(chan chan protocol.ProviderInfo)}
	reg := NewRegistry(adapter)
	swept, probed := make(chan struct{}), make(chan struct{})
	go func() { defer close(swept); _, _ = reg.Refresh(ctx) }()
	sweep := <-adapter.began
	go func() { defer close(probed); _, _ = reg.ProbeOne(ctx, MockDriverID) }()
	after := <-adapter.began
	after <- protocol.ProviderInfo{ID: MockDriverID, Available: true}
	<-probed
	sweep <- protocol.ProviderInfo{ID: MockDriverID}
	<-swept
	if got, err := reg.Providers(ctx); err != nil || len(got) != 1 || !got[0].Available {
		t.Errorf("providers = %+v, %v; want the later probe's", got, err)
	}
}
