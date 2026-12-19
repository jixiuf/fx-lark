package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, home, content string) string {
	t.Helper()
	path := filepath.Join(home, ".fx-lark", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"FX_LARK_CONFIG", "FX_LARK_APP_ID", "FX_LARK_APP_SECRET", "FX_LARK_DOMAIN",
		"FX_LARK_WORKSPACE", "FX_LARK_PERMISSION_MODE", "FX_LARK_GROUP_POLICY",
		"FX_LARK_FX_BIN", "FX_LARK_REACT_EMOJI", "FX_LARK_QUESTION_TIMEOUT_SEC",
		"FX_LARK_STATE_PATH", "FX_LARK_DEBUG", "FX_LARK_ADMINS", "FX_LARK_BASE_URL",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadMultiApps(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"

[apps.helper]
appId = "cli_helper"
appSecret = "sec_helper"
domain = "lark"
permissionMode = "ask"
groupPolicy = "open"
`)

	def, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if def.AppName != "default" || def.AppID != "cli_default" || def.AppSecret != "sec_default" || def.Domain != "feishu" || def.PermissionMode != "auto" || def.GroupPolicy != "mention" {
		t.Fatalf("default app = %+v", def)
	}

	helper, err := Load(path, "helper")
	if err != nil {
		t.Fatal(err)
	}
	if helper.AppName != "helper" || helper.AppID != "cli_helper" || helper.AppSecret != "sec_helper" || helper.Domain != "lark" || helper.BaseURL() != "https://open.larksuite.com" {
		t.Fatalf("helper app = %+v", helper)
	}
	if helper.PermissionMode != "ask" || helper.GroupPolicy != "open" {
		t.Fatalf("helper app permissions = %+v", helper)
	}
	defState := def.StatePathFor("default")
	helperState := helper.StatePathFor("helper")
	if !strings.HasSuffix(defState, "/.fx-lark/state.json") || !strings.HasSuffix(helperState, "/.fx-lark/state-helper.json") {
		t.Fatalf("state paths: default=%q helper=%q", defState, helperState)
	}

	byID, err := Load(path, "cli_helper")
	if err != nil {
		t.Fatal(err)
	}
	if byID.AppName != "helper" || byID.AppID != "cli_helper" {
		t.Fatalf("byID app = %+v", byID)
	}

	if _, err := Load(path, "missing"); err == nil || !strings.Contains(err.Error(), "available: default, helper") {
		t.Fatalf("unknown app err = %v", err)
	}
}

func TestLoadNoAppsAndMissingSecret(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps]
`)
	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "no apps configured") {
		t.Fatalf("empty apps err = %v", err)
	}
	path = writeConfig(t, home, `
[apps.other]
appId = "cli_other"
appSecret = "s"
`)
	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), `app "default" not found`) {
		t.Fatalf("missing default err = %v", err)
	}
	path = writeConfig(t, home, `
[apps.default]
appId = "cli_default"
`)
	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "appId/appSecret not configured") {
		t.Fatalf("missing secret err = %v", err)
	}
}

func TestLoadGroupOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
permissionMode = "auto"
groupPolicy = "mention"
allowedCommands = ["git *"]
deniedCommands = ["rm -rf *"]
ignoreMessagePatterns = ["签到*", "已读 *"]

[apps.default.groups.oc_group]
mcp = "feishu"
skills = "lark-im"
permissionMode = "ask"
groupPolicy = "open"
system_prompt = "group prompt"
allowedCommands = ["go test *"]
deniedCommands = ["curl *"]
ignoreMessagePatterns = ["ok"]

[apps.default.groups.oc_inherit]
system_prompt = "inherit capabilities"

