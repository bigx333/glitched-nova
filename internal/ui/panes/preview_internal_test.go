package panes

import "testing"

func TestPreviewPortOpensOnlyServers(t *testing.T) {
	m := NewManager()
	defer m.Close()
	for url, want := range map[string]string{
		"file:///etc/hosts":         "http://127.0.0.1:3000",
		"novavisual://v/x":          "http://127.0.0.1:3000",
		"":                          "http://127.0.0.1:3000",
		" https://dev.example.com ": "https://dev.example.com",
	} {
		ps := m.previewStateFor("k" + url)
		ps.selectPort(nil, 3000, url)
		if got := ps.activeURL.Peek(); got != want {
			t.Errorf("a port at %q opens %q, want %q", url, got, want)
		}
	}
}
