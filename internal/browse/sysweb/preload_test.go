package sysweb

import (
	"strings"
	"testing"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/webtarget"
)

func TestPreloadScriptInstallsWebtargetAndAnnotate(t *testing.T) {
	got := PreloadScript()
	if !strings.HasPrefix(got, webtarget.PreloadScript()) || !strings.HasSuffix(got, annotate.PreloadScript()) {
		t.Fatal("the preload script doesn't install webtarget's script and then annotate's overlay")
	}
}
