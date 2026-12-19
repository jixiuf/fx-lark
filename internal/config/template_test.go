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
		"apps", "streaming", "reactEmoji", "questionTimeoutSec",
		"sessionIdleTimeoutSec", "fxBin", "debug",
	} {
		if _, ok := parsed[key]; !ok {
			t.Fatalf("template missing top-level field %q:\n%s", key, raw)
		}
	}
	for _, removed := range []string{
		"workspace", "statePath", "admins", "mcp", "skills",
		"allowedCommands", "deniedCommands", "allowedTools", "deniedTools",
		"allowedPaths", "deniedPaths", "writePaths", "allowedDomains", "deniedDomains",
		"sessionMode", "sessionGapAskSec", "sessionGapAutoReset", "sessionQueuePolicy",
	} {
		if _, ok := parsed[removed]; ok {
			t.Fatalf("template should not carry top-level %q anymore:\n%s", removed, raw)
		}
	}
	apps := parsed["apps"].(map[string]any)
	defaultApp := apps["default"].(map[string]any)
	for _, key := range []string{
		"appId", "appSecret", "domain", "permissionMode", "groupPolicy", "admins",
		"mcp", "skills", "allowedCommands", "deniedCommands", "allowedTools", "deniedTools",
		"allowedPaths", "deniedPaths", "writePaths", "allowedDomains", "deniedDomains",
		"ignoreMessagePatterns", "sessionMode", "sessionGapAskSec", "sessionGapAutoReset",
		"sessionQueuePolicy", "system_prompt", "groups",
	} {
		if _, ok := defaultApp[key]; !ok {
			t.Fatalf("template app missing field %q:\n%s", key, raw)
		}
	}
	if defaultApp["domain"] != "feishu" || defaultApp["permissionMode"] != "auto" || defaultApp["groupPolicy"] != "mention" {
		t.Fatalf("default app values = %#v", defaultApp)
	}
	if defaultApp["mcp"] != "all" || defaultApp["skills"] != "all" || defaultApp["sessionMode"] != "topic" || defaultApp["sessionGapAutoReset"] != false {
		t.Fatalf("default app policy values = %#v", defaultApp)
	}
	if strings.TrimSpace(defaultApp["system_prompt"].(string)) != DefaultSystemPrompt {
		t.Fatalf("template system_prompt should contain the editable default prompt")
	}
	if parsed["streaming"] != true || parsed["fxBin"] != "fx" {
		t.Fatalf("default values = %#v", parsed)
	}
	text := string(raw)
	for _, want := range []string{
		"权限模式（传给 fx acp）",
		"\"auto\"        自动",
		"\"ask\"         询问",
		"\"full-access\" 完全权限",
		"\"mention\" 群聊必须 @机器人",
		"\"open\"    处理群内所有消息",
		"allowedCommands = []",
		"deniedCommands = []",
		"allowedTools = []",
		"deniedTools = []",
		"allowedPaths = []",
		"deniedPaths = []",
		"writePaths = []",
		"allowedDomains = []",
		"deniedDomains = []",
		"admins = []",
		"# 该应用的工作区。",
		"# 该应用独立的会话绑定文件（FX_LARK_STATE_PATH 优先）。",
		"[apps.default.groups]",
		"system_prompt  追加语义 —— 拼接在 app 级 system_prompt 之后",
		"其余全部字段    覆盖语义 —— 不写 = 继承 app 级；写 [] = 清空对应的 app 规则",
		"该群/单聊的追加系统提示（追加语义：与 app 级提示拼接，不是覆盖）",
		"# mcp = \"all\"                    # 覆盖语义：覆盖 app 级 mcp，不写继承；可取: all / none / a,b / all,-a",
		"# skills = \"all\"                 # 覆盖语义：覆盖 app 级 skills，不写继承；可取: all / none / a,b / all,-a",
		"# permissionMode = \"auto\"        # 覆盖语义：覆盖 app 级 permissionMode，不写继承；可取: auto / ask / full-access",
		"# groupPolicy = \"mention\"        # 覆盖语义：覆盖 app 级 groupPolicy，不写继承；可取: mention / open",
		"# allowedCommands = [\"git *\"]    # 覆盖语义：覆盖 app 级 allowedCommands，不写继承；[] 清空全局允许列表",
		"# deniedCommands = []            # 覆盖语义：覆盖 app 级 deniedCommands，不写继承；[] 清空全局拒绝列表",
		"# allowedTools = [\"skill\", \"toolbox\", \"read_file\"] # 覆盖语义：覆盖 app 级 allowedTools，不写继承；[] 清空",
		"# deniedTools = [\"shell\", \"write_file\", \"edit_file\"] # 覆盖语义：覆盖 app 级 deniedTools，不写继承；[] 清空",
		"# allowedPaths = [\"~/project\"]   # 覆盖语义：覆盖 app 级 allowedPaths，不写继承；[] 清空",
		"# deniedPaths = [\"~/.fx\"]        # 覆盖语义：覆盖 app 级 deniedPaths，不写继承；[] 清空",
		"# writePaths = [\"~/project/src\"] # 覆盖语义：覆盖 app 级 writePaths，不写继承；[] 清空",
		"# allowedDomains = [\"example.com\"] # 覆盖语义：覆盖 app 级 allowedDomains，不写继承；[] 清空",
		"# deniedDomains = [\"localhost\"]  # 覆盖语义：覆盖 app 级 deniedDomains，不写继承；[] 清空",
		"# admins = [\"ou_xxxxxxxx\"]       # 覆盖语义：覆盖 app 级 admins，不写继承；[] 关闭该群的管理员绕过",
		"# ignoreMessagePatterns = [\"签到*\", \"ok\"] # 覆盖语义：覆盖 app 级忽略模式，不写继承；[] 关闭该群的消息忽略",
		"# 例: [\"签到*\", \"已读 *\", \"ok\"]",
		"ignoreMessagePatterns = []",
		"sessionMode = \"topic\"",
		"sessionGapAskSec = 600",
		"sessionGapAutoReset = false",
		"sessionQueuePolicy = \"steer\"",
		"# sessionMode = \"shared\"         # 覆盖语义：覆盖 app 级 sessionMode，不写继承；可取: topic / shared",
		"# sessionGapAskSec = 300         # 覆盖语义：覆盖 app 级 sessionGapAskSec，不写继承；0 关闭询问",
		"# sessionGapAutoReset = true     # 覆盖语义：覆盖 app 级 sessionGapAutoReset，不写继承；true 自动开启新会话，false 询问",
		"# sessionQueuePolicy = \"wait\"    # 覆盖语义：覆盖 app 级队列策略，不写继承；wait / steer / interrupt",
		"# allowedCommands = [\"curl *\"]",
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
