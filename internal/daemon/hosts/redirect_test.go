package hosts

import (
	"net/http"
	"testing"
)

func TestStayAtServer(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{"http://box/a", "http://box/b", true},
		{"http://box/a", "https://BOX/a", true},
		{"https://box/a", "http://box/a", false},
		{"http://box/a", "http://box:81/a", false},
		{"https://box/a", "https://files.box/a", false},
	} {
		from, _ := http.NewRequest(http.MethodGet, tc.from, nil)
		to, _ := http.NewRequest(http.MethodGet, tc.to, nil)
		if err := stayAtServer(to, []*http.Request{from}); (err == nil) != tc.ok {
			t.Errorf("from %s to %s: %v", tc.from, tc.to, err)
		}
	}
}
