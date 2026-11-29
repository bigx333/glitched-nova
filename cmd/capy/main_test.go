package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestShellPlaceholderView(t *testing.T) {
	a := &shellApp{version: appVersion}
	tt := ui.NewTester(a.view, 1280, 800)
	if !tt.HasText("Capy Local") {
		t.Fatalf("expected placeholder title in rendered UI; got texts=%q", tt.Texts())
	}
}
