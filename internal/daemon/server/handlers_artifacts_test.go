package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestArtifactRPCAndHTTP(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agent := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Artifact capture"})
	if err != nil {
		t.Fatal(err)
	}
	clip := []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp42\x00\x00\x00\x0cmdatdata")
	res, err := agent.ArtifactSave(ctx, protocol.ArtifactSaveParams{ThreadID: th.ID, FileName: "my video.mp4", ContentBase64: base64.StdEncoding.EncodeToString(clip), DurationSeconds: 4.25})
	if err != nil {
		t.Fatal(err)
	}
	a := res.Artifact
	if a.Kind != protocol.ArtifactRecording || a.DurationSeconds != 4.25 || a.APIURL != "/api/artifacts/"+th.ID+"/"+a.SHA256 {
		t.Fatalf("artifact %+v", a)
	}
	got, err := cli.ArtifactGet(ctx, protocol.IDParams{ID: a.ID})
	if err != nil || got.Artifact != a {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	body, ct, err := cli.DownloadArtifact(ctx, th.ID, a.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	body.Close()
	if err != nil || ct != "video/mp4" || !bytes.Equal(data, clip) {
		t.Fatalf("download: %v %q %v", data, ct, err)
	}
	fetch := func(path, token, span string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Nova-Token", token)
		if span != "" {
			req.Header.Set("Range", span)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("status=%d want=%d err=%v body=%s", resp.StatusCode, want, err, raw)
		}
		if want == http.StatusPartialContent {
			disp, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
			if err != nil || disp != "inline" || params["filename"] != a.FileName || resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "private, max-age=3600" || !strings.HasPrefix(resp.Header.Get("Content-Range"), "bytes 4-7/") || string(raw) != "ftyp" {
				t.Fatalf("%v: body=%q", resp.Header, raw)
			}
		}
	}
	fetch(a.APIURL, "", "", 401)
	fetch(a.APIURL, srv.Tokens().Agent, "", 403)
	fetch(a.APIURL+"?token="+url.QueryEscape(srv.Tokens().Full), "", "bytes=4-7", 206)
	fetch(a.APIURL, srv.Tokens().Full, "bytes=4-7", 206)
	fetch(a.APIURL, srv.Tokens().Full, "bytes=999-1000", 416)
	fetch("/api/artifacts/other/"+a.SHA256, srv.Tokens().Full, "", 404)
	if _, err := agent.ArtifactDelete(ctx, protocol.IDParams{ID: a.ID}); err == nil {
		t.Fatal("agent deleted capture")
	}
	if _, err := cli.ArtifactDelete(ctx, protocol.IDParams{ID: a.ID}); err != nil {
		t.Fatal(err)
	}
	fetch(a.APIURL, srv.Tokens().Full, "", 404)
	if _, err := cli.ArtifactGet(ctx, protocol.IDParams{ID: a.ID}); err == nil {
		t.Fatal("deleted record survived")
	}
}

func TestArtifactAutoCollectionAtTurnEnd(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	mock := provider.NewMockAdapter(provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "art-perm", Kind: protocol.RequestKindPermission, Title: "Verify", ToolName: "bash"}}, TextChunks: []string{"Done"}})
	srv := startTestServer(t, mock)
	c := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := c.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Verify", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	dir := ".nova/artifacts/" + th.ID + "/"
	preview, err := c.ThreadContextPreview(ctx, th.ID)
	if err != nil || !strings.Contains(preview.SystemPrompt, dir) {
		t.Fatalf("missing artifact instructions: %v", err)
	}
	events, err := c.SubscribeEvents(ctx, protocol.SubscribeEventsParams{Tables: []string{protocol.TableThreadArtifacts}})
	if err != nil {
		t.Fatal(err)
	}
	defer events.Cancel()
	if _, err = c.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "verify"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := srv.Store().GetRuntimeRequest(ctx, "art-perm"); return err == nil }, "permission request not reached")
	if err = os.WriteFile(filepath.Join(th.WorktreePath, dir, "home.png"), makeTestPNGBytes(t, 4, 4), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = c.RequestResolve(ctx, protocol.RequestResolveParams{ID: "art-perm", Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
		t.Fatal(err)
	}
	var ev protocol.RealtimeEvent
	for {
		ok, err := events.NextContext(ctx, &ev)
		if err != nil || !ok {
			t.Fatalf("missing artifact insert: %v", err)
		}
		if ev.Hint != nil && ev.Hint.Table == protocol.TableThreadArtifacts && ev.Hint.Scopes.ThreadID == th.ID && ev.Hint.Op == protocol.HintInsert {
			break
		}
	}
	list, err := c.ArtifactList(ctx, protocol.ArtifactListParams{ThreadID: th.ID, Kind: protocol.ArtifactScreenshot})
	if err != nil || len(list.Artifacts) != 1 || list.Artifacts[0].ID != ev.Hint.EntityID {
		t.Fatalf("captures %+v %v", list, err)
	}
	if again, err := c.ArtifactScan(ctx, protocol.ArtifactScanParams{ThreadID: th.ID}); err != nil || len(again.Artifacts) != 1 {
		t.Fatalf("rescan %+v %v", again, err)
	}
}

func TestArtifactPRCreationAndUpdate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	script := `#!/bin/sh
case "$2" in
 create) printf '%s' "$6" > created-body; echo https://github.com/org/repo/pull/73;;
 view) echo '{"number":73,"title":"New","body":"Existing description","url":"https://github.com/org/repo/pull/73","state":"OPEN"}';;
 edit) printf '%s' "$5" > edited-body;;
 *) exit 1;;
esac
`
	if err := os.WriteFile(gh, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	srv := startPoolServer(t, ctx, server.Config{Pulls: git.NewPullsClient(nil, git.WithGHBinary(gh))})
	c := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := c.ThreadCreate(ctx, protocol.ThreadCreateParams{WorktreePath: dir, Title: "Verify PR"})
	if err != nil {
		t.Fatal(err)
	}
	pub := protocol.ArtifactSaveParams{ThreadID: th.ID, FileName: "public.png", ContentBase64: base64.StdEncoding.EncodeToString(makeTestPNGBytes(t, 2, 2)), PublicURL: "https://cdn.example.com/a.png"}
	if _, err := c.ArtifactSave(ctx, pub); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, ".nova/artifacts", th.ID, "private.png"), makeTestPNGBytes(t, 3, 3), 0600); err != nil {
		t.Fatal(err)
	}
	pr, err := c.PRCreate(ctx, protocol.PRCreateParams{ThreadID: th.ID, RepoPath: dir, Title: "New", Body: "Initial"})
	if err != nil || pr.Number != 73 || pr.LinkedThreadID != th.ID {
		t.Fatalf("PR=%+v err=%v", pr, err)
	}
	list, err := c.ArtifactList(ctx, protocol.ArtifactListParams{ThreadID: th.ID, PRNumber: 73})
	if err != nil || len(list.Artifacts) != 2 {
		t.Fatalf("linked %+v %v", list, err)
	}
	for _, a := range list.Artifacts {
		if a.PRURL != pr.URL {
			t.Fatalf("wrong PR %+v", a)
		}
	}
	if _, err = c.ArtifactAttachPR(ctx, protocol.ArtifactAttachPRParams{ThreadID: th.ID, PRNumber: 73, UpdateBody: true}); err != nil {
		t.Fatal(err)
	}
	for name, prefix := range map[string]string{"created-body": "Initial", "edited-body": "Existing description"} {
		buf, err := os.ReadFile(filepath.Join(dir, name))
		body := string(buf)
		if err != nil || !strings.HasPrefix(body, prefix) || !strings.Contains(body, pub.PublicURL) || strings.Contains(body, "private.png") || strings.Contains(body, "127.0.0.1") || strings.Count(body, "<!-- nova-artifacts:start -->") != 1 {
			t.Fatalf("%s: %s, %v", name, body, err)
		}
	}
}
