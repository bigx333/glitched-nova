package sandbox

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

func TestBoatAdapter(t *testing.T) {
	const apiKey = "boat_test_secret_1234567890"
	const orgHeader = "team_acme"

	var (
		mu             sync.Mutex
		deletedConfirm string
		uploadedInline []byte
		uploadedSigned []byte
		signedPutAuth  string
		forkPatched    string
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Signed upload target requires NO Authorization header per boat-v1.yaml.
		if r.Method == http.MethodPut && r.URL.Path == "/signed-upload-target" {
			mu.Lock()
			signedPutAuth = r.Header.Get("Authorization")
			uploadedSigned, _ = io.ReadAll(r.Body)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}

		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      false,
				"type":    "sandbox.error",
				"status":  401,
				"code":    "unauthorized",
				"message": "Invalid API key",
			})
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"type": "user.info",
				"user": map[string]any{
					"id":            "usr_1",
					"login":         "octocat",
					"email":         "octocat@example.com",
					"accountStatus": "active",
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
			if got := r.Header.Get("X-Boat-Org"); got != orgHeader {
				t.Errorf("expected X-Boat-Org=%q, got %q", orgHeader, got)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["type"] != "large" || body["from"] != "nova-base" || body["name"] != "dev-box" {
				t.Errorf("unexpected create body: %#v", body)
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"type":       "sandbox.created",
				"status":     "provisioning",
				"ttlSeconds": 3600,
				"sandbox": map[string]any{
					"id":                "bx_23456789",
					"name":              "dev-box",
					"state":             "provisioning",
					"type":              "large",
					"labels":            map[string]string{LabelManaged: "true"},
					"desktopAvailable":  true,
					"snapshotAvailable": false,
					"createdAt":         "2026-05-31T12:00:00Z",
					"updatedAt":         "2026-05-31T12:00:00Z",
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes":
			cursor := r.URL.Query().Get("cursor")
			if cursor == "" {
				next := "page2"
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":   true,
					"type": "sandbox.list",
					"sandboxes": []map[string]any{
						{"id": "bx_23456789", "name": "dev-box", "state": "idle", "type": "large", "desktopAvailable": true, "snapshotAvailable": true},
					},
					"pageInfo": map[string]any{"nextCursor": next, "hasMore": true, "limit": 100},
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":   true,
					"type": "sandbox.list",
					"sandboxes": []map[string]any{
						{"id": "bx_3456789a", "name": "archived-box", "state": "archived", "type": "default", "desktopAvailable": false, "snapshotAvailable": true},
					},
					"pageInfo": map[string]any{"nextCursor": nil, "hasMore": false, "limit": 100},
				})
			}

		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes/bx_23456789":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"type": "sandbox.info",
				"sandbox": map[string]any{
					"id":                "bx_23456789",
					"name":              "dev-box",
					"state":             "ready",
					"type":              "large",
					"ip":                "203.0.113.10",
					"sshEndpoint":       "203.0.113.10:22001",
					"desktopAvailable":   true,
					"desktopUrl":         "https://desktop.on.boat.dev/stream?_token=abc",
					"snapshotAvailable":  true,
					"snapshotVerifiedAt": time.Now().UTC().Add(5 * time.Second).Format(time.RFC3339Nano),
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_23456789/stop":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"type":   "sandbox.stopping",
				"id":     "bx_23456789",
				"status": "archiving",
				"sandbox": map[string]any{
					"id":    "bx_23456789",
					"name":  "dev-box",
					"state": "archiving",
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_23456789/resume":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"type":   "sandbox.resuming",
				"id":     "bx_23456789",
				"status": "resuming",
				"sandbox": map[string]any{
					"id":    "bx_23456789",
					"name":  "dev-box",
					"state": "provisioning",
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_23456789/fork":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"type":   "sandbox.forking",
				"id":     "bx_fork1234",
				"status": "forking",
				"sandbox": map[string]any{
					"id":         "bx_fork1234",
					"name":       "Sandbox fork",
					"state":      "provisioning",
					"visibility": "private",
				},
			})

		case r.Method == http.MethodPatch && r.URL.Path == "/sandboxes/bx_fork1234":
			var body boatUpdateSandboxRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			forkPatched = body.Name
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"type": "sandbox.info",
				"sandbox": map[string]any{
					"id":    "bx_fork1234",
					"name":  body.Name,
					"state": "provisioning",
				},
			})

		case r.Method == http.MethodDelete && r.URL.Path == "/sandboxes/bx_23456789":
			confirm := r.Header.Get("X-Ascii-Confirm-Delete")
			mu.Lock()
			deletedConfirm = confirm
			mu.Unlock()
			if confirm != "bx_23456789" {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "confirm_delete_mismatch", "message": "X-Ascii-Confirm-Delete must equal sandboxId"})
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "deletion.accepted"})

		case r.Method == http.MethodPost && r.URL.Path == "/saved-snapshots":
			var body boatSavedSnapshotSaveRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"type":   "snapshot.saved.saving",
				"status": "saving",
				"snapshot": map[string]any{
					"name":            body.Name,
					"status":          "saving",
					"sourceSandboxId": body.SandboxID,
					"createdAt":       "2026-05-31T12:10:00Z",
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/saved-snapshots":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"type": "snapshot.saved.list",
				"snapshots": []map[string]any{
					{
						"name":            "nova-base",
						"status":          "ready",
						"sourceSandboxId": "bx_23456789",
						"snapshotId":      "snap_uuid_1",
						"sizeBytes":       104857600,
						"createdAt":       "2026-05-31T12:10:00Z",
					},
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_23456789/commands":
			var body boatCommandRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Detached {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":        true,
					"type":      "command.started",
					"success":   true,
					"commandId": "cmd_bg_1",
					"processId": 42,
					"pid":       1234,
					"command":   body.Command,
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":        true,
					"type":      "command.finished",
					"success":   true,
					"commandId": "cmd_sync_1",
					"exitCode":  0,
					"stdout":    "hello from boat\n",
					"stderr":    "",
					"timedOut":  false,
				})
			}

		case r.Method == http.MethodPut && r.URL.Path == "/sandboxes/bx_23456789/files":
			var body boatFileWriteRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			dec, _ := base64.StdEncoding.DecodeString(body.Content)
			mu.Lock()
			uploadedInline = dec
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"type":     "file.written",
				"success":  true,
				"path":     body.Path,
				"encoding": body.Encoding,
				"size":     len(dec),
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_23456789/files/upload-url":
			var body boatFileURLRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"type":      "file.upload_url",
				"url":       srv.URL + "/signed-upload-target",
				"method":    "PUT",
				"path":      body.Path,
				"expiresAt": "2026-05-31T13:00:00Z",
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_23456789/sshkey":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"type":        "ssh_key.configured",
				"success":     true,
				"machineIp":   "203.0.113.10",
				"sshUser":     "user",
				"sshEndpoint": "203.0.113.10:22001",
				"hostKey":     "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest",
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_23456789/host":
			var body boatHostPortRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"type":        "port.hosted",
				"success":     true,
				"port":        body.Port,
				"url":         "https://swift-otter-27480.on.boat.dev?_token=tok_secret_xyz",
				"isProtected": true,
				"access":      "private",
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_23456789/desktop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"type":       "desktop.url",
				"success":    true,
				"desktopUrl": "https://desktop.on.boat.dev/vnc.html?_token=desk123",
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &BoatAdapter{BaseURL: srv.URL, HTTPClient: srv.Client()}
	creds := map[string]string{CredAuthMethod: "oauth", CredAccessToken: apiKey, CredOrg: orgHeader}
	ctx := context.Background()

	// Validate credentials (valid + unauthorized).
	status, err := adapter.ValidateCredentials(ctx, creds)
	if err != nil || status.Valid == nil || !*status.Valid || !strings.Contains(status.MaskedHint, "octocat") {
		t.Fatalf("ValidateCredentials valid failed: status=%+v err=%v", status, err)
	}
	if strings.Contains(status.MaskedHint, apiKey) {
		t.Fatalf("MaskedHint leaked raw OAuth token: %q", status.MaskedHint)
	}
	_, err = adapter.ValidateCredentials(ctx, map[string]string{CredAuthMethod: "oauth", CredAccessToken: "boat_wrong"})
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}

	// Create.
	inst, err := adapter.Create(ctx, creds, protocol.SandboxCreateParams{
		Name:       "dev-box",
		Size:       "large",
		SnapshotID: "nova-base",
		TTLSeconds: 3600,
		Env:        map[string]string{"FOO": "bar"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if inst.ID != "bx_23456789" || inst.State != StateStarting || inst.WorkDir != "/home/user" {
		t.Fatalf("unexpected created instance: %+v", inst)
	}

	// List with pagination (2 pages).
	list, err := adapter.List(ctx, creds)
	if err != nil || len(list) != 2 {
		t.Fatalf("List expected 2 items across pages, got len=%d err=%v", len(list), err)
	}
	if list[0].State != StateRunning || list[1].State != StateStopped {
		t.Fatalf("unexpected list states: %s, %s", list[0].State, list[1].State)
	}

	// Get, Stop, Start.
	got, err := adapter.Get(ctx, creds, "bx_23456789")
	if err != nil || got.State != StateRunning || got.ProviderMeta["sshEndpoint"] != "203.0.113.10:22001" {
		t.Fatalf("Get: %+v err=%v", got, err)
	}
	stopped, err := adapter.Stop(ctx, creds, "bx_23456789")
	if err != nil || stopped.State != StateStopping {
		t.Fatalf("Stop: %+v err=%v", stopped, err)
	}
	resumed, err := adapter.Start(ctx, creds, "bx_23456789")
	if err != nil || (resumed.State != StateRunning && resumed.State != StateStarting) {
		t.Fatalf("Start: %+v err=%v", resumed, err)
	}

	// Fork + PATCH rename.
	forked, err := adapter.Fork(ctx, creds, "bx_23456789", "my-fork")
	if err != nil || forked.ID != "bx_fork1234" || forked.Name != "my-fork" {
		t.Fatalf("Fork: %+v err=%v", forked, err)
	}
	mu.Lock()
	if forkPatched != "my-fork" {
		t.Fatalf("expected PATCH rename to my-fork, got %q", forkPatched)
	}
	mu.Unlock()

	// Snapshots.
	snap, err := adapter.CreateSnapshot(ctx, creds, "bx_23456789", "Nova Base!")
	if err != nil || snap.Name != "nova-base" || snap.Status != "saving" {
		t.Fatalf("CreateSnapshot: %+v err=%v", snap, err)
	}
	snaps, err := adapter.ListSnapshots(ctx, creds)
	if err != nil || len(snaps) != 1 || snaps[0].ID != "snap_uuid_1" {
		t.Fatalf("ListSnapshots: %+v err=%v", snaps, err)
	}

	// Exec (sync + detached).
	execRes, err := adapter.Exec(ctx, creds, "bx_23456789", protocol.SandboxExecParams{Command: "echo hi", TimeoutSeconds: 9999})
	if err != nil || execRes.ExitCode != 0 || execRes.Stdout != "hello from boat\n" || execRes.CommandID != "cmd_sync_1" {
		t.Fatalf("Exec sync: %+v err=%v", execRes, err)
	}
	bgRes, err := adapter.Exec(ctx, creds, "bx_23456789", protocol.SandboxExecParams{Command: "sleep 10", Detached: true})
	if err != nil || bgRes.ExitCode != 0 || bgRes.CommandID != "cmd_bg_1" {
		t.Fatalf("Exec detached: %+v err=%v", bgRes, err)
	}

	// FileUploader: inline (<= 5 MiB) AND signed upload-url (> 5 MiB).
	if err := adapter.UploadFile(ctx, creds, "bx_23456789", "/tmp/small.bin", []byte("small-payload")); err != nil {
		t.Fatalf("UploadFile inline: %v", err)
	}
	largeData := bytes.Repeat([]byte("A"), boatInlineFileMaxBytes+1024)
	if err := adapter.UploadFile(ctx, creds, "bx_23456789", "/tmp/large.bin", largeData); err != nil {
		t.Fatalf("UploadFile signed: %v", err)
	}
	mu.Lock()
	if string(uploadedInline) != "small-payload" {
		t.Fatalf("inline upload mismatch: %q", string(uploadedInline))
	}
	if len(uploadedSigned) != len(largeData) || signedPutAuth != "" {
		t.Fatalf("signed upload mismatch: len=%d auth=%q", len(uploadedSigned), signedPutAuth)
	}
	mu.Unlock()

	// SSH key, Host port endpoint, Desktop URL.
	sshInfo, err := adapter.ConfigureSSHKey(ctx, creds, "bx_23456789", "ssh-ed25519 AAAAC3test")
	if err != nil || sshInfo.Host != "203.0.113.10" || sshInfo.Port != 22001 || sshInfo.User != "user" {
		t.Fatalf("ConfigureSSHKey: %+v err=%v", sshInfo, err)
	}
	ep, err := adapter.Endpoint(ctx, creds, "bx_23456789", DefaultNovadPort)
	if err != nil {
		t.Fatalf("Endpoint: %v", err)
	}
	if ep.Transport != EndpointHTTPSProxy || !ep.TLSRequired ||
		ep.HTTPURL != "https://swift-otter-27480.on.boat.dev" ||
		ep.WSURL != "wss://swift-otter-27480.on.boat.dev/ws" ||
		ep.Headers["Cookie"] != "_port_auth=tok_secret_xyz" ||
		len(ep.QueryParams) != 0 {
		t.Fatalf("unexpected Boat endpoint: %+v", ep)
	}
	deskURL, err := adapter.DesktopURL(ctx, creds, "bx_23456789")
	if err != nil || !strings.Contains(deskURL, "vnc.html") {
		t.Fatalf("DesktopURL: %q err=%v", deskURL, err)
	}

	// Delete with required X-Ascii-Confirm-Delete header.
	if err := adapter.Delete(ctx, creds, "bx_23456789"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	mu.Lock()
	if deletedConfirm != "bx_23456789" {
		t.Fatalf("expected X-Ascii-Confirm-Delete=bx_23456789, got %q", deletedConfirm)
	}
	mu.Unlock()
}

func TestDockerAdapterUnixSocket(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	var (
		mu          sync.Mutex
		state       = "running"
		uploadedTar []byte
		deleted     bool
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/_ping", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("OK"))
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"Version": "27.4.0", "ApiVersion": "1.47"})
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/containers/create", func(w http.ResponseWriter, r *http.Request) {
		var body dockerCreateRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Labels[LabelManaged] != "true" {
			t.Errorf("missing %s label: %#v", LabelManaged, body.Labels)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": "ctr_abc123"})
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/containers/ctr_abc123/start", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		state = "running"
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/containers/ctr_abc123/stop", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		state = "exited"
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/containers/ctr_abc123/json", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		curState := state
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Id":       "ctr_abc123",
			"Name":     "/nova-local-box",
			"Created":  "2026-05-31T12:00:00Z",
			"Platform": "amd64",
			"State":    map[string]any{"Status": curState},
			"Config": map[string]any{
				"Image":      "ubuntu:24.04",
				"WorkingDir": "/workspace",
				"Labels":     map[string]string{LabelManaged: "true", "nova.name": "local-box"},
			},
			"NetworkSettings": map[string]any{
				"Ports": map[string]any{
					"27480/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": "49152"}},
				},
			},
		})
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Query().Get("filters"), LabelManaged+"=true") {
			t.Errorf("expected label filter, got %q", r.URL.Query().Get("filters"))
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"Id":      "ctr_abc123",
				"Names":   []string{"/nova-local-box"},
				"Image":   "ubuntu:24.04",
				"Created": time.Now().Unix(),
				"State":   "running",
				"Labels":  map[string]string{LabelManaged: "true", "nova.name": "local-box"},
				"Ports": []map[string]any{
					{"IP": "127.0.0.1", "PrivatePort": DefaultNovadPort, "PublicPort": 49152, "Type": "tcp"},
				},
			},
		})
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/containers/ctr_abc123/exec", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "exec_1"})
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/exec/exec_1/start", func(w http.ResponseWriter, r *http.Request) {
		// Emit multiplexed stdout (type 1) + stderr (type 2) frames.
		var buf bytes.Buffer
		writeDockerFrame := func(stream byte, s string) {
			hdr := make([]byte, 8)
			hdr[0] = stream
			binary.BigEndian.PutUint32(hdr[4:8], uint32(len(s)))
			buf.Write(hdr)
			buf.WriteString(s)
		}
		writeDockerFrame(1, "stdout-line\n")
		writeDockerFrame(2, "stderr-warn\n")
		_, _ = w.Write(buf.Bytes())
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/exec/exec_1/json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": 0})
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/containers/ctr_abc123/archive", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		uploadedTar = raw
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/"+dockerAPIVersion+"/containers/ctr_abc123", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			deleted = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	adapter := &DockerAdapter{SocketPath: sockPath}
	ctx := context.Background()

	status, err := adapter.ValidateCredentials(ctx, nil)
	if err != nil || !status.Configured || status.Source != "socket" || status.Valid == nil || !*status.Valid {
		t.Fatalf("ValidateCredentials: %+v err=%v", status, err)
	}

	inst, err := adapter.Create(ctx, nil, protocol.SandboxCreateParams{Name: "local-box", Size: "default"})
	if err != nil || inst.ID != "ctr_abc123" || inst.State != StateRunning || inst.HTTPURL != "http://127.0.0.1:49152" {
		t.Fatalf("Create: %+v err=%v", inst, err)
	}

	list, err := adapter.List(ctx, nil)
	if err != nil || len(list) != 1 || list[0].WSURL != "ws://127.0.0.1:49152/ws" {
		t.Fatalf("List: %+v err=%v", list, err)
	}

	execRes, err := adapter.Exec(ctx, nil, "ctr_abc123", protocol.SandboxExecParams{Command: "echo hi"})
	if err != nil || execRes.ExitCode != 0 || execRes.Stdout != "stdout-line\n" || execRes.Stderr != "stderr-warn\n" {
		t.Fatalf("Exec: %+v err=%v", execRes, err)
	}

	if err := adapter.UploadFile(ctx, nil, "ctr_abc123", "/tmp/hello.txt", []byte("tar-content")); err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	mu.Lock()
	tr := tar.NewReader(bytes.NewReader(uploadedTar))
	hdr, herr := tr.Next()
	content, _ := io.ReadAll(tr)
	mu.Unlock()
	if herr != nil || hdr.Name != "hello.txt" || string(content) != "tar-content" {
		t.Fatalf("uploaded tar mismatch: hdr=%+v content=%q err=%v", hdr, string(content), herr)
	}

	ep, err := adapter.Endpoint(ctx, nil, "ctr_abc123", DefaultNovadPort)
	if err != nil || ep.Transport != EndpointDirect || ep.HTTPURL != "http://127.0.0.1:49152" || ep.WSURL != "ws://127.0.0.1:49152/ws" {
		t.Fatalf("Endpoint: %+v err=%v", ep, err)
	}

	stopped, err := adapter.Stop(ctx, nil, "ctr_abc123")
	if err != nil || stopped.State != StateStopped {
		t.Fatalf("Stop: %+v err=%v", stopped, err)
	}
	started, err := adapter.Start(ctx, nil, "ctr_abc123")
	if err != nil || started.State != StateRunning {
		t.Fatalf("Start: %+v err=%v", started, err)
	}
	if err := adapter.Delete(ctx, nil, "ctr_abc123"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	mu.Lock()
	if !deleted {
		t.Fatalf("expected container delete call")
	}
	mu.Unlock()
}