[apps.default.groups.oc_clear]
allowedCommands = []
deniedCommands = []
ignoreMessagePatterns = []
`)
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.MCPForChat("oc_group"); got != "feishu" {
		t.Fatalf("group mcp = %q", got)
	}
	if got := cfg.SkillsForChat("oc_group"); got != "lark-im" {
		t.Fatalf("group skills = %q", got)
	}
	if got := cfg.PermissionModeForChat("oc_group"); got != "ask" {
		t.Fatalf("group permissionMode = %q", got)
	}
	if got := cfg.GroupPolicyForChat("oc_group"); got != "open" {
		t.Fatalf("group groupPolicy = %q", got)
	}
	if got := cfg.MCPForChat("oc_inherit"); got != cfg.MCP {
		t.Fatalf("inherited mcp = %q", got)
	}
	if got := cfg.SkillsForChat("oc_inherit"); got != cfg.Skills {
		t.Fatalf("inherited skills = %q", got)
	}
	if got := cfg.PermissionModeForChat("oc_inherit"); got != "auto" {
		t.Fatalf("inherited permissionMode = %q", got)
	}
	if got := cfg.GroupPolicyForChat("oc_inherit"); got != "mention" {
		t.Fatalf("inherited groupPolicy = %q", got)
	}
	if got := cfg.AllowedCommandsForChat("oc_group"); strings.Join(got, ",") != "go test *" {
		t.Fatalf("group allowedCommands = %v", got)
	}
	if got := cfg.DeniedCommandsForChat("oc_group"); strings.Join(got, ",") != "curl *" {
		t.Fatalf("group deniedCommands = %v", got)
	}
	if got := cfg.AllowedCommandsForChat("oc_inherit"); strings.Join(got, ",") != "git *" {
		t.Fatalf("inherited allowedCommands = %v", got)
	}
	if got := cfg.DeniedCommandsForChat("oc_inherit"); strings.Join(got, ",") != "rm -rf *" {
		t.Fatalf("inherited deniedCommands = %v", got)
	}
	if got := cfg.AllowedCommandsForChat("oc_clear"); len(got) != 0 {
		t.Fatalf("cleared allowedCommands = %v", got)
	}
	if got := cfg.DeniedCommandsForChat("oc_clear"); len(got) != 0 {
		t.Fatalf("cleared deniedCommands = %v", got)
	}
	if got := cfg.IgnoreMessagePatternsForChat("oc_group"); strings.Join(got, ",") != "ok" {
		t.Fatalf("group ignoreMessagePatterns = %v", got)
	}
	if got := cfg.IgnoreMessagePatternsForChat("oc_inherit"); strings.Join(got, ",") != "签到*,已读 *" {
		t.Fatalf("inherited ignoreMessagePatterns = %v", got)
	}
	if got := cfg.IgnoreMessagePatternsForChat("oc_clear"); len(got) != 0 {
		t.Fatalf("cleared ignoreMessagePatterns = %v", got)
	}
	if got := cfg.IgnoreMessagePatternsForChat("oc_unknown"); strings.Join(got, ",") != "签到*,已读 *" {
		t.Fatalf("unknown chat ignoreMessagePatterns = %v", got)
	}
	if got := cfg.MCPForChat("oc_unknown"); got != cfg.MCP {
		t.Fatalf("unknown chat mcp = %q", got)
	}
}

func TestLoadPolicyOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
allowedTools = ["read_file"]
deniedTools = ["shell"]
allowedPaths = ["~/proj"]
deniedPaths = ["~/.fx"]
writePaths = ["~/proj/src"]
allowedDomains = ["example.com"]
deniedDomains = ["localhost"]

[apps.default.groups.oc_group]
allowedTools = ["grep_files"]
deniedTools = ["web_fetch"]
allowedPaths = ["~/project"]
deniedPaths = ["~/project/.env"]
writePaths = ["~/project/docs"]
allowedDomains = ["docs.example.com"]
deniedDomains = ["bad.example.com"]

[apps.default.groups.oc_clear]
allowedTools = []
deniedTools = []
allowedPaths = []
deniedPaths = []
writePaths = []
allowedDomains = []
deniedDomains = []
`)
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.AllowedToolsForChat("oc_group"), ","); got != "grep_files" {
		t.Fatalf("group allowedTools = %q", got)
	}
	if got := strings.Join(cfg.DeniedToolsForChat("oc_group"), ","); got != "web_fetch" {
		t.Fatalf("group deniedTools = %q", got)
	}
	if got := strings.Join(cfg.AllowedPathsForChat("oc_group"), ","); got != "~/project" {
		t.Fatalf("group allowedPaths = %q", got)
	}
	if got := strings.Join(cfg.DeniedPathsForChat("oc_group"), ","); got != "~/project/.env" {
		t.Fatalf("group deniedPaths = %q", got)
	}
	if got := strings.Join(cfg.WritePathsForChat("oc_group"), ","); got != "~/project/docs" {
		t.Fatalf("group writePaths = %q", got)
	}
	if got := strings.Join(cfg.AllowedDomainsForChat("oc_group"), ","); got != "docs.example.com" {
		t.Fatalf("group allowedDomains = %q", got)
	}
	if got := strings.Join(cfg.DeniedDomainsForChat("oc_group"), ","); got != "bad.example.com" {
		t.Fatalf("group deniedDomains = %q", got)
	}
	if got := strings.Join(cfg.AllowedToolsForChat("oc_inherit"), ","); got != "read_file" {
		t.Fatalf("inherited allowedTools = %q", got)
	}
	for name, got := range map[string][]string{
		"allowedTools":   cfg.AllowedToolsForChat("oc_clear"),
		"deniedTools":    cfg.DeniedToolsForChat("oc_clear"),
		"allowedPaths":   cfg.AllowedPathsForChat("oc_clear"),
		"deniedPaths":    cfg.DeniedPathsForChat("oc_clear"),
		"writePaths":     cfg.WritePathsForChat("oc_clear"),
		"allowedDomains": cfg.AllowedDomainsForChat("oc_clear"),
		"deniedDomains":  cfg.DeniedDomainsForChat("oc_clear"),
	} {
		if len(got) != 0 {
			t.Fatalf("cleared %s = %v", name, got)
		}
	}
}

