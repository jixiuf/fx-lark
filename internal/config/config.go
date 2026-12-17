package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// GroupConfig holds per-chat overrides/additions for one app. The map is keyed
// by Feishu chat_id (oc_...) and works for both group chats and p2p chats.
// Empty fields inherit the app/global setting; system_prompt is appended after
// the app-level system_prompt.
type GroupConfig struct {
	SystemPrompt    string   `toml:"system_prompt,omitempty"`
	MCP             string   `toml:"mcp,omitempty"`
	Skills          string   `toml:"skills,omitempty"`
	PermissionMode  string   `toml:"permissionMode,omitempty"`
	GroupPolicy     string   `toml:"groupPolicy,omitempty"`
	AllowedCommands []string `toml:"allowedCommands,omitempty"`
	DeniedCommands  []string `toml:"deniedCommands,omitempty"`
	AllowedTools    []string `toml:"allowedTools,omitempty"`
	DeniedTools     []string `toml:"deniedTools,omitempty"`
	AllowedPaths    []string `toml:"allowedPaths,omitempty"`
	DeniedPaths     []string `toml:"deniedPaths,omitempty"`
	WritePaths      []string `toml:"writePaths,omitempty"`
	AllowedDomains  []string `toml:"allowedDomains,omitempty"`
	DeniedDomains   []string `toml:"deniedDomains,omitempty"`
}

// AppConfig is one Feishu/Lark application entry under "apps" in config.toml.
type AppConfig struct {
	AppID          string `toml:"appId"`
	AppSecret      string `toml:"appSecret"`
	Domain         string `toml:"domain,omitempty"`
	PermissionMode string `toml:"permissionMode,omitempty"`
	GroupPolicy    string `toml:"groupPolicy,omitempty"`
	SystemPrompt   string `toml:"system_prompt,omitempty"`
	// Groups is keyed by chat_id (oc_...): group chat or p2p chat with the bot.
	Groups map[string]GroupConfig `toml:"groups,omitempty"`
}

// Config is the fx-lark configuration. Values are read from
// ~/.fx-lark/config.toml (or --config) and can be overridden by FX_LARK_*
// environment variables. The selected app (default key "default" or via
// --lark-appid) supplies AppID, AppSecret, Domain, PermissionMode and
// GroupPolicy.
type Config struct {
	Apps               map[string]AppConfig `toml:"apps"`
	Workspace          string               `toml:"workspace"`
	Streaming          *bool                `toml:"streaming,omitempty"`
	ReactEmoji         string               `toml:"reactEmoji,omitempty"`
	QuestionTimeoutSec int                  `toml:"questionTimeoutSec,omitempty"`
	MCP                string               `toml:"mcp,omitempty"`
	Skills             string               `toml:"skills,omitempty"`
	AllowedCommands    []string             `toml:"allowedCommands,omitempty"`
	DeniedCommands     []string             `toml:"deniedCommands,omitempty"`
	AllowedTools       []string             `toml:"allowedTools,omitempty"`
	DeniedTools        []string             `toml:"deniedTools,omitempty"`
	AllowedPaths       []string             `toml:"allowedPaths,omitempty"`
	DeniedPaths        []string             `toml:"deniedPaths,omitempty"`
	WritePaths         []string             `toml:"writePaths,omitempty"`
	AllowedDomains     []string             `toml:"allowedDomains,omitempty"`
	DeniedDomains      []string             `toml:"deniedDomains,omitempty"`
	FXBin              string               `toml:"fxBin"`
	StatePath          string               `toml:"statePath"`
	Debug              bool                 `toml:"debug,omitempty"`

	// Resolved from Apps + selector/env; never read from TOML directly.
	AppName         string                 `toml:"-"`
	AppID           string                 `toml:"-"`
	AppSecret       string                 `toml:"-"`
	Domain          string                 `toml:"-"`
	PermissionMode  string                 `toml:"-"`
	GroupPolicy     string                 `toml:"-"`
	AppSystemPrompt string                 `toml:"-"`
	GroupOverrides  map[string]GroupConfig `toml:"-"`
}

