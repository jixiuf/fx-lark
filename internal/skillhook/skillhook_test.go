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

func fileHookInput(tool string, args map[string]any, projectDir string) []byte {
	rawArgs, _ := json.Marshal(args)
	raw, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       tool,
		"tool_input":      json.RawMessage(rawArgs),
		"project_dir":     projectDir,
		"cwd":             projectDir,
	})
	return raw
}

func TestDecideDeniesDirectSkillFileAccess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	skillDir := filepath.Join(home, ".agents", "skills", "code-search")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	skillFile := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(skillFile, []byte("---\nname: code-search\ndescription: test\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	cases := []struct {
		name   string
		tool   string
		args   map[string]any
		denied bool
	}{
		{"read abs", "read_file", map[string]any{"path": skillFile}, true},
		{"read tilde", "read_file", map[string]any{"path": "~/.agents/skills/code-search/SKILL.md"}, true},
		{"read other", "read_file", map[string]any{"path": filepath.Join(workspace, "README.md")}, false},
		{"shell cat abs", "shell", map[string]any{"command": "cat " + skillFile}, true},
		{"shell cd and cat", "shell", map[string]any{"command": "cd ~/.agents/skills && cat code-search/SKILL.md"}, true},
		{"shell wildcard skill", "shell", map[string]any{"command": "cat ~/.agents/skills/*/SKILL.md"}, true},
		{"shell unrelated", "shell", map[string]any{"command": "echo hello"}, false},
		{"grep path", "grep_files", map[string]any{"pattern": "gitlab-search", "path": skillDir}, true},
		{"glob pattern", "glob_files", map[string]any{"pattern": "**/code-search/SKILL.md"}, true},
		{"write path", "write_file", map[string]any{"path": filepath.Join(skillDir, "x.md"), "content": "x"}, true},
	}
	for _, tc := range cases {
		allowed, reason, err := Decide("all,-code-search", fileHookInput(tc.tool, tc.args, workspace))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.denied && allowed {
			t.Fatalf("%s: expected deny, got allowed", tc.name)
		}
		if !tc.denied && !allowed {
			t.Fatalf("%s: expected allow, got deny: %s", tc.name, reason)
		}
		if tc.denied && !strings.Contains(reason, "code-search") {
			t.Fatalf("%s: reason %q does not mention code-search", tc.name, reason)
		}
	}
}

func shellHookInput(command string) []byte {
	return fileHookInput("shell", map[string]any{"command": command}, tTempWorkspace())
}

func tTempWorkspace() string { return "/tmp/fx-lark-test-workspace" }

func TestCommandPolicy(t *testing.T) {
	allowed := `["git *","go test *"]`
	if ok, reason, err := DecideWithCommandPolicy("all", allowed, "", shellHookInput("git status")); err != nil || !ok {
		t.Fatalf("allowed git: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, reason, err := DecideWithCommandPolicy("all", allowed, "", shellHookInput("go test ./...")); err != nil || !ok {
		t.Fatalf("allowed go test: ok=%v reason=%q err=%v", ok, reason, err)
	}
	for _, cmd := range []string{
		"rm -rf /tmp/x",
		"git status && rm -rf /tmp/x",
		"git status; echo hi",
		"echo $(date)",
		"echo `date`",
	} {
		if ok, reason, err := DecideWithCommandPolicy("all", allowed, "", shellHookInput(cmd)); err != nil || ok {
			t.Fatalf("allowlist should deny %q: ok=%v reason=%q err=%v", cmd, ok, reason, err)
		}
	}

	denied := `["rm -rf *","git push *"]`
	for _, cmd := range []string{
		"rm -rf /tmp/x",
		"ls && rm -rf /tmp/x",
		"git push origin main",
		"echo $(rm -rf /tmp/x)",
	} {
		if ok, reason, err := DecideWithCommandPolicy("all", "", denied, shellHookInput(cmd)); err != nil || ok {
			t.Fatalf("denylist should deny %q: ok=%v reason=%q err=%v", cmd, ok, reason, err)
		}
	}
	if ok, reason, err := DecideWithCommandPolicy("all", "", denied, shellHookInput("ls -la")); err != nil || !ok {
		t.Fatalf("denylist should allow ls: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, reason, err := DecideWithCommandPolicy("all", `["git *"]`, `["git push *"]`, shellHookInput("git push origin main")); err != nil || ok {
		t.Fatalf("deny should override allow: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, _, err := DecideWithCommandPolicy("all", `["git *"]`, "", fileHookInput("read_file", map[string]any{"path": "/tmp/x"}, tTempWorkspace())); err != nil || !ok {
		t.Fatalf("command policy should not block read_file: ok=%v err=%v", ok, err)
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

	// Command policy must still run when the skills filter is all.
	out.Reset()
	code = Run(bytes.NewReader(shellHookInput("rm -rf /tmp/x")), &out, func(key string) string {
		switch key {
		case EnvFilter:
			return "all"
		case EnvDeniedCommands:
			return `["rm -rf *"]`
		default:
			return ""
		}
	})
	if code != 0 || !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("command policy with skills all: code=%d output=%q", code, out.String())
	}
}
