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
		"mcp", "skills", "allowedCommands", "deniedCommands",
		"allowedTools", "deniedTools", "allowedPaths", "deniedPaths", "writePaths",
		"allowedDomains", "deniedDomains", "fxBin", "statePath", "debug",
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
	text := string(raw)
	for _, want := range []string{
		"permissionMode 可取: auto（自动）/ ask（询问）/ full-access（完全权限）",
		"groupPolicy 可取: mention（群聊必须 @机器人）/ open（处理群内所有消息）",
		"allowedCommands: 可选；非空时 shell 命令的每个命令段都必须匹配任一模式",
		"deniedCommands: 可选；shell 命令匹配任一模式则拒绝，优先于 allowedCommands",
		"# [apps.default.groups.oc_chat_id]",
		"system_prompt  追加到 app 级 system_prompt 后面（不是覆盖）",
		"mcp            覆盖全局 mcp；可取: all / none / a,b / all,-a",
		"skills         覆盖全局 skills；可取: all / none / a,b / all,-a",
		"permissionMode 覆盖 app 级 permissionMode；可取: auto / ask / full-access",
		"groupPolicy    覆盖 app 级 groupPolicy；可取: mention / open",
		"allowedCommands 覆盖全局 allowedCommands",
		"deniedCommands  覆盖全局 deniedCommands",
		"allowedTools / deniedTools 覆盖全局工具策略",
		"allowedPaths / deniedPaths / writePaths 覆盖全局路径策略",
		"allowedDomains / deniedDomains 覆盖全局域名策略",
		"# allowedTools = [\"skill\", \"toolbox\", \"read_file\", \"grep_files\", \"glob_files\"]",
		"# deniedTools = [\"shell\", \"write_file\", \"edit_file\", \"web_fetch\", \"subagent\"]",
		"# allowedPaths = [\"~/project\"]",
		"# deniedPaths = [\"~/.fx\", \"~/.fx-lark\", \"~/.agents\"]",
		"# writePaths = [\"~/project/src\"]",
		"# allowedDomains = [\"example.com\", \"*.example.com\"]",
		"# deniedDomains = [\"localhost\", \"*.internal\"]",
		"# mcp = \"all\"",
		"# skills = \"all\"",
		"# permissionMode = \"auto\"",
		"# groupPolicy = \"mention\"",
		"# allowedCommands = [\"git *\", \"go test *\"]",
		"# deniedCommands = [\"rm -rf *\", \"git push *\"]",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("template missing %q:\n%s", want, text)
		}
	}

	if _, err := WriteTemplate(path, false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected exists error, got %v", err)
	}
	if _, err := WriteTemplate(path, true); err != nil {
		t.Fatalf("force overwrite: %v", err)
	}
}

func TestLoadGeneratesDefaultConfigWhenMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearEnv(t)
	path := filepath.Join(home, ".fx-lark", "config.toml")

	if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "appId/appSecret not configured") {
		t.Fatalf("Load missing config err = %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("default config not generated: %v", err)
	}
	if !strings.Contains(string(raw), `appId = ""`) || !strings.Contains(string(raw), `appSecret = ""`) {
		t.Fatalf("generated config should leave credentials empty:\n%s", raw)
	}
}