type mockKeychain struct {
	mu          sync.Mutex
	unsupported bool
	items       map[string][]byte
}

func (m *mockKeychain) Get(key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unsupported {
		return nil, errors.ErrUnsupported
	}
	v, ok := m.items[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), v...), nil
}

func (m *mockKeychain) Set(key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unsupported {
		return errors.ErrUnsupported
	}
	if m.items == nil {
		m.items = map[string][]byte{}
	}
	m.items[key] = append([]byte(nil), value...)
	return nil
}

func (m *mockKeychain) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.unsupported {
		return errors.ErrUnsupported
	}
	delete(m.items, key)
	return nil
}

func TestSecretStoreFallbackEnvAndRedaction(t *testing.T) {
	// 0. Default NewSecretStore uses atomic 0600 file directly (no OS keychain).
	defaultDir := t.TempDir()
	storeDefault := NewSecretStore(defaultDir)
	if err := storeDefault.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:   "oauth",
		CredAccessToken:  "boat_default_oauth_5555",
		CredRefreshToken: "boat_default_ref_5555",
		CredOAuthLogin:   "octocat",
		CredOAuthEmail:   "octocat@boat.dev",
	}); err != nil {
		t.Fatalf("Set default 0600 file: %v", err)
	}
	if fi, err := os.Stat(storeDefault.FallbackFilePath()); err != nil {
		t.Fatalf("stat default secrets file: %v", err)
	} else if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions on default sandbox-secrets.json, got %04o", perm)
	}
	if stDef := storeDefault.Status(protocol.SandboxProviderBoat); !stDef.Configured || stDef.Source != "oauth" || stDef.MaskedHint != "octocat (octocat@boat.dev)" {
		t.Fatalf("unexpected default file status: %+v", stDef)
	}

	// 1. Optional custom SecretBackend hook (mock path) never leaks OAuth tokens in Status JSON.
	kc := &mockKeychain{}
	storeKC := NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir:   t.TempDir(),
		Backend:   kc,
		EnvLookup: func(string) string { return "" },
	})
	rawSecret := "boat_super_secret_token_9876"
	if err := storeKC.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:  "oauth",
		CredAccessToken: rawSecret,
		CredOAuthEmail:  "user@boat.dev",
	}); err != nil {
		t.Fatalf("Set keychain: %v", err)
	}
	st := storeKC.Status(protocol.SandboxProviderBoat)
	if !st.Configured || st.Source != "oauth" || st.MaskedHint != "user@boat.dev" {
		t.Fatalf("unexpected keychain status: %+v", st)
	}
	statusJSON, _ := json.Marshal(st)
	if strings.Contains(string(statusJSON), rawSecret) {
		t.Fatalf("Status JSON leaked raw secret: %s", string(statusJSON))
	}
	got, err := storeKC.Get(protocol.SandboxProviderBoat)
	if err != nil || got[CredAccessToken] != rawSecret {
		t.Fatalf("Get keychain: %+v err=%v", got, err)
	}

	// 2. Fallback to atomic 0600 file when keychain returns errors.ErrUnsupported.
	dir := t.TempDir()
	storeFile := NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir:   dir,
		Backend:   &mockKeychain{unsupported: true},
		EnvLookup: func(string) string { return "" },
	})
	if err := storeFile.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:  "oauth",
		CredAccessToken: "boat_file_secret_abcd",
		CredOAuthLogin:  "devuser",
		CredBaseURL:     "https://boat.internal/api/v1",
	}); err != nil {
		t.Fatalf("Set file fallback: %v", err)
	}
	fi, err := os.Stat(storeFile.FallbackFilePath())
	if err != nil {
		t.Fatalf("stat fallback file: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions on sandbox-secrets.json, got %04o", perm)
	}
	stFile := storeFile.Status(protocol.SandboxProviderBoat)
	if !stFile.Configured || stFile.Source != "oauth" || stFile.MaskedHint != "devuser" || stFile.BaseURL != "https://boat.internal/api/v1" {
		t.Fatalf("unexpected file status: %+v", stFile)
	}
	if err := storeFile.Delete(protocol.SandboxProviderBoat); err != nil {
		t.Fatalf("Delete file fallback: %v", err)
	}
	if stAfter := storeFile.Status(protocol.SandboxProviderBoat); stAfter.Configured || stAfter.Source != "none" {
		t.Fatalf("expected unconfigured after delete, got %+v", stAfter)
	}

	// 3. Env-var fallback (BOAT_OAUTH_CLIENT_ID / BOAT_ORG / DOCKER_HOST; static BOAT_API_KEY is ignored).
	envMap := map[string]string{
		"BOAT_API_KEY":         "boat_env_secret_1111",
		"BOAT_OAUTH_CLIENT_ID": "boatapp_env_123",
		"BOAT_ORG":             "acme-org",
		"DOCKER_HOST":          "unix:///var/run/docker.sock",
	}
	storeEnv := NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir:         t.TempDir(),
		DisableKeychain: true,
		EnvLookup:       func(k string) string { return envMap[k] },
	})
	est := storeEnv.Status(protocol.SandboxProviderBoat)
	if est.Configured {
		t.Fatalf("BOAT_API_KEY env var must not configure OAuth-only Boat provider: %+v", est)
	}
	creds, err := storeEnv.Get(protocol.SandboxProviderBoat)
	if err != nil || creds[CredOAuthClientID] != "boatapp_env_123" || creds[CredOrg] != "acme-org" || creds[CredAPIKey] != "" {
		t.Fatalf("unexpected env fallback creds for boat: %+v err=%v", creds, err)
	}
	dst := storeEnv.Status(protocol.SandboxProviderDocker)
	if !dst.Configured || dst.Source != "env" || dst.MaskedHint != "unix:///var/run/docker.sock" {
		t.Fatalf("env fallback status for docker failed: %+v", dst)
	}
}

type mockBootstrapAdapter struct {
	mu              sync.Mutex
	endpoint        EndpointInfo
	execCalls       []protocol.SandboxExecParams
	uploadedPath    string
	uploadedData    []byte
	uploadCount     int
	versionMatch    bool
	unameArchStdout string
	startExit       int    // of the command that reads startResult
	startResult     string // of the new novad; replaced, if it is empty
}

func (m *mockBootstrapAdapter) ID() protocol.SandboxProviderID { return protocol.SandboxProviderBoat }
func (m *mockBootstrapAdapter) Info() protocol.SandboxProviderInfo {
	return protocol.SandboxProviderInfo{
		ID: protocol.SandboxProviderBoat,
		Capabilities: protocol.SandboxCapabilities{
			SupportsPortProxy: true,
		},
	}
}
func (m *mockBootstrapAdapter) ValidateCredentials(context.Context, map[string]string) (protocol.SandboxCredentialStatus, error) {
	return protocol.SandboxCredentialStatus{Configured: true, Valid: boolPtr(true)}, nil
}
func (m *mockBootstrapAdapter) Create(context.Context, map[string]string, protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	return protocol.SandboxInstance{}, nil
}
func (m *mockBootstrapAdapter) List(context.Context, map[string]string) ([]protocol.SandboxInstance, error) {
	return nil, nil
}
func (m *mockBootstrapAdapter) Get(context.Context, map[string]string, string) (protocol.SandboxInstance, error) {
	return protocol.SandboxInstance{}, nil
}
func (m *mockBootstrapAdapter) Start(context.Context, map[string]string, string) (protocol.SandboxInstance, error) {
	return protocol.SandboxInstance{}, nil
}
func (m *mockBootstrapAdapter) Stop(context.Context, map[string]string, string) (protocol.SandboxInstance, error) {
	return protocol.SandboxInstance{}, nil
}
func (m *mockBootstrapAdapter) Delete(context.Context, map[string]string, string) error { return nil }
func (m *mockBootstrapAdapter) Exec(_ context.Context, _ map[string]string, _ string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	m.mu.Lock()
	m.execCalls = append(m.execCalls, params)
	versionMatch := m.versionMatch
	unameOut := m.unameArchStdout
	m.mu.Unlock()
	if strings.TrimSpace(params.Command) == "uname -m" {
		if unameOut == "" {
			unameOut = "x86_64\n"
		}
		return protocol.SandboxExecResult{ExitCode: 0, Stdout: unameOut}, nil
	}
	if strings.Contains(params.Command, ".novad-version") && !strings.Contains(params.Command, "tar -xzf") && !strings.Contains(params.Command, "nohup") {
		if versionMatch {
			return protocol.SandboxExecResult{ExitCode: 0}, nil
		}
		return protocol.SandboxExecResult{ExitCode: 1}, nil // not installed yet
	}
	if params.Env[lifecycle.EnvRemoteToken] != "" {
		return protocol.SandboxExecResult{Stdout: tokenStaged + "\n"}, nil
	}
	if strings.Contains(params.Command, ".result") {
		return protocol.SandboxExecResult{Stdout: cmp.Or(m.startResult, "replaced"), ExitCode: m.startExit, TimedOut: m.startExit == 124}, nil
	}
	return protocol.SandboxExecResult{ExitCode: 0}, nil
}
func (m *mockBootstrapAdapter) Endpoint(_ context.Context, _ map[string]string, _ string, _ int) (EndpointInfo, error) {
	return m.endpoint, nil
}
func (m *mockBootstrapAdapter) UploadFile(_ context.Context, _ map[string]string, _ string, remotePath string, data []byte) error {
	m.mu.Lock()
	m.uploadCount++
	m.uploadedPath = remotePath
	m.uploadedData = append([]byte(nil), data...)
	m.mu.Unlock()
	return nil
}

// mockBootstrapExecOnlyAdapter does NOT implement FileUploader to exercise chunked base64 upload fallback.
// It embeds the interface, as the mock itself would bring its UploadFile along.
type mockBootstrapExecOnlyAdapter struct {
	Adapter
}

func (m *mockBootstrapExecOnlyAdapter) ID() protocol.SandboxProviderID {
	return protocol.SandboxProviderID("exec-only")
}

func readTarGzEntries(t *testing.T, data []byte) map[string]struct {
	mode int64
	body []byte
} {
	t.Helper()
	gzr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gzr.Close()
	tr := tar.NewReader(gzr)
	out := make(map[string]struct {
		mode int64
		body []byte
	})
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %s: %v", hdr.Name, err)
		}
		out[hdr.Name] = struct {
			mode int64
			body []byte
		}{mode: hdr.Mode, body: body}
	}
	return out
}