func TestLoadAdmins(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
admins = ["ou_app"]

[apps.default.groups.oc_group]
admins = ["ou_group"]

[apps.default.groups.oc_clear]
admins = []

[apps.other]
appId = "cli_other"
appSecret = "sec_other"
`)
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.AdminsForChat("oc_group"); len(got) != 1 || got[0] != "ou_group" {
		t.Fatalf("group admins = %v", got)
	}
	if got := cfg.AdminsForChat("oc_clear"); len(got) != 0 {
		t.Fatalf("cleared admins = %v", got)
	}
	if got := cfg.AdminsForChat("oc_inherit"); len(got) != 1 || got[0] != "ou_app" {
		t.Fatalf("app admins = %v", got)
	}
	if !cfg.IsAdminForChat("oc_group", "ou_group") || cfg.IsAdminForChat("oc_group", "ou_app") {
		t.Fatal("admin check should use the group list only")
	}
	if !cfg.IsAdminForChat("oc_inherit", "ou_app") {
		t.Fatal("app admins should apply outside groups")
	}

	other, err := Load(path, "other")
	if err != nil {
		t.Fatal(err)
	}
	if got := other.AdminsForChat("oc_any"); len(got) != 0 {
		t.Fatalf("app without admins = %v, want empty", got)
	}
}

func TestStatePathIsolation(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, "config.toml")
	content := `
[apps.default]
appId = "cli_default"
appSecret = "sec"

[apps.cli]
appId = "cli_cli"
appSecret = "sec_cli"

[apps.helper]
appId = "cli_helper"
appSecret = "sec_helper"
statePath = "` + filepath.Join(dir, "custom-helper.json") + `"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	defaultState := filepath.Join(dir, ".fx-lark", "state.json")

	cfg, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	// The default app uses the default location.
	cfgState := cfg.StatePathFor("default")
	if cfgState != defaultState {
		t.Fatalf("default statePath = %q, want %q", cfgState, defaultState)
	}
	// Non-default apps get isolated files next to it, unless overridden.
	cliPath := cfg.StatePathFor("cli")
	if cliPath != filepath.Join(dir, ".fx-lark", "state-cli.json") {
		t.Fatalf("cli statePath = %q", cliPath)
	}
	helperPath := cfg.StatePathFor("helper")
	if helperPath != filepath.Join(dir, "custom-helper.json") {
		t.Fatalf("helper statePath = %q", helperPath)
	}

	// A single non-default app still gets its own file name.
	single := filepath.Join(dir, "single.toml")
	if err := os.WriteFile(single, []byte(`
[apps.solo]
appId = "cli_solo"
appSecret = "sec"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg2, err := Load(single, "solo")
	if err != nil {
		t.Fatal(err)
	}
	cfg2State := cfg2.StatePathFor("solo")
	if cfg2State != filepath.Join(dir, ".fx-lark", "state-solo.json") {
		t.Fatalf("single-app statePath = %q", cfg2State)
	}
}

func TestStatePathEnvBeatsPerAppStatePath(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	envPath := filepath.Join(dir, "env-state.json")
	t.Setenv("FX_LARK_STATE_PATH", envPath)
	path := filepath.Join(dir, "config.toml")
	content := `
[apps.default]
appId = "cli_default"
appSecret = "sec"

[apps.helper]
appId = "cli_helper"
appSecret = "sec_helper"
statePath = "` + filepath.Join(dir, "custom-helper.json") + `"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path, "helper")
	if err != nil {
		t.Fatal(err)
	}
	// With FX_LARK_STATE_PATH set, the env path is the base and the
	// non-default app is isolated next to it; the per-app statePath is
	// ignored (env keeps priority).
	want := filepath.Join(dir, "state-helper.json")
	helperState := cfg.StatePathFor("helper")
	if helperState != want {
		t.Fatalf("env statePath = %q, want %q", helperState, want)
	}
	defPath := cfg.StatePathFor("default")
	if defPath != envPath {
		t.Fatalf("StatePathFor(default) = %q, want %q", defPath, envPath)
	}
	// ... so StatePathFor must agree with serve, not read the per-app file.
	helperPath := cfg.StatePathFor("helper")
	if helperPath != want {
		t.Fatalf("StatePathFor(helper) = %q, want %q", helperPath, want)
	}
}

func TestLoadAppWorkspace(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, "config.toml")
	content := `
[apps.default]
appId = "cli_default"
appSecret = "sec"

[apps.helper]
appId = "cli_helper"
appSecret = "sec"
workspace = "~/helper-proj"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	def, err := Load(path, "default")
	if err != nil {
		t.Fatal(err)
	}
	// Without an app workspace the working directory is used.
	if def.Workspace != wd {
		t.Fatalf("default workspace = %q, want %q", def.Workspace, wd)
	}
	helper, err := Load(path, "helper")
	if err != nil {
		t.Fatal(err)
	}
	if helper.Workspace != filepath.Join(dir, "helper-proj") {
		t.Fatalf("helper workspace = %q (want ~ expanded)", helper.Workspace)
	}
}

// TestValidFileUnknownKeys: ValidFile reports unknown/misplaced keys at every
// level (top-level, app, group) with their location.
func TestValidFileUnknownKeys(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := writeConfig(t, home, `
mcp = "all"
unknownTop = 1

[apps.default]
appId = "cli_default"
appSecret = "sec"
unknownApp = "x"

[apps.default.groups.oc_g]
unknownGroup = true

[apps.default.groups.oc_ok]
`)
	issues, err := ValidFile(path)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(issues, "\n")
	for _, want := range []string{
		`顶层 "mcp" 不生效（已移除，请写到 [apps.<名称>].mcp）`,
		`顶层 "unknownTop" 不生效`,
		`apps.default "unknownApp" 不生效`,
		`apps.default.groups.oc_g "unknownGroup" 不生效`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("issues missing %q: %v", want, issues)
		}
	}
	if strings.Contains(joined, "oc_ok") {
		t.Fatalf("known group should not be reported: %v", issues)
	}

	// A clean config yields no issues.
	clean := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec"
`)
	issues, err = ValidFile(clean)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Fatalf("clean config issues = %v", issues)
	}
}

