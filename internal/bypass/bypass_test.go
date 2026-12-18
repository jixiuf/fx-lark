package bypass

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bypasses.toml")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.GrantsFor("oc_x", "ou_a"); len(got) != 0 {
		t.Fatalf("empty store grants = %v", got)
	}
	grant := Grant{ChatID: "oc_x", Type: TypeTools, OpenID: "ou_a", Reason: "需要读取文件", ApprovedBy: "ou_admin"}
	if err := s.AddGroupGrant(grant); err != nil {
		t.Fatal(err)
	}
	if err := s.AddGroupGrant(Grant{ChatID: "oc_x", Type: TypeSkills}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddGroupGrant(Grant{ChatID: "oc_y", Type: TypeAll, OpenID: "ou_b"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddGroupGrant(Grant{ChatID: "oc_x", Type: "bogus"}); err == nil {
		t.Fatal("unknown type should be rejected")
	}

	// Reload from disk and verify matching.
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.GrantsFor("oc_x", "ou_a"); len(got) != 2 {
		t.Fatalf("grants for oc_x/ou_a = %v", got)
	}
	if got := reloaded.GrantsFor("oc_x", "ou_other"); len(got) != 1 || got[0].Type != TypeSkills {
		t.Fatalf("everyone-grants for oc_x = %v", got)
	}
	if got := reloaded.GrantsFor("oc_y", "ou_other"); len(got) != 0 {
		t.Fatalf("person-bound grant must not cover others: %v", got)
	}
	if got := reloaded.GrantsFor("oc_y", "ou_b"); len(got) != 1 || got[0].Type != TypeAll {
		t.Fatalf("grants for oc_y/ou_b = %v", got)
	}
}

func TestStoreRefusesWriteOnCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bypasses.toml")
	if err := os.WriteFile(path, []byte("not [valid toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.LoadErr() == nil {
		t.Fatal("expected load error for corrupt file")
	}
	if err := s.AddGroupGrant(Grant{ChatID: "oc_x", Type: TypeTools}); err == nil {
		t.Fatal("writes must be refused on corrupt file")
	}
}

func TestGrantDescribe(t *testing.T) {
	g := Grant{ChatID: "oc_x", Type: TypeTools}
	if !strings.Contains(g.Describe(), "所有人") || !strings.Contains(g.Describe(), "tools") {
		t.Fatalf("describe = %q", g.Describe())
	}
	g.OpenID = "ou_a"
	if !strings.Contains(g.Describe(), "ou_a") {
		t.Fatalf("describe = %q", g.Describe())
	}
}
