// Package protocol defines the shared NDJSON RPC wire envelope, domain models,
// realtime event contracts, and typed RPC methods exchanged between the Nova
// local daemon (novad), the native MyGo desktop UI, CLI commands, and injected
// MCP servers.
package protocol

import (
	"encoding/json"
	"errors"
	"strings"
)

// ProtocolVersion is the wire protocol version negotiated between clients and novad.
const ProtocolVersion = 1

// Scope identifies the authorization authority of an IPC bearer token or session.
type Scope string

const (
	// ScopeFull grants full desktop UI and CLI access to all daemon RPC methods.
	ScopeFull Scope = "full"
	// ScopeAgent grants restricted access for injected agent MCP servers,
	// pinned to an allowlisted subset of methods and the calling thread.
	ScopeAgent Scope = "agent"
)

// ErrorCode classifies structured RPC errors returned by the daemon.
type ErrorCode string

const (
	ErrCodeInvalidRequest ErrorCode = "invalid_request"
	ErrCodeUnauthorized   ErrorCode = "unauthorized"
	ErrCodeForbidden      ErrorCode = "forbidden"
	ErrCodeNotFound       ErrorCode = "not_found"
	ErrCodeConflict       ErrorCode = "conflict"
	ErrCodeAlreadyExists  ErrorCode = "already_exists"
	ErrCodePrecondition   ErrorCode = "precondition_failed"
	ErrCodeRateLimited    ErrorCode = "rate_limited"
	ErrCodeCanceled       ErrorCode = "canceled"
	ErrCodeTimeout        ErrorCode = "timeout"
	ErrCodeUnavailable    ErrorCode = "unavailable"
	ErrCodeInternal       ErrorCode = "internal"
	ErrCodeUnsupported    ErrorCode = "unsupported"
	ErrCodeProviderError  ErrorCode = "provider_error"
	ErrCodeGitError       ErrorCode = "git_error"
	ErrCodeFSError        ErrorCode = "fs_error"
	// ErrCodeOutcomeUnknown means a machine may have acted before the hub
	// lost the reply. Read the result before considering another write.
	ErrCodeOutcomeUnknown ErrorCode = "outcome_unknown"
	// ErrCodeEventsMissed ends a subscription that left out events: subscribe
	// again and reload.
	ErrCodeEventsMissed ErrorCode = "events_missed"
)

// RPCError is the structured error payload inside an error Response.
type RPCError struct {
	Code      ErrorCode       `json:"code"`
	Message   string          `json:"message"`
	Retryable bool            `json:"retryable,omitempty"`
	Details   json.RawMessage `json:"details,omitempty"`
}

// Error implements the error interface.
func (e *RPCError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message == "" {
		return string(e.Code)
	}
	return e.Message // Users read it. Programs go by Code.
}

// UnknownMethod reports the answer of a hub, or of a machine behind it, that
// is too old for an RPC method.
func UnknownMethod(err error) bool {
	var rpcErr *RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == ErrCodeNotFound && strings.Contains(rpcErr.Message, "unknown RPC method")
}

// NewRPCError constructs a structured RPCError.
func NewRPCError(code ErrorCode, message string, retryable bool) *RPCError {
	return &RPCError{
		Code:      code,
		Message:   message,
		Retryable: retryable,
	}
}

// Request is a client-to-server NDJSON RPC invocation frame.
//
// Wire form:
//
//	{"id": 1, "method": "thread.list", "params": {...}}
//
// For streaming methods (e.g. subscribe.*, terminal.attach), the server emits
// zero or more StreamItem frames with the same ID, ending with Done=true or Err.
type Request struct {
	ID        uint64          `json:"id"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	CommandID string          `json:"commandId,omitempty"`
	Cancel    bool            `json:"cancel,omitempty"`
	Ack       int             `json:"ack,omitempty"`
	// Via holds the host IDs of the hubs that the request passed. Hubs can be
	// connected in circles.
	Via []string `json:"via,omitempty"`
}

// SearchesHosts says whether a hub that gets a request of method asks its hosts
// in turn, and those theirs.
func SearchesHosts(method string) bool {
	switch method {
	case MethodThreadGet, MethodProjectGet, MethodRequestGet, MethodArtifactGet, MethodDriveVolumeList:
		return true
	}
	return false
}

// Cancel is a typed helper representing a stream cancellation frame:
//
//	{"id": 42, "cancel": true}
type Cancel struct {
	ID     uint64 `json:"id"`
	Cancel bool   `json:"cancel"`
}

// NewCancel creates a cancellation frame for an active request or stream ID.
func NewCancel(id uint64) Cancel {
	return Cancel{ID: id, Cancel: true}
}

// Ack is a typed helper representing a credit-window acknowledgement frame for
// high-volume server streams (PTY output, thread event streams):
//
//	{"id": 42, "ack": 8}
type Ack struct {
	ID  uint64 `json:"id"`
	Ack int    `json:"ack"`
}

// NewAck creates a stream credit acknowledgement frame.
func NewAck(id uint64, credits int) Ack {
	return Ack{ID: id, Ack: credits}
}

// Response is a server-to-client NDJSON frame carrying either a unary result
// (OK), a streaming element (Item), stream completion (Done), or an error (Err).
//
// Wire forms:
//   - Unary success: {"id": 1, "ok": {...}}
//   - Stream item:   {"id": 1, "item": {...}}
//   - Stream end:    {"id": 1, "done": true}
//   - Error:         {"id": 1, "err": {"code": "...", "message": "..."}}
type Response struct {
	ID   uint64          `json:"id"`
	OK   json.RawMessage `json:"ok,omitempty"`
	Item json.RawMessage `json:"item,omitempty"`
	Done bool            `json:"done,omitempty"`
	Err  *RPCError       `json:"err,omitempty"`
}

// StreamItem is a typed helper representing a single streaming item frame:
//
//	{"id": 42, "item": {...}}
type StreamItem struct {
	ID   uint64          `json:"id"`
	Item json.RawMessage `json:"item"`
}

// NewOKResponse marshals v into a unary success Response.
func NewOKResponse(id uint64, v any) (Response, error) {
	if v == nil {
		return Response{ID: id, OK: json.RawMessage("null")}, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return Response{}, err
	}
	return Response{ID: id, OK: raw}, nil
}

// NewStreamItem marshals v into a streaming Response frame.
func NewStreamItem(id uint64, v any) (Response, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return Response{}, err
	}
	return Response{ID: id, Item: raw}, nil
}

// NewStreamDone returns the terminal completion frame for a stream.
func NewStreamDone(id uint64) Response {
	return Response{ID: id, Done: true}
}

// NewErrorResponse returns an error Response frame.
func NewErrorResponse(id uint64, err *RPCError) Response {
	return Response{ID: id, Err: err}
}

// MarshalParams marshals params into json.RawMessage for Request.Params.
func MarshalParams(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

// UnmarshalParams decodes Request.Params into dst. If Params is empty or null,
// dst is left untouched and nil is returned.
func UnmarshalParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, dst)
}
