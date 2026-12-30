package sandbox

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestInstaBoxSnapshotLifecycleAndFork(t *testing.T) {
	const src = "/v1/machines/" + ibTestID
	const snap = `{"id":"sn_abc","name":"base","status":"ready","sourceMachineId":"` + ibTestID + `","rootSizeBytes":12,"dataSizeBytes":34}`
	var deleted bool
	a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Header.Get("Idempotency-Key") == "" {
			t.Error("missing idempotency key")
		}
		var body map[string]any
		if r.Method == "POST" {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "POST " + src + "/snapshots":
			if body["name"] != "base" {
				t.Error(body)
			}
			w.WriteHeader(202)
			fmt.Fprint(w, strings.Replace(snap, "ready", "pending", 1))
		case "GET /v1/snapshots":
			fmt.Fprint(w, `{"snapshots":[`+snap+`]}`)
		case "POST /v1/machines":
			if body["snapshotId"] != "sn_abc" || body["templateId"] != nil {
				t.Error(body)
			}
			fmt.Fprint(w, `{"machineId":"m_zzzzzzzzzzzzzzzzzzzzzzzzzz"}`)
		case "POST " + src + "/fork":
			if body["name"] != "fork" || body["metadata"].(map[string]any)[LabelManaged] != "true" {
				t.Error(body)
			}
			fmt.Fprint(w, `{"machineId":"m_yyyyyyyyyyyyyyyyyyyyyyyyyy"}`)
		case "DELETE /v1/snapshots/sn_abc":
			deleted = r.Header.Get("X-Confirm-Delete") == "sn_abc"
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(400)
		}
	})
	ctx := t.Context()
	s, err := a.CreateSnapshot(ctx, c, ibTestID, "base")
	if err != nil || s.Status != "pending" {
		t.Fatal(s, err)
	}
	list, err := a.ListSnapshots(ctx, c)
	if err != nil || len(list) != 1 || list[0].SizeBytes != 46 || list[0].Status != "ready" {
		t.Fatal(list, err)
	}
	restored, err := a.Create(ctx, c, protocol.SandboxCreateParams{SnapshotID: list[0].ID})
	if err != nil || restored.SnapshotID != s.ID || restored.ID == ibTestID {
		t.Fatal(restored, err)
	}
	fork, err := a.Fork(ctx, c, ibTestID, "Fork")
	if err != nil || fork.ID == ibTestID || fork.State != StateStarting {
		t.Fatal(fork, err)
	}
	if err := a.DeleteSnapshot(ctx, c, s.ID); err != nil || !deleted {
		t.Fatal("missing deletion confirmation", err)
	}
	if a.DeleteSnapshot(ctx, c, "../foo") == nil {
		t.Fatal("unsafe snapshot ID")
	}
}

func TestInstaBoxViewerAndSSH(t *testing.T) {
	for _, surface := range []string{"watch", "desktop", "browser", "unsafe"} {
		t.Run(surface, func(t *testing.T) {
			const path = "/v1/machines/" + ibTestID
			expiry := time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
			a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				switch r.URL.Path {
				case path + "/desktop":
					if body["action"] != "start" {
						t.Error(body)
					}
					fmt.Fprint(w, `{"installed":true,"running":true}`)
				case path + "/exec":
					if surface != "browser" || !strings.Contains(fmt.Sprint(body["cmd"]), "chromium") {
						t.Error(body)
					}
					fmt.Fprint(w, `{"exitCode":0}`)
				case path + "/desktop/stream":
					if body["viewOnly"] != (surface == "watch" || surface == "unsafe") || body["ttlSeconds"] != float64(60) {
						t.Error(body)
					}
					host := "dashboard.instabox.sh"
					if surface == "unsafe" {
						host += ".invalid"
					}
					fmt.Fprintf(w, `{"url":"https://%s/desktop/%s#token=test","expiresAt":"%s"}`, host, ibTestID, expiry)
				case path + "/ssh-tokens":
					if body["ttlSeconds"] != float64(300) {
						t.Error(body)
					}
					fmt.Fprintf(w, `{"machineId":"%s","token":"ibssh_abcdefghijklmnopqrstuvwxyz","host":"ssh.instabox.sh","port":2222,"command":"untrusted","expiresAt":"%s"}`, ibTestID, expiry)
				default:
					t.Error(r.URL)
					w.WriteHeader(404)
				}
			})
			if surface == "unsafe" {
				if link, err := a.StreamURL(t.Context(), c, ibTestID, "watch"); err == nil || link != "" {
					t.Fatal("accepted external link")
				}
				return
			}
			if link, err := a.StreamURL(t.Context(), c, ibTestID, surface); err != nil || link == "" {
				t.Fatal(err)
			}
			cmd, err := a.SSHCommand(t.Context(), c, ibTestID)
			if err != nil || cmd != "ssh -p 2222 ibssh_abcdefghijklmnopqrstuvwxyz@ssh.instabox.sh" {
				t.Fatal("invalid command", err)
			}
		})
	}
}
