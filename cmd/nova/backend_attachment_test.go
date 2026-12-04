package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

func TestReadAttachmentBodyRejectsOverflow(t *testing.T) {
	data, err := readAttachmentBody(strings.NewReader("12345"), 5)
	if err != nil || !bytes.Equal(data, []byte("12345")) {
		t.Fatalf("at limit: data=%q err=%v", data, err)
	}
	if data, err := readAttachmentBody(strings.NewReader("123456"), 5); !errors.Is(err, protocol.ErrAttachmentTooLarge) {
		t.Fatalf("over limit must fail with ErrAttachmentTooLarge, got %q, %v", data, err)
	}
}

func TestClassifyAttachmentDownloadErr(t *testing.T) {
	for _, tc := range []struct {
		code      int
		permanent error
	}{
		{404, protocol.ErrAttachmentUnavailable},
		{410, protocol.ErrAttachmentUnavailable},
		{401, nil},
		{403, nil},
		{413, protocol.ErrAttachmentTooLarge},
		{408, nil},
		{429, nil},
		{502, nil},
	} {
		err := classifyAttachmentDownloadErr(fmt.Errorf("wrapped: %w", &client.HubHTTPError{Op: "download attachment a", StatusCode: tc.code}))
		for _, sentinel := range []error{protocol.ErrAttachmentUnavailable, protocol.ErrAttachmentTooLarge} {
			if want := sentinel == tc.permanent; errors.Is(err, sentinel) != want {
				t.Errorf("HTTP %d: errors.Is(%v) = %v, want %v", tc.code, sentinel, !want, want)
			}
		}
	}
	plain := errors.New("connection reset")
	if got := classifyAttachmentDownloadErr(plain); got != plain {
		t.Fatalf("non-HTTP error changed: %v", got)
	}
}
