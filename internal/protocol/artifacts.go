package protocol

import "time"

const (
	MethodArtifactList     = "artifact.list"
	MethodArtifactGet      = "artifact.get"
	MethodArtifactScan     = "artifact.scan"
	MethodArtifactSave     = "artifact.save"
	MethodArtifactDelete   = "artifact.delete"
	MethodArtifactAttachPR = "artifact.attachPR"

	MaxPRScreenshots     = 6
	MaxScreenshotBytes   = 5 << 20
	MaxRecordingBytes    = 50 << 20
	MaxArtifactFileBytes = 10 << 20
)

type ArtifactKind string

const (
	ArtifactScreenshot ArtifactKind = "screenshot"
	ArtifactRecording  ArtifactKind = "recording"
	ArtifactFile       ArtifactKind = "file"
)

type ArtifactStatus string

const (
	ArtifactReady     ArtifactStatus = "ready"
	ArtifactUploading ArtifactStatus = "uploading"
	ArtifactUploaded  ArtifactStatus = "uploaded"
	ArtifactFailed    ArtifactStatus = "failed"
)

// ThreadArtifact is a persistent snapshot. APIURL requires daemon authentication.
// Only PublicURL may be included in an external pull request.
type ThreadArtifact struct {
	ID              string         `json:"id"`
	ThreadID        string         `json:"threadId"`
	ProjectID       string         `json:"projectId,omitempty"`
	Kind            ArtifactKind   `json:"kind"`
	FileName        string         `json:"fileName"`
	ContentType     string         `json:"contentType"`
	SizeBytes       int64          `json:"sizeBytes"`
	DurationSeconds float64        `json:"durationSeconds,omitempty"`
	SHA256          string         `json:"sha256"`
	SourcePath      string         `json:"sourcePath,omitempty"`
	PRNumber        int            `json:"prNumber,omitempty"`
	PRURL           string         `json:"prUrl,omitempty"`
	PublicURL       string         `json:"publicUrl,omitempty"`
	APIURL          string         `json:"apiUrl"`
	Status          ArtifactStatus `json:"status"`
	Error           string         `json:"error,omitempty"`
	CreatedAt       time.Time      `json:"createdAt"`
	UpdatedAt       time.Time      `json:"updatedAt"`
}

// A PR can have artifacts from multiple threads in the same project.
type ArtifactListParams struct {
	ThreadID  string       `json:"threadId,omitempty"`
	ProjectID string       `json:"projectId,omitempty"`
	PRNumber  int          `json:"prNumber,omitempty"`
	PRURL     string       `json:"prUrl,omitempty"`
	Kind      ArtifactKind `json:"kind,omitempty"`
}

type ArtifactListResult struct {
	Artifacts []ThreadArtifact `json:"artifacts"`
	Skipped   []string         `json:"skipped,omitempty"`
}

type ArtifactGetParams = IDParams
type ArtifactDeleteParams = IDParams

type ArtifactGetResult struct {
	Artifact ThreadArtifact `json:"artifact"`
}

type ArtifactScanParams struct {
	ThreadID string `json:"threadId"`
}

type ArtifactSaveParams struct {
	ThreadID        string       `json:"threadId"`
	Path            string       `json:"path,omitempty"`
	FileName        string       `json:"fileName,omitempty"`
	ContentBase64   string       `json:"contentBase64,omitempty"`
	Kind            ArtifactKind `json:"kind,omitempty"`
	DurationSeconds float64      `json:"durationSeconds,omitempty"`
	PublicURL       string       `json:"publicUrl,omitempty"`
}

type ArtifactAttachPRParams struct {
	ThreadID    string   `json:"threadId"`
	PRNumber    int      `json:"prNumber"`
	PRURL       string   `json:"prUrl,omitempty"`
	ArtifactIDs []string `json:"artifactIds,omitempty"`
	UpdateBody  bool     `json:"updateBody,omitempty"`
}
