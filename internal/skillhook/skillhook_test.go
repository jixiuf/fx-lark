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

func TestSkillToolAcceptsOpenForm(t *testing.T) {
	// fx projects a skill open to tool_name="skill" while keeping the
	// caller's toolbox arguments, so the target arrives under "open".
	cases := [][]byte{
		makeHookInput("faceapi", ""),
		makeHookInput("", "skill:39bea855a7ae776e:2/faceapi"),
		fileHookInput("skill", map[string]any{"open": "faceapi"}, t.TempDir()),
		fileHookInput("skill", map[string]any{"open": "skill:39bea855a7ae776e:2/faceapi"}, t.TempDir()),
	}
	for i, input := range cases {
		if allowed, reason, err := Decide("faceapi", input); err != nil || !allowed {
			t.Fatalf("case %d should be allowed: allowed=%v reason=%q err=%v", i, allowed, reason, err)
		}
	}
	if allowed, reason, err := Decide("faceapi", makeHookInput("cms", "")); err != nil || allowed || !strings.Contains(reason, "cms") {
		t.Fatalf("other skill should be denied: allowed=%v reason=%q err=%v", allowed, reason, err)
	}
	if allowed, _, err := Decide("faceapi", fileHookInput("skill", map[string]any{"open": "cms"}, t.TempDir())); err != nil || allowed {
		t.Fatalf("open-form other skill should be denied: allowed=%v err=%v", allowed, err)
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

func TestMetaToolsPassToolPolicy(t *testing.T) {
	env := PolicyEnv{AllowedTools: `["skill","toolbox"]`, DeniedTools: `["shell"]`}
	workspace := t.TempDir()
	// The bridge's own meta tools stay reachable even under a strict tool
	// policy: ask_user asks questions, request_bypass is the admin approval
	// channel for the restrictions themselves.
	for _, tool := range []string{"mcp_feishu_ask_user", "mcp_feishu_request_bypass"} {
		if ok, reason, err := DecideWithPolicy("all", env, fileHookInput(tool, map[string]any{}, workspace)); err != nil || !ok {
			t.Fatalf("%s should pass tool policy: ok=%v reason=%q err=%v", tool, ok, reason, err)
		}
	}
	if ok, _, err := DecideWithPolicy("faceapi", env, fileHookInput("mcp_feishu_request_bypass", map[string]any{}, workspace)); err != nil || !ok {
		t.Fatalf("request_bypass should pass skills filter too: ok=%v err=%v", ok, err)
	}
}

func TestToolPolicy(t *testing.T) {
	env := PolicyEnv{
		AllowedTools: `["read_file","grep_files","toolbox"]`,
		DeniedTools:  `["shell"]`,
	}
	workspace := t.TempDir()
	if ok, reason, err := DecideWithPolicy("all", env, fileHookInput("read_file", map[string]any{"path": filepath.Join(workspace, "a.txt")}, workspace)); err != nil || !ok {
		t.Fatalf("allowed read_file: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, reason, err := DecideWithPolicy("all", env, fileHookInput("web_fetch", map[string]any{"url": "https://example.com"}, workspace)); err != nil || ok || !strings.Contains(reason, "allowedTools") {
		t.Fatalf("denied web_fetch: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, reason, err := DecideWithPolicy("all", PolicyEnv{AllowedTools: `["shell"]`, DeniedTools: `["bash"]`}, shellHookInput("ls")); err != nil || ok || !strings.Contains(reason, "deniedTools") {
		t.Fatalf("denied shell alias: ok=%v reason=%q err=%v", ok, reason, err)
	}

	toolboxRun := func(run string, args map[string]any) []byte {
		return fileHookInput("toolbox", map[string]any{"run": run, "arguments": args}, workspace)
	}
	if ok, reason, err := DecideWithPolicy("all", env, toolboxRun("read_file", map[string]any{"path": filepath.Join(workspace, "a.txt")})); err != nil || !ok {
		t.Fatalf("allowed toolbox run: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, reason, err := DecideWithPolicy("all", env, toolboxRun("shell", map[string]any{"command": "ls"})); err != nil || ok || !strings.Contains(reason, "工具策略") {
		t.Fatalf("denied toolbox run shell: ok=%v reason=%q err=%v", ok, reason, err)
	}
	pathEnv := PolicyEnv{AllowedTools: `["toolbox","read_file"]`, AllowedPaths: `[` + `"` + filepath.Join(workspace, "allowed") + `"` + `]`}
	if ok, reason, err := DecideWithPolicy("all", pathEnv, toolboxRun("read_file", map[string]any{"path": filepath.Join(workspace, "other.txt")})); err != nil || ok || !strings.Contains(reason, "路径策略") {
		t.Fatalf("denied toolbox nested path: ok=%v reason=%q err=%v", ok, reason, err)
	}
	commandEnv := PolicyEnv{AllowedTools: `["toolbox","shell"]`, AllowedCommands: `["git *"]`}
	if ok, reason, err := DecideWithPolicy("all", commandEnv, toolboxRun("shell", map[string]any{"command": "rm -rf /tmp/x"})); err != nil || ok || !strings.Contains(reason, "允许列表") {
		t.Fatalf("denied toolbox nested command: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, reason, err := DecideWithPolicy("faceapi", PolicyEnv{AllowedTools: `["toolbox","skill"]`}, toolboxRun("skill", map[string]any{"name": "cms"})); err != nil || ok || !strings.Contains(reason, "cms") {
		t.Fatalf("denied toolbox nested skill: ok=%v reason=%q err=%v", ok, reason, err)
	}
	// A nested toolbox run must not bypass the tool policy.
	deep := toolboxRun("toolbox", map[string]any{
		"run":       "toolbox",
		"arguments": map[string]any{"run": "shell", "arguments": map[string]any{"command": "ls"}},
	})
	if ok, reason, err := DecideWithPolicy("all", env, deep); err != nil || ok || !strings.Contains(reason, "工具策略") {
		t.Fatalf("denied nested toolbox run shell: ok=%v reason=%q err=%v", ok, reason, err)
	}
	// The meta-tool exemption is exact: a name that merely contains
	// "ask_user" gets no free pass from the tool policy.
	if ok, reason, err := DecideWithPolicy("all", env, fileHookInput("my_ask_user_helper", map[string]any{}, workspace)); err != nil || ok || !strings.Contains(reason, "allowedTools") {
		t.Fatalf("lookalike meta tool should be denied: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, _, err := DecideWithPolicy("all", env, fileHookInput("ask_user", map[string]any{}, workspace)); err != nil || !ok {
		t.Fatalf("exact ask_user should pass: ok=%v err=%v", ok, err)
	}
	if ok, _, err := DecideWithPolicy("all", env, fileHookInput("request_bypass", map[string]any{}, workspace)); err != nil || !ok {
		t.Fatalf("request_bypass should pass: ok=%v err=%v", ok, err)
	}
}

func TestNestedToolboxOpenSkillFilter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	skillDir := filepath.Join(home, ".agents", "skills", "code-search")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: code-search\ndescription: test\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nested := fileHookInput("toolbox", map[string]any{
		"run":       "toolbox",
		"arguments": map[string]any{"open": "code-search"},
	}, t.TempDir())
	if ok, reason, err := Decide("faceapi", nested); err != nil || ok || !strings.Contains(reason, "code-search") {
		t.Fatalf("denied nested toolbox open skill: ok=%v reason=%q err=%v", ok, reason, err)
	}
}

func TestShellBarePathAndOptionValues(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := PolicyEnv{
		AllowedPaths: `["` + workspace + `"]`,
		DeniedPaths:  `["` + filepath.Join(workspace, "secrets") + `"]`,
	}
	cases := []struct {
		command string
		want    bool
	}{
		{"git status", true},
		{"echo hi", true},
		{"cat secrets/token", false},
		{"cd secrets && cat token", false},
		{"ls secrets", false},
		{"curl --output=/etc/x http://example.com", false},
		{"curl -o/etc/x http://example.com", false},
		{"curl -o /etc/x http://example.com", false},
		{"cp a.txt /etc/x", false},
	}
	for _, tc := range cases {
		ok, reason, err := DecideWithPolicy("all", env, fileHookInput("shell", map[string]any{"command": tc.command}, workspace))
		if err != nil {
			t.Fatalf("%s: %v", tc.command, err)
		}
		if ok != tc.want {
			t.Fatalf("%q: ok=%v want=%v reason=%q", tc.command, ok, tc.want, reason)
		}
	}
}

func TestGlobPatternDotDotEscape(t *testing.T) {
	workspace := t.TempDir()
	env := PolicyEnv{AllowedPaths: `["` + workspace + `"]`}
	if ok, _, err := DecideWithPolicy("all", env, fileHookInput("glob_files", map[string]any{"pattern": "**/*.md", "path": workspace}, workspace)); err != nil || !ok {
		t.Fatalf("normal glob: ok=%v err=%v", ok, err)
	}
	if ok, reason, err := DecideWithPolicy("all", env, fileHookInput("glob_files", map[string]any{"pattern": "../.fx/**", "path": workspace}, workspace)); err != nil || ok || !strings.Contains(reason, "..") {
		t.Fatalf("glob .. escape: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, reason, err := DecideWithPolicy("all", env, fileHookInput("grep_files", map[string]any{"pattern": "x", "include": "a..b.txt", "path": workspace}, workspace)); err != nil || !ok {
		t.Fatalf("grep include with .. inside filename: ok=%v reason=%q err=%v", ok, reason, err)
	}
	if ok, _, err := DecideWithPolicy("all", env, fileHookInput("grep_files", map[string]any{"pattern": "x", "include": "../x.txt", "path": workspace}, workspace)); err != nil || ok {
		t.Fatalf("grep include .. escape should deny: ok=%v err=%v", ok, err)
	}
}

func TestPathPolicy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	workspace := t.TempDir()
	project := filepath.Join(workspace, "project")
	src := filepath.Join(project, "src")
	secret := filepath.Join(workspace, "secret.txt")
	for _, dir := range []string{project, src} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := PolicyEnv{
		AllowedPaths: `["` + project + `"]`,
		DeniedPaths:  `["` + secret + `"]`,
		WritePaths:   `["` + src + `"]`,
	}
	check := func(name, tool string, args map[string]any, want bool) {
		t.Helper()
		ok, reason, err := DecideWithPolicy("all", env, fileHookInput(tool, args, workspace))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if ok != want {
			t.Fatalf("%s: ok=%v want=%v reason=%q", name, ok, want, reason)
		}
	}
	check("read inside allowed", "read_file", map[string]any{"path": filepath.Join(project, "a.txt")}, true)
	check("read outside allowed", "read_file", map[string]any{"path": filepath.Join(workspace, "a.txt")}, false)
	check("read denied", "read_file", map[string]any{"path": secret}, false)
	check("grep default outside allowed", "grep_files", map[string]any{"pattern": "x"}, false)
	check("grep project", "grep_files", map[string]any{"pattern": "x", "path": project}, true)
	check("grep workspace contains denied", "grep_files", map[string]any{"pattern": "x", "path": workspace}, false)
	check("write outside writePaths", "write_file", map[string]any{"path": filepath.Join(project, "a.txt"), "content": "x"}, false)
	check("write inside writePaths", "write_file", map[string]any{"path": filepath.Join(src, "a.txt"), "content": "x"}, true)
	check("edit denied", "edit_file", map[string]any{"path": secret, "old_string": "a", "new_string": "b"}, false)
}

func TestDomainPolicy(t *testing.T) {
	env := PolicyEnv{
		AllowedDomains: `["example.com","*.example.com"]`,
		DeniedDomains:  `["bad.example.com","localhost"]`,
	}
	cases := []struct {
		url  string
		want bool
	}{
		{"https://example.com/doc", true},
		{"https://api.example.com/doc", true},
		{"https://bad.example.com/doc", false},
		{"https://other.com/doc", false},
		{"http://localhost:8080/x", false},
	}
	for _, tc := range cases {
		ok, reason, err := DecideWithPolicy("all", env, fileHookInput("web_fetch", map[string]any{"url": tc.url}, t.TempDir()))
		if err != nil {
			t.Fatalf("%s: %v", tc.url, err)
		}
		if ok != tc.want {
			t.Fatalf("%s: ok=%v want=%v reason=%q", tc.url, ok, tc.want, reason)
		}
	}
}

func TestShellPathPolicy(t *testing.T) {
	workspace := t.TempDir()
	env := PolicyEnv{
		AllowedPaths: `["` + workspace + `"]`,
		DeniedPaths:  `["` + filepath.Join(workspace, "secrets") + `"]`,
	}
	cases := []struct {
		command string
		want    bool
	}{
		{"git status", true},
		{"cat src/a.txt", true},
		{"cat /etc/passwd", false},
		{"cat ../outside.txt", false},
		{"cat secrets/token", false},
		{"cat $HOME/.fx-lark/config.toml", false},
		{"curl file:///etc/passwd", false},
	}
	for _, tc := range cases {
		ok, reason, err := DecideWithPolicy("all", env, fileHookInput("shell", map[string]any{"command": tc.command}, workspace))
		if err != nil {
			t.Fatalf("%s: %v", tc.command, err)
		}
		if ok != tc.want {
			t.Fatalf("%q: ok=%v want=%v reason=%q", tc.command, ok, tc.want, reason)
		}
	}
}

func TestRunReadsPolicyEnv(t *testing.T) {
	var out bytes.Buffer
	code := Run(bytes.NewReader(fileHookInput("grep_files", map[string]any{"pattern": "x"}, "/tmp/outside")), &out, func(key string) string {
		if key == EnvAllowedPaths {
			return `["/tmp/allowed"]`
		}
		return ""
	})
	if code != 0 || !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("code=%d output=%q", code, out.String())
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
	code = Run(bytes.NewReader(makeHookInput("cms", "")), &out, func(key string) string {
		if key == EnvFilter {
			return "all"
		}
		return ""
	})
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
