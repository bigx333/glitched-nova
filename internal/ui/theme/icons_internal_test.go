package theme

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Off a Mac, an icon without a drawing here shows as a plain placeholder.
func TestIconsHaveADrawing(t *testing.T) {
	initFallbacks()
	name := regexp.MustCompile(`(?:\bIcon\w*\(|\b[Ii]con\w*:\s*|\b[Ii]con\w*\s*(?::?=|,.*=)\s*)"([a-z0-9.]+)"`)
	seen := 0
	for _, dir := range []string{"..", "../../../cmd/nova"} {
		err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			for _, m := range name.FindAllStringSubmatch(string(src), -1) {
				seen++
				if fallbackMap[m[1]] == nil {
					t.Errorf("%s: %q has no drawing", path, m[1])
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen < 100 {
		t.Fatalf("only %d icons found", seen)
	}
}