func TestBootstrapNovadRoundtrip(t *testing.T) {
	origInterval := BootstrapPollInterval
	origTimeout := BootstrapHealthTimeout
	BootstrapPollInterval = 10 * time.Millisecond
	BootstrapHealthTimeout = 3 * time.Second
	t.Cleanup(func() {
		BootstrapPollInterval = origInterval
		BootstrapHealthTimeout = origTimeout
	})

	var healthHits atomic.Int32
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if givesTicket(w, r) {
			return
		}
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Proxy-Auth") != "proxy-ok" || r.URL.Query().Get("_token") != "qtok" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if healthHits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, Version: "0.1.0-test"})
	}))
	defer healthSrv.Close()

	binDir := t.TempDir()
	fakeBinPath := filepath.Join(binDir, "novad-linux-amd64")
	fakeBinContent := []byte("ELF-FAKE-NOVAD-BINARY-PAYLOAD-FOR-TEST")
	if err := os.WriteFile(fakeBinPath, fakeBinContent, 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	fakeSqlitePath := filepath.Join(binDir, "libSqlitecore-linux-amd64.so")
	fakeSqliteContent := []byte("ELF-FAKE-SQLITECORE-SO-PAYLOAD")
	if err := os.WriteFile(fakeSqlitePath, fakeSqliteContent, 0o755); err != nil {
		t.Fatalf("write fake sqlitecore: %v", err)
	}
	t.Setenv("NOVA_LINUX_SQLITECORE_LIB", "")

	expectedFP := computeBundleFingerprint(fakeBinContent, fakeSqliteContent)

	// 1. With FileUploader adapter.
	mock := &mockBootstrapAdapter{
		endpoint: EndpointInfo{
			Transport:   EndpointHTTPSProxy,
			HTTPURL:     healthSrv.URL,
			WSURL:       httpToWSURL(healthSrv.URL),
			Headers:     map[string]string{"X-Proxy-Auth": "proxy-ok"},
			QueryParams: map[string]string{"_token": "qtok"},
		},
	}
	inst := protocol.SandboxInstance{ID: "bx_boot1", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	ep, err := BootstrapNovad(context.Background(), mock, nil, inst, fakeBinPath, "remote_tok_abc", DefaultNovadPort)
	if err != nil {
		t.Fatalf("BootstrapNovad with FileUploader: %v", err)
	}
	if ep.HTTPURL != healthSrv.URL || healthHits.Load() < 2 {
		t.Fatalf("unexpected endpoint or health hits=%d: %+v", healthHits.Load(), ep)
	}
	// Verify uploaded .tar.gz contains novad (0755), libSqlitecore.so (0755), and .novad-version (0644).
	entries := readTarGzEntries(t, mock.uploadedData)
	if got := entries["novad"]; !bytes.Equal(got.body, fakeBinContent) || got.mode != 0o755 {
		t.Fatalf("uploaded novad entry mismatch: mode=%o body=%q", got.mode, string(got.body))
	}
	if got := entries["libSqlitecore.so"]; !bytes.Equal(got.body, fakeSqliteContent) || got.mode != 0o755 {
		t.Fatalf("uploaded libSqlitecore.so entry mismatch: mode=%o body=%q", got.mode, string(got.body))
	}
	if got := entries[".novad-version"]; string(got.body) != expectedFP || got.mode != 0o644 {
		t.Fatalf("uploaded .novad-version entry mismatch: mode=%o body=%q want=%q", got.mode, string(got.body), expectedFP)
	}
	// Verify launch command included PATH + IS_SANDBOX=1 export, /run/nova-host-auth sync, --data-dir, --listen, MYGO_NATIVE_SQLITECORE, and Detached=true.
	foundLaunch := false
	for _, call := range mock.execCalls {
		if call.Detached &&
			strings.Contains(call.Command, `export PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH" IS_SANDBOX=1`) &&
			strings.Contains(call.Command, "/run/nova-host-auth") &&
			strings.Contains(call.Command, "--data-dir") &&
			strings.Contains(call.Command, "--listen '127.0.0.1:27480'") &&
			strings.Contains(call.Command, "MYGO_NATIVE_SQLITECORE") {
			foundLaunch = true
		}
	}
	if !foundLaunch {
		t.Fatalf("expected detached novad launch exec call, got: %+v", mock.execCalls)
	}

	// 2. Without FileUploader (chunked base64 exec fallback).
	execMock := &mockBootstrapAdapter{endpoint: mock.endpoint}
	execOnly := &mockBootstrapExecOnlyAdapter{Adapter: execMock}
	if _, err := BootstrapNovad(context.Background(), execOnly, nil, inst, fakeBinPath, "remote_tok_abc", DefaultNovadPort); err != nil {
		t.Fatalf("BootstrapNovad base64 fallback: %v", err)
	}
	foundB64 := false
	for _, call := range execMock.execCalls {
		if strings.Contains(call.Command, "base64 -d") {
			foundB64 = true
		}
	}
	if !foundB64 {
		t.Fatalf("expected base64 decode step in exec fallback")
	}
}

func TestRegistryEndToEnd(t *testing.T) {
	boatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "user.info", "user": map[string]any{"login": "novadev"}})
		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "sandbox.created", "status": "ready",
				"sandbox": map[string]any{"id": "bx_reg12345", "name": "reg-box", "state": "ready", "type": "default"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_reg12345/host":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "port.hosted", "success": true, "port": 27480,
				"url": "https://reg-27480.on.boat.dev?_token=t1",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer boatSrv.Close()

	secrets := NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir:         t.TempDir(),
		DisableKeychain: true,
		EnvLookup:       func(string) string { return "" },
	})
	reg := NewRegistry(secrets)
	// Point built-in Boat adapter at test server and Docker at a non-existent temp socket for fast probe.
	reg.Register(&BoatAdapter{BaseURL: boatSrv.URL, HTTPClient: boatSrv.Client()})
	reg.Register(&DockerAdapter{SocketPath: filepath.Join(t.TempDir(), "missing.sock")})

	ctx := context.Background()
	providers := reg.ListProviders(ctx)
	if len(providers) != 2 {
		t.Fatalf("expected 2 registered providers (boat, docker), got %d", len(providers))
	}

	// Seed Boat OAuth tokens in SecretStore, then verify SetCredentials updates
	// optional settings without clobbering OAuth tokens or storing static API keys.
	if err := secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:   "oauth",
		CredAccessToken:  "boat_registry_oauth_5555",
		CredRefreshToken: "boat_registry_refresh_5555",
		CredOAuthLogin:   "reg-user",
		CredOAuthEmail:   "reg@boat.dev",
	}); err != nil {
		t.Fatalf("seed boat oauth creds: %v", err)
	}
	setStatus, err := reg.SetCredentials(ctx, protocol.SandboxSetCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
		APIKey:     "boat_should_be_ignored",
		Extra:      map[string]string{CredOrg: "reg-org"},
	})
	if err != nil || !setStatus.Configured || setStatus.AuthMethod != "oauth" || setStatus.MaskedHint != "reg-user (reg@boat.dev)" {
		t.Fatalf("SetCredentials: %+v err=%v", setStatus, err)
	}
	// The organization that pays is reported, stays when it isn't mentioned,
	// and goes when it is sent empty (151).
	for _, step := range []struct {
		extra map[string]string
		want  string
	}{{nil, "reg-org"}, {map[string]string{CredOrg: ""}, ""}, {map[string]string{CredOrg: "reg-org"}, "reg-org"}} {
		if got, err := reg.SetCredentials(ctx, protocol.SandboxSetCredentialsParams{ProviderID: protocol.SandboxProviderBoat, Extra: step.extra}); err != nil || got.Org != step.want {
			t.Fatalf("saving %v leaves the organization %q, want %q (%v)", step.extra, got.Org, step.want, err)
		}
	}
	testStatus, err := reg.TestCredentials(ctx, protocol.SandboxTestCredentialsParams{
		ProviderID: protocol.SandboxProviderBoat,
	})
	if err != nil || testStatus.Valid == nil || !*testStatus.Valid {
		t.Fatalf("TestCredentials: %+v err=%v", testStatus, err)
	}

	// Create + EnsureEndpoint via Registry.
	inst, err := reg.Create(ctx, protocol.SandboxCreateParams{
		ProviderID: protocol.SandboxProviderBoat,
		Name:       "reg-box",
	})
	if err != nil || inst.ID != "bx_reg12345" {
		t.Fatalf("Registry.Create: %+v err=%v", inst, err)
	}
	ep, err := reg.EnsureEndpoint(ctx, protocol.SandboxProviderBoat, "bx_reg12345", DefaultNovadPort)
	if err != nil || ep.HTTPURL != "https://reg-27480.on.boat.dev" || ep.WSURL != "wss://reg-27480.on.boat.dev/ws" ||
		ep.Headers["Cookie"] != "_port_auth=t1" || len(ep.QueryParams) != 0 {
		t.Fatalf("Registry.EnsureEndpoint: %+v err=%v", ep, err)
	}

	// Unsupported optional capability (Fork on Docker) returns ErrNotSupported.
	_, err = reg.Fork(ctx, protocol.SandboxProviderDocker, "ctr_1", "fork1")
	if !errors.Is(err, ErrNotSupported) {
		t.Fatalf("expected ErrNotSupported for Docker Fork, got %v", err)
	}

	// Unknown provider returns ErrProviderNotFound.
	_, err = reg.Adapter("unknown-cloud")
	if !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("expected ErrProviderNotFound, got %v", err)
	}
}

