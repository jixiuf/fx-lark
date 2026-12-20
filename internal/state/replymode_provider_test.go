package state

import (
	"path/filepath"
	"testing"
)

func TestReplyModeStoreProviders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replymodes.toml")
	s, err := OpenReplyModes(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, set := s.Provider("oc_1"); set {
		t.Fatal("provider should start unset")
	}
	if _, set := s.AppProvider(); set {
		t.Fatal("app provider should start unset")
	}
	if err := s.SetProvider("oc_1", "zai"); err != nil {
		t.Fatalf("SetProvider: %v", err)
	}
	if err := s.SetAppProvider("google"); err != nil {
		t.Fatalf("SetAppProvider: %v", err)
	}
	// A chat-level reply-mode setting written earlier must survive provider
	// writes: one store, several settings.
	if err := s.SetSessionMode("oc_1", "shared"); err != nil {
		t.Fatalf("SetSessionMode: %v", err)
	}

	reopened, err := OpenReplyModes(path)
	if err != nil {
		t.Fatal(err)
	}
	if provider, set := reopened.Provider("oc_1"); !set || provider != "zai" {
		t.Fatalf("reloaded provider = %q set=%v, want zai set=true", provider, set)
	}
	if provider, set := reopened.AppProvider(); !set || provider != "google" {
		t.Fatalf("reloaded app provider = %q set=%v, want google set=true", provider, set)
	}
	if mode, set := reopened.SessionMode("oc_1"); !set || mode != "shared" {
		t.Fatalf("reloaded session mode = %q set=%v, want shared set=true", mode, set)
	}

	if err := reopened.ClearProvider("oc_1"); err != nil {
		t.Fatalf("ClearProvider: %v", err)
	}
	if err := reopened.ClearAppProvider(); err != nil {
		t.Fatalf("ClearAppProvider: %v", err)
	}
	final, err := OpenReplyModes(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, set := final.Provider("oc_1"); set {
		t.Fatal("provider should be cleared")
	}
	if _, set := final.AppProvider(); set {
		t.Fatal("app provider should be cleared")
	}
}

func TestReplyModeStoreProviderValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replymodes.toml")
	s, err := OpenReplyModes(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetProvider("", "zai"); err == nil {
		t.Fatal("empty chat id should be rejected")
	}
	if err := s.SetProvider("oc_1", ""); err == nil {
		t.Fatal("empty provider should be rejected")
	}
	if err := s.SetAppProvider(""); err == nil {
		t.Fatal("empty app provider should be rejected")
	}
}
