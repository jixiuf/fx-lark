package skillhook

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeHookInput(name, location string) []byte {
	args, _ := json.Marshal(map[string]any{"name": name, "location": location})
	raw, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "skill",
		"tool_input":      json.RawMessage(args),
	})
	return raw
}

func TestDecideSkillFilter(t *testing.T) {
	if allowed, reason, err := Decide("all", makeHookInput("cms", "")); err != nil || !allowed {
		t.Fatalf("all: allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if allowed, _, err := Decide("dcp,lark-im", makeHookInput("dcp", "")); err != nil || !allowed {
		t.Fatalf("allowed name failed: %v %v", allowed, err)
	}
	if allowed, reason, err := Decide("dcp", makeHookInput("cms", "")); err != nil || allowed || !strings.Contains(reason, "cms") {
		t.Fatalf("denied name: allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if allowed, reason, err := Decide("all,-cms", makeHookInput("cms", "")); err != nil || allowed || !strings.Contains(reason, "cms") {
		t.Fatalf("denylist: allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if allowed, _, err := Decide("dcp", makeHookInput("", "skill:0000000000000001:0/dcp")); err != nil || !allowed {
		t.Fatalf("allowed location failed: %v %v", allowed, err)
	}
	if allowed, reason, err := Decide("dcp", makeHookInput("", "skill:0000000000000001:0/cms")); err != nil || allowed || !strings.Contains(reason, "cms") {
		t.Fatalf("denied location: allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if allowed, reason, err := Decide("dcp", makeHookInput("", "/home/user/.agents/skills/cms")); err != nil || allowed || !strings.Contains(reason, "cms") {
		t.Fatalf("denied path location: allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if allowed, _, err := Decide("none", makeHookInput("", "")); err != nil || allowed {
		t.Fatalf("none should deny unknown skill: allowed=%v err=%v", allowed, err)
	}
	if allowed, _, err := Decide("all", []byte("not json")); err != nil || !allowed {
		t.Fatalf("all should not parse input: allowed=%v err=%v", allowed, err)
	}
}

func toolboxHookInput(open, kind, projectDir string) []byte {
	args := map[string]any{"open": open}
	if kind != "" {
		args["kind"] = kind
	}
	rawArgs, _ := json.Marshal(args)
	raw, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "toolbox",
		"tool_input":      json.RawMessage(rawArgs),
		"project_dir":     projectDir,
	})
	return raw
}

func TestDecideToolboxOpen(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	skillDir := filepath.Join(home, ".agents", "skills", "code-search")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: code-search\ndescription: test\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	if allowed, reason, err := Decide("all,-code-search", toolboxHookInput("code-search", "", workspace)); err != nil || allowed || !strings.Contains(reason, "code-search") {
		t.Fatalf("toolbox open denied skill: allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if allowed, reason, err := Decide("dcp", toolboxHookInput("code-search", "skill", workspace)); err != nil || allowed || !strings.Contains(reason, "code-search") {
		t.Fatalf("toolbox open kind=skill: allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if allowed, _, err := Decide("dcp", toolboxHookInput("chrome-devtools", "", workspace)); err != nil || !allowed {
		t.Fatalf("toolbox open non-skill should pass: allowed=%v err=%v", allowed, err)
	}
	if allowed, _, err := Decide("all,-code-search", toolboxHookInput("code-search", "tool", workspace)); err != nil || !allowed {
		t.Fatalf("toolbox open kind=tool should pass: allowed=%v err=%v", allowed, err)
	}
	searchInput, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "toolbox",
		"tool_input":      map[string]any{"search": "code-search"},
	})
	if allowed, _, err := Decide("all,-code-search", searchInput); err != nil || !allowed {
		t.Fatalf("toolbox search should pass through: allowed=%v err=%v", allowed, err)
	}
}

func TestRunWritesDenyJSON(t *testing.T) {
	var out bytes.Buffer
	code := Run(bytes.NewReader(makeHookInput("cms", "")), &out, func(key string) string {
		if key == EnvFilter {
			return "dcp"
		}
		return ""
	})
	if code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	var parsed struct {
		HookSpecificOutput struct {
			HookEventName      string `json:"hookEventName"`
			PermissionDecision string `json:"permissionDecision"`
			Reason             string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("output = %q: %v", out.String(), err)
	}
	if parsed.HookSpecificOutput.PermissionDecision != "deny" || !strings.Contains(parsed.HookSpecificOutput.Reason, "cms") {
		t.Fatalf("parsed = %+v", parsed)
	}

	out.Reset()
	code = Run(bytes.NewReader(makeHookInput("cms", "")), &out, func(string) string { return "all" })
	if code != 0 || out.Len() != 0 {
		t.Fatalf("all output = %q code=%d", out.String(), code)
	}
}
