package sandbox

import (
	"cmp"
	"errors"
	"net/http"

	"glitched-nova/internal/protocol"
)

// NoRoomError is a provider's refusal to make another machine because the account is
// at a limit or out of credit. Nothing was made, so the same machine may be asked of
// another provider.
type NoRoomError struct {
	*APIError
	Why string // after the provider's name, as in "is at its machine limit"
}

func (e *NoRoomError) Unwrap() error { return e.APIError }

const (
	atMachineLimit = "is at its machine limit"
	atStartLimit   = "allows no more new machines for now"
	outOfCredit    = "has no credit for a new machine"
)

// noRoomCodes are the codes that say so, by provider. Any other refusal isn't clear
// enough: see https://instabox.sh/docs/api.md and https://docs.boat.dev/limits.
var noRoomCodes = map[protocol.SandboxProviderID]map[string]string{
	protocol.SandboxProviderInstaBox: {
		"quota_exceeded": atMachineLimit, "concurrency_limit": atMachineLimit, "early_allowance_ended": atMachineLimit,
		"credit_exhausted": outOfCredit, "spend_limit_reached": outOfCredit, "subscription_required": outOfCredit,
		"payment_method_required": outOfCredit, "payment_failed": outOfCredit,
	},
	protocol.SandboxProviderBoat: {
		"limit_reached": atMachineLimit, "member_limit_reached": atMachineLimit,
		"trial_compute_limit_reached": outOfCredit, "billing_required": outOfCredit, "team_member_cap_reached": outOfCredit,
	},
}

// startWindows are the limits behind a "rate_limited" that last. The one for a minute
// is soon over.
var startWindows = map[string]bool{
	"starts_per_hour": true, "starts_per_day": true, "creates_per_day": true, "extra_starts_daily_cap": true, // InstaBox
	"hour": true, "day": true, // Boat
}

// noRoom makes a NoRoomError of an answer to the request for a new machine, if it is
// one. It returns any other err as it is.
func noRoom(err error) error {
	e, ok := errors.AsType[*APIError](err)
	if !ok || e.StatusCode != http.StatusPaymentRequired && e.StatusCode != http.StatusTooManyRequests {
		return err
	}
	code := cmp.Or(e.Code, e.Message) // {"error": "billing_required"}
	why := noRoomCodes[e.Provider][code]
	if code == "rate_limited" && startWindows[e.Window] {
		why = atStartLimit
	}
	if why == "" {
		return err
	}
	return &NoRoomError{e, why}
}