// DefaultSystemPrompt is the bridge's default client system prompt written
// into the generated config. It is fully user-editable: the bridge does not
// append any hidden built-in Feishu prompt on top of the configured value.
const DefaultSystemPrompt = `你在飞书聊天中与用户对话。需要用户确认、选择、单选、多选或补充信息时，优先调用 MCP 工具 ask_user（飞书交互卡片，支持点击按钮、多选与文字回复），不要调用内置 ask_user_question（它在飞书桥接中不可用）。问题与选项要简短清晰；开放式问题可以不提供 options，让用户直接回复文字。

每条用户消息前会由桥接附带一个 [飞书消息上下文] 块，字段含义如下：
- message_id：当前这条飞书消息的 message_id（通常 om_ 开头）。要获取/引用/回复当前消息时使用它。
- chat_id：当前单聊或群聊的 chat_id（oc_ 开头）。要查询群信息或群聊天记录时使用它。
- chat_name：群或会话名称，仅辅助识别，不保证唯一。
- chat_mode：群模式/消息形式（如 group/chat 普通群、group/thread 话题形式群、topic 等），仅辅助判断。
- chat_type：聊天类型，p2p 表示单聊，group 表示群聊。
- sender_open_id：当前发送者的 open_id（ou_ 开头）。
- thread_id：话题 ID（通常 omt_ 开头）；消息属于话题时才有。
- root_id：回复链或话题的根消息 ID（om_ 开头）；消息是回复时才有。
- parent_id：当前消息直接回复的父消息 ID（om_ 开头）；消息是回复时才有。
- quoted_message_id：当前消息引用的消息 ID（om_ 开头）；消息带引用时才有。
- topic_root_id：本会话已注入的话题根消息 ID（om_ 开头），仅注入时出现。

这些 ID 可直接用于飞书 OpenAPI 或 lark-* skills / lark-cli，例如：
- 用 message_id 或 quoted_message_id 获取/查询单条消息内容（引用卡片、合并转发等）
- 用 chat_id 查询群信息、群名称或群历史消息
- 用 thread_id 或 root_id 查询话题/回复链上下文
当引用卡片只有占位内容、上下文不足、需要历史消息或无法判断群/话题时，应先根据上述 ID 主动查询飞书上下文，不要凭空猜测；如果缺少必要 ID 或查询失败，明确告诉用户缺少什么线索。`

// GroupConfigForChat returns the configured per-chat overrides for chatID.
func (c *Config) GroupConfigForChat(chatID string) GroupConfig {
	if c == nil || chatID == "" {
		return GroupConfig{}
	}
	return c.GroupOverrides[chatID]
}

func firstNonEmpty(value, fallback string) string {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		return trimmed
	}
	return fallback
}

// SystemPromptForChat returns the configured client system prompt for chatID:
// app-level system_prompt followed by the per-chat system_prompt, if any.
// The bridge appends no hidden default when these are empty.
func (c *Config) SystemPromptForChat(chatID string) string {
	var parts []string
	if p := strings.TrimSpace(c.AppSystemPrompt); p != "" {
		parts = append(parts, p)
	}
	if g := c.GroupConfigForChat(chatID); g.SystemPrompt != "" {
		if p := strings.TrimSpace(g.SystemPrompt); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n\n")
}

// MCPForChat returns the effective MCP filter for chatID.
func (c *Config) MCPForChat(chatID string) string {
	return firstNonEmpty(c.GroupConfigForChat(chatID).MCP, c.MCP)
}

// SkillsForChat returns the effective skills filter for chatID.
func (c *Config) SkillsForChat(chatID string) string {
	return firstNonEmpty(c.GroupConfigForChat(chatID).Skills, c.Skills)
}

// PermissionModeForChat returns the effective permission mode for chatID.
func (c *Config) PermissionModeForChat(chatID string) string {
	return firstNonEmpty(c.GroupConfigForChat(chatID).PermissionMode, c.PermissionMode)
}

// GroupPolicyForChat returns the effective group policy for chatID.
func (c *Config) GroupPolicyForChat(chatID string) string {
	return firstNonEmpty(c.GroupConfigForChat(chatID).GroupPolicy, c.GroupPolicy)
}

// AllowedCommandsForChat returns the effective shell command allowlist.
// A group-level empty list explicitly clears the global allowlist.
func (c *Config) AllowedCommandsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.AllowedCommands != nil {
		return group.AllowedCommands
	}
	return c.AllowedCommands
}

