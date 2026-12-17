package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// GroupConfig holds per-chat prompt additions for one app. The map is keyed
// by Feishu chat_id (oc_...) and works for both group chats and p2p chats.
type GroupConfig struct {
	SystemPrompt string `json:"system_prompt,omitempty"`
}

// AppConfig is one Feishu/Lark application entry under "apps" in config.json.
type AppConfig struct {
	AppID          string `json:"appId"`
	AppSecret      string `json:"appSecret"`
	Domain         string `json:"domain,omitempty"`
	PermissionMode string `json:"permissionMode,omitempty"`
	GroupPolicy    string `json:"groupPolicy,omitempty"`
	SystemPrompt   string `json:"system_prompt,omitempty"`
	// Groups is keyed by chat_id (oc_...): group chat or p2p chat with the bot.
	Groups map[string]GroupConfig `json:"groups,omitempty"`
}

// Config is the fx-lark configuration. Values are read from
// ~/.fx-lark/config.json (or --config) and can be overridden by FX_LARK_*
// environment variables. The selected app (default key "default" or via
// --lark-appid) supplies AppID, AppSecret, Domain, PermissionMode and
// GroupPolicy.
type Config struct {
	Apps               map[string]AppConfig `json:"apps"`
	Workspace          string               `json:"workspace"`
	Streaming          *bool                `json:"streaming,omitempty"`
	ReactEmoji         string               `json:"reactEmoji,omitempty"`
	QuestionTimeoutSec int                  `json:"questionTimeoutSec,omitempty"`
	MCP                string               `json:"mcp,omitempty"`
	Skills             string               `json:"skills,omitempty"`
	FXBin              string               `json:"fxBin"`
	StatePath          string               `json:"statePath"`
	Debug              bool                 `json:"debug,omitempty"`

	// Resolved from Apps + selector/env; never read from JSON directly.
	AppName         string            `json:"-"`
	AppID           string            `json:"-"`
	AppSecret       string            `json:"-"`
	Domain          string            `json:"-"`
	PermissionMode  string            `json:"-"`
	GroupPolicy     string            `json:"-"`
	AppSystemPrompt string            `json:"-"`
	GroupPrompts    map[string]string `json:"-"`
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

// SystemPromptForChat returns the configured client system prompt for chatID:
// app-level system_prompt followed by the per-chat system_prompt, if any.
// The bridge appends no hidden default when these are empty.
func (c *Config) SystemPromptForChat(chatID string) string {
	var parts []string
	if p := strings.TrimSpace(c.AppSystemPrompt); p != "" {
		parts = append(parts, p)
	}
	if chatID != "" {
		if p := strings.TrimSpace(c.GroupPrompts[chatID]); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n\n")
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
	return filepath.Join(HomeDir(), ".fx-lark", "config.json")
}

func DefaultStatePath() string {
	return filepath.Join(HomeDir(), ".fx-lark", "state.json")
}

type templateGroup struct {
	SystemPrompt string `json:"system_prompt"`
}

type templateApp struct {
	AppID          string                   `json:"appId"`
	AppSecret      string                   `json:"appSecret"`
	Domain         string                   `json:"domain"`
	PermissionMode string                   `json:"permissionMode"`
	GroupPolicy    string                   `json:"groupPolicy"`
	SystemPrompt   string                   `json:"system_prompt"`
	Groups         map[string]templateGroup `json:"groups"`
}

type templateConfig struct {
	Apps               map[string]templateApp `json:"apps"`
	Workspace          string                 `json:"workspace"`
	Streaming          bool                   `json:"streaming"`
	ReactEmoji         string                 `json:"reactEmoji"`
	QuestionTimeoutSec int                    `json:"questionTimeoutSec"`
	MCP                string                 `json:"mcp"`
	Skills             string                 `json:"skills"`
	FXBin              string                 `json:"fxBin"`
	StatePath          string                 `json:"statePath"`
	Debug              bool                   `json:"debug"`
}

// WriteTemplate writes a config.json template that explicitly lists every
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
	tpl := templateConfig{
		Apps: map[string]templateApp{
			"default": {
				AppID:          "",
				AppSecret:      "",
				Domain:         DomainFeishu,
				PermissionMode: "auto",
				GroupPolicy:    "mention",
				SystemPrompt:   DefaultSystemPrompt,
				Groups:         map[string]templateGroup{},
			},
		},
		Workspace:          "",
		Streaming:          true,
		ReactEmoji:         "Get",
		QuestionTimeoutSec: 600,
		MCP:                "all",
		Skills:             "all",
		FXBin:              "fx",
		StatePath:          "~/.fx-lark/state.json",
		Debug:              false,
	}
	raw, err := json.MarshalIndent(tpl, "", "  ")
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')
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
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(cfg.Apps) == 0 {
		return nil, fmt.Errorf("%s: no apps configured; add \"apps\": {\"default\": {\"appId\": ..., \"appSecret\": ...}}", path)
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
	cfg.GroupPrompts = make(map[string]string, len(app.Groups))
	for chatID, group := range app.Groups {
		if prompt := strings.TrimSpace(group.SystemPrompt); prompt != "" {
			cfg.GroupPrompts[chatID] = prompt
		}
	}

	applyEnv(cfg)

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
	case "auto", "ask", "full-access", "yolo":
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
	if v := os.Getenv("FX_LARK_MCP"); v != "" {
		cfg.MCP = v
	}
	if v := os.Getenv("FX_LARK_SKILLS"); v != "" {
		cfg.Skills = v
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
