package sandbox

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"glitched-nova/internal/protocol"
)

var ibSnapshotID = regexp.MustCompile(`^(sn|im)_[a-zA-Z0-9_-]+$`)
var ibSnapshotName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func (a *InstaBoxAdapter) Fork(ctx context.Context, creds map[string]string, id, name string) (protocol.SandboxInstance, error) {
	if !instaBoxID.MatchString(id) {
		return protocol.SandboxInstance{}, errors.New("invalid InstaBox machine ID")
	}
	name = strings.Trim(instaBoxNameSeparator.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(name) > 63 {
		return protocol.SandboxInstance{}, errors.New("InstaBox fork name exceeds 63 characters")
	}
	labels := mergeLabels(nil)
	body := map[string]any{"metadata": labels}
	if name != "" {
		body["name"] = name
	}
	inst, err := a.createMachine(ctx, creds, "/machines/"+id+"/fork", uuid.NewString(), body)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	if inst.ID == id {
		return protocol.SandboxInstance{}, errors.New("InstaBox returned source machine as fork")
	}
	inst.Name, inst.Labels = name, labels
	return inst, nil
}

type ibSnapshot struct {
	ID, Name, SourceMachineID, Status string
	RootSizeBytes, DataSizeBytes      int64
	CreatedAt                         time.Time
}

func (s ibSnapshot) snapshot() (protocol.SandboxSnapshot, error) {
	if !ibSnapshotID.MatchString(s.ID) || s.Name == "" || (s.Status != "ready" && s.Status != "pending" && s.Status != "failed") {
		return protocol.SandboxSnapshot{}, errors.New("invalid InstaBox snapshot response")
	}
	return protocol.SandboxSnapshot{ID: s.ID, Name: s.Name, ProviderID: protocol.SandboxProviderInstaBox, SandboxID: s.SourceMachineID, CreatedAt: s.CreatedAt, Status: s.Status, SizeBytes: s.RootSizeBytes + s.DataSizeBytes}, nil
}

func (a *InstaBoxAdapter) CreateSnapshot(ctx context.Context, creds map[string]string, id, name string) (protocol.SandboxSnapshot, error) {
	if !instaBoxID.MatchString(id) || !ibSnapshotName.MatchString(name) || ibSnapshotID.MatchString(name) {
		return protocol.SandboxSnapshot{}, errors.New("invalid InstaBox machine ID or snapshot name")
	}
	var snap ibSnapshot
	if err := a.request(ctx, creds, http.MethodPost, "/machines/"+id+"/snapshots", map[string]string{"Idempotency-Key": uuid.NewString()}, map[string]string{"name": name}, &snap); err != nil {
		return protocol.SandboxSnapshot{}, err
	}
	if snap.SourceMachineID != id || snap.Status == "failed" {
		return protocol.SandboxSnapshot{}, errors.New("InstaBox snapshot failed or has the wrong source")
	}
	return snap.snapshot()
}

func (a *InstaBoxAdapter) ListSnapshots(ctx context.Context, creds map[string]string) ([]protocol.SandboxSnapshot, error) {
	var res struct{ Snapshots []ibSnapshot }
	if err := a.request(ctx, creds, http.MethodGet, "/snapshots", nil, nil, &res); err != nil {
		return nil, err
	}
	if res.Snapshots == nil {
		return nil, errors.New("invalid InstaBox snapshot list")
	}
	out := make([]protocol.SandboxSnapshot, 0, len(res.Snapshots))
	for _, raw := range res.Snapshots {
		snap, err := raw.snapshot()
		if err != nil {
			return nil, err
		}
		out = append(out, snap)
	}
	return out, nil
}

func (a *InstaBoxAdapter) DeleteSnapshot(ctx context.Context, creds map[string]string, id string) error {
	if !ibSnapshotID.MatchString(id) {
		return errors.New("use an InstaBox snapshot ID to delete a snapshot")
	}
	return a.request(ctx, creds, http.MethodDelete, "/snapshots/"+id, map[string]string{"Idempotency-Key": uuid.NewString(), "X-Confirm-Delete": id}, nil, nil)
}
