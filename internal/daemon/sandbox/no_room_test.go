package sandbox

import (
	"errors"
	"net/http"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestNoRoomForANewMachine(t *testing.T) {
	const boat, instaBox = protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox
	for _, c := range []struct {
		provider protocol.SandboxProviderID
		status   int
		body     string
		why      string
	}{
		{instaBox, 429, `{"error":{"code":"quota_exceeded","message":"1 machine on Free"}}`, atMachineLimit},
		{instaBox, 429, `{"error":{"code":"rate_limited","reason":"starts_per_day","message":"m"}}`, atStartLimit},
		{instaBox, 402, `{"error":{"code":"spend_limit_reached","message":"m"}}`, outOfCredit},
		{boat, 429, `{"error":"limit_reached","message":"m"}`, atMachineLimit},
		{boat, 429, `{"error":"rate_limited","window":"day","message":"m"}`, atStartLimit},
		{boat, 402, `{"error":"billing_required"}`, outOfCredit},

		{instaBox, 429, `{"error":{"code":"rate_limited","message":"this minute"}}`, ""},
		{boat, 429, `{"error":"rate_limited","window":"minute","message":"m"}`, ""},
		{instaBox, 503, `{"error":{"code":"no_capacity","message":"limit"}}`, ""},
		{instaBox, 429, `{"error":{"message":"the limit is reached"}}`, ""},
		{boat, 402, `{"message":"add a card"}`, ""},
		{instaBox, 500, `{"error":{"code":"quota_exceeded","message":"m"}}`, ""},
	} {
		err := noRoom(parseAPIError(c.provider, c.status, []byte(c.body)))
		e, ok := errors.AsType[*NoRoomError](err)
		if ok != (c.why != "") || ok && e.Why != c.why {
			t.Errorf("%s %d %s = %v", c.provider, c.status, c.body, err)
		}
		if api, ok := errors.AsType[*APIError](err); !ok || api.StatusCode != c.status {
			t.Errorf("%s: lost the answer: %v", c.body, err)
		}
	}
	if err := noRoom(http.ErrHandlerTimeout); err != http.ErrHandlerTimeout {
		t.Errorf("a timeout became %v", err)
	}
}
