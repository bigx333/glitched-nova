package protocol

import "time"

// Visual RPC method names.
const (
	MethodVisualPublish     = "visual.publish"
	MethodVisualGet         = "visual.get"
	MethodVisualList        = "visual.list"
	MethodVisualUpdateState = "visual.updateState"
)

// VisualKind classifies a published visual artifact.
type VisualKind string

const (
	VisualKindHTML   VisualKind = "html"
	VisualKindWidget VisualKind = "widget"
	VisualKindImage  VisualKind = "image"
)

// Valid reports whether k is a recognized VisualKind.
func (k VisualKind) Valid() bool {
	return k == VisualKindHTML || k == VisualKindWidget || k == VisualKindImage
}

// VisualArtifact represents metadata and serving URLs for a persisted visual.
type VisualArtifact struct {
	ID          string     `json:"id"`
	ThreadID    string     `json:"threadId"`
	RunID       string     `json:"runId,omitempty"`
	TurnItemID  string     `json:"turnItemId,omitempty"`
	Kind        VisualKind `json:"kind"`
	Version     int        `json:"version"`
	Title       string     `json:"title,omitempty"`
	Description string     `json:"description,omitempty"`
	Width       int        `json:"width,omitempty"`
	Height      int        `json:"height,omitempty"`
	ContentType string     `json:"contentType"`
	Bytes       int        `json:"bytes"`
	SHA256      string     `json:"sha256"`
	UIStateJSON string     `json:"uiStateJson,omitempty"`
	APIURL      string     `json:"apiUrl,omitempty"`
	FileURL     string     `json:"fileUrl,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// VisualPublishParams creates or updates a visual artifact in place when ID is set.
type VisualPublishParams struct {
	ID            string     `json:"id,omitempty"`
	ThreadID      string     `json:"threadId"`
	RunID         string     `json:"runId,omitempty"`
	TurnItemID    string     `json:"turnItemId,omitempty"`
	Kind          VisualKind `json:"kind"`
	Title         string     `json:"title,omitempty"`
	Description   string     `json:"description,omitempty"`
	Width         int        `json:"width,omitempty"`
	Height        int        `json:"height,omitempty"`
	ContentType   string     `json:"contentType,omitempty"`
	ContentBase64 string     `json:"contentBase64"`
	UIStateJSON   string     `json:"uiStateJson,omitempty"`
}

// VisualPublishResult returns the persisted visual artifact metadata.
type VisualPublishResult struct {
	Artifact VisualArtifact `json:"artifact"`
}

// VisualGetParams requests metadata and optionally content for one visual artifact.
type VisualGetParams struct {
	ID             string `json:"id"`
	IncludeContent bool   `json:"includeContent,omitempty"`
}

// VisualGetResult returns one visual artifact and its optional base64 payload.
type VisualGetResult struct {
	Artifact      VisualArtifact `json:"artifact"`
	ContentBase64 string         `json:"contentBase64,omitempty"`
}

// VisualListParams lists all visual artifacts attached to a thread.
type VisualListParams struct {
	ThreadID string `json:"threadId"`
}

// VisualListResult returns visual artifacts in thread order.
type VisualListResult struct {
	Visuals []VisualArtifact `json:"visuals"`
}

// VisualUpdateStateParams persists interactive UI state for a visual artifact.
type VisualUpdateStateParams struct {
	ID          string `json:"id"`
	UIStateJSON string `json:"uiStateJson"`
}

// VisualUpdateStateResult acknowledges a UI state update.
type VisualUpdateStateResult struct {
	OK        bool      `json:"ok"`
	UpdatedAt time.Time `json:"updatedAt"`
}