// DeniedCommandsForChat returns the effective shell command denylist.
// A group-level empty list explicitly clears the global denylist.
func (c *Config) DeniedCommandsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.DeniedCommands != nil {
		return group.DeniedCommands
	}
	return c.DeniedCommands
}

func (c *Config) AllowedToolsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.AllowedTools != nil {
		return group.AllowedTools
	}
	return c.AllowedTools
}

func (c *Config) DeniedToolsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.DeniedTools != nil {
		return group.DeniedTools
	}
	return c.DeniedTools
}

func (c *Config) AllowedPathsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.AllowedPaths != nil {
		return group.AllowedPaths
	}
	return c.AllowedPaths
}

func (c *Config) DeniedPathsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.DeniedPaths != nil {
		return group.DeniedPaths
	}
	return c.DeniedPaths
}

func (c *Config) WritePathsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.WritePaths != nil {
		return group.WritePaths
	}
	return c.WritePaths
}

func (c *Config) AllowedDomainsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.AllowedDomains != nil {
		return group.AllowedDomains
	}
	return c.AllowedDomains
}

func (c *Config) DeniedDomainsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.DeniedDomains != nil {
		return group.DeniedDomains
	}
	return c.DeniedDomains
}

const (
	DomainFeishu = "feishu"
	DomainLark   = "lark"
)

func HomeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return "."
}

func DefaultConfigPath() string {
	return filepath.Join(HomeDir(), ".fx-lark", "config.toml")
}

func DefaultStatePath() string {
	return filepath.Join(HomeDir(), ".fx-lark", "state.json")
}

func tomlQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// WriteTemplate writes a config.toml template that explicitly lists every
// supported field (including empty values) for easy editing.
func WriteTemplate(path string, force bool) (string, error) {
	if path == "" {
		path = os.Getenv("FX_LARK_CONFIG")
	}
	if path == "" {
		path = DefaultConfigPath()
	}
	if !force {
		if _, err := os.Stat(path); err == nil {
			return "", fmt.Errorf("%s already exists (use --force to overwrite)", path)
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	var b strings.Builder
	b.WriteString("# fx-lark configuration\n")
	b.WriteString("# 多行 system_prompt 可使用 TOML 多行字符串 \"\"\"...\"\"\"\n")
	b.WriteString("# mcp / skills 过滤语法: all（默认）/ none / a,b / all,-a\n\n")
	fmt.Fprintf(&b, "workspace = %s\n", tomlQuote(""))
	fmt.Fprintf(&b, "streaming = true\n")
	fmt.Fprintf(&b, "reactEmoji = %s\n", tomlQuote("Get"))
	fmt.Fprintf(&b, "questionTimeoutSec = 600\n")
	b.WriteString("# mcp 可取: all / none / a,b / all,-a\n")
	fmt.Fprintf(&b, "mcp = %s\n", tomlQuote("all"))
	b.WriteString("# skills 可取: all / none / a,b / all,-a\n")
	b.WriteString("# skills 过滤通过 fx PreToolUse hook 拦截 skill / toolbox open 及对技能目录的直接读写/搜索/命令访问；需先执行 fx-lark hooks install，并在工作区执行 fx hook trust\n")
	fmt.Fprintf(&b, "skills = %s\n", tomlQuote("all"))
	b.WriteString("# allowedCommands: 可选；非空时 shell 命令的每个命令段都必须匹配任一模式（* 任意字符，? 单字符）\n")
	b.WriteString("# deniedCommands: 可选；shell 命令匹配任一模式则拒绝，优先于 allowedCommands；禁止 $() / 反引号 / 进程替换\n")
	b.WriteString("allowedCommands = []\n")
	b.WriteString("deniedCommands = []\n")
	b.WriteString("# allowedTools: 可选；非空时只允许列出的工具（支持 *、? 和 shell 等工具名）；deniedTools 优先\n")
	b.WriteString("# allowedPaths: 可选；非空时文件类工具目标路径必须位于这些目录/文件内（相对路径按 workspace 解析，支持 ~）；deniedPaths 优先\n")
	b.WriteString("# writePaths: 可选；非空时 write_file/edit_file 只能写这些路径（同时仍需满足 allowedPaths）\n")
	b.WriteString("# allowedDomains: 可选；非空时 web_fetch 只允许这些域名（支持 *.example.com）；deniedDomains 优先\n")
	b.WriteString("allowedTools = []\n")
	b.WriteString("deniedTools = []\n")
	b.WriteString("allowedPaths = []\n")
	b.WriteString("deniedPaths = []\n")
	b.WriteString("writePaths = []\n")
	b.WriteString("allowedDomains = []\n")
	b.WriteString("deniedDomains = []\n")
	fmt.Fprintf(&b, "fxBin = %s\n", tomlQuote("fx"))
	fmt.Fprintf(&b, "statePath = %s\n", tomlQuote("~/.fx-lark/state.json"))
	fmt.Fprintf(&b, "debug = false\n\n")
	b.WriteString("[apps.default]\n")
	fmt.Fprintf(&b, "appId = %s\n", tomlQuote(""))
	fmt.Fprintf(&b, "appSecret = %s\n", tomlQuote(""))
	b.WriteString("# domain 可取: feishu / lark\n")
	fmt.Fprintf(&b, "domain = %s\n", tomlQuote(DomainFeishu))
	b.WriteString("# permissionMode 可取: auto（自动）/ ask（询问）/ full-access（完全权限）\n")
	fmt.Fprintf(&b, "permissionMode = %s\n", tomlQuote("auto"))
	b.WriteString("# groupPolicy 可取: mention（群聊必须 @机器人）/ open（处理群内所有消息）\n")
	fmt.Fprintf(&b, "groupPolicy = %s\n", tomlQuote("mention"))
	b.WriteString("system_prompt = \"\"\"\n")
	b.WriteString(DefaultSystemPrompt)
	b.WriteString("\n\"\"\"\n\n")
	b.WriteString("[apps.default.groups]\n")
	b.WriteString("# 按 chat_id（群聊或单聊的 oc_...）覆盖/追加配置；不写或留空则继承 app / 全局配置。\n")
	b.WriteString("# 可用字段:\n")
	b.WriteString("#   system_prompt  追加到 app 级 system_prompt 后面（不是覆盖）\n")
	b.WriteString("#   mcp            覆盖全局 mcp；可取: all / none / a,b / all,-a\n")
	b.WriteString("#   skills         覆盖全局 skills；可取: all / none / a,b / all,-a（通过 fx hook 拦截 skill 调用）\n")
	b.WriteString("#   permissionMode 覆盖 app 级 permissionMode；可取: auto / ask / full-access\n")
	b.WriteString("#   groupPolicy    覆盖 app 级 groupPolicy；可取: mention / open\n")
	b.WriteString("#   allowedCommands 覆盖全局 allowedCommands；空数组 [] 表示清空全局允许列表（即不限制允许范围）\n")
	b.WriteString("#   deniedCommands  覆盖全局 deniedCommands；空数组 [] 表示清空全局拒绝列表\n")
	b.WriteString("#   allowedTools / deniedTools 覆盖全局工具策略；空数组 [] 表示清空\n")
	b.WriteString("#   allowedPaths / deniedPaths / writePaths 覆盖全局路径策略；空数组 [] 表示清空\n")
	b.WriteString("#   allowedDomains / deniedDomains 覆盖全局域名策略；空数组 [] 表示清空\n")
	b.WriteString("#\n")
	b.WriteString("# 示例:\n")
	b.WriteString("# [apps.default.groups.oc_chat_id]\n")
	b.WriteString("# system_prompt = \"\"\"\n")
	b.WriteString("# 该群/单聊的追加提示\n")
	b.WriteString("# \"\"\"\n")
	b.WriteString("# mcp = \"all\"\n")
	b.WriteString("# skills = \"all\"\n")
	b.WriteString("# permissionMode = \"auto\"\n")
	b.WriteString("# groupPolicy = \"mention\"\n")
	b.WriteString("# allowedCommands = [\"git *\", \"go test *\"]\n")
	b.WriteString("# deniedCommands = [\"rm -rf *\", \"git push *\"]\n")
	b.WriteString("# allowedTools = [\"skill\", \"toolbox\", \"read_file\", \"grep_files\", \"glob_files\"]\n")
	b.WriteString("# deniedTools = [\"shell\", \"write_file\", \"edit_file\", \"web_fetch\", \"subagent\"]\n")
	b.WriteString("# allowedPaths = [\"~/project\"]\n")
	b.WriteString("# deniedPaths = [\"~/.fx\", \"~/.fx-lark\", \"~/.agents\"]\n")
	b.WriteString("# writePaths = [\"~/project/src\"]\n")
	b.WriteString("# allowedDomains = [\"example.com\", \"*.example.com\"]\n")
	b.WriteString("# deniedDomains = [\"localhost\", \"*.internal\"]\n")
	raw := []byte(b.String())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return path, nil
}

// Load resolves the effective configuration for the selected app. selector is
// the --lark-appid value: empty means "default"; it matches an "apps" key or
// an entry's appId.
func Load(path, selector string) (*Config, error) {
	cfg := &Config{
		FXBin: "fx",
	}

	if path == "" {
		path = os.Getenv("FX_LARK_CONFIG")
	}
	if path == "" {
		path = DefaultConfigPath()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			if _, werr := WriteTemplate(path, false); werr != nil {
				return nil, fmt.Errorf("generate %s: %w", path, werr)
			}
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
	}
	if err := toml.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(cfg.Apps) == 0 {
		return nil, fmt.Errorf("%s: no apps configured; add [apps.default] with appId/appSecret", path)
	}

	if selector == "" {
		selector = "default"
	}
	appName, app, err := selectApp(cfg.Apps, selector)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg.AppName = appName
	cfg.AppID = app.AppID
	cfg.AppSecret = app.AppSecret
	cfg.Domain = app.Domain
	cfg.PermissionMode = app.PermissionMode
	cfg.GroupPolicy = app.GroupPolicy
	cfg.AppSystemPrompt = app.SystemPrompt
	cfg.GroupOverrides = make(map[string]GroupConfig, len(app.Groups))
	for chatID, group := range app.Groups {
		normalized, err := normalizeGroupPolicy(group)
		if err != nil {
			return nil, fmt.Errorf("groups[%s]: %w", chatID, err)
		}
		cfg.GroupOverrides[chatID] = normalized
		if mode := strings.TrimSpace(group.PermissionMode); mode != "" {
			switch mode {
			case "auto", "ask", "full-access":
			default:
				return nil, fmt.Errorf("groups[%s]: invalid permissionMode %q (want auto, ask, or full-access)", chatID, mode)
			}
		}
		if policy := strings.TrimSpace(group.GroupPolicy); policy != "" {
			if policy != "mention" && policy != "open" {
				return nil, fmt.Errorf("groups[%s]: invalid groupPolicy %q (want mention or open)", chatID, policy)
			}
		}
	}

	applyEnv(cfg)

	var errPattern error
	if cfg.AllowedCommands, errPattern = normalizeCommandPatterns("allowedCommands", cfg.AllowedCommands); errPattern != nil {
		return nil, errPattern
	}
	if cfg.DeniedCommands, errPattern = normalizeCommandPatterns("deniedCommands", cfg.DeniedCommands); errPattern != nil {
		return nil, errPattern
	}
	if cfg.AllowedTools, errPattern = normalizeList("allowedTools", cfg.AllowedTools); errPattern != nil {
		return nil, errPattern
	}
	if cfg.DeniedTools, errPattern = normalizeList("deniedTools", cfg.DeniedTools); errPattern != nil {
		return nil, errPattern
	}
	if cfg.AllowedPaths, errPattern = normalizeList("allowedPaths", cfg.AllowedPaths); errPattern != nil {
		return nil, errPattern
	}
	if cfg.DeniedPaths, errPattern = normalizeList("deniedPaths", cfg.DeniedPaths); errPattern != nil {
		return nil, errPattern
	}
	if cfg.WritePaths, errPattern = normalizeList("writePaths", cfg.WritePaths); errPattern != nil {
		return nil, errPattern
	}
	if cfg.AllowedDomains, errPattern = normalizeList("allowedDomains", cfg.AllowedDomains); errPattern != nil {
		return nil, errPattern
	}
	if cfg.DeniedDomains, errPattern = normalizeList("deniedDomains", cfg.DeniedDomains); errPattern != nil {
		return nil, errPattern
	}

	if cfg.ReactEmoji == "" {
		cfg.ReactEmoji = "Get"
	}
	if cfg.QuestionTimeoutSec <= 0 {
		cfg.QuestionTimeoutSec = 600
	}
	if cfg.Domain == "" {
		cfg.Domain = DomainFeishu
	}
	cfg.Domain = strings.ToLower(cfg.Domain)
	if cfg.Domain != DomainFeishu && cfg.Domain != DomainLark {
		return nil, fmt.Errorf("invalid domain %q (want feishu or lark)", cfg.Domain)
	}
	if cfg.PermissionMode == "" {
		cfg.PermissionMode = "auto"
	}
	switch cfg.PermissionMode {
	case "auto", "ask", "full-access":
	default:
		return nil, fmt.Errorf("invalid permissionMode %q (want auto, ask, or full-access)", cfg.PermissionMode)
	}
	if cfg.GroupPolicy == "" {
		cfg.GroupPolicy = "mention"
	}
	if cfg.GroupPolicy != "mention" && cfg.GroupPolicy != "open" {
		return nil, fmt.Errorf("invalid groupPolicy %q (want mention or open)", cfg.GroupPolicy)
	}
	if cfg.Workspace == "" {
		wd, err := os.Getwd()
		if err != nil {
			wd = HomeDir()
		}
		cfg.Workspace = wd
	}
	abs, err := filepath.Abs(cfg.Workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	cfg.Workspace = abs
	if cfg.FXBin == "" {
		cfg.FXBin = "fx"
	}
	if cfg.StatePath == "" {
		if cfg.AppName == "default" {
			cfg.StatePath = DefaultStatePath()
		} else {
			cfg.StatePath = filepath.Join(filepath.Dir(DefaultStatePath()), "state-"+safeAppName(cfg.AppName)+".json")
		}
	}
	if strings.HasPrefix(cfg.StatePath, "~") {
		cfg.StatePath = filepath.Join(HomeDir(), strings.TrimPrefix(cfg.StatePath, "~"))
	}
	if cfg.AppID == "" || cfg.AppSecret == "" {
		return nil, fmt.Errorf("app %q: appId/appSecret not configured in %s (or FX_LARK_APP_ID/FX_LARK_APP_SECRET)", cfg.AppName, path)
	}
	return cfg, nil
}

func selectApp(apps map[string]AppConfig, selector string) (string, AppConfig, error) {
	if app, ok := apps[selector]; ok {
		return selector, app, nil
	}
	for name, app := range apps {
		if app.AppID == selector {
			return name, app, nil
		}
	}
	names := make([]string, 0, len(apps))
	for name := range apps {
		names = append(names, name)
	}
	sort.Strings(names)
	return "", AppConfig{}, fmt.Errorf("app %q not found (available: %s)", selector, strings.Join(names, ", "))
}

func normalizeCommandPatterns(field string, patterns []string) ([]string, error) {
	if patterns == nil {
		return nil, nil
	}
	out := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			return nil, fmt.Errorf("invalid %s: empty command pattern", field)
		}
		out = append(out, pattern)
	}
	return out, nil
}

func normalizeList(field string, values []string) ([]string, error) {
	if values == nil {
		return nil, nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, fmt.Errorf("invalid %s: empty value", field)
		}
		out = append(out, value)
	}
	return out, nil
}