func TestLoadRejectsInvalidGroupPolicy(t *testing.T) {
	for _, body := range []string{
		"permissionMode = \"yolo\"",
		"groupPolicy = \"all\"",
	} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		clearEnv(t)
		path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"

[apps.default.groups.oc_group]
`+body+"\n")
		if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "groups[oc_group]") {
			t.Fatalf("%s err = %v", body, err)
		}
	}
}

// TestLoadRejectsEmptyIgnoreMessagePattern covers group and app level: blank
// patterns cannot be distinguished from "ignore nothing".
func TestLoadRejectsEmptyIgnoreMessagePattern(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{name: "group", body: "\n[apps.default.groups.oc_group]\nignoreMessagePatterns = [\" \"]\n"},
		{name: "app", body: "ignoreMessagePatterns = [\"\"]\n"},
	} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		clearEnv(t)
		path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
`+tc.body)
		if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "ignoreMessagePatterns") {
			t.Fatalf("%s: err = %v", tc.name, err)
		}
	}
}

// TestSessionModeAndGapConfig: sessionMode / sessionGapAskSec parse at global
// level with per-chat overrides (groups cover p2p chats too).
func TestSessionModeAndGapConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
sessionMode = "shared"
sessionGapAskSec = 120
sessionGapAutoReset = true

[apps.default.groups.oc_g]
sessionMode = "topic"
sessionGapAskSec = 0
sessionGapAutoReset = false
sessionQueuePolicy = "interrupt"

