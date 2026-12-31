package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/cliupdate"
)

func TestRunAgyInstaller(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		wantErr    string
	}{
		{"runs the script", "#!/bin/bash\necho ran > \"$AGY_TEST_OUT\"\n", 200, ""},
		{"a script that fails", "#!/bin/bash\necho no disk space >&2\nexit 3\n", 200, "no disk space"},
		{"a page instead of the script", "<html>Sign in to this Wi-Fi</html>", 200, "something else"},
		{"a redirect", "#!/bin/bash\n", 302, "HTTP 302"},
		{"a server error", "#!/bin/bash\n", 503, "HTTP 503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir() + "/out"
			t.Setenv("AGY_TEST_OUT", out)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			err := runAgyInstaller(context.Background(), srv.Client().Transport, srv.URL, cliupdate.RunUpdate)
			if (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want %q", err, tc.wantErr)
			}
			if _, statErr := os.Stat(out); (statErr == nil) != (tc.wantErr == "") {
				t.Errorf("the script ran: %v", statErr == nil)
			}
		})
	}
}
