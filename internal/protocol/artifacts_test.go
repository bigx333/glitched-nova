package protocol

import "testing"

func TestArtifactRPCScopesAndWireMetadata(t *testing.T) {
	for _, method := range []string{MethodArtifactList, MethodArtifactSave, MethodArtifactAttachPR} {
		if RequiredScope(method) != ScopeAgent {
			t.Errorf("MCP requires access to %s", method)
		}
	}
	for _, method := range []string{MethodArtifactGet, MethodArtifactDelete, MethodArtifactScan} {
		if RequiredScope(method) != ScopeFull {
			t.Errorf("%s should require full access", method)
		}
	}
	a := ThreadArtifact{ID: "art", ThreadID: "thread", ProjectID: "project", Kind: ArtifactRecording, FileName: "check.mov", DurationSeconds: 2.75, SizeBytes: 1024, Status: ArtifactReady, PRNumber: 81, PRURL: "https://github.com/org/repo/pull/81", APIURL: "/api/artifacts/thread/hash"}
	if got := roundTrip(t, a); got != a {
		t.Fatalf("got %+v, want %+v", got, a)
	}
}
