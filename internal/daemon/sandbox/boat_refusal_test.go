package sandbox

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestBoatSaysWhyASandboxCannotStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, answer, want string
		status             int
		call               string
	}{
		{"disk", `{"error":"snapshot_data_expired","message":"gone"}`, "boat.dev has deleted the saved disk of this sandbox, so it can't start again. The chats that the hub knows are kept.", http.StatusConflict, "start"},
		{"resume", `{"error":"machine_class_plan_required","message":"no","requiredPlanDollars":100}`, `doesn't include the size that this sandbox needs. It has the size "large". Move to the $100 plan or a bigger one, then try again.`, http.StatusForbidden, "start"},
		{"fork", `{"error":"machine_class_plan_required","message":"no"}`, `doesn't include the size that this sandbox needs. It has the size "large". Move to a bigger plan, then try again.`, http.StatusForbidden, "fork"},
		{"trial", `{"code":"trial_machine_class_not_allowed","message":"no"}`, `doesn't include the sandbox size "xlarge".`, http.StatusForbidden, "create"},
		{"create", `{"code":"machine_class_plan_required","message":"no"}`, `doesn't include the sandbox size "xlarge". Choose a smaller size, or move to a bigger plan.`, http.StatusForbidden, "create"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"ok":true,"sandbox":{"id":"bx_1","state":"archived","type":"large"}}`))
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			a := NewBoatAdapter()
			creds := map[string]string{CredAccessToken: "boat_test_1234", CredBaseURL: srv.URL}
			var err error
			switch tc.call {
			case "create":
				_, err = a.Create(t.Context(), creds, protocol.SandboxCreateParams{Name: "x", Size: "xlarge"})
			case "fork":
				_, err = a.Fork(t.Context(), creds, "bx_1", "y")
			default:
				_, err = a.Start(t.Context(), creds, "bx_1")
			}
			e, ok := errors.AsType[*APIError](err)
			if !ok {
				t.Fatalf("%T %v", err, err)
			}
			if text, retry := e.Explain(); !strings.Contains(text, tc.want) || retry || !e.IsFinal() || errors.Is(err, ErrUnauthorized) {
				t.Errorf("%q, retry %v, final %v, %v", text, retry, e.IsFinal(), err)
			}
		})
	}
}