func TestBuildOrCacheLinuxNovadPrebuiltResolution(t *testing.T) {
	ctx := context.Background()

	// 1. Explicit cacheDir prebuilt binary resolves without invoking `go build`.
	cacheDir := t.TempDir()
	cachedBin := filepath.Join(cacheDir, "novad-linux-amd64")
	if err := os.WriteFile(cachedBin, []byte("PREBUILT-CACHED-NOVAD"), 0o755); err != nil {
		t.Fatalf("write cached bin: %v", err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", "")
	gotCached, err := BuildOrCacheLinuxNovad(ctx, "/nonexistent-repo", cacheDir, "amd64")
	if err != nil {
		t.Fatalf("BuildOrCacheLinuxNovad(cacheDir): %v", err)
	}
	if gotCached != cachedBin {
		t.Fatalf("expected cached binary %q, got %q", cachedBin, gotCached)
	}

	// 2. NOVA_LINUX_NOVAD_BIN takes precedence over cacheDir and works even without a Go repo.
	envBin := filepath.Join(t.TempDir(), "custom-novad-linux-arm64")
	if err := os.WriteFile(envBin, []byte("PREBUILT-ENV-NOVAD"), 0o755); err != nil {
		t.Fatalf("write env bin: %v", err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", envBin)
	gotEnv, err := BuildOrCacheLinuxNovad(ctx, "/nonexistent-repo", cacheDir, "arm64")
	if err != nil {
		t.Fatalf("BuildOrCacheLinuxNovad(NOVA_LINUX_NOVAD_BIN): %v", err)
	}
	if gotEnv != envBin {
		t.Fatalf("expected env binary %q, got %q", envBin, gotEnv)
	}
}

func TestBootstrapNovadTimeoutIncludesLogTailAndStopsStaleDaemon(t *testing.T) {
	origInterval := BootstrapPollInterval
	origTimeout := BootstrapHealthTimeout
	BootstrapPollInterval = 10 * time.Millisecond
	BootstrapHealthTimeout = 80 * time.Millisecond
	t.Cleanup(func() {
		BootstrapPollInterval = origInterval
		BootstrapHealthTimeout = origTimeout
	})

	// Server always returns 503 so waitForNovadHealth times out.
	unhealthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer unhealthySrv.Close()

	mock := &mockBootstrapAdapter{
		endpoint: EndpointInfo{
			Transport: EndpointHTTPSProxy,
			HTTPURL:   unhealthySrv.URL,
			WSURL:     httpToWSURL(unhealthySrv.URL),
		},
	}
	logMock := &mockLogTailBootstrapAdapter{
		mockBootstrapAdapter: mock,
		logTail:              "fatal: bind 0.0.0.0:27480: address already in use",
	}

	fakeBinPath := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(fakeBinPath, []byte("ELF-FAKE-NOVAD"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}

	inst := protocol.SandboxInstance{ID: "bx_timeout", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	_, err := BootstrapNovad(context.Background(), logMock, nil, inst, fakeBinPath, "tok_xyz", DefaultNovadPort)
	if err == nil {
		t.Fatalf("expected timeout error from BootstrapNovad")
	}
	if !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("expected novad.log tail in timeout error, got: %v", err)
	}

	// The new novad stops the old one: see TestTakeOver in cmd/novad.
	stopsOld := false
	for _, call := range mock.execCalls {
		if call.Detached && strings.Contains(call.Command, " --take-over "+remoteNovadData+"/novad-starts/") {
			stopsOld = true
		}
	}
	if !stopsOld {
		t.Fatalf("expected launchCmd to make novad take over from a stale one, got calls: %+v", mock.execCalls)
	}
}

type mockLogTailBootstrapAdapter struct {
	*mockBootstrapAdapter
	logTail string
}

func (m *mockLogTailBootstrapAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if strings.Contains(params.Command, "tail -n 20") {
		return protocol.SandboxExecResult{ExitCode: 0, Stdout: m.logTail + "\n"}, nil
	}
	return m.mockBootstrapAdapter.Exec(ctx, creds, id, params)
}

func TestResolveLinuxSqlitecore(t *testing.T) {
	ctx := context.Background()

	// 1. NOVA_LINUX_SQLITECORE_LIB env override wins over everything.
	envFile := filepath.Join(t.TempDir(), "custom-sqlite.so")
	if err := os.WriteFile(envFile, []byte("ENV-SQLITE-SO"), 0o755); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	t.Setenv("NOVA_LINUX_SQLITECORE_LIB", envFile)
	got, err := ResolveLinuxSqlitecore(ctx, t.TempDir(), "amd64")
	if err != nil || got != envFile {
		t.Fatalf("env override: got=%q err=%v want=%q", got, err, envFile)
	}
	t.Setenv("NOVA_LINUX_SQLITECORE_LIB", "")

	// 2. Sibling of resolved novad binary (both arch-specific and libSqlitecore.so).
	sibDir := t.TempDir()
	fakeNovad := filepath.Join(sibDir, "novad-linux-arm64")
	if err := os.WriteFile(fakeNovad, []byte("NOVAD"), 0o755); err != nil {
		t.Fatalf("write fake novad: %v", err)
	}
	sibGeneric := filepath.Join(sibDir, "libSqlitecore.so")
	if err := os.WriteFile(sibGeneric, []byte("SIBLING-GENERIC"), 0o755); err != nil {
		t.Fatalf("write sibling generic: %v", err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", fakeNovad)
	got, err = ResolveLinuxSqlitecore(ctx, t.TempDir(), "arm64")
	if err != nil || got != sibGeneric {
		t.Fatalf("sibling generic: got=%q err=%v want=%q", got, err, sibGeneric)
	}
	sibArch := filepath.Join(sibDir, "libSqlitecore-linux-arm64.so")
	if err := os.WriteFile(sibArch, []byte("SIBLING-ARCH"), 0o755); err != nil {
		t.Fatalf("write sibling arch: %v", err)
	}
	got, err = ResolveLinuxSqlitecore(ctx, t.TempDir(), "arm64")
	if err != nil || got != sibArch {
		t.Fatalf("sibling arch: got=%q err=%v want=%q", got, err, sibArch)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", "")

	// 3. Explicit cacheDir hit.
	cacheDir := t.TempDir()
	cachedSO := filepath.Join(cacheDir, "libSqlitecore-linux-amd64.so")
	if err := os.WriteFile(cachedSO, []byte("CACHED-SO"), 0o755); err != nil {
		t.Fatalf("write cached so: %v", err)
	}
	got, err = ResolveLinuxSqlitecore(ctx, cacheDir, "amd64")
	if err != nil || got != cachedSO {
		t.Fatalf("cacheDir hit: got=%q err=%v want=%q", got, err, cachedSO)
	}

	// 4. HTTP download with strict SHA-256 verification (valid + mismatch).
	validPayload := []byte("VALID-DOWNLOADED-SQLITECORE-ELF")
	validSum := sha256.Sum256(validPayload)
	validHash := hex.EncodeToString(validSum[:])

	var serveCorrupt atomic.Bool
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveCorrupt.Load() {
			_, _ = w.Write([]byte("CORRUPTED-PAYLOAD"))
			return
		}
		_, _ = w.Write(validPayload)
	}))
	defer dlSrv.Close()

	origSpecs := sqlitecoreReleases
	origClient := sqlitecoreHTTPClient
	sqlitecoreReleases = map[string]sqlitecoreReleaseSpec{
		"amd64": {URL: dlSrv.URL + "/sqlite.so", SHA256: validHash},
	}
	sqlitecoreHTTPClient = dlSrv.Client()
	t.Cleanup(func() {
		sqlitecoreReleases = origSpecs
		sqlitecoreHTTPClient = origClient
	})

	// 4a. Mismatched SHA-256 must fail and leave no file in cacheDir.
	serveCorrupt.Store(true)
	badCacheDir := t.TempDir()
	if _, err := ResolveLinuxSqlitecore(ctx, badCacheDir, "amd64"); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got: %v", err)
	}
	entries, _ := os.ReadDir(badCacheDir)
	if len(entries) != 0 {
		t.Fatalf("expected clean cacheDir after failed download, found %d files", len(entries))
	}

	// 4b. Valid SHA-256 must download and rename atomically into cacheDir.
	serveCorrupt.Store(false)
	goodCacheDir := t.TempDir()
	got, err = ResolveLinuxSqlitecore(ctx, goodCacheDir, "amd64")
	if err != nil {
		t.Fatalf("valid download failed: %v", err)
	}
	expectedOut := filepath.Join(goodCacheDir, "libSqlitecore-linux-amd64.so")
	if got != expectedOut {
		t.Fatalf("downloaded path=%q want=%q", got, expectedOut)
	}
	raw, err := os.ReadFile(got)
	if err != nil || !bytes.Equal(raw, validPayload) {
		t.Fatalf("downloaded content mismatch: got=%q err=%v", string(raw), err)
	}
}

func TestBootstrapNovadCacheHitSkipsUploadAndArchProbe(t *testing.T) {
	origInterval := BootstrapPollInterval
	origTimeout := BootstrapHealthTimeout
	BootstrapPollInterval = 10 * time.Millisecond
	BootstrapHealthTimeout = 3 * time.Second
	t.Cleanup(func() {
		BootstrapPollInterval = origInterval
		BootstrapHealthTimeout = origTimeout
	})

	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if givesTicket(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true})
	}))
	defer healthSrv.Close()

	dir := t.TempDir()
	fakeNovad := filepath.Join(dir, "novad-linux-arm64")
	fakeSqlite := filepath.Join(dir, "libSqlitecore-linux-arm64.so")
	if err := os.WriteFile(fakeNovad, []byte("NOVAD-ARM64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeSqlite, []byte("SQLITE-ARM64"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVA_LINUX_SQLITECORE_LIB", "")

	mock := &mockBootstrapAdapter{
		endpoint: EndpointInfo{
			Transport: EndpointDirect,
			HTTPURL:   healthSrv.URL,
			WSURL:     httpToWSURL(healthSrv.URL),
		},
		versionMatch:    true,
		unameArchStdout: "aarch64\n",
	}

	// Generic "linux" arch must trigger uname -m probe; matching .novad-version must skip upload.
	inst := protocol.SandboxInstance{ID: "ctr_cached", ProviderID: protocol.SandboxProviderDocker, Arch: "linux"}
	if _, err := BootstrapNovad(context.Background(), mock, nil, inst, fakeNovad, "tok_cache_hit", DefaultNovadPort); err != nil {
		t.Fatalf("BootstrapNovad cache hit: %v", err)
	}
	if mock.uploadCount != 0 {
		t.Fatalf("expected 0 uploads on .novad-version cache hit, got %d", mock.uploadCount)
	}
	sawUname := false
	sawTar := false
	sawLaunch := false
	for _, call := range mock.execCalls {
		if strings.TrimSpace(call.Command) == "uname -m" {
			sawUname = true
		}
		if strings.Contains(call.Command, "tar -xzf") {
			sawTar = true
		}
		if call.Detached && strings.Contains(call.Command, "nohup") {
			sawLaunch = true
		}
	}
	if !sawUname {
		t.Fatalf("expected uname -m probe when inst.Arch is generic 'linux'")
	}
	if sawTar {
		t.Fatalf("expected tar extraction to be skipped on .novad-version cache hit")
	}
	if !sawLaunch {
		t.Fatalf("expected novad launch command even on cache hit")
	}
}

func TestInstallNovadBundleContainsNoCredentials(t *testing.T) {
	dir := t.TempDir()
	fakeNovad := filepath.Join(dir, "novad")
	fakeSqlite := filepath.Join(dir, "libSqlitecore.so")
	if err := os.WriteFile(fakeNovad, []byte("NOVAD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeSqlite, []byte("SQLITE-SO"), 0o755); err != nil {
		t.Fatal(err)
	}

	mock := &mockBootstrapAdapter{}
	inst := protocol.SandboxInstance{ID: "builder_1", ProviderID: protocol.SandboxProviderDocker, Arch: "amd64"}
	if err := InstallNovadBundle(context.Background(), mock, nil, inst, fakeNovad, fakeSqlite, ""); err != nil {
		t.Fatalf("InstallNovadBundle: %v", err)
	}
	if mock.uploadCount != 1 {
		t.Fatalf("expected 1 archive upload, got %d", mock.uploadCount)
	}
	for _, call := range mock.execCalls {
		if strings.Contains(call.Command, "remote-token") || call.Env[lifecycle.EnvRemoteToken] != "" {
			t.Fatalf("InstallNovadBundle must never write remote-token or secrets: %+v", call)
		}
	}
	entries := readTarGzEntries(t, mock.uploadedData)
	if len(entries) != 3 {
		t.Fatalf("expected exactly 3 archive entries (novad, libSqlitecore.so, .novad-version), got %d", len(entries))
	}
}

func TestDockerCreateAutoPull404AndNameCollision409(t *testing.T) {
	var (
		mu             sync.Mutex
		createAttempts []string
		pullCalls      int
		pullQuery      string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/containers/create":
			name := r.URL.Query().Get("name")
			mu.Lock()
			createAttempts = append(createAttempts, name)
			attempt := len(createAttempts)
			mu.Unlock()
			switch attempt {
			case 1:
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image: ubuntu:24.04"})
			case 2:
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Conflict. The container name is already in use"})
			default:
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{"Id": "ctr_pulled_1"})
			}
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/images/create":
			mu.Lock()
			pullCalls++
			pullQuery = r.URL.RawQuery
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{\"status\":\"Pulling from library/ubuntu\"}\n{\"status\":\"Status: Downloaded newer image for ubuntu:24.04\"}\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/containers/ctr_pulled_1/start":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/containers/ctr_pulled_1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":       "ctr_pulled_1",
				"Name":     "/my-box-abcdef",
				"Image":    "sha256:abc",
				"Platform": "linux",
				"State":    map[string]any{"Status": "running"},
				"Config":   map[string]any{"Image": "ubuntu:24.04", "WorkingDir": "/workspace", "Labels": map[string]string{LabelManaged: "true"}},
				"NetworkSettings": map[string]any{
					"Ports": map[string]any{"27480/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": "50001"}}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/images/sha256:abc/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"Architecture": "arm64"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &DockerAdapter{SocketPath: srv.URL, HTTPClient: srv.Client()}
	inst, err := adapter.Create(context.Background(), nil, protocol.SandboxCreateParams{Name: "my-box"})
	if err != nil {
		t.Fatalf("Create with 404 auto-pull + 409 retry: %v", err)
	}
	if inst.ID != "ctr_pulled_1" || inst.Arch != "arm64" {
		t.Fatalf("unexpected created instance: %+v", inst)
	}
	mu.Lock()
	defer mu.Unlock()
	if pullCalls != 1 || !strings.Contains(pullQuery, "fromImage=ubuntu") || !strings.Contains(pullQuery, "tag=24.04") {
		t.Fatalf("unexpected pull calls=%d query=%q", pullCalls, pullQuery)
	}
	if len(createAttempts) != 3 {
		t.Fatalf("expected 3 create attempts (404 -> pull -> 409 -> suffixed ok), got %v", createAttempts)
	}
	if createAttempts[0] != "my-box" || createAttempts[1] != "my-box" || !strings.HasPrefix(createAttempts[2], "my-box-") || len(createAttempts[2]) != len("my-box-")+6 {
		t.Fatalf("unexpected container name retries: %v", createAttempts)
	}
}

func TestDockerPullStreamErrorFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + dockerAPIVersion + "/containers/create":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image"})
		case "/" + dockerAPIVersion + "/images/create":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{\"status\":\"Pulling\"}\n{\"errorDetail\":{\"message\":\"pull access denied\"}}\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &DockerAdapter{SocketPath: srv.URL, HTTPClient: srv.Client()}
	_, err := adapter.Create(context.Background(), nil, protocol.SandboxCreateParams{Image: "private/missing:latest"})
	if err == nil || !strings.Contains(err.Error(), "pull access denied") {
		t.Fatalf("expected pull stream error, got: %v", err)
	}
}

func TestDockerGetResolvesRealArch(t *testing.T) {
	var (
		imageArch  string
		daemonArch string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/" + dockerAPIVersion + "/containers/ctr_arch/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":       "ctr_arch",
				"Name":     "/arch-box",
				"Image":    "sha256:img1",
				"Platform": "linux", // Docker returns OS here, never CPU arch.
				"State":    map[string]any{"Status": "running"},
				"Config":   map[string]any{"Image": "ubuntu:24.04"},
			})
		case "/" + dockerAPIVersion + "/images/sha256:img1/json":
			if imageArch == "" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Architecture": imageArch})
		case "/" + dockerAPIVersion + "/info":
			if daemonArch == "" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Architecture": daemonArch})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &DockerAdapter{SocketPath: srv.URL, HTTPClient: srv.Client()}
	ctx := context.Background()

	// 1. Image Architecture -> arm64.
	imageArch = "arm64"
	daemonArch = "x86_64"
	inst, err := adapter.Get(ctx, nil, "ctr_arch")
	if err != nil || inst.Arch != "arm64" {
		t.Fatalf("expected arch arm64 from image inspect, got %q err=%v", inst.Arch, err)
	}

	// 2. Fallback to daemon /info Architecture ("x86_64" -> "amd64").
	imageArch = ""
	daemonArch = "x86_64"
	inst, err = adapter.Get(ctx, nil, "ctr_arch")
	if err != nil || inst.Arch != "amd64" {
		t.Fatalf("expected arch amd64 from /info, got %q err=%v", inst.Arch, err)
	}

	// 3. Neither endpoint available -> empty arch (never "linux").
	imageArch = ""
	daemonArch = ""
	inst, err = adapter.Get(ctx, nil, "ctr_arch")
	if err != nil || inst.Arch != "" {
		t.Fatalf("expected empty arch instead of 'linux', got %q err=%v", inst.Arch, err)
	}
}

func TestDockerEnsureBaseImageBuildAndReuse(t *testing.T) {
	dir := t.TempDir()
	novadPath := filepath.Join(dir, "novad-linux-arm64")
	sqlitePath := filepath.Join(dir, "libSqlitecore-linux-arm64.so")
	if err := os.WriteFile(novadPath, []byte("NOVAD-BASE-IMG"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sqlitePath, []byte("SQLITE-BASE-IMG"), 0o755); err != nil {
		t.Fatal(err)
	}
	fp, err := computeBundleFingerprintFiles(novadPath, sqlitePath)
	if err != nil {
		t.Fatal(err)
	}
	if dockerBaseEnvRecipeVersion != "v3" {
		t.Fatalf("expected dockerBaseEnvRecipeVersion=v3, got %q", dockerBaseEnvRecipeVersion)
	}
	expectedTag := fmt.Sprintf("glitched-nova-sandbox:ubuntu-24.04-%s-arm64-%s", dockerBaseEnvRecipeVersion, fp)

	// Populate host secrets and host auth directories to prove EnsureBaseImage NEVER leaks them.
	fakeHostHome := t.TempDir()
	for _, d := range []string{".codex", ".claude", ".gemini"} {
		if err := os.MkdirAll(filepath.Join(fakeHostHome, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fakeHostHome, ".claude.json"), []byte(`{"oauthAccount":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret-must-not-bake")
	t.Setenv("OPENAI_API_KEY", "sk-openai-secret-must-not-bake")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "oauth-secret-must-not-bake")

	var (
		mu               sync.Mutex
		images           = map[string]string{"ubuntu:24.04": "arm64"}
		builderCreated   int
		builderDeleted   int
		commitCount      int
		uploadedCount    int
		sawToolchainPrep bool
		sawBundleInstall bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/"+dockerAPIVersion+"/images/") && strings.HasSuffix(r.URL.Path, "/json"):
			imgName := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"+dockerAPIVersion+"/images/"), "/json")
			mu.Lock()
			arch, ok := images[imgName]
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Architecture": arch})

		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/info":
			_ = json.NewEncoder(w).Encode(map[string]string{"Architecture": "aarch64"})

		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/containers/create":
			var req dockerCreateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Labels[LabelManaged] == "true" {
				t.Errorf("builder container must not carry LabelManaged")
			}
			if len(req.HostConfig.Binds) > 0 {
				t.Errorf("builder container must never receive host binds: %v", req.HostConfig.Binds)
			}
			if len(req.Env) > 0 {
				t.Errorf("builder container must never receive host/secret env vars: %v", req.Env)
			}
			mu.Lock()
			builderCreated++
			id := fmt.Sprintf("builder_%d", builderCreated)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start") && strings.Contains(r.URL.Path, "/containers/"):
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/archive"):
			mu.Lock()
			uploadedCount++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/exec"):
			var req dockerExecCreateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			joined := strings.Join(req.Cmd, " ")
			if strings.Contains(joined, "remote-token") ||
				strings.Contains(joined, "sk-ant-secret") ||
				strings.Contains(joined, "sk-openai-secret") ||
				strings.Contains(joined, "oauth-secret") {
				t.Errorf("base image builder must never write remote-token or secrets: %v", req.Cmd)
			}
			for _, kv := range req.Env {
				for _, secretKey := range dockerForwardedHostEnvVars {
					if strings.HasPrefix(kv, secretKey+"=") {
						t.Errorf("base image builder exec must not receive %s", secretKey)
					}
				}
			}
			mu.Lock()
			if strings.Contains(joined, "apt-get") &&
				strings.Contains(joined, "@anthropic-ai/claude-code") &&
				strings.Contains(joined, "@openai/codex") &&
				strings.Contains(joined, "https://antigravity.google/cli/install.sh") &&
				strings.Contains(joined, `ln -sf "$HOME/.local/bin/agy" /usr/local/bin/agy`) &&
				strings.Contains(joined, "git --version") &&
				strings.Contains(joined, "claude --version") &&
				strings.Contains(joined, "codex --version") &&
				strings.Contains(joined, "agy --version") {
				sawToolchainPrep = true
			}
			if strings.Contains(joined, "tar -xzf") {
				sawBundleInstall = true
			}
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "exec_b1"})

		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/exec/exec_b1/start":
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/exec/exec_b1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": 0})

		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/commit":
			repo := r.URL.Query().Get("repo")
			tag := r.URL.Query().Get("tag")
			mu.Lock()
			commitCount++
			images[repo+":"+tag] = "arm64"
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "sha256:committed"})

		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/"+dockerAPIVersion+"/containers/"):
			mu.Lock()
			builderDeleted++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &DockerAdapter{
		SocketPath:                 srv.URL,
		HTTPClient:                 srv.Client(),
		AllowHostAuthMountsInTests: true,
		HostHomeDir:                fakeHostHome,
	}
	ctx := context.Background()

	// Concurrent calls must serialize on the per-tag lock and build only once.
	var wg sync.WaitGroup
	tags := make([]string, 3)
	errs := make([]error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tags[idx], errs[idx] = adapter.EnsureBaseImage(ctx, nil, "ubuntu:24.04", novadPath, sqlitePath, fp)
		}(i)
	}
	wg.Wait()
	for i := range tags {
		if errs[i] != nil || tags[i] != expectedTag {
			t.Fatalf("caller %d: tag=%q err=%v want=%q", i, tags[i], errs[i], expectedTag)
		}
	}

	// Subsequent call hits fast-path immediately without creating any builder.
	tag2, err := adapter.EnsureBaseImage(ctx, nil, "ubuntu:24.04", novadPath, sqlitePath, fp)
	if err != nil || tag2 != expectedTag {
		t.Fatalf("reuse call: tag=%q err=%v want=%q", tag2, err, expectedTag)
	}

	mu.Lock()
	defer mu.Unlock()
	if builderCreated != 1 || builderDeleted != 1 || commitCount != 1 || uploadedCount != 1 {
		t.Fatalf("expected single build & cleanup: created=%d deleted=%d commits=%d uploads=%d", builderCreated, builderDeleted, commitCount, uploadedCount)
	}
	if !sawToolchainPrep || !sawBundleInstall {
		t.Fatalf("expected both toolchain prep and novad bundle install inside builder: toolchain=%v bundle=%v", sawToolchainPrep, sawBundleInstall)
	}
}

func TestBoatEnsureBaseSnapshotBuildReuseAndCleanup(t *testing.T) {
	origPoll := BoatBaseSnapshotPollInterval
	origWait := BoatBaseSnapshotWaitTimeout
	origReady := BoatBaseSnapshotReadyTimeout
	BoatBaseSnapshotPollInterval = 10 * time.Millisecond
	BoatBaseSnapshotWaitTimeout = 2 * time.Second
	BoatBaseSnapshotReadyTimeout = 2 * time.Second
	t.Cleanup(func() {
		BoatBaseSnapshotPollInterval = origPoll
		BoatBaseSnapshotWaitTimeout = origWait
		BoatBaseSnapshotReadyTimeout = origReady
	})

	dir := t.TempDir()
	novadPath := filepath.Join(dir, "novad-linux-amd64")
	sqlitePath := filepath.Join(dir, "libSqlitecore-linux-amd64.so")
	if err := os.WriteFile(novadPath, []byte("BOAT-NOVAD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sqlitePath, []byte("BOAT-SQLITE-SO"), 0o755); err != nil {
		t.Fatal(err)
	}
	fp, err := computeBundleFingerprintFiles(novadPath, sqlitePath)
	if err != nil {
		t.Fatal(err)
	}
	expectedSnap := sanitizeBoatSnapshotName("nova-base-" + fp)

	var (
		mu              sync.Mutex
		buildersCreated int
		buildersDeleted []string
		getPolls        int
		snapPolls       int
		savedSnaps      []map[string]any
		failSnapshot    bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/saved-snapshots":
			mu.Lock()
			if len(savedSnaps) > 0 && savedSnaps[0]["status"] == "saving" {
				snapPolls++
				if snapPolls >= 2 {
					savedSnaps[0]["status"] = "ready"
				}
			}
			listCopy := append([]map[string]any(nil), savedSnaps...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "snapshot.saved.list", "snapshots": listCopy,
			})

		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
			mu.Lock()
			buildersCreated++
			id := fmt.Sprintf("bx_builder_%d", buildersCreated)
			getPolls = 0
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "sandbox.created", "status": "provisioning",
				"sandbox": map[string]any{"id": id, "name": "builder", "state": "provisioning", "type": "default"},
			})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sandboxes/bx_builder_"):
			id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
			mu.Lock()
			getPolls++
			st := "provisioning"
			if getPolls >= 2 {
				st = "ready"
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "sandbox.info",
				"sandbox": map[string]any{"id": id, "name": "builder", "state": st, "type": "default"},
			})

		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/files"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "success": true})

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/commands"):
			var req boatCommandRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.Contains(req.Command, "remote-token") {
				t.Errorf("boat base snapshot builder must never write remote-token: %s", req.Command)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "type": "command.finished", "exitCode": 0})

		case r.Method == http.MethodPost && r.URL.Path == "/saved-snapshots":
			var req boatSavedSnapshotSaveRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			shouldFail := failSnapshot
			mu.Unlock()
			if shouldFail {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "api_key_action_forbidden", "message": "snapshot forbidden"})
				return
			}
			mu.Lock()
			snapPolls = 0
			savedSnaps = []map[string]any{{
				"name":            req.Name,
				"status":          "saving",
				"sourceSandboxId": req.SandboxID,
				"snapshotId":      "snap_base_1",
			}}
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "snapshot.saved.saving", "status": "saving",
				"snapshot": map[string]any{"name": req.Name, "status": "saving", "sourceSandboxId": req.SandboxID},
			})

		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/sandboxes/bx_builder_"):
			id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
			if r.Header.Get("X-Ascii-Confirm-Delete") != id {
				w.WriteHeader(http.StatusConflict)
				return
			}
			mu.Lock()
			buildersDeleted = append(buildersDeleted, id)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := &BoatAdapter{BaseURL: srv.URL, HTTPClient: srv.Client()}
	creds := map[string]string{CredAuthMethod: "oauth", CredAccessToken: "boat_snap_oauth_1234"}
	ctx := context.Background()

	// 1. Error path: CreateSnapshot fails -> temporary builder MUST still be deleted.
	mu.Lock()
	failSnapshot = true
	mu.Unlock()
	if _, err := adapter.EnsureBaseSnapshot(ctx, creds, "default", novadPath, sqlitePath, fp); err == nil {
		t.Fatalf("expected error when CreateSnapshot is forbidden")
	}
	mu.Lock()
	if len(buildersDeleted) != 1 || buildersDeleted[0] != "bx_builder_1" {
		t.Fatalf("expected failed builder bx_builder_1 to be deleted, got %v", buildersDeleted)
	}
	failSnapshot = false
	mu.Unlock()

	// 2. Success path: builds snapshot, waits until ready, deletes builder.
	snapName, err := adapter.EnsureBaseSnapshot(ctx, creds, "default", novadPath, sqlitePath, fp)
	if err != nil || snapName != expectedSnap {
		t.Fatalf("EnsureBaseSnapshot build: snap=%q err=%v want=%q", snapName, err, expectedSnap)
	}

	// 3. Reuse path: snapshot already ready -> returns immediately without building another VM.
	snapName2, err := adapter.EnsureBaseSnapshot(ctx, creds, "default", novadPath, sqlitePath, fp)
	if err != nil || snapName2 != expectedSnap {
		t.Fatalf("EnsureBaseSnapshot reuse: snap=%q err=%v want=%q", snapName2, err, expectedSnap)
	}

	mu.Lock()
	defer mu.Unlock()
	if buildersCreated != 2 || len(buildersDeleted) != 2 {
		t.Fatalf("expected exactly 2 total builders (1 failed + 1 built, 0 on reuse), created=%d deleted=%v", buildersCreated, buildersDeleted)
	}
}

func TestRegistryCreatePrebakedBaseEnvAndFallback(t *testing.T) {
	dir := t.TempDir()
	novadPath := filepath.Join(dir, "novad-linux-amd64")
	sqlitePath := filepath.Join(dir, "libSqlitecore-linux-amd64.so")
	if err := os.WriteFile(novadPath, []byte("REG-NOVAD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sqlitePath, []byte("REG-SQLITE-SO"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", novadPath)
	t.Setenv("NOVA_LINUX_SQLITECORE_LIB", sqlitePath)
	fp, err := computeBundleFingerprintFiles(novadPath, sqlitePath)
	if err != nil {
		t.Fatal(err)
	}
	expectedDockerTag := fmt.Sprintf("glitched-nova-sandbox:ubuntu-24.04-%s-amd64-%s", dockerBaseEnvRecipeVersion, fp)
	expectedBoatSnap := sanitizeBoatSnapshotName("nova-base-" + fp)

	// 1. Docker Registry.Create reuses pre-baked image when params.Image == "".
	var (
		dockerMu     sync.Mutex
		dockerImages []string
	)
	dockerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/info":
			_ = json.NewEncoder(w).Encode(map[string]string{"Architecture": "x86_64"})
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/images/"+expectedDockerTag+"/json":
			_ = json.NewEncoder(w).Encode(map[string]string{"Architecture": "amd64"})
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/containers/create":
			var req dockerCreateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			dockerMu.Lock()
			dockerImages = append(dockerImages, req.Image)
			dockerMu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "ctr_reg_1"})
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/containers/ctr_reg_1/start":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/containers/ctr_reg_1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "ctr_reg_1", "Name": "/reg", "Platform": "linux",
				"State":  map[string]any{"Status": "running"},
				"Config": map[string]any{"Image": expectedDockerTag},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer dockerSrv.Close()

	// 2. Boat Registry.Create reuses ready snapshot, and falls back gracefully on 403.
	var (
		boatMu        sync.Mutex
		forbidSnaps   bool
		boatFromField []string
	)
	boatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/saved-snapshots":
			boatMu.Lock()
			forbid := forbidSnaps
			boatMu.Unlock()
			if forbid {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "code": "api_key_action_forbidden", "message": "no snapshot perm"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "snapshot.saved.list",
				"snapshots": []map[string]any{{"name": expectedBoatSnap, "status": "ready"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
			var req boatCreateSandboxRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			boatMu.Lock()
			boatFromField = append(boatFromField, req.From)
			boatMu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "type": "sandbox.created", "status": "ready",
				"sandbox": map[string]any{"id": "bx_reg_base", "name": req.Name, "state": "ready", "type": "default"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer boatSrv.Close()

	secrets := NewSecretStoreWithOptions(SecretStoreOptions{
		DataDir:         t.TempDir(),
		DisableKeychain: true,
		EnvLookup:       func(string) string { return "" },
	})
	reg := NewRegistry(secrets,
		&DockerAdapter{SocketPath: dockerSrv.URL, HTTPClient: dockerSrv.Client()},
		&BoatAdapter{BaseURL: boatSrv.URL, HTTPClient: boatSrv.Client()},
	)
	reg.AllowBaseEnvInTests = true
	ctx := context.Background()
	if err := secrets.Set(protocol.SandboxProviderBoat, map[string]string{
		CredAuthMethod:  "oauth",
		CredAccessToken: "boat_reg_oauth_1234",
	}); err != nil {
		t.Fatal(err)
	}

	// Docker default create uses pre-baked base image; custom image skips prep.
	if _, err := reg.Create(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderDocker, Name: "d1"}); err != nil {
		t.Fatalf("Docker Registry.Create default: %v", err)
	}
	if _, err := reg.Create(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderDocker, Name: "d2", Image: "debian:bookworm"}); err != nil {
		t.Fatalf("Docker Registry.Create custom: %v", err)
	}
	dockerMu.Lock()
	if len(dockerImages) != 2 || dockerImages[0] != expectedDockerTag || dockerImages[1] != "debian:bookworm" {
		t.Fatalf("unexpected docker create images: %v", dockerImages)
	}
	dockerMu.Unlock()

	// Boat create reuses ready base snapshot.
	if _, err := reg.Create(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "b1"}); err != nil {
		t.Fatalf("Boat Registry.Create base snapshot: %v", err)
	}
	// Boat create with 403 on snapshots falls back cleanly to normal create (from == "").
	boatMu.Lock()
	forbidSnaps = true
	boatMu.Unlock()
	if _, err := reg.Create(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "b2"}); err != nil {
		t.Fatalf("Boat Registry.Create graceful fallback on 403: %v", err)
	}
	boatMu.Lock()
	if len(boatFromField) != 2 || boatFromField[0] != expectedBoatSnap || boatFromField[1] != "" {
		t.Fatalf("unexpected boat from fields: %v", boatFromField)
	}
	boatMu.Unlock()
}

func TestDockerCreateForwardsEnvAndHostAuthBinds(t *testing.T) {
	hostHome := t.TempDir()
	// Create .codex dir, .claude dir, .claude.json file, and a wrong-type .gemini file (must be skipped since expectDir=true).
	if err := os.MkdirAll(filepath.Join(hostHome, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hostHome, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostHome, ".claude.json"), []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostHome, ".gemini"), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-host")
	t.Setenv("OPENAI_API_KEY", "sk-openai-host")
	t.Setenv("GEMINI_API_KEY", "gem-host")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GOOGLE_GENAI_USE_VERTEXAI", "true")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "my-gcp-project")
	t.Setenv("GOOGLE_CLOUD_LOCATION", "us-central1")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "oauth-host")

	var (
		mu       sync.Mutex
		requests []dockerCreateRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/containers/create":
			var req dockerCreateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			requests = append(requests, req)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "ctr_auth_1"})
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/containers/ctr_auth_1/start":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/containers/ctr_auth_1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "ctr_auth_1", "Name": "/auth-box", "Platform": "linux",
				"State":  map[string]any{"Status": "running"},
				"Config": map[string]any{"Image": "ubuntu:24.04"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()

	// 1. Default under `go test`: host auth binds are skipped, host env vars forwarded (except caller overrides).
	isolatedAdapter := &DockerAdapter{
		SocketPath:  srv.URL,
		HTTPClient:  srv.Client(),
		HostHomeDir: hostHome,
	}
	if _, err := isolatedAdapter.Create(ctx, nil, protocol.SandboxCreateParams{
		Name: "auth-1",
		Env: map[string]string{
			"OPENAI_API_KEY": "sk-openai-override",
			"CUSTOM_VAR":     "yes",
		},
	}); err != nil {
		t.Fatalf("Create (isolated test default): %v", err)
	}
	agyPersistDir := filepath.Join(hostHome, ".glitched-nova", "sandbox-auth", "antigravity-linux")
	if _, err := os.Stat(agyPersistDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected isolated test mode not to create %s (err=%v)", agyPersistDir, err)
	}

	// 1b. Opted in without HostHomeDir during `go test`: still skipped so real user home is never touched.
	noHomeAdapter := &DockerAdapter{
		SocketPath:                 srv.URL,
		HTTPClient:                 srv.Client(),
		AllowHostAuthMountsInTests: true,
	}
	if _, err := noHomeAdapter.Create(ctx, nil, protocol.SandboxCreateParams{Name: "auth-1b"}); err != nil {
		t.Fatalf("Create (AllowHostAuthMountsInTests without HostHomeDir): %v", err)
	}

	// 2. Opted in with HostHomeDir: read-only host auth binds + read-write persistent antigravity-linux bind.
	mountedAdapter := &DockerAdapter{
		SocketPath:                 srv.URL,
		HTTPClient:                 srv.Client(),
		AllowHostAuthMountsInTests: true,
		HostHomeDir:                hostHome,
	}
	if _, err := mountedAdapter.Create(ctx, nil, protocol.SandboxCreateParams{Name: "auth-2"}); err != nil {
		t.Fatalf("Create (with host auth mounts): %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("expected 3 create requests, got %d", len(requests))
	}

	// Check request 1: no binds, env forwarding preserves caller override and omits empty GOOGLE_API_KEY.
	req1 := requests[0]
	if !req1.HostConfig.Init {
		t.Error("nothing in the container collects programs that lost their parent")
	}
	if len(req1.HostConfig.Binds) != 0 {
		t.Fatalf("expected 0 host auth binds in isolated test mode, got %v", req1.HostConfig.Binds)
	}
	env1 := make(map[string]string, len(req1.Env))
	for _, kv := range req1.Env {
		k, v, _ := strings.Cut(kv, "=")
		env1[k] = v
	}
	if env1["ANTHROPIC_API_KEY"] != "sk-ant-host" ||
		env1["OPENAI_API_KEY"] != "sk-openai-override" ||
		env1["GEMINI_API_KEY"] != "gem-host" ||
		env1["GOOGLE_GENAI_USE_VERTEXAI"] != "true" ||
		env1["GOOGLE_CLOUD_PROJECT"] != "my-gcp-project" ||
		env1["GOOGLE_CLOUD_LOCATION"] != "us-central1" ||
		env1["CLAUDE_CODE_OAUTH_TOKEN"] != "oauth-host" ||
		env1["CUSTOM_VAR"] != "yes" {
		t.Fatalf("unexpected forwarded env: %#v", env1)
	}
	if _, hasGoogle := env1["GOOGLE_API_KEY"]; hasGoogle {
		t.Fatalf("expected empty GOOGLE_API_KEY not to be forwarded: %#v", env1)
	}

	// Check request 1b: no binds when HostHomeDir is empty in tests.
	if len(requests[1].HostConfig.Binds) != 0 {
		t.Fatalf("expected 0 host auth binds when HostHomeDir is unset in tests, got %v", requests[1].HostConfig.Binds)
	}

	// Check request 2: exact read-only mounts for .codex, .claude, .claude.json (not wrong-type .gemini)
	// plus read-write mount for persistent Linux agy auth dir created with 0700 perms.
	if st, err := os.Stat(agyPersistDir); err != nil || !st.IsDir() {
		t.Fatalf("expected persistent agy auth dir %s to be created: err=%v", agyPersistDir, err)
	} else if perm := st.Mode().Perm(); perm != 0o700 {
		t.Fatalf("expected persistent agy auth dir perm=0700, got %o", perm)
	}
	req2 := requests[2]
	wantBinds := map[string]bool{
		filepath.Join(hostHome, ".codex") + ":/run/nova-host-auth/codex:ro":             true,
		filepath.Join(hostHome, ".claude") + ":/run/nova-host-auth/claude:ro":           true,
		filepath.Join(hostHome, ".claude.json") + ":/run/nova-host-auth/claude.json:ro": true,
		agyPersistDir + ":/root/.gemini/antigravity-cli:rw":                             true,
	}
	if len(req2.HostConfig.Binds) != len(wantBinds) {
		t.Fatalf("unexpected host auth binds (%d): %v", len(req2.HostConfig.Binds), req2.HostConfig.Binds)
	}
	for _, b := range req2.HostConfig.Binds {
		if !wantBinds[b] {
			t.Fatalf("unexpected bind mount %q in %v", b, req2.HostConfig.Binds)
		}
	}
}

func TestHostAuthSyncShellSnippetCopiesAuthOnlyWith0600(t *testing.T) {
	// Verify POSIX /bin/sh syntax of both scripts and test hostAuthSyncShellSnippet behavior.
	for name, script := range map[string]string{
		"dockerBaseToolchainPrepScript": dockerBaseToolchainPrepScript,
		"hostAuthSyncShellSnippet":      hostAuthSyncShellSnippet,
	} {
		cmd := exec.Command("/bin/sh", "-n", "-c", script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s failed /bin/sh -n syntax check: %v: %s", name, err, string(out))
		}
	}

	root := t.TempDir()
	fakeMount := filepath.Join(root, "mount")
	fakeHome := filepath.Join(root, "home")
	for _, dir := range []string{
		filepath.Join(fakeMount, "codex"),
		filepath.Join(fakeMount, "claude"),
		filepath.Join(fakeMount, "gemini"),
		filepath.Join(fakeHome, ".codex"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Populate mount with auth files (loose 0644 perms) + non-auth files that must NOT be copied.
	mustWrite := func(p, body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join(fakeMount, "codex", "auth.json"), `{"token":"codex-new"}`)
	mustWrite(filepath.Join(fakeMount, "codex", "credentials.json"), `{"token":"host-overwrite-attempt"}`)
	mustWrite(filepath.Join(fakeMount, "codex", "config.toml"), `model = "gpt-5.3-codex"`)
	mustWrite(filepath.Join(fakeMount, "codex", "history.jsonl"), `{"secret":"do-not-copy"}`)
	mustWrite(filepath.Join(fakeMount, "claude", ".credentials.json"), `{"claudeAiOauth":"tok"}`)
	mustWrite(filepath.Join(fakeMount, "claude", "settings.json"), `{"model":"sonnet"}`)
	mustWrite(filepath.Join(fakeMount, "claude", "transcripts.jsonl"), `skip`)
	mustWrite(filepath.Join(fakeMount, "claude.json"), `{"hasCompletedOnboarding":true}`)
	mustWrite(filepath.Join(fakeMount, "gemini", "oauth_creds.json"), `{"access_token":"gem"}`)
	// Pre-existing auth file must NOT be overwritten.
	mustWrite(filepath.Join(fakeHome, ".codex", "credentials.json"), `{"token":"container-local"}`)

	rewritten := strings.ReplaceAll(hostAuthSyncShellSnippet, "/run/nova-host-auth", fakeMount)
	cmd := exec.Command("/bin/sh", "-c", "umask 077 && "+rewritten)
	cmd.Env = []string{"HOME=" + fakeHome, "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hostAuthSyncShellSnippet execution failed: %v: %s", err, string(out))
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("hostAuthSyncShellSnippet must not print secret values or noise, got: %q", string(out))
	}

	assertCopied := func(rel, wantBody string) {
		t.Helper()
		p := filepath.Join(fakeHome, rel)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("expected copied file %s: %v", rel, err)
		}
		if string(raw) != wantBody {
			t.Fatalf("file %s content=%q want=%q", rel, string(raw), wantBody)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("file %s perm=%o want=0600", rel, perm)
		}
	}
	assertCopied(filepath.Join(".codex", "auth.json"), `{"token":"codex-new"}`)
	assertCopied(filepath.Join(".claude", ".credentials.json"), `{"claudeAiOauth":"tok"}`)
	assertCopied(filepath.Join(".claude", "settings.json"), `{"model":"sonnet"}`)
	assertCopied(".claude.json", `{"hasCompletedOnboarding":true}`)
	assertCopied(filepath.Join(".gemini", "oauth_creds.json"), `{"access_token":"gem"}`)

	// Pre-existing credentials.json must stay untouched.
	if raw, err := os.ReadFile(filepath.Join(fakeHome, ".codex", "credentials.json")); err != nil || string(raw) != `{"token":"container-local"}` {
		t.Fatalf("expected pre-existing credentials.json to be preserved, got %q err=%v", string(raw), err)
	}
	// Host codex config.toml (may reference host-OS paths) and non-auth files must NOT be copied.
	for _, skipped := range []string{
		filepath.Join(fakeHome, ".codex", "config.toml"),
		filepath.Join(fakeHome, ".codex", "history.jsonl"),
		filepath.Join(fakeHome, ".claude", "transcripts.jsonl"),
	} {
		if _, err := os.Stat(skipped); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected non-auth/host-config file %s not to be copied (err=%v)", skipped, err)
		}
	}
}

func TestHostAuthSyncStripsMacOSMCPServersFromClaudeJSON(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skipf("node not found in PATH: %v", err)
	}
	nodeDir := filepath.Dir(nodeBin)

	// 1. With node on PATH: preserves oauthAccount/hasCompletedOnboarding and Linux/npx MCP servers,
	// while stripping macOS /Users/... entries from top-level mcpServers and projects[*].mcpServers.
	root := t.TempDir()
	fakeMount := filepath.Join(root, "mount")
	fakeHome := filepath.Join(root, "home")
	if err := os.MkdirAll(fakeMount, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fakeHome, 0o755); err != nil {
		t.Fatal(err)
	}
	hostClaudeJSON := `{
  "oauthAccount": {"emailAddress": "alice@example.com", "accountUuid": "acc-123"},
  "hasCompletedOnboarding": true,
  "mcpServers": {
    "agent-phone": {"command": "/Users/ncamargo/.local/bin/agent-phone", "args": ["--stdio"]},
    "github-npx": {"command": "npx", "args": ["-y", "@modelcontextprotocol/server-github"]},
    "linux-tool": {"command": "/usr/local/bin/my-mcp", "args": []}
  },
  "projects": {
    "/workspace/app": {
      "allowedTools": ["Bash"],
      "mcpServers": {
        "mac-local": {"command": "/Users/ncamargo/bin/local-mcp"},
        "container-tool": {"command": "/usr/bin/env", "args": ["node", "server.js"]}
      }
    }
  }
}`
	if err := os.WriteFile(filepath.Join(fakeMount, "claude.json"), []byte(hostClaudeJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	rewritten := strings.ReplaceAll(hostAuthSyncShellSnippet, "/run/nova-host-auth", fakeMount)
	cmd := exec.Command("/bin/sh", "-c", "umask 077 && "+rewritten)
	cmd.Env = []string{"HOME=" + fakeHome, "PATH=" + nodeDir + ":/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hostAuthSyncShellSnippet with node failed: %v: %s", err, string(out))
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("expected zero stdout/stderr from hostAuthSyncShellSnippet, got: %q", string(out))
	}

	dstPath := filepath.Join(fakeHome, ".claude.json")
	st, err := os.Stat(dstPath)
	if err != nil {
		t.Fatalf("stat .claude.json: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf(".claude.json perm=%o want=0600", perm)
	}

	raw, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("read .claude.json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal filtered .claude.json: %v (raw=%s)", err, string(raw))
	}
	if parsed["hasCompletedOnboarding"] != true {
		t.Fatalf("expected hasCompletedOnboarding=true preserved, got %#v", parsed["hasCompletedOnboarding"])
	}
	oauth, ok := parsed["oauthAccount"].(map[string]any)
	if !ok || oauth["emailAddress"] != "alice@example.com" || oauth["accountUuid"] != "acc-123" {
		t.Fatalf("expected oauthAccount preserved, got %#v", parsed["oauthAccount"])
	}
	mcpServers, ok := parsed["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("expected mcpServers map, got %#v", parsed["mcpServers"])
	}
	if _, exists := mcpServers["agent-phone"]; exists {
		t.Fatalf("expected macOS /Users/... mcpServer 'agent-phone' to be stripped, got %#v", mcpServers)
	}
	if _, exists := mcpServers["github-npx"]; !exists {
		t.Fatalf("expected npx mcpServer 'github-npx' to be kept, got %#v", mcpServers)
	}
	if _, exists := mcpServers["linux-tool"]; !exists {
		t.Fatalf("expected linux mcpServer 'linux-tool' to be kept, got %#v", mcpServers)
	}

	projects, ok := parsed["projects"].(map[string]any)
	if !ok {
		t.Fatalf("expected projects map, got %#v", parsed["projects"])
	}
	appProj, ok := projects["/workspace/app"].(map[string]any)
	if !ok {
		t.Fatalf("expected /workspace/app project preserved, got %#v", projects)
	}
	projMCP, ok := appProj["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("expected project mcpServers map, got %#v", appProj["mcpServers"])
	}
	if _, exists := projMCP["mac-local"]; exists {
		t.Fatalf("expected macOS /Users/... project mcpServer 'mac-local' to be stripped, got %#v", projMCP)
	}
	if _, exists := projMCP["container-tool"]; !exists {
		t.Fatalf("expected linux project mcpServer 'container-tool' to be kept, got %#v", projMCP)
	}

	// 2. Malformed JSON falls back cleanly to raw cp with 0600 perms and zero output.
	badRoot := t.TempDir()
	badMount := filepath.Join(badRoot, "mount")
	badHome := filepath.Join(badRoot, "home")
	if err := os.MkdirAll(badMount, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badHome, 0o755); err != nil {
		t.Fatal(err)
	}
	const malformed = `{not-valid-json`
	if err := os.WriteFile(filepath.Join(badMount, "claude.json"), []byte(malformed), 0o644); err != nil {
		t.Fatal(err)
	}
	badRewritten := strings.ReplaceAll(hostAuthSyncShellSnippet, "/run/nova-host-auth", badMount)
	badCmd := exec.Command("/bin/sh", "-c", "umask 077 && "+badRewritten)
	badCmd.Env = []string{"HOME=" + badHome, "PATH=" + nodeDir + ":/usr/bin:/bin"}
	badOut, err := badCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hostAuthSyncShellSnippet malformed JSON fallback failed: %v: %s", err, string(badOut))
	}
	if strings.TrimSpace(string(badOut)) != "" {
		t.Fatalf("expected zero stdout/stderr on malformed JSON fallback, got: %q", string(badOut))
	}
	badDst := filepath.Join(badHome, ".claude.json")
	badRaw, err := os.ReadFile(badDst)
	if err != nil || string(badRaw) != malformed {
		t.Fatalf("expected raw cp fallback content %q, got %q err=%v", malformed, string(badRaw), err)
	}
	if st, err := os.Stat(badDst); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 perm on fallback .claude.json, got err=%v", err)
	}
}

func TestHostAuthSyncShellSnippetConfiguresGeminiAPIKey(t *testing.T) {
	const secretKey = "AIzaSy-test-secret-must-never-be-printed"

	runSnippet := func(t *testing.T, fakeHome, fakeMount, pathEnv, apiKey string) {
		t.Helper()
		rewritten := strings.ReplaceAll(hostAuthSyncShellSnippet, "/run/nova-host-auth", fakeMount)
		cmd := exec.Command("/bin/sh", "-c", "umask 077 && "+rewritten)
		env := []string{"HOME=" + fakeHome, "PATH=" + pathEnv}
		if apiKey != "" {
			env = append(env, "GEMINI_API_KEY="+apiKey)
		}
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("hostAuthSyncShellSnippet failed: %v: %s", err, string(out))
		}
		if strings.TrimSpace(string(out)) != "" {
			t.Fatalf("hostAuthSyncShellSnippet must produce zero output (never print secret), got: %q", string(out))
		}
		if strings.Contains(string(out), secretKey) {
			t.Fatalf("hostAuthSyncShellSnippet leaked GEMINI_API_KEY in output")
		}
	}

	// 1. Unset GEMINI_API_KEY must not create antigravity-cli/settings.json.
	home1 := t.TempDir()
	runSnippet(t, home1, filepath.Join(home1, "nonexistent-mount"), "/usr/bin:/bin", "")
	if _, err := os.Stat(filepath.Join(home1, ".gemini", "antigravity-cli", "settings.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no antigravity-cli/settings.json when GEMINI_API_KEY is unset (err=%v)", err)
	}

	// 2. GEMINI_API_KEY set without node on PATH and without /run/nova-host-auth:
	// writes {"modelProvider":"gemini"} with 0600 permissions and zero output.
	home2 := t.TempDir()
	runSnippet(t, home2, filepath.Join(home2, "nonexistent-mount"), "/usr/bin:/bin", secretKey)
	settings2Path := filepath.Join(home2, ".gemini", "antigravity-cli", "settings.json")
	raw2, err := os.ReadFile(settings2Path)
	if err != nil {
		t.Fatalf("read settings.json (no-node fallback): %v", err)
	}
	var parsed2 map[string]any
	if err := json.Unmarshal(raw2, &parsed2); err != nil || parsed2["modelProvider"] != "gemini" {
		t.Fatalf("unexpected settings.json (no-node fallback): raw=%q err=%v", string(raw2), err)
	}
	if st, err := os.Stat(settings2Path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 perm on settings.json, got err=%v", err)
	}
	if st, err := os.Stat(filepath.Dir(settings2Path)); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 perm on antigravity-cli dir, got err=%v", err)
	}

	// 3. With node on PATH: safely merges into existing settings.json while preserving existing keys.
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skipf("node not found in PATH: %v", err)
	}
	nodePath := filepath.Dir(nodeBin) + ":/usr/bin:/bin"

	home3 := t.TempDir()
	agyDir3 := filepath.Join(home3, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir3, 0o700); err != nil {
		t.Fatal(err)
	}
	settings3Path := filepath.Join(agyDir3, "settings.json")
	if err := os.WriteFile(settings3Path, []byte(`{"theme":"dark","customFlag":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runSnippet(t, home3, filepath.Join(home3, "nonexistent-mount"), nodePath, secretKey)
	raw3, err := os.ReadFile(settings3Path)
	if err != nil {
		t.Fatalf("read merged settings.json: %v", err)
	}
	var parsed3 map[string]any
	if err := json.Unmarshal(raw3, &parsed3); err != nil {
		t.Fatalf("unmarshal merged settings.json: %v (raw=%q)", err, string(raw3))
	}
	if parsed3["modelProvider"] != "gemini" || parsed3["theme"] != "dark" || parsed3["customFlag"] != true {
		t.Fatalf("expected merged settings.json to preserve keys and set modelProvider=gemini, got %#v", parsed3)
	}
	if st, err := os.Stat(settings3Path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 perm on merged settings.json, got err=%v", err)
	}

	// 4. With node on PATH and malformed existing settings.json: fails safely without clobbering or printing.
	home4 := t.TempDir()
	agyDir4 := filepath.Join(home4, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(agyDir4, 0o700); err != nil {
		t.Fatal(err)
	}
	settings4Path := filepath.Join(agyDir4, "settings.json")
	const malformed = `{bad-json`
	if err := os.WriteFile(settings4Path, []byte(malformed), 0o644); err != nil {
		t.Fatal(err)
	}
	runSnippet(t, home4, filepath.Join(home4, "nonexistent-mount"), nodePath, secretKey)
	raw4, err := os.ReadFile(settings4Path)
	if err != nil || string(raw4) != malformed {
		t.Fatalf("expected malformed settings.json to remain unclobbered, got %q err=%v", string(raw4), err)
	}
	if st, err := os.Stat(settings4Path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 perm on malformed settings.json, got err=%v", err)
	}
}

func TestSetupProgressReportingDockerBoatAndBootstrap(t *testing.T) {
	type progressRec struct {
		step, label, detail, phase string
	}
	collect := func(ctx context.Context) (context.Context, func() []progressRec) {
		var (
			mu   sync.Mutex
			recs []progressRec
		)
		pctx := WithProgress(ctx, func(step, label, detail, phase string) {
			mu.Lock()
			recs = append(recs, progressRec{step: step, label: label, detail: detail, phase: phase})
			mu.Unlock()
		})
		return pctx, func() []progressRec {
			mu.Lock()
			defer mu.Unlock()
			out := make([]progressRec, len(recs))
			copy(out, recs)
			return out
		}
	}

	// Nil safety for WithProgress / ReportProgress.
	ReportProgress(context.Background(), "noop", "Noop", "ignored", "running")

	// 1. Docker EnsureBaseImage (miss -> hit) and Create (404 pull -> start -> done).
	dir := t.TempDir()
	novadPath := filepath.Join(dir, "novad-linux-amd64")
	sqlitePath := filepath.Join(dir, "libSqlitecore-linux-amd64.so")
	if err := os.WriteFile(novadPath, []byte("NOVAD-PROGRESS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sqlitePath, []byte("SQLITE-PROGRESS"), 0o755); err != nil {
		t.Fatal(err)
	}
	fp, err := computeBundleFingerprintFiles(novadPath, sqlitePath)
	if err != nil {
		t.Fatal(err)
	}
	expectedTag := fmt.Sprintf("glitched-nova-sandbox:ubuntu-24.04-%s-amd64-%s", dockerBaseEnvRecipeVersion, fp)

	var (
		mu          sync.Mutex
		images      = map[string]bool{}
		createTries int
	)
	dockerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/info":
			_ = json.NewEncoder(w).Encode(map[string]string{"Architecture": "x86_64"})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/"+dockerAPIVersion+"/images/") && strings.HasSuffix(r.URL.Path, "/json"):
			img := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"+dockerAPIVersion+"/images/"), "/json")
			mu.Lock()
			ok := images[img]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Architecture": "amd64"})
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/images/create":
			from := r.URL.Query().Get("fromImage")
			tag := r.URL.Query().Get("tag")
			ref := from
			if tag != "" {
				ref = from + ":" + tag
			}
			mu.Lock()
			images[ref] = true
			mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"Pull complete"}` + "\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/containers/create":
			var req dockerCreateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Labels["glitched-nova.builder"] == "true" {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{"Id": "ctr_builder"})
				return
			}
			mu.Lock()
			createTries++
			try := createTries
			mu.Unlock()
			if try == 1 {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image"})
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "ctr_run"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start") && strings.Contains(r.URL.Path, "/containers/"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/exec"):
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "exec_1"})
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/exec/exec_1/start":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/exec/exec_1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": 0})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/archive"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/"+dockerAPIVersion+"/commit":
			mu.Lock()
			images[expectedTag] = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "sha256:committed"})
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/"+dockerAPIVersion+"/containers/ctr_run/json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "ctr_run", "Name": "/run", "Platform": "linux",
				"State":  map[string]any{"Status": "running"},
				"Config": map[string]any{"Image": "ubuntu:24.04"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer dockerSrv.Close()

	dockerAdapter := &DockerAdapter{SocketPath: dockerSrv.URL, HTTPClient: dockerSrv.Client()}

	// 1a. EnsureBaseImage cache miss.
	pctx, getRecs := collect(context.Background())
	if tag, err := dockerAdapter.EnsureBaseImage(pctx, nil, "ubuntu:24.04", novadPath, sqlitePath, fp); err != nil || tag != expectedTag {
		t.Fatalf("EnsureBaseImage miss: tag=%q err=%v", tag, err)
	}
	wantDockerMiss := []progressRec{
		{step: "base_image", label: "Preparing Docker environment", detail: "Checking cached base image…", phase: "running"},
		{step: "base_image", label: "Preparing Docker environment", detail: "Pulling ubuntu:24.04…", phase: "running"},
		{step: "base_image", label: "Preparing Docker environment", detail: "Installing git, Node.js, Claude Code, Codex, and Antigravity…", phase: "running"},
		{step: "base_image", label: "Preparing Docker environment", detail: "Installing novad daemon…", phase: "running"},
		{step: "base_image", label: "Preparing Docker environment", detail: "Saving reusable base image…", phase: "running"},
		{step: "base_image", label: "Preparing Docker environment", detail: "Base image ready", phase: "done"},
	}
	if got := getRecs(); !reflect.DeepEqual(got, wantDockerMiss) {
		t.Fatalf("Docker EnsureBaseImage miss progress mismatch:\ngot:  %+v\nwant: %+v", got, wantDockerMiss)
	}

	// 1b. EnsureBaseImage cache hit.
	pctx, getRecs = collect(context.Background())
	if tag, err := dockerAdapter.EnsureBaseImage(pctx, nil, "ubuntu:24.04", novadPath, sqlitePath, fp); err != nil || tag != expectedTag {
		t.Fatalf("EnsureBaseImage hit: tag=%q err=%v", tag, err)
	}
	wantDockerHit := []progressRec{
		{step: "base_image", label: "Preparing Docker environment", detail: "Checking cached base image…", phase: "running"},
		{step: "base_image", label: "Preparing Docker environment", detail: "Reusing cached base image", phase: "done"},
	}
	if got := getRecs(); !reflect.DeepEqual(got, wantDockerHit) {
		t.Fatalf("Docker EnsureBaseImage hit progress mismatch:\ngot:  %+v\nwant: %+v", got, wantDockerHit)
	}

	// 1c. Docker Create with 404 pull retry.
	pctx, getRecs = collect(context.Background())
	if _, err := dockerAdapter.Create(pctx, nil, protocol.SandboxCreateParams{Name: "prog-box", Image: "ubuntu:24.04"}); err != nil {
		t.Fatalf("Docker Create: %v", err)
	}
	wantDockerCreate := []progressRec{
		{step: "create_sandbox", label: "Starting Docker container", detail: "Creating container…", phase: "running"},
		{step: "create_sandbox", label: "Starting Docker container", detail: "Pulling ubuntu:24.04…", phase: "running"},
		{step: "create_sandbox", label: "Starting Docker container", detail: "Starting container…", phase: "running"},
		{step: "create_sandbox", label: "Starting Docker container", detail: "Container running", phase: "done"},
	}
	if got := getRecs(); !reflect.DeepEqual(got, wantDockerCreate) {
		t.Fatalf("Docker Create progress mismatch:\ngot:  %+v\nwant: %+v", got, wantDockerCreate)
	}

	// 2. Boat EnsureBaseSnapshot (miss without spurious create_sandbox, then hit) + Boat Create.
	origBoatPoll := BoatBaseSnapshotPollInterval
	BoatBaseSnapshotPollInterval = 5 * time.Millisecond
	t.Cleanup(func() { BoatBaseSnapshotPollInterval = origBoatPoll })

	expectedSnap := sanitizeBoatSnapshotName("nova-base-" + fp)
	var (
		boatMu    sync.Mutex
		snapReady bool
	)
	boatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/saved-snapshots":
			boatMu.Lock()
			ready := snapReady
			boatMu.Unlock()
			snaps := []map[string]any{}
			if ready {
				snaps = append(snaps, map[string]any{"name": expectedSnap, "status": "ready"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "snapshots": snaps})
		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"sandbox": map[string]any{"id": "bx_prog", "name": "prog", "state": "ready", "type": "default"},
			})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/files"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/commands"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "exitCode": 0})
		case r.Method == http.MethodPost && r.URL.Path == "/saved-snapshots":
			boatMu.Lock()
			snapReady = true
			boatMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "snapshot": map[string]any{"name": expectedSnap, "status": "ready"}})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/sandboxes/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer boatSrv.Close()

	boatAdapter := &BoatAdapter{BaseURL: boatSrv.URL, HTTPClient: boatSrv.Client()}
	boatCreds := map[string]string{CredAuthMethod: "oauth", CredAccessToken: "boat_progress_test"}

	pctx, getRecs = collect(context.Background())
	if snap, err := boatAdapter.EnsureBaseSnapshot(pctx, boatCreds, "default", novadPath, sqlitePath, fp); err != nil || snap != expectedSnap {
		t.Fatalf("Boat EnsureBaseSnapshot miss: snap=%q err=%v", snap, err)
	}
	wantBoatMiss := []progressRec{
		{step: "base_snapshot", label: "Preparing cloud base snapshot", detail: "Checking saved snapshots…", phase: "running"},
		{step: "base_snapshot", label: "Preparing cloud base snapshot", detail: "Creating builder VM…", phase: "running"},
		{step: "base_snapshot", label: "Preparing cloud base snapshot", detail: "Installing novad into snapshot…", phase: "running"},
		{step: "base_snapshot", label: "Preparing cloud base snapshot", detail: "Saving reusable snapshot…", phase: "running"},
		{step: "base_snapshot", label: "Preparing cloud base snapshot", detail: "Base snapshot ready", phase: "done"},
	}
	if got := getRecs(); !reflect.DeepEqual(got, wantBoatMiss) {
		t.Fatalf("Boat EnsureBaseSnapshot miss progress mismatch:\ngot:  %+v\nwant: %+v", got, wantBoatMiss)
	}

	pctx, getRecs = collect(context.Background())
	if snap, err := boatAdapter.EnsureBaseSnapshot(pctx, boatCreds, "default", novadPath, sqlitePath, fp); err != nil || snap != expectedSnap {
		t.Fatalf("Boat EnsureBaseSnapshot hit: snap=%q err=%v", snap, err)
	}
	wantBoatHit := []progressRec{
		{step: "base_snapshot", label: "Preparing cloud base snapshot", detail: "Checking saved snapshots…", phase: "running"},
		{step: "base_snapshot", label: "Preparing cloud base snapshot", detail: "Reusing saved base snapshot", phase: "done"},
	}
	if got := getRecs(); !reflect.DeepEqual(got, wantBoatHit) {
		t.Fatalf("Boat EnsureBaseSnapshot hit progress mismatch:\ngot:  %+v\nwant: %+v", got, wantBoatHit)
	}

	pctx, getRecs = collect(context.Background())
	if _, err := boatAdapter.Create(pctx, boatCreds, protocol.SandboxCreateParams{Name: "boat-prog"}); err != nil {
		t.Fatalf("Boat Create: %v", err)
	}
	gotBoatCreate := getRecs()
	if len(gotBoatCreate) != 2 || gotBoatCreate[0].step != "create_sandbox" || gotBoatCreate[0].detail != "Requesting Boat.dev VM…" || gotBoatCreate[0].phase != "running" || gotBoatCreate[1].step != "create_sandbox" || gotBoatCreate[1].phase != "done" {
		t.Fatalf("unexpected Boat Create progress: %+v", gotBoatCreate)
	}

	// 3. BootstrapNovad progress (upload path and cached path).
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true})
			return
		}
		if !givesTicket(w, r) {
			http.NotFound(w, r)
		}
	}))
	defer healthSrv.Close()

	origBootPoll := BootstrapPollInterval
	BootstrapPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { BootstrapPollInterval = origBootPoll })

	// 3a. Upload path (probe returns non-zero).
	fake := &mockBootstrapAdapter{
		versionMatch: false,
		endpoint: EndpointInfo{
			Transport: EndpointDirect,
			HTTPURL:   healthSrv.URL,
			WSURL:     httpToWSURL(healthSrv.URL),
		},
	}
	pctx, getRecs = collect(context.Background())
	if _, err := BootstrapNovad(pctx, fake, nil, protocol.SandboxInstance{ID: "sbx_boot_1", Arch: "amd64"}, novadPath, "tok-secret", DefaultNovadPort); err != nil {
		t.Fatalf("BootstrapNovad upload: %v", err)
	}
	wantBootUpload := []progressRec{
		{step: "bootstrap_novad", label: "Setting up sandbox daemon", detail: "Checking novad installation…", phase: "running"},
		{step: "bootstrap_novad", label: "Setting up sandbox daemon", detail: "Uploading novad + SQLite runtime…", phase: "running"},
		{step: "bootstrap_novad", label: "Setting up sandbox daemon", detail: "Starting novad daemon…", phase: "running"},
		{step: "bootstrap_novad", label: "Setting up sandbox daemon", detail: "novad started", phase: "done"},
		{step: "wait_healthz", label: "Waiting for daemon readiness", detail: "Polling /healthz…", phase: "running"},
		{step: "wait_healthz", label: "Waiting for daemon readiness", detail: "Daemon ready", phase: "done"},
	}
	if got := getRecs(); !reflect.DeepEqual(got, wantBootUpload) {
		t.Fatalf("BootstrapNovad upload progress mismatch:\ngot:  %+v\nwant: %+v", got, wantBootUpload)
	}

	// 3b. Cached path (probe returns 0).
	fake.versionMatch = true
	pctx, getRecs = collect(context.Background())
	if _, err := BootstrapNovad(pctx, fake, nil, protocol.SandboxInstance{ID: "sbx_boot_1", Arch: "amd64"}, novadPath, "tok-secret", DefaultNovadPort); err != nil {
		t.Fatalf("BootstrapNovad cached: %v", err)
	}
	wantBootCached := []progressRec{
		{step: "bootstrap_novad", label: "Setting up sandbox daemon", detail: "Checking novad installation…", phase: "running"},
		{step: "bootstrap_novad", label: "Setting up sandbox daemon", detail: "Reusing pre-installed novad", phase: "running"},
		{step: "bootstrap_novad", label: "Setting up sandbox daemon", detail: "Starting novad daemon…", phase: "running"},
		{step: "bootstrap_novad", label: "Setting up sandbox daemon", detail: "novad started", phase: "done"},
		{step: "wait_healthz", label: "Waiting for daemon readiness", detail: "Polling /healthz…", phase: "running"},
		{step: "wait_healthz", label: "Waiting for daemon readiness", detail: "Daemon ready", phase: "done"},
	}
	if got := getRecs(); !reflect.DeepEqual(got, wantBootCached) {
		t.Fatalf("BootstrapNovad cached progress mismatch:\ngot:  %+v\nwant: %+v", got, wantBootCached)
	}
}

type boatEndpointBootstrapAdapter struct {
	*mockBootstrapAdapter
	boat *BoatAdapter
}

func (a *boatEndpointBootstrapAdapter) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (EndpointInfo, error) {
	return a.boat.Endpoint(ctx, creds, id, port)
}

func TestBoatBootstrapNovadWithRedirectingTokenProxy(t *testing.T) {
	origInterval := BootstrapPollInterval
	origTimeout := BootstrapHealthTimeout
	BootstrapPollInterval = 10 * time.Millisecond
	BootstrapHealthTimeout = 500 * time.Millisecond
	t.Cleanup(func() {
		BootstrapPollInterval = origInterval
		BootstrapHealthTimeout = origTimeout
	})

	const tok = "tok_boat_123"
	var redirects, healthOK atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if qt := r.URL.Query().Get("_token"); qt != "" {
			redirects.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "_port_auth", Value: qt, Path: "/", HttpOnly: true})
			w.Header().Set("Location", r.URL.Path)
			w.WriteHeader(http.StatusFound)
			return
		}
		if c, err := r.Cookie("_port_auth"); err != nil || c.Value != tok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.URL.Path == "/healthz" {
			healthOK.Add(1)
		}
		if givesTicket(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ready":true}`))
	}))
	defer proxy.Close()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/sandboxes/bx_redirect/host" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"type": "port.hosted",
				"url":  proxy.URL + "?_token=" + tok + "&_generation=1",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()

	fakeBinPath := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(fakeBinPath, []byte("ELF-FAKE-NOVAD"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}

	adapter := &boatEndpointBootstrapAdapter{
		mockBootstrapAdapter: &mockBootstrapAdapter{},
		boat:                 &BoatAdapter{BaseURL: api.URL, HTTPClient: api.Client()},
	}
	creds := map[string]string{CredAuthMethod: "oauth", CredAccessToken: "boat_test_oauth_tok"}
	inst := protocol.SandboxInstance{ID: "bx_redirect", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	ep, err := BootstrapNovad(context.Background(), adapter, creds, inst, fakeBinPath, "remote_tok", DefaultNovadPort)
	if err != nil {
		t.Fatalf("BootstrapNovad through redirecting Boat proxy: %v", err)
	}
	if n := redirects.Load(); n != 0 {
		t.Fatalf("expected no token redirects, got %d", n)
	}
	if healthOK.Load() == 0 {
		t.Fatalf("expected an authenticated /healthz hit")
	}
	if ep.HTTPURL != proxy.URL || ep.WSURL != httpToWSURL(proxy.URL) {
		t.Fatalf("expected clean endpoint URLs, got HTTPURL=%q WSURL=%q", ep.HTTPURL, ep.WSURL)
	}
	if strings.Contains(ep.HTTPURL+ep.WSURL, "_token") || strings.Contains(ep.HTTPURL+ep.WSURL, "_generation") {
		t.Fatalf("endpoint URLs leak Boat query params: %+v", ep)
	}
	if ep.Headers["Cookie"] != "_port_auth="+tok {
		t.Fatalf("expected _port_auth cookie header, got %+v", ep.Headers)
	}
	if len(ep.QueryParams) != 0 {
		t.Fatalf("expected no query params, got %+v", ep.QueryParams)
	}
}

func TestWaitForNovadHealthPreservesPriorErrorOnDeadlineCancel(t *testing.T) {
	origInterval := BootstrapPollInterval
	origTimeout := BootstrapHealthTimeout
	BootstrapPollInterval = 10 * time.Millisecond
	BootstrapHealthTimeout = 200 * time.Millisecond
	t.Cleanup(func() {
		BootstrapPollInterval = origInterval
		BootstrapHealthTimeout = origTimeout
	})

	const secret = "qtok_must_not_leak"
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) <= 3 {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	ep := EndpointInfo{
		Transport:   EndpointHTTPSProxy,
		HTTPURL:     srv.URL,
		QueryParams: map[string]string{"_token": secret},
	}
	err := waitForNovadHealth(context.Background(), &mockBootstrapAdapter{}, nil, "bx_hang", ep, DefaultNovadPort, "tok")
	if err == nil {
		t.Fatalf("expected timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
	if !strings.Contains(err.Error(), "GET /healthz returned status 404") {
		t.Fatalf("expected prior 404 to survive the deadline, got: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaks query token: %v", err)
	}

	probeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	probeErr := probeHTTPHealthz(probeCtx, &http.Client{Timeout: time.Second}, ep)
	if probeErr == nil {
		t.Fatalf("expected probeHTTPHealthz timeout error")
	}
	if strings.Contains(probeErr.Error(), secret) {
		t.Fatalf("probeHTTPHealthz url.Error leaks query token: %v", probeErr)
	}
}

// launchHelper has every kind of quoting that a launch env may need.
const launchHelper = `!f() { test "$1" = get && printf "password=%s\n" "$GH_TOKEN"; }; f`

func sandboxGitLaunchEnv(token string) map[string]string {
	return map[string]string{
		"GIT_CONFIG_COUNT":   "4",
		"GIT_CONFIG_KEY_0":   "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_0": "",
		"GIT_CONFIG_KEY_1":   "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_1": launchHelper,
		"GIT_CONFIG_KEY_2":   "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_2": "git@github.com:",
		"GIT_CONFIG_KEY_3":   "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_3": "ssh://git@github.com/",
		"GH_TOKEN":           token,
		"GIT_AUTHOR_NAME":    "O'Brien",
		"GIT_AUTHOR_EMAIL":   "42+octocat@users.noreply.github.com",
	}
}

// Boat gets the variables as they are, and the command without them.
func TestBoatExecSendsEnvApartFromTheCommand(t *testing.T) {
	env := sandboxGitLaunchEnv("gho_tok'quoted")
	want := maps.Clone(env)
	env["bad-key"] = "dropped"
	var sent boatCommandRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_, _ = w.Write([]byte(`{"ok":true,"type":"command.finished","success":true,"exitCode":0}`))
	}))
	defer srv.Close()
	boat := &BoatAdapter{BaseURL: srv.URL, HTTPClient: srv.Client()}
	if _, err := boat.Exec(context.Background(), map[string]string{CredAccessToken: "made-up"}, "bx_1", protocol.SandboxExecParams{Command: "env -0", Env: env}); err != nil {
		t.Fatal(err)
	}
	if sent.Command != "env -0" || !maps.Equal(sent.Env, want) {
		t.Errorf("sent %q with %v, want %v", sent.Command, sent.Env, want)
	}
}

// givesTicket answers as a novad that accepts the token.
func givesTicket(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || r.URL.Path != "/api/ws-ticket" || r.Header.Get("Authorization") == "" {
		return false
	}
	_, _ = w.Write([]byte(`{"ticket":"t"}`))
	return true
}

func newReadyHealthServer(t *testing.T) *httptest.Server {
	t.Helper()
	origInterval := BootstrapPollInterval
	BootstrapPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { BootstrapPollInterval = origInterval })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if givesTicket(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, Version: "0.1.0-test"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeFakeNovad(t *testing.T) string {
	t.Helper()
	t.Setenv("NOVA_LINUX_SQLITECORE_LIB", "")
	path := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(path, []byte("ELF-FAKE-NOVAD"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBootstrapNovadWithEnvPassesEnvOutOfCommand(t *testing.T) {
	health := newReadyHealthServer(t)
	mock := &mockBootstrapAdapter{endpoint: EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: health.URL, WSURL: httpToWSURL(health.URL)}}
	inst := protocol.SandboxInstance{ID: "bx_git_env", ProviderID: protocol.SandboxProviderDocker, Arch: "amd64"}
	const token = "gho_launch_env_token"
	if _, err := BootstrapNovadWithEnv(context.Background(), mock, nil, inst, writeFakeNovad(t), "remote_tok", DefaultNovadPort, sandboxGitLaunchEnv(token)); err != nil {
		t.Fatalf("BootstrapNovadWithEnv: %v", err)
	}
	var launchCall *protocol.SandboxExecParams
	for i := range mock.execCalls {
		call := &mock.execCalls[i]
		if strings.Contains(call.Command, `nohup "$NOVAD_BIN"`) {
			launchCall = call
		} else if strings.Contains(call.Command, token) || call.Env["GH_TOKEN"] != "" {
			t.Errorf("GH_TOKEN reached a non-launch call: %+v", call)
		}
	}
	if bytes.Contains(mock.uploadedData, []byte(token)) {
		t.Error("GH_TOKEN reached the installed novad bundle")
	}
	if launchCall == nil {
		t.Fatal("expected novad launch exec call")
	}
	if strings.Contains(launchCall.Command, token) {
		t.Errorf("GH_TOKEN must not appear in Command (Docker logs Cmd in exec events): %s", launchCall.Command)
	}
	if launchCall.Env["GH_TOKEN"] != token {
		t.Errorf("launch Env[GH_TOKEN] = %q, want %q", launchCall.Env["GH_TOKEN"], token)
	}
	if launchCall.Env["GIT_CONFIG_COUNT"] != "4" || launchCall.Env["GIT_CONFIG_KEY_1"] != "credential.https://github.com.helper" || launchCall.Env["GIT_CONFIG_VALUE_2"] != "git@github.com:" {
		t.Errorf("launch Env missing GitHub GIT_CONFIG_*: %+v", launchCall.Env)
	}
	written := slices.ContainsFunc(mock.execCalls, func(call protocol.SandboxExecParams) bool {
		return !call.Detached && call.Env["NOVA_REMOTE_TOKEN"] == "remote_tok"
	})
	if _, ok := launchCall.Env["NOVA_REMOTE_TOKEN"]; ok || !written {
		t.Errorf("the remote token goes to the command that writes it (%v), and not to the launch (%v)", written, ok)
	}
}

// Exit 0 alone isn't enough: Docker's Exec also says that when it can't tell.
func TestBootstrapStopsWhenTheTokenIsNotWritten(t *testing.T) {
	for name, res := range map[string]protocol.SandboxExecResult{
		"failed":      {ExitCode: 1, Stderr: "disk full"},
		"unconfirmed": {Stderr: "disk full"},
	} {
		t.Run(name, func(t *testing.T) { bootstrapWithoutToken(t, res) })
	}
}

func bootstrapWithoutToken(t *testing.T, res protocol.SandboxExecResult) {
	health := newReadyHealthServer(t)
	mock := &mockBootstrapAdapter{endpoint: EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: health.URL, WSURL: httpToWSURL(health.URL)}}
	inst := protocol.SandboxInstance{ID: "bx_token", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	_, err := BootstrapNovad(context.Background(), &failingTokenAdapter{mock, res}, nil, inst, writeFakeNovad(t), "remote_tok", DefaultNovadPort)
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("err = %v", err)
	}
	for _, call := range mock.execCalls {
		if call.Detached {
			t.Error("novad was launched without its token")
		}
	}
}

// The old novad answers until it is stopped, and must not pass for the new one.
func TestBootstrapWaitsForANovadWithTheNewToken(t *testing.T) {
	origInterval := BootstrapPollInterval
	BootstrapPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { BootstrapPollInterval = origInterval })
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
			_, _ = w.Write([]byte(`{"ready":true}`))
		case r.Header.Get("Authorization") != "Bearer remote_tok" || asked.Add(1) == 1:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case asked.Load() == 2: // a page of the proxy
			_, _ = w.Write([]byte("<html>starting</html>"))
		default:
			givesTicket(w, r)
		}
	}))
	defer srv.Close()
	mock := &mockBootstrapAdapter{endpoint: EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: srv.URL, WSURL: httpToWSURL(srv.URL)}}
	inst := protocol.SandboxInstance{ID: "bx_old_novad", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	if _, err := BootstrapNovad(context.Background(), mock, nil, inst, writeFakeNovad(t), "remote_tok", DefaultNovadPort); err != nil {
		t.Fatal(err)
	}
	if n := asked.Load(); n != 3 {
		t.Errorf("the bootstrap ended after %d answers to the new token, want 3", n)
	}
}

type failingTokenAdapter struct {
	*mockBootstrapAdapter
	res protocol.SandboxExecResult
}

func (a *failingTokenAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if params.Env[lifecycle.EnvRemoteToken] != "" {
		return a.res, nil
	}
	return a.mockBootstrapAdapter.Exec(ctx, creds, id, params)
}

type failingLaunchAdapter struct {
	*mockBootstrapAdapter
}

func (a *failingLaunchAdapter) Exec(ctx context.Context, creds map[string]string, id string, params protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if strings.Contains(params.Command, `nohup "$NOVAD_BIN"`) {
		return protocol.SandboxExecResult{}, fmt.Errorf("exec %q with %q: connection reset", params.Command, params.Env)
	}
	return a.mockBootstrapAdapter.Exec(ctx, creds, id, params)
}

func TestBootstrapNovadWithEnvScrubsTokenFromErrors(t *testing.T) {
	const token = "gho_must_not_leak"
	var mu sync.Mutex
	var details []string
	ctx := WithProgress(context.Background(), func(_, _, detail, _ string) {
		mu.Lock()
		details = append(details, detail)
		mu.Unlock()
	})
	adapter := &failingLaunchAdapter{mockBootstrapAdapter: &mockBootstrapAdapter{}}
	inst := protocol.SandboxInstance{ID: "bx_git_env_fail", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	_, err := BootstrapNovadWithEnv(ctx, adapter, nil, inst, writeFakeNovad(t), "remote_tok", DefaultNovadPort, sandboxGitLaunchEnv(token))
	if err == nil {
		t.Fatal("expected launch failure")
	}
	if strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Errorf("error must redact GH_TOKEN: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, d := range details {
		if strings.Contains(d, token) {
			t.Errorf("progress detail leaks GH_TOKEN: %s", d)
		}
	}
}

// Files with secrets are the user's alone, but what novad's programs make has
// the usual rights.
func TestLaunchCommandLeavesAUsualUmask(t *testing.T) {
	origInterval, origTimeout := BootstrapPollInterval, BootstrapHealthTimeout
	BootstrapPollInterval, BootstrapHealthTimeout = 10*time.Millisecond, 80*time.Millisecond
	t.Cleanup(func() { BootstrapPollInterval, BootstrapHealthTimeout = origInterval, origTimeout })
	mock := &mockBootstrapAdapter{endpoint: EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: "http://127.0.0.1:1", WSURL: "ws://127.0.0.1:1"}}
	bin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	inst := protocol.SandboxInstance{ID: "bx_umask", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	_, _ = BootstrapNovad(context.Background(), mock, nil, inst, bin, "tok", DefaultNovadPort)
	command, writeToken := "", protocol.SandboxExecParams{}
	for _, call := range mock.execCalls {
		if strings.Contains(call.Command, "nohup") {
			command = call.Command
		} else if call.Env[lifecycle.EnvRemoteToken] != "" {
			writeToken = call
		}
	}
	if command == "" || writeToken.Command == "" || writeToken.Detached {
		t.Fatalf("no launch command, or none before it that writes the token, in %+v", mock.execCalls)
	}
	dir := t.TempDir()
	novad := filepath.Join(dir, ".local", "bin", "novad") // every path in it is below $HOME
	if err := os.MkdirAll(filepath.Dir(novad), 0o755); err != nil {
		t.Fatal(err)
	}
	testscript.Write(t, novad, "#!/bin/sh\numask > "+dir+"/mask\n")
	if strings.Contains(command, "kill") || strings.Contains(command, "/root") {
		t.Fatalf("not safe to run here: %s", command)
	}
	run := func(command string, env ...string) (string, error) {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Env = append([]string{"HOME=" + dir}, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(writeToken.Command); err == nil || !strings.Contains(out, lifecycle.EnvRemoteToken) {
		t.Errorf("without a token: %v, %q", err, out)
	}
	if log, _ := os.ReadFile(filepath.Join(dir, ".glitched-nova", "novad.log")); !strings.Contains(string(log), lifecycle.EnvRemoteToken) {
		t.Errorf("novad.log does not say what is missing: %q", log)
	}
	// What older attempts left goes, but not one that may still go on, or the lock.
	starts := filepath.Join(dir, ".glitched-nova", "novad-starts")
	if err := os.MkdirAll(starts, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, age := range map[string]time.Duration{"old": time.Hour, "old.result": time.Hour, "now": time.Minute, lifecycle.LockFileName: time.Hour} {
		at := time.Now().Add(-age)
		if err := errors.Join(os.WriteFile(filepath.Join(starts, name), nil, 0o600), os.Chtimes(filepath.Join(starts, name), at, at)); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := run(writeToken.Command, lifecycle.EnvRemoteToken+"="+writeToken.Env[lifecycle.EnvRemoteToken]); err != nil || strings.TrimSpace(out) != tokenStaged {
		t.Fatalf("%v: %s", err, out)
	}
	for name, stays := range map[string]bool{"old": false, "old.result": false, "now": true, lifecycle.LockFileName: true} {
		if _, err := os.Stat(filepath.Join(starts, name)); (err == nil) != stays {
			t.Errorf("%s: %v", name, err)
		}
		_ = os.Remove(filepath.Join(starts, name))
	}
	if _, err := os.Stat(filepath.Join(dir, ".glitched-nova", "remote-token")); err == nil {
		t.Error("the token's file changed before the launch")
	}
	staged, _ := filepath.Glob(filepath.Join(dir, ".glitched-nova", "novad-starts", "*"))
	if len(staged) != 1 || !strings.Contains(command, " --take-over $HOME"+strings.TrimPrefix(staged[0], dir)+" ") {
		t.Fatalf("novad doesn't get the token's file %v: %s", staged, command)
	}
	if out, err := run(command); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var mask []byte
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && len(mask) == 0; time.Sleep(10 * time.Millisecond) {
		mask, _ = os.ReadFile(filepath.Join(dir, "mask"))
	}
	if got := strings.TrimSpace(string(mask)); got != "0022" {
		t.Errorf("novad runs with the mask %q", got)
	}
	// novad itself makes it the active one: see TestTakeOver in cmd/novad.
	if info, err := os.Stat(staged[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the token's file: %v, %v", info, err)
	}
	if got, _ := os.ReadFile(staged[0]); string(got) != "tok" {
		t.Errorf("the token's file holds %q", got)
	}
}

func TestDockerContainerThatCannotStartIsDeleted(t *testing.T) {
	for _, broken := range []string{"start", "json"} {
		deleted := make(chan string, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/containers/create"):
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"Id":"c1"}`))
			case strings.HasSuffix(r.URL.Path, "/"+broken):
				http.Error(w, `{"message":"port is already allocated"}`, http.StatusInternalServerError)
			case r.Method == http.MethodDelete:
				deleted <- r.URL.Path
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		a := &DockerAdapter{SocketPath: srv.URL, HTTPClient: srv.Client(), HostHomeDir: t.TempDir()}
		if _, err := a.Create(t.Context(), nil, protocol.SandboxCreateParams{Name: "x"}); err == nil {
			t.Errorf("%s fails and Create doesn't", broken)
		}
		select {
		case path := <-deleted:
			if !strings.HasSuffix(path, "/containers/c1") {
				t.Errorf("deleted %s", path)
			}
		default:
			t.Errorf("%s fails and the container stays", broken)
		}
		srv.Close()
	}
}

// An install would replace a novad that runs, which may be of this version.
func TestBootstrapStopsWithoutAClearAnswerAboutTheInstalledVersion(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, answer := range map[string]unclearProbeAdapter{
		"error":     {err: errors.New("connection reset")},
		"timed out": {res: protocol.SandboxExecResult{TimedOut: true}},
		"signal":    {res: protocol.SandboxExecResult{ExitCode: 137}},
	} {
		mock := &mockBootstrapAdapter{}
		answer.mockBootstrapAdapter = mock
		inst := protocol.SandboxInstance{ID: "bx_unclear", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
		if _, err := BootstrapNovad(t.Context(), &answer, nil, inst, bin, "tok", DefaultNovadPort); err == nil {
			t.Errorf("%s: no error", name)
		}
		if len(mock.execCalls) != 0 || mock.uploadCount != 0 {
			t.Errorf("%s: went on with %d uploads and %+v", name, mock.uploadCount, mock.execCalls)
		}
	}
}

// The old novad takes the token too, also if it is about to be stopped for one
// of another version.
func TestBootstrapAsksForHealthOnlyOnceTheNewNovadHasDecided(t *testing.T) {
	mock := &mockBootstrapAdapter{}
	var early atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		last := mock.execCalls[len(mock.execCalls)-1]
		if last.Detached || !strings.Contains(last.Command, "f="+remoteNovadData+"/novad-starts/") {
			early.Store(true)
		}
		_, _ = w.Write([]byte(`{"ok":true,"ticket":"t"}`))
	}))
	defer srv.Close()
	mock.endpoint = EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: srv.URL}
	bin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	inst := protocol.SandboxInstance{ID: "bx_early", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	if _, err := BootstrapNovad(t.Context(), mock, nil, inst, bin, "tok", DefaultNovadPort); err != nil {
		t.Fatal(err)
	}
	if early.Load() {
		t.Errorf("asked before the decision: %+v", mock.execCalls)
	}
}

type refusedLaunchAdapter struct {
	*mockBootstrapAdapter
	res protocol.SandboxExecResult
	err error
}

func (a refusedLaunchAdapter) Exec(ctx context.Context, creds map[string]string, id string, p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	res, err := a.mockBootstrapAdapter.Exec(ctx, creds, id, p)
	if p.Detached {
		return a.res, a.err
	}
	return res, err
}

// No novad runs then that would remove its token.
func TestBootstrapRemovesTheTokenOfARefusedLaunch(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, a := range []refusedLaunchAdapter{{err: errors.New("no process left")}, {res: protocol.SandboxExecResult{ExitCode: 1}}, {res: protocol.SandboxExecResult{TimedOut: true}}} {
		a.mockBootstrapAdapter = &mockBootstrapAdapter{}
		inst := protocol.SandboxInstance{ID: "bx_refused", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
		if _, err := BootstrapNovad(t.Context(), a, nil, inst, bin, "tok", DefaultNovadPort); err == nil || !strings.Contains(err.Error(), "start novad") {
			t.Errorf("error %v", err)
		}
		staged, calls := "", a.execCalls
		for _, call := range calls {
			if _, after, ok := strings.Cut(call.Command, " --take-over "); ok {
				staged, _, _ = strings.Cut(after, " ")
			}
		}
		if last := calls[len(calls)-1]; staged == "" || last.Command != "rm -f "+staged {
			t.Errorf("%q stays, the last command was %q", staged, last.Command)
		}
	}
}

// The old novad answers well in each case, and must not count for the new one.
func TestBootstrapReportsWhyNoNovadStarted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"ticket":"t"}`))
	}))
	defer srv.Close()
	bin := filepath.Join(t.TempDir(), "novad-linux-amd64")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	inst := protocol.SandboxInstance{ID: "bx_result", ProviderID: protocol.SandboxProviderBoat, Arch: "amd64"}
	for result, want := range map[string]string{
		"kept\n":                      "",
		"replaced\n":                  "",
		"failed: it did not stop":     "it did not stop",
		"\n":                          "no result; novad.log tail: flag provided",
		"cat: no such file or folder": "no such file",
	} {
		mock := &mockBootstrapAdapter{startResult: result, endpoint: EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: srv.URL}}
		_, err := BootstrapNovad(t.Context(), &mockLogTailBootstrapAdapter{mock, "flag provided"}, nil, inst, bin, "tok", DefaultNovadPort)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v", result, err)
		}
	}
	for _, exit := range []int{1, 124} {
		mock := &mockBootstrapAdapter{startExit: exit, endpoint: EndpointInfo{Transport: EndpointHTTPSProxy, HTTPURL: srv.URL}}
		if _, err := BootstrapNovad(t.Context(), mock, nil, inst, bin, "tok", DefaultNovadPort); err == nil {
			t.Errorf("a result that was read with exit %d counts", exit)
		}
	}
}

// Without an HTTP address, a command in the sandbox checks novad. Another start
// can have replaced it, and its token, in the meantime. The token stays out of
// arguments and output, and off the port, which another program could have.
func TestHealthInsideTheSandboxComparesTheToken(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip(err)
	}
	origInterval, origTimeout := BootstrapPollInterval, BootstrapHealthTimeout
	BootstrapPollInterval, BootstrapHealthTimeout = 10*time.Millisecond, time.Second
	t.Cleanup(func() { BootstrapPollInterval, BootstrapHealthTimeout = origInterval, origTimeout })
	var ready atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/healthz" || r.Header.Get("Authorization") != "" {
			t.Errorf("asked %s %s with %v", r.Method, r.URL, r.Header)
		}
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: ready.Load()})
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	home := t.TempDir()
	testscript.Write(t, filepath.Join(home, "curl"), "#!/bin/sh\necho \"$@\" >>"+home+"/args\nexec "+curl+" \"$@\"\n")
	if err := os.MkdirAll(filepath.Join(home, ".glitched-nova"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		active string // the token in the file, or "" without one
		ready  bool
		fails  string
	}{
		{"hub-token", true, ""},
		{"hub-token", false, "in-sandbox /healthz exit=0"},
		{"another-token", true, "novad has another token"},
		{"", true, "novad has another token"},
	} {
		ready.Store(tc.ready)
		file := filepath.Join(home, ".glitched-nova", "remote-token")
		_ = os.Remove(file)
		if tc.active != "" {
			if err := lifecycle.WriteRemoteToken(file, tc.active); err != nil {
				t.Fatal(err)
			}
		}
		shell := &localShellAdapter{home: home}
		err := waitForNovadHealth(t.Context(), shell, nil, "bx", EndpointInfo{Transport: EndpointSSHTunnel}, port, "hub-token")
		if (err == nil) != (tc.fails == "") || err != nil && !strings.Contains(err.Error(), tc.fails) {
			t.Errorf("%+v: %v", tc, err)
		}
		args, _ := os.ReadFile(filepath.Join(home, "args"))
		if all := fmt.Sprint(err, shell.commands, shell.printed, string(args)); strings.Contains(all, "hub-token") || strings.Contains(all, "another-token") {
			t.Errorf("%+v: a login is in %s", tc, all)
		}
	}
}

type localShellAdapter struct {
	Adapter
	home, commands string
	printed        []string
}

func (a *localShellAdapter) Exec(ctx context.Context, _ map[string]string, _ string, p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	a.commands += p.Command + "\n"
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", p.Command)
	cmd.Env = []string{"HOME=" + a.home, "PATH=" + a.home + ":/usr/bin:/bin"}
	for k, v := range p.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	a.printed = append(a.printed, string(out))
	if ctx.Err() != nil {
		return protocol.SandboxExecResult{}, ctx.Err()
	}
	if err != nil {
		return protocol.SandboxExecResult{ExitCode: 1, Stderr: string(out)}, nil
	}
	return protocol.SandboxExecResult{Stdout: string(out)}, nil
}

type unclearProbeAdapter struct {
	*mockBootstrapAdapter
	res protocol.SandboxExecResult
	err error
}

func (a *unclearProbeAdapter) Exec(ctx context.Context, creds map[string]string, id string, p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
	if strings.Contains(p.Command, ".novad-version") {
		return a.res, a.err
	}
	return a.mockBootstrapAdapter.Exec(ctx, creds, id, p)
}
