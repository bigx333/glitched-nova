package pages

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A setting that is renamed takes its phone note or its reason to be left
// out along: otherwise it comes to the phone without anyone deciding so.
func TestPhoneSettingsKeysExist(t *testing.T) {
	files, err := filepath.Glob("settings*.go")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range files {
		if f == "settings_phone.go" || strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
	}
	for _, key := range slices.Concat(slices.Collect(maps.Keys(PhoneOmits)), slices.Collect(maps.Keys(phoneNotes))) {
		if !strings.Contains(src.String(), `"`+key+`"`) {
			t.Errorf("no setting has the key %q", key)
		}
	}
}
