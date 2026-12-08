package accountpool

import (
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestSecretStoreAccountRoundTripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	s := NewSecretStore(dir, func() int64 { return 1 })
	id := "11111111-2222-4333-8444-555555555555"
	in := AccountSecret{Kind: protocol.PoolAccountKindOAuth, AccessToken: "a", RefreshToken: "r", ExpiresAt: i64(9)}
	if err := s.WriteAccount(id, in); err != nil {
		t.Fatal(err)
	}
	out, err := s.ReadAccount(id)
	if err != nil || out.AccessToken != "a" || *out.ExpiresAt != 9 {
		t.Fatalf("read = %+v, %v", out, err)
	}
	dirInfo, _ := os.Stat(s.Dir())
	fileInfo, _ := os.Stat(filepath.Join(s.Dir(), "account-"+id+".json"))
	if dirInfo.Mode().Perm() != 0o700 || fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("perms dir=%v file=%v", dirInfo.Mode().Perm(), fileInfo.Mode().Perm())
	}
	if err := s.WriteAccount("../escape", in); err == nil {
		t.Fatal("unsafe account id must be rejected")
	}
	if err := s.DeleteAccount(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadAccount(id); err == nil {
		t.Fatal("deleted secret still readable")
	}
	if err := s.DeleteAccount(id); err != nil {
		t.Fatal("deleting twice must be fine")
	}
}

func TestSecretStoreHubTokenRotationGraceAndPrune(t *testing.T) {
	dir := t.TempDir()
	now := int64(1000)
	clock := func() int64 { return now }
	s := NewSecretStore(dir, clock)
	tok, err := s.ForHost("host-a")
	if err != nil || !hubTokenPattern.MatchString(tok) {
		t.Fatalf("token = %q, %v", tok, err)
	}
	if again, _ := s.ForHost("host-a"); again != tok {
		t.Fatal("ForHost must be stable")
	}
	if host, _ := s.Authenticate(tok); host != "host-a" {
		t.Fatalf("authenticate = %q", host)
	}
	if host, _ := s.Authenticate(tok + "x"); host != "" {
		t.Fatal("wrong token must not authenticate")
	}
	rotated, err := s.Rotate("host-a")
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := s.ForHost("host-a")
	if fresh == tok || rotated.MintedAt != now {
		t.Fatal("rotation must mint a new token")
	}
	now += hubTokenGraceMS - 1
	if host, _ := s.Authenticate(tok); host != "host-a" {
		t.Fatal("old token must work inside the grace window")
	}
	now += 1
	if host, _ := s.Authenticate(tok); host != "" {
		t.Fatal("old token must expire after the grace window")
	}

	// A fresh store reads tokens back from disk.
	reloaded := NewSecretStore(dir, clock)
	if host, _ := reloaded.Authenticate(fresh); host != "host-a" {
		t.Fatal("token must persist")
	}
	if _, err := reloaded.ForHost("weird/host id"); err != nil {
		t.Fatal(err)
	}
	list, _ := reloaded.List()
	if len(list) != 2 || list[0].HostID != "host-a" || list[0].LastUsedAt == nil {
		t.Fatalf("list = %+v", list)
	}
	if err := reloaded.Prune([]string{"host-a"}); err != nil {
		t.Fatal(err)
	}
	if list, _ = reloaded.List(); len(list) != 1 {
		t.Fatalf("after prune = %+v", list)
	}
	entries, _ := os.ReadDir(reloaded.Dir())
	if len(entries) != 1 {
		t.Fatalf("files after prune = %d", len(entries))
	}
}
