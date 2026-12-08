package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/protocol"
)

func TestClient_VisualMethodsAndDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const tok = "visual-test-token"
	now := time.Now().UTC().Truncate(time.Second)
	artifact := protocol.VisualArtifact{
		ID:          "vis_html_demo_1234abcd",
		ThreadID:    "thr_vis_1",
		Kind:        protocol.VisualKindHTML,
		Version:     2,
		Title:       "Demo Chart",
		ContentType: "text/html; charset=utf-8",
		Bytes:       24,
		APIURL:      "/api/visuals/vis_html_demo_1234abcd?v=2",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	htmlBody := []byte("<html><body>ok</body></html>")

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var req protocol.Request
			if err := json.Unmarshal(bytes.TrimSpace(data), &req); err != nil {
				return
			}
			var resp protocol.Response
			switch req.Method {
			case protocol.MethodVisualPublish:
				var p protocol.VisualPublishParams
				_ = protocol.UnmarshalParams(req.Params, &p)
				out := artifact
				out.ThreadID = p.ThreadID
				resp, _ = protocol.NewOKResponse(req.ID, protocol.VisualPublishResult{Artifact: out})
			case protocol.MethodVisualGet:
				var p protocol.VisualGetParams
				_ = protocol.UnmarshalParams(req.Params, &p)
				res := protocol.VisualGetResult{Artifact: artifact}
				if p.IncludeContent {
					res.ContentBase64 = base64.StdEncoding.EncodeToString(htmlBody)
				}
				resp, _ = protocol.NewOKResponse(req.ID, res)
			case protocol.MethodVisualList:
				resp, _ = protocol.NewOKResponse(req.ID, protocol.VisualListResult{Visuals: []protocol.VisualArtifact{artifact}})
			case protocol.MethodVisualUpdateState:
				resp, _ = protocol.NewOKResponse(req.ID, protocol.VisualUpdateStateResult{OK: true, UpdatedAt: now})
			default:
				resp = protocol.NewErrorResponse(req.ID, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false))
			}
			raw, _ := json.Marshal(resp)
			raw = append(raw, '\n')
			if err := conn.Write(r.Context(), websocket.MessageText, raw); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("/api/visuals/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tok && r.Header.Get("X-Nova-Token") != tok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/visuals/")
		if id == "missing" {
			http.Error(w, "visual not found", http.StatusNotFound)
			return
		}
		if id != artifact.ID || r.URL.Query().Get("v") != "2" {
			http.Error(w, "unexpected id or version", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(htmlBody)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	cfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL,
		WSURL:           "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws",
		Token:           tok,
		Scope:           protocol.ScopeAgent,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := New(Options{StaticConfig: &cfg})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = cli.Close() }()

	pub, err := cli.VisualPublish(ctx, protocol.VisualPublishParams{
		ThreadID:      "thr_vis_1",
		Kind:          protocol.VisualKindHTML,
		Title:         "Demo Chart",
		ContentBase64: base64.StdEncoding.EncodeToString(htmlBody),
	})
	if err != nil || pub.Artifact.ID != artifact.ID {
		t.Fatalf("VisualPublish = (%+v, %v)", pub, err)
	}

	got, err := cli.VisualGet(ctx, protocol.VisualGetParams{ID: artifact.ID, IncludeContent: true})
	if err != nil || got.Artifact.ID != artifact.ID {
		t.Fatalf("VisualGet = (%+v, %v)", got, err)
	}
	raw, err := base64.StdEncoding.DecodeString(got.ContentBase64)
	if err != nil || !bytes.Equal(raw, htmlBody) {
		t.Fatalf("VisualGet content = %q (err=%v)", string(raw), err)
	}

	listed, err := cli.VisualList(ctx, protocol.VisualListParams{ThreadID: "thr_vis_1"})
	if err != nil || len(listed.Visuals) != 1 || listed.Visuals[0].ID != artifact.ID {
		t.Fatalf("VisualList = (%+v, %v)", listed, err)
	}

	upd, err := cli.VisualUpdateState(ctx, protocol.VisualUpdateStateParams{ID: artifact.ID, UIStateJSON: `{"tab":"a"}`})
	if err != nil || !upd.OK {
		t.Fatalf("VisualUpdateState = (%+v, %v)", upd, err)
	}

	body, ct, err := cli.VisualDownload(ctx, artifact.ID, 2)
	if err != nil || ct != "text/html; charset=utf-8" || !bytes.Equal(body, htmlBody) {
		t.Fatalf("VisualDownload = (%q, %q, %v)", string(body), ct, err)
	}

	// Missing visual returns HubHTTPError 404; empty id returns error.
	_, _, err = cli.VisualDownload(ctx, "missing", 1)
	var httpErr *HubHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound {
		t.Fatalf("VisualDownload(missing) err = %v, want HubHTTPError 404", err)
	}
	if _, _, err := cli.VisualDownload(ctx, "", 1); err == nil {
		t.Fatalf("VisualDownload empty id should fail")
	}

	// Verify X-Nova-Token header support for proxied/remote hubs.
	xTokCfg := cfg
	xTokCfg.TokenHeader = "X-Nova-Token"
	xCli, err := New(Options{StaticConfig: &xTokCfg})
	if err != nil {
		t.Fatalf("New xCli: %v", err)
	}
	defer func() { _ = xCli.Close() }()
	xBody, _, err := xCli.VisualDownload(ctx, artifact.ID, 2)
	if err != nil || !bytes.Equal(xBody, htmlBody) {
		t.Fatalf("VisualDownload via X-Nova-Token = (%q, %v)", string(xBody), err)
	}
}
