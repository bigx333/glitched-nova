package protocol

import (
	"reflect"
	"testing"
	"time"
)

func TestVisualConstantsAndKinds(t *testing.T) {
	if TableVisualArtifacts != "visual_artifacts" {
		t.Fatalf("TableVisualArtifacts = %q, want visual_artifacts", TableVisualArtifacts)
	}
	if MethodVisualPublish != "visual.publish" ||
		MethodVisualGet != "visual.get" ||
		MethodVisualList != "visual.list" ||
		MethodVisualUpdateState != "visual.updateState" {
		t.Fatalf("unexpected visual RPC method names")
	}
	if RequiredScope(MethodVisualPublish) != ScopeAgent {
		t.Fatalf("RequiredScope(%s) = %q, want %q", MethodVisualPublish, RequiredScope(MethodVisualPublish), ScopeAgent)
	}
	for _, m := range []string{MethodVisualGet, MethodVisualList, MethodVisualUpdateState} {
		if got := RequiredScope(m); got != ScopeFull {
			t.Fatalf("RequiredScope(%s) = %q, want %q", m, got, ScopeFull)
		}
	}

	for _, k := range []VisualKind{VisualKindHTML, VisualKindWidget, VisualKindImage} {
		if !k.Valid() {
			t.Errorf("VisualKind(%q).Valid() = false, want true", k)
		}
	}
	for _, k := range []VisualKind{"", "svg", "video"} {
		if k.Valid() {
			t.Errorf("VisualKind(%q).Valid() = true, want false", k)
		}
	}
}

func TestVisualProtocolJSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 8, 15, 30, 0, 0, time.UTC)

	artifact := VisualArtifact{
		ID:          "vis_01",
		ThreadID:    "thr_01",
		RunID:       "run_01",
		TurnItemID:  "ti_01",
		Kind:        VisualKindHTML,
		Version:     2,
		Title:       "Latency Breakdown",
		Description: "Interactive latency report",
		Width:       728,
		Height:      420,
		ContentType: "text/html; charset=utf-8",
		Bytes:       4096,
		SHA256:      "deadbeef",
		UIStateJSON: `{"env":"prod"}`,
		APIURL:      "/api/visuals/vis_01",
		FileURL:     "novavisual://v/vis_01/index.html",
		CreatedAt:   now,
		UpdatedAt:   now.Add(time.Minute),
	}

	if got := roundTrip(t, artifact); !reflect.DeepEqual(got, artifact) {
		t.Fatalf("VisualArtifact round-trip mismatch:\ngot:  %+v\nwant: %+v", got, artifact)
	}

	pubParams := VisualPublishParams{
		ID:            "vis_01",
		ThreadID:      "thr_01",
		RunID:         "run_01",
		TurnItemID:    "ti_01",
		Kind:          VisualKindWidget,
		Title:         "SLO Dashboard",
		Description:   "Frameless native dashboard",
		Width:         680,
		Height:        360,
		ContentType:   "application/json",
		ContentBase64: "e30=",
		UIStateJSON:   `{"env":"prod"}`,
	}
	rawParams, err := MarshalParams(pubParams)
	if err != nil {
		t.Fatalf("MarshalParams: %v", err)
	}
	req := roundTrip(t, Request{ID: 7, Method: MethodVisualPublish, Params: rawParams})
	var decodedPub VisualPublishParams
	if err := UnmarshalParams(req.Params, &decodedPub); err != nil {
		t.Fatalf("UnmarshalParams: %v", err)
	}
	if !reflect.DeepEqual(decodedPub, pubParams) {
		t.Fatalf("VisualPublishParams mismatch:\ngot:  %+v\nwant: %+v", decodedPub, pubParams)
	}

	pubRes := VisualPublishResult{Artifact: artifact}
	if got := roundTrip(t, pubRes); !reflect.DeepEqual(got, pubRes) {
		t.Fatalf("VisualPublishResult mismatch: %+v", got)
	}

	getParams := VisualGetParams{ID: "vis_01", IncludeContent: true}
	if got := roundTrip(t, getParams); !reflect.DeepEqual(got, getParams) {
		t.Fatalf("VisualGetParams mismatch: %+v", got)
	}

	getRes := VisualGetResult{Artifact: artifact, ContentBase64: "PGh0bWw+PC9odG1sPg=="}
	if got := roundTrip(t, getRes); !reflect.DeepEqual(got, getRes) {
		t.Fatalf("VisualGetResult mismatch: %+v", got)
	}

	listParams := VisualListParams{ThreadID: "thr_01"}
	if got := roundTrip(t, listParams); !reflect.DeepEqual(got, listParams) {
		t.Fatalf("VisualListParams mismatch: %+v", got)
	}

	listRes := VisualListResult{Visuals: []VisualArtifact{artifact}}
	if got := roundTrip(t, listRes); !reflect.DeepEqual(got, listRes) {
		t.Fatalf("VisualListResult mismatch: %+v", got)
	}

	updParams := VisualUpdateStateParams{ID: "vis_01", UIStateJSON: `{"env":"staging"}`}
	if got := roundTrip(t, updParams); !reflect.DeepEqual(got, updParams) {
		t.Fatalf("VisualUpdateStateParams mismatch: %+v", got)
	}

	updRes := VisualUpdateStateResult{OK: true, UpdatedAt: now}
	if got := roundTrip(t, updRes); !reflect.DeepEqual(got, updRes) {
		t.Fatalf("VisualUpdateStateResult mismatch: %+v", got)
	}
}
