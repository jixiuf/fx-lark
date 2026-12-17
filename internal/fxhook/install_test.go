package fxhook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallMergesAndUninstall(t *testing.T) {
	dir := t.TempDir()
	hookPath := filepath.Join(dir, "hooks.json")
	initial := `{
  "hooks": {
    "PreToolUse": [
      {"matcher": "shell", "hooks": [{"type": "command", "id": "other", "command": "./guard.sh"}]}
    ],
    "Stop": [{"hooks": [{"type": "command", "id": "stop", "command": "./stop.sh"}]}]
  }
}`
	if err := os.WriteFile(hookPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	exe := "/usr/local/bin/fx-lark"
	_, settingsPath, err := Install(dir, exe)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(hookPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					ID      string          `json:"id"`
					Command json.RawMessage `json:"command"`
				} `json:"hooks"`
			} `json:"PreToolUse"`
			Stop json.RawMessage `json:"Stop"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Hooks.PreToolUse) != 2 || len(doc.Hooks.Stop) == 0 {
		t.Fatalf("hooks = %s", raw)
	}
	last := doc.Hooks.PreToolUse[1]
	if last.Matcher != "skill|Skill|toolbox|read_file|grep_files|glob_files|shell|write_file|edit_file" || len(last.Hooks) != 1 || last.Hooks[0].ID != HookID {
		t.Fatalf("guard = %+v", last)
	}
	var command []string
	if err := json.Unmarshal(last.Hooks[0].Command, &command); err != nil {
		t.Fatal(err)
	}
	if len(command) != 2 || command[0] != exe || command[1] != "hook-skill-guard" {
		t.Fatalf("command = %+v", command)
	}
	var settings map[string]any
	raw, err = os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	exp, _ := settings["experimental"].(map[string]any)
	if exp["hooks"] != true {
		t.Fatalf("settings = %s", raw)
	}

	// Installing twice replaces the guard, keeping one copy.
	if _, _, err := Install(dir, exe); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(hookPath)
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Hooks.PreToolUse) != 2 {
		t.Fatalf("duplicate install: %s", raw)
	}

	if _, changed, err := Uninstall(dir); err != nil || !changed {
		t.Fatalf("uninstall changed=%v err=%v", changed, err)
	}
	raw, _ = os.ReadFile(hookPath)
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Hooks.PreToolUse) != 1 || doc.Hooks.PreToolUse[0].Matcher != "shell" {
		t.Fatalf("after uninstall: %s", raw)
	}
}
