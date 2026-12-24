package pages

import (
	"context"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	boatLocalOAuthCallbackAddr = "127.0.0.1:27481"
	boatLocalOAuthCallbackPath = "/api/boat/callback"
	boatLocalOAuthFlowTimeout  = 10 * time.Minute
)

type backendCallPinner interface {
	PinCall() func(context.Context, string, any, any) error
}

func pinBackendCall(b state.Backend) func(context.Context, string, any, any) error {
	if p, ok := b.(backendCallPinner); ok {
		return p.PinCall()
	}
	return func(ctx context.Context, method string, params any, result any) error {
		if b == nil {
			return fmt.Errorf("backend unavailable")
		}
		return b.Call(ctx, method, params, result)
	}
}

// prepareBoatDesktopOAuthStart resolves whether the active hub will run PKCE
// or clientless claim auth before sandbox.oauthStart is invoked. For every
// PKCE start (explicit client ID OR hub-configured BOAT_OAUTH_CLIENT_ID with
// empty email), it binds a desktop loopback callback when bindLocal is true so
// the desktop browser can complete sign-in even against a remote hub.
func prepareBoatDesktopOAuthStart(
	ctx context.Context,
	st *state.AppState,
	ss *settingsPageState,
	startEpoch uint64,
	flowID uint64,
	pinnedCall func(context.Context, string, any, any) error,
	explicitClientID, email, accountEmail string,
	bindLocal bool,
) (mode, resolvedEmail, redirectURI string, listener *boatLocalOAuthListener, err error) {
	explicitClientID = strings.TrimSpace(explicitClientID)
	email = strings.TrimSpace(email)
	accountEmail = strings.TrimSpace(accountEmail)

	usePKCE := explicitClientID != ""
	if !usePKCE && email == "" {
		var statusRes protocol.SandboxOAuthStatusResult
		if serr := pinnedCall(ctx, protocol.MethodSandboxOAuthStatus, protocol.SandboxOAuthStatusParams{
			ProviderID: protocol.SandboxProviderBoat,
		}, &statusRes); serr != nil {
			return "", "", "", nil, serr
		}
		if statusRes.ClientConfigured {
			usePKCE = true
		} else if accountEmail != "" {
			email = accountEmail
		}
	}

	mode = "claim"
	if usePKCE {
		mode = "pkce"
		if bindLocal {
			redirectURI, listener, err = startBoatLocalOAuthListener(st, ss, startEpoch, flowID, pinnedCall)
			if err != nil {
				return "", "", "", nil, err
			}
		}
	}
	return mode, email, redirectURI, listener, nil
}

// boatLocalOAuthListener runs an ephemeral local loopback HTTP server on the
// desktop machine so the browser OAuth callback always lands locally, even when
// Nova is connected to a remote novad hub. On callback it forwards the one-time
// code + state to the active hub via sandbox.oauthComplete so the hub exchanges
// and stores the OAuth tokens in its own SecretStore.
type boatLocalOAuthListener struct {
	mu      sync.Mutex
	srv     *http.Server
	cancel  context.CancelFunc
	handled bool
}

func (l *boatLocalOAuthListener) stop() {
	if l == nil {
		return
	}
	l.mu.Lock()
	srv := l.srv
	cancel := l.cancel
	l.srv = nil
	l.cancel = nil
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if srv != nil {
		ctx, c := context.WithTimeout(context.Background(), 2*time.Second)
		defer c()
		_ = srv.Shutdown(ctx)
	}
}

