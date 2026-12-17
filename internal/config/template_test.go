package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestWriteTemplateContainsAllFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	got, err := WriteTemplate(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != path {
		t.Fatalf("path = %q, want %q", got, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"apps", "workspace", "streaming", "reactEmoji", "questionTimeoutSec",
		"mcp", "skills", "fxBin", "statePath", "debug",
	} {
		if _, ok := parsed[key]; !ok {
			t.Fatalf("template missing top-level field %q:\n%s", key, raw)
		}
	}
	apps := parsed["apps"].(map[string]any)
	defaultApp := apps["default"].(map[string]any)
	for _, key := range []string{
		"appId", "appSecret", "domain", "permissionMode", "groupPolicy",
		"system_prompt", "groups",
	} {
		if _, ok := defaultApp[key]; !ok {
			t.Fatalf("template app missing field %q:\n%s", key, raw)
		}
	}
	if defaultApp["domain"] != "feishu" || defaultApp["permissionMode"] != "auto" || defaultApp["groupPolicy"] != "mention" {
		t.Fatalf("default app values = %#v", defaultApp)
	}
	if strings.TrimSpace(defaultApp["system_prompt"].(string)) != DefaultSystemPrompt {
		t.Fatalf("template system_prompt should contain the editable default prompt")
	}
	if parsed["streaming"] != true || parsed["fxBin"] != "fx" || parsed["mcp"] != "all" || parsed["skills"] != "all" {
		t.Fatalf("default values = %#v", parsed)
	}

	if _, err := WriteTemplate(path, false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected exists error, got %v", err)
	}
	if _, err := WriteTemplate(path, true); err != nil {
		t.Fatalf("force overwrite: %v", err)
	}
}
