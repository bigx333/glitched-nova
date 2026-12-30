package pulls

import "testing"

func TestPullRepoNames(t *testing.T) {
	for _, c := range []struct {
		identity string
		want     bool
	}{{"acme/shop", true}, {"Acme/Shop", true}, {"remote:acme/shop", true}, {"github.com/acme/shop", true}, {"other-acme/shop", false}, {"acme/shop2", false}, {"root:abc", false}, {"", false}} {
		if got := sameRepo("ACME/shop", c.identity); got != c.want {
			t.Errorf("sameRepo(%q) = %v", c.identity, got)
		}
	}
}
