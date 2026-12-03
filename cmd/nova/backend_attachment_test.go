package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestReadAttachmentBodyRejectsOverflow(t *testing.T) {
	data, err := readAttachmentBody(strings.NewReader("12345"), 5)
	if err != nil || !bytes.Equal(data, []byte("12345")) {
		t.Fatalf("at limit: data=%q err=%v", data, err)
	}
	if data, err := readAttachmentBody(strings.NewReader("123456"), 5); err == nil {
		t.Fatalf("over limit must fail, got %q", data)
	}
}