func normalizeGroupPolicy(group GroupConfig) (GroupConfig, error) {
	allowedCommands, err := normalizeCommandPatterns("allowedCommands", group.AllowedCommands)
	if err != nil {
		return GroupConfig{}, err
	}
	deniedCommands, err := normalizeCommandPatterns("deniedCommands", group.DeniedCommands)
	if err != nil {
		return GroupConfig{}, err
	}
	allowedTools, err := normalizeList("allowedTools", group.AllowedTools)
	if err != nil {
		return GroupConfig{}, err
	}
	deniedTools, err := normalizeList("deniedTools", group.DeniedTools)
	if err != nil {
		return GroupConfig{}, err
	}
	allowedPaths, err := normalizeList("allowedPaths", group.AllowedPaths)
	if err != nil {
		return GroupConfig{}, err
	}
	deniedPaths, err := normalizeList("deniedPaths", group.DeniedPaths)
	if err != nil {
		return GroupConfig{}, err
	}
	writePaths, err := normalizeList("writePaths", group.WritePaths)
	if err != nil {
		return GroupConfig{}, err
	}
	allowedDomains, err := normalizeList("allowedDomains", group.AllowedDomains)
	if err != nil {
		return GroupConfig{}, err
	}
	deniedDomains, err := normalizeList("deniedDomains", group.DeniedDomains)
	if err != nil {
		return GroupConfig{}, err
	}
	return GroupConfig{
		SystemPrompt:    group.SystemPrompt,
		MCP:             strings.TrimSpace(group.MCP),
		Skills:          strings.TrimSpace(group.Skills),
		PermissionMode:  strings.TrimSpace(group.PermissionMode),
		GroupPolicy:     strings.TrimSpace(group.GroupPolicy),
		AllowedCommands: allowedCommands,
		DeniedCommands:  deniedCommands,
		AllowedTools:    allowedTools,
		DeniedTools:     deniedTools,
		AllowedPaths:    allowedPaths,
		DeniedPaths:     deniedPaths,
		WritePaths:      writePaths,
		AllowedDomains:  allowedDomains,
		DeniedDomains:   deniedDomains,
	}, nil
}

