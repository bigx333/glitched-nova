package client

import (
	"context"
	"errors"
	"time"
)

// SetPatience has calls that can take long wait at least as long as patience
// says, also where the caller's own deadline is shorter: the hub breaks off
// what nobody waits for. A caller that cancels still ends its call at once.
func (c *Client) SetPatience(patience func(method string, params any) time.Duration) {
	c.patience.Store(&patience)
}

func (c *Client) patient(ctx context.Context, method string, params any) (context.Context, context.CancelFunc) {
	none := func() {}
	patience := c.patience.Load()
	if patience == nil {
		return ctx, none
	}
	deadline, limited := ctx.Deadline()
	least := (*patience)(method, params)
	if !limited || time.Until(deadline) >= least {
		return ctx, none
	}
	longer, cancel := context.WithTimeout(context.WithoutCancel(ctx), least)
	stop := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			cancel()
		}
	})
	return longer, func() { stop(); cancel() }
}