[apps.default.groups.oc_p2p]
sessionGapAskSec = 30
`)
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.SessionModeForChat("oc_unknown"); got != "shared" {
		t.Fatalf("global sessionMode = %q", got)
	}
	if got := cfg.SessionModeForChat("oc_g"); got != "topic" {
		t.Fatalf("group sessionMode override = %q", got)
	}
	if got := cfg.SessionGapAskSecForChat("oc_g"); got != 0 {
		t.Fatalf("group gap override = %d", got)
	}
	if got := cfg.SessionGapAskSecForChat("oc_p2p"); got != 30 {
		t.Fatalf("group gap override = %d", got)
	}
	if got := cfg.SessionGapAskSecForChat("oc_unknown"); got != 120 {
		t.Fatalf("global gap = %d", got)
	}
	if !cfg.SessionGapAutoResetForChat("oc_unknown") {
		t.Fatal("global sessionGapAutoReset = false, want true")
	}
	if cfg.SessionGapAutoResetForChat("oc_g") {
		t.Fatal("group sessionGapAutoReset override = true, want false")
	}
	if cfg.SessionGapAutoResetForChat("oc_p2p") == false {
		t.Fatal("inherited sessionGapAutoReset = false, want global true")
	}
	if got := cfg.SessionQueuePolicyForChat("oc_unknown"); got != "steer" {
		t.Fatalf("app queue policy default = %q, want steer", got)
	}
	if got := cfg.SessionQueuePolicyForChat("oc_g"); got != "interrupt" {
		t.Fatalf("group queue policy override = %q", got)
	}
	if got := cfg.SessionQueuePolicyForChat("oc_p2p"); got != "steer" {
		t.Fatalf("inherited queue policy = %q, want steer", got)
	}
}

func TestLoadRejectsInvalidSessionModeAndGap(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
sessionMode = "yolo"
`)
	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "invalid sessionMode") {
		t.Fatalf("app sessionMode err = %v", err)
	}
	path = writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"

[apps.default.groups.oc_g]
sessionMode = "yolo"
`)
	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "groups[oc_g]") {
		t.Fatalf("group sessionMode err = %v", err)
	}
	path = writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
sessionGapAskSec = -5
`)
	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "sessionGapAskSec") {
		t.Fatalf("negative gap err = %v", err)
	}
	path = writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
sessionQueuePolicy = "yolo"
`)
	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "invalid sessionQueuePolicy") {
		t.Fatalf("invalid queue policy err = %v", err)
	}
}

func TestLoadRejectsUnknownPermissionMode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
permissionMode = "yolo"
`)
	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "invalid permissionMode") {
		t.Fatalf("unknown permissionMode err = %v", err)
	}
}

func TestLoadSystemPrompts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
system_prompt = "app prompt"

[apps.default.groups.oc_group1]
system_prompt = "group prompt"

[apps.default.groups.oc_p2p_chat]
system_prompt = "p2p prompt"

[apps.default.groups.oc_empty]

[apps.other]
appId = "cli_other"
appSecret = "sec_other"
system_prompt = "other app prompt"
`)
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.SystemPromptForChat("oc_group1"); got != "app prompt\n\ngroup prompt" {
		t.Fatalf("group prompt = %q", got)
	}
	if got := cfg.SystemPromptForChat("oc_unknown"); got != "app prompt" {
		t.Fatalf("unknown chat prompt = %q", got)
	}
	if got := cfg.SystemPromptForChat("oc_p2p_chat"); got != "app prompt\n\np2p prompt" {
		t.Fatalf("p2p chat prompt = %q", got)
	}
	if got := cfg.SystemPromptForChat(""); got != "app prompt" {
		t.Fatalf("empty chat prompt = %q", got)
	}
	other, err := Load(path, "other")
	if err != nil {
		t.Fatal(err)
	}
	if got := other.SystemPromptForChat("oc_group1"); got != "other app prompt" {
		t.Fatalf("other app prompt leaked group prompt: %q", got)
	}
}

func TestSessionIdleTimeoutDefaultAndOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := writeConfig(t, home, `
[apps.default]
appId = "cli_default"
appSecret = "sec_default"
`)
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.SessionIdleTimeout(); got != 172800 {
		t.Fatalf("default sessionIdleTimeout = %d, want 172800", got)
	}

	path = writeConfig(t, home, `
sessionIdleTimeoutSec = 3600

[apps.default]
appId = "cli_default"
appSecret = "sec_default"
`)
	cfg, err = Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.SessionIdleTimeout(); got != 3600 {
		t.Fatalf("config sessionIdleTimeout = %d", got)
	}
}