func applyEnv(cfg *Config) {
	if v := os.Getenv("FX_LARK_APP_ID"); v != "" {
		cfg.AppID = v
	}
	if v := os.Getenv("FX_LARK_APP_SECRET"); v != "" {
		cfg.AppSecret = v
	}
	if v := os.Getenv("FX_LARK_DOMAIN"); v != "" {
		cfg.Domain = v
	}
	if v := os.Getenv("FX_LARK_WORKSPACE"); v != "" {
		cfg.Workspace = v
	}
	if v := os.Getenv("FX_LARK_PERMISSION_MODE"); v != "" {
		cfg.PermissionMode = v
	}
	if v := os.Getenv("FX_LARK_GROUP_POLICY"); v != "" {
		cfg.GroupPolicy = v
	}
	if v := os.Getenv("FX_LARK_FX_BIN"); v != "" {
		cfg.FXBin = v
	}
	if v := os.Getenv("FX_LARK_REACT_EMOJI"); v != "" {
		cfg.ReactEmoji = v
	}
	if v := os.Getenv("FX_LARK_QUESTION_TIMEOUT_SEC"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.QuestionTimeoutSec = n
		}
	}
	if v := os.Getenv("FX_LARK_STATE_PATH"); v != "" {
		cfg.StatePath = v
	}
	if v := os.Getenv("FX_LARK_DEBUG"); v == "1" || strings.EqualFold(v, "true") {
		cfg.Debug = true
	}
}

func safeAppName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "app"
	}
	return b.String()
}

func (c *Config) StreamingEnabled() bool {
	if c.Streaming == nil {
		return true
	}
	return *c.Streaming
}

func (c *Config) BaseURL() string {
	if c.Domain == DomainLark {
		return "https://open.larksuite.com"
	}
	return "https://open.feishu.cn"
}