func startBoatLocalOAuthListener(
	st *state.AppState,
	ss *settingsPageState,
	startEpoch uint64,
	flowID uint64,
	pinnedCall func(context.Context, string, any, any) error,
) (redirectURI string, listener *boatLocalOAuthListener, err error) {
	ln, err := net.Listen("tcp", boatLocalOAuthCallbackAddr)
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", nil, fmt.Errorf("bind local boat oauth callback: %w", err)
		}
	}
	redirectURI = fmt.Sprintf("http://%s%s", ln.Addr().String(), boatLocalOAuthCallbackPath)
	if pinnedCall == nil {
		pinnedCall = pinBackendCall(st.Backend)
	}

	flowCtx, cancel := context.WithTimeout(context.Background(), boatLocalOAuthFlowTimeout)
	l := &boatLocalOAuthListener{cancel: cancel}

	mux := http.NewServeMux()
	mux.HandleFunc(boatLocalOAuthCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")

		if st.HubEpoch() != startEpoch {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, renderLocalBoatOAuthHTML(
				"Hub changed during sign-in",
				"You switched hubs while signing in to Boat. Switch back to the original hub and start connecting Boat again.",
				false,
			))
			go l.stop()
			return
		}

		l.mu.Lock()
		if l.handled {
			l.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, renderLocalBoatOAuthHTML("Already connected", "Boat sign-in has already been processed. You can close this tab and return to Glitched Nova.", true))
			return
		}
		l.handled = true
		l.mu.Unlock()

		defer func() {
			go func() {
				time.Sleep(500 * time.Millisecond)
				l.stop()
			}()
		}()

		q := r.URL.Query()
		params := protocol.SandboxOAuthCompleteParams{
			ProviderID:       protocol.SandboxProviderBoat,
			State:            q.Get("state"),
			Code:             q.Get("code"),
			Error:            q.Get("error"),
			ErrorDescription: q.Get("error_description"),
		}

		rpcCtx, rpcCancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer rpcCancel()
		var res protocol.SandboxOAuthStatusResult
		callErr := pinnedCall(rpcCtx, protocol.MethodSandboxOAuthComplete, params, &res)
		if callErr != nil {
			title := "Sign-in failed"
			statusCode := http.StatusBadGateway
			if strings.TrimSpace(params.Error) != "" {
				title = "Sign-in cancelled"
				statusCode = http.StatusOK
			} else if strings.TrimSpace(params.Code) == "" {
				statusCode = http.StatusBadRequest
			}
			w.WriteHeader(statusCode)
			_, _ = io.WriteString(w, renderLocalBoatOAuthHTML(title, callErr.Error(), false))
			st.Dispatch(func() {
				if st.HubEpoch() != startEpoch || ss.boatOAuthFlowID != flowID {
					return
				}
				ss.endBoatSignIn(callErr.Error())
				st.PushToast(state.ToastError, "Boat sign-in failed", callErr.Error())
			})
			return
		}

		ident := nonEmpty(res.Email, nonEmpty(res.Login, "your Boat account"))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, renderLocalBoatOAuthHTML(
			"Connected to boat.dev",
			fmt.Sprintf("Signed in as %s. Saved to your active hub — you can close this tab and return to Glitched Nova.", ident),
			true,
		))

		st.Dispatch(func() {
			if st.HubEpoch() != startEpoch || ss.boatOAuthFlowID != flowID {
				return
			}
			ss.endBoatSignIn("")
			hint := ident
			if res.Login != "" && res.Email != "" {
				hint = fmt.Sprintf("%s (%s)", res.Login, res.Email)
			}
			updateSandboxProviderCredStatus(st, protocol.SandboxProviderBoat, protocol.SandboxCredentialStatus{
				Configured:   res.Connected,
				Source:       "oauth",
				AuthMethod:   "oauth",
				AccountLogin: res.Login,
				AccountEmail: res.Email,
				MaskedHint:   hint,
			})
			ss.devicesRev.Set(ss.devicesRev.Peek() + 1)
			st.Touch(state.DomainData)
			st.PushToast(state.ToastSuccess, "Connected to boat.dev", hint)
			fetchMachinesAndSandboxes(st, ss, true)
		})
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	l.srv = srv

	go func() {
		_ = srv.Serve(ln)
	}()
	go func() {
		<-flowCtx.Done()
		l.stop()
		l.mu.Lock()
		handled := l.handled
		l.mu.Unlock()
		if flowCtx.Err() == context.DeadlineExceeded && !handled {
			st.Dispatch(func() {
				if st.HubEpoch() == startEpoch && ss.boatOAuthFlowID == flowID {
					ss.endBoatSignIn("Boat sign-in expired. Start again to open a new link.")
				}
			})
		}
	}()

	return redirectURI, l, nil
}

func renderLocalBoatOAuthHTML(title, message string, ok bool) string {
	accent := "#16a34a"
	if !ok {
		accent = "#dc2626"
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>%s — Glitched Nova</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", sans-serif; background: #0f1115; color: #f3f4f6; display: flex; align-items: center; justify-content: center; min-height: 100vh; margin: 0; }
  .card { max-width: 420px; padding: 28px 32px; border-radius: 14px; background: #171a21; border: 1px solid rgba(255,255,255,0.08); box-shadow: 0 20px 50px rgba(0,0,0,0.45); }
  .dot { display: inline-block; width: 10px; height: 10px; border-radius: 999px; background: %s; margin-right: 10px; vertical-align: middle; }
  h1 { font-size: 18px; margin: 0 0 10px; font-weight: 600; }
  p { font-size: 14px; line-height: 1.5; color: #9ca3af; margin: 0; }
</style>
</head>
<body>
  <div class="card">
    <h1><span class="dot"></span>%s</h1>
    <p>%s</p>
  </div>
</body>
</html>`, html.EscapeString(title), accent, html.EscapeString(title), html.EscapeString(message))
}
