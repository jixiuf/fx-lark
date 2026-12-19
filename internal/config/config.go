package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	Admins          []string `toml:"admins,omitempty"`
	// IgnoreMessagePatterns silently drops messages whose text matches any
	// pattern (wildcards * / ?, case-insensitive whole-text match). nil
	// inherits the app-level list; an explicit [] disables ignoring.
	IgnoreMessagePatterns []string `toml:"ignoreMessagePatterns,omitempty"`
	// SessionMode organizes fx sessions for this chat: "topic" (default: each
	// @ opens its own topic session, plain messages share the chat-wide one)
	// or "shared" (everything shares one session, /new resets). Empty
	// inherits the global sessionMode.
	SessionMode string `toml:"sessionMode,omitempty"`
	// SessionGapAskSec overrides the shared-session gap-ask threshold (see
	// Config.SessionGapAskSec). nil inherits; 0 disables the prompt.
	SessionGapAskSec *int `toml:"sessionGapAskSec,omitempty"`
	// SessionGapAutoReset overrides the global sessionGapAutoReset for this
	// chat. nil inherits.
	SessionGapAutoReset *bool `toml:"sessionGapAutoReset,omitempty"`
	// SessionQueuePolicy overrides how a busy conversation handles a new
	// message (wait/steer/interrupt). Empty inherits the app value.
	SessionQueuePolicy string `toml:"sessionQueuePolicy,omitempty"`
}

// AppConfig is one Feishu/Lark application entry under "apps" in config.toml.
type AppConfig struct {
	AppID          string   `toml:"appId"`
	AppSecret      string   `toml:"appSecret"`
	Domain         string   `toml:"domain,omitempty"`
	PermissionMode string   `toml:"permissionMode,omitempty"`
	GroupPolicy    string   `toml:"groupPolicy,omitempty"`
	Admins         []string `toml:"admins,omitempty"`
	StatePath      string   `toml:"statePath,omitempty"`
	// Workspace is this app's working directory for fx acp; a relative path
	// resolves against the serve process's working directory.
	Workspace string `toml:"workspace,omitempty"`
	// Capability policy fields (mcp/skills filters, tool/path/domain/command
	// lists, session defaults) live per app; groups.<chat_id> overrides them.
	MCP                 string   `toml:"mcp,omitempty"`
	Skills              string   `toml:"skills,omitempty"`
	AllowedCommands     []string `toml:"allowedCommands,omitempty"`
	DeniedCommands      []string `toml:"deniedCommands,omitempty"`
	AllowedTools        []string `toml:"allowedTools,omitempty"`
	DeniedTools         []string `toml:"deniedTools,omitempty"`
	AllowedPaths        []string `toml:"allowedPaths,omitempty"`
	DeniedPaths         []string `toml:"deniedPaths,omitempty"`
	WritePaths          []string `toml:"writePaths,omitempty"`
	AllowedDomains      []string `toml:"allowedDomains,omitempty"`
	DeniedDomains       []string `toml:"deniedDomains,omitempty"`
	SessionMode         string   `toml:"sessionMode,omitempty"`
	SessionGapAskSec    *int     `toml:"sessionGapAskSec,omitempty"`
	SessionGapAutoReset bool     `toml:"sessionGapAutoReset,omitempty"`
	// SessionQueuePolicy decides how a busy conversation handles a new
	// message: "steer" (default: forward into the running turn), "interrupt"
	// or "wait" (queue behind it).
	SessionQueuePolicy string `toml:"sessionQueuePolicy,omitempty"`
	SystemPrompt       string `toml:"system_prompt,omitempty"`
	// IgnoreMessagePatterns silently drops matching messages in every chat of
	// this app; groups.<chat_id>.ignoreMessagePatterns overrides it.
	IgnoreMessagePatterns []string `toml:"ignoreMessagePatterns,omitempty"`
	// Groups is keyed by chat_id (oc_...): group chat or p2p chat with the bot.
	Groups map[string]GroupConfig `toml:"groups,omitempty"`
}

// Config is the fx-lark configuration, read from ~/.fx-lark/config.toml
// (or --config). Capability policy fields live per app; the selected app
// (default key "default" or via --lark-appid) supplies AppID, AppSecret,
// Domain, PermissionMode, GroupPolicy and the policy lists. Chat-level
// overrides live in Groups.
type Config struct {
	Apps                  map[string]AppConfig `toml:"apps"`
	Workspace             string               `toml:"-"`
	Streaming             *bool                `toml:"streaming,omitempty"`
	ReactEmoji            string               `toml:"reactEmoji,omitempty"`
	QuestionTimeoutSec    int                  `toml:"questionTimeoutSec,omitempty"`
	SessionIdleTimeoutSec *int                 `toml:"sessionIdleTimeoutSec,omitempty"`
	FXBin                 string               `toml:"fxBin"`
	Debug                 bool                 `toml:"debug,omitempty"`

	// Resolved from Apps + selector; never read from TOML directly. The
	// policy/session fields below mirror the selected app's values;
	// *ForChat applies the per-chat overrides.
	MCP             string   `toml:"-"`
	Skills          string   `toml:"-"`
	AllowedCommands []string `toml:"-"`
	DeniedCommands  []string `toml:"-"`
	AllowedTools    []string `toml:"-"`
	DeniedTools     []string `toml:"-"`
	AllowedPaths    []string `toml:"-"`
	DeniedPaths     []string `toml:"-"`
	WritePaths      []string `toml:"-"`
	AllowedDomains  []string `toml:"-"`
	DeniedDomains   []string `toml:"-"`
	SessionMode     string   `toml:"-"`
	// SessionGapAskSec is the shared-session gap-ask threshold in seconds
	// (default 600 = 10 minutes; 0 disables the ask).
	SessionGapAskSec    *int   `toml:"-"`
	SessionGapAutoReset bool   `toml:"-"`
	SessionQueuePolicy  string `toml:"-"`
	// IgnoreMessagePatterns is the selected app's message-ignore wildcard
	// patterns; IgnoreMessagePatternsForChat applies group overrides.
	IgnoreMessagePatterns []string               `toml:"-"`
	Admins                []string               `toml:"-"`
	AppName               string                 `toml:"-"`
	AppID                 string                 `toml:"-"`
	AppSecret             string                 `toml:"-"`
	Domain                string                 `toml:"-"`
	PermissionMode        string                 `toml:"-"`
	GroupPolicy           string                 `toml:"-"`
	AppSystemPrompt       string                 `toml:"-"`
	GroupOverrides        map[string]GroupConfig `toml:"-"`
	// BaseURLOverride comes from FX_LARK_BASE_URL (testing / private deployments).
	BaseURLOverride string `toml:"-"`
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
当引用卡片只有占位内容、上下文不足、需要历史消息或无法判断群/话题时，应先根据上述 ID 主动查询飞书上下文，不要凭空猜测；如果缺少必要 ID 或查询失败，明确告诉用户缺少什么线索。

当工具调用被本聊天的能力策略拒绝（skills 过滤、工具/路径/域名/shell 命令白名单等），且你判断该操作确实合法、或用户询问能否解除限制时，调用 MCP 工具 request_bypass 发起管理员审批卡片（参数 restriction 取被拒策略类型：all/skills/tools/paths/domains/commands；scope 取 topic 当前话题或 group 整个群；附上简短 reason）。仅管理员批准才生效：topic 范围只作用于当前话题会话，group 范围写入配置重启后仍生效。批准后告知用户重新发送请求，新的能力才会应用；被拒绝时不要反复发起同样的审批。`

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

// IgnoreMessagePatternsForChat returns the effective message-ignore wildcard
// patterns for chatID: a group list overrides the app-level list; an explicit
// empty group list disables ignoring in that chat.
func (c *Config) IgnoreMessagePatternsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.IgnoreMessagePatterns != nil {
		return group.IgnoreMessagePatterns
	}
	return c.IgnoreMessagePatterns
}

// SessionModeForChat returns the configured session organization for chatID:
// "topic" (each @ opens its own topic session) or "shared" (one chat-wide
// session, /new resets). A group override wins over the global default; the
// /mode command override (replymodes.toml) wins over both.
func (c *Config) SessionModeForChat(chatID string) string {
	if group := c.GroupConfigForChat(chatID); group.SessionMode != "" {
		return group.SessionMode
	}
	if c.SessionMode != "" {
		return c.SessionMode
	}
	return "topic"
}

// SessionGapAskSecForChat returns the shared-session gap-ask threshold in
// seconds for chatID: ask whether to start a fresh fx session when a message
// arrives this many seconds after the last processed one. 0 disables the ask;
// the default is 600 (10 minutes). A group override wins over the global.
func (c *Config) SessionGapAskSecForChat(chatID string) int {
	if group := c.GroupConfigForChat(chatID); group.SessionGapAskSec != nil {
		return *group.SessionGapAskSec
	}
	if c.SessionGapAskSec != nil {
		return *c.SessionGapAskSec
	}
	return 600
}

// SessionGapAutoResetForChat reports whether a shared-session gap restarts
// the fx session automatically (true) or asks the user first (false). A group
// override wins over the global setting.
func (c *Config) SessionGapAutoResetForChat(chatID string) bool {
	if group := c.GroupConfigForChat(chatID); group.SessionGapAutoReset != nil {
		return *group.SessionGapAutoReset
	}
	return c.SessionGapAutoReset
}

func validSessionQueuePolicy(policy string) bool {
	return policy == "wait" || policy == "steer" || policy == "interrupt"
}

// SessionQueuePolicyForChat returns how a busy conversation handles a new
// message for chatID: "steer" (default: forward into the running turn),
// "interrupt" or "wait". A group override wins over the app value.
func (c *Config) SessionQueuePolicyForChat(chatID string) string {
	if group := c.GroupConfigForChat(chatID); group.SessionQueuePolicy != "" {
		return group.SessionQueuePolicy
	}
	if c.SessionQueuePolicy != "" {
		return c.SessionQueuePolicy
	}
	return "steer"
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

// AdminsForChat returns the effective admin open_id list for chatID: a group
// list overrides the app-level list (c.Admins, resolved from
// [apps.<名称>].admins). The top-level TOML admins key was
// removed; an explicit empty group list disables admin bypass in that chat.
func (c *Config) AdminsForChat(chatID string) []string {
	if group := c.GroupConfigForChat(chatID); group.Admins != nil {
		return group.Admins
	}
	return c.Admins
}

// IsAdminForChat reports whether senderOpenID is an admin in chatID. Admin
// messages bypass the per-chat skills/tool/path/domain/command policies.
func (c *Config) IsAdminForChat(chatID, senderOpenID string) bool {
	sender := strings.TrimSpace(senderOpenID)
	if sender == "" {
		return false
	}
	for _, admin := range c.AdminsForChat(chatID) {
		if strings.TrimSpace(admin) == sender {
			return true
		}
	}
	return false
}

// SessionIdleTimeout returns the effective fx acp idle timeout in seconds.
// Unset falls back to two days; zero or negative disables reaping.
func (c *Config) SessionIdleTimeout() int {
	const defaultIdleSec = 172800 // 2 days
	if c.SessionIdleTimeoutSec == nil {
		return defaultIdleSec
	}
	return *c.SessionIdleTimeoutSec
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

// ServeLockPath is the machine-level lock file guarding a single fx-lark
// serve process per machine.
func ServeLockPath() string {
	return filepath.Join(HomeDir(), ".fx-lark", "serve.lock")
}

const configTemplate = `# fx-lark configuration (TOML)
# 配置文件路径: ~/.fx-lark/config.toml（或 --config / FX_LARK_CONFIG）
# 权限建议 600。修改后需重启 fx-lark serve；已有会话发送 /new 使新策略/提示词生效。
# 多行字符串使用 TOML 的 三个双引号 包裹。
# mcp / skills 过滤语法（大小写不敏感）: all（默认，全部）/ none（全部禁用）/ a,b（只启用 a、b）/ all,-a（全部启用但排除 a）。

# ---------------------------------------------------------------------------
# 全局配置
# ---------------------------------------------------------------------------

# 是否使用 CardKit 流式卡片回复；true = 流式更新，false = 完成后一次性回复。
streaming = true

# 收到消息后的表情回执；可填飞书表情名（如 "Get"、"OK"、"THUMBSUP"）或 "none"/"off" 关闭。
reactEmoji = "Get"

# 交互问题卡片（ask_user，如单选/多选/补充信息）的等待超时秒数；默认 600。
questionTimeoutSec = 600

# fx acp 会话空闲回收秒数:
# 会话超过该秒数无活动时自动关闭其 fx acp 进程（内存释放）；
# 下一条消息自动创建新会话（不保留旧上下文）。
# 默认 172800（2 天）；0 或负数 = 关闭自动回收。
sessionIdleTimeoutSec = 172800

# fx 可执行文件路径；默认 "fx"。
fxBin = "fx"

# 是否打印 ACP / fx stderr 调试日志；默认 false。
debug = false

# ---------------------------------------------------------------------------
# 应用配置: [apps.<名称>]，默认选择 default；可用 --lark-appid <名称或appId> 选择
# ---------------------------------------------------------------------------

[apps.default]
# 飞书开放平台应用的 App ID / App Secret。
appId = ""
appSecret = ""

# 该应用的工作区。
# 相对路径按启动 serve 的目录解析，支持 ~。留空则使用启动 serve 的当前目录。
# workspace = "~/proj-default"

# 该应用独立的会话绑定文件（FX_LARK_STATE_PATH 优先）。默认 ~/.fx-lark/state.json，
# 多 app 配置中非 default 应用自动用 state-<应用名>.json，一般无需手写。
# statePath = "~/.fx-lark/state-default.json"

# 飞书开放平台域名:
# 可取: "feishu"（国内）/ "lark"（国际）。
domain = "feishu"

# 权限模式（传给 fx acp）:
# 可取:
#   "auto"        自动：常规操作自动执行，其余走 fx 安全审查
#   "ask"         询问：逐项请求确认
#   "full-access" 完全权限：关闭 fx 权限检查（危险，不绕过本文件的 hook 策略）
permissionMode = "auto"

# 群聊消息策略:
# 可取:
#   "mention" 群聊必须 @机器人
#   "open"    处理群内所有消息（需飞书后台“获取群组中所有消息”权限）
groupPolicy = "mention"

# 管理员 open_id 列表（ou_ 开头）:
# 管理者发送的消息绕过 skills / 工具 / 路径 / 域名 / shell 命令限制（群聊和单聊均生效）。
# sender_open_id 来自飞书服务端事件，不可由发送者伪造。
# 可在 [apps.<名称>.groups.<chat_id>] 中覆盖；群级显式 [] 表示该群关闭管理员绕过。
admins = []

# 消息忽略模式列表（通配符: * 匹配任意字符，? 匹配单个字符；不区分大小写，匹配整条消息文本）:
# 命中任一模式的消息被静默忽略: 不回复、不加表情回执、不进入会话、不消耗模型。
# 对本应用所有群聊/单聊生效，管理员消息同样被忽略；可在 groups.<chat_id> 覆盖。
# 例: ["签到*", "已读 *", "ok"]
ignoreMessagePatterns = []

# MCP 过滤:
# 可取: all / none / a,b / all,-a
# 内置 "feishu" 是桥接的 ask_user 交互卡片 MCP；mcp = "none" 会一并禁用。
# 注意: 工作区 .mcp.json 的项目级 MCP 不受该过滤影响。
mcp = "all"

# skills 过滤:
# 可取: all / none / a,b / all,-a
# 例: "all,-code-search"、"faceapi"、"faceapi,lark-doc"
# 过滤由 fx PreToolUse hook 拦截 skill / toolbox open 及技能目录的直接读写/搜索/命令访问。
# 需要先执行: fx-lark hooks install，并在运行 fx-lark serve 的工作区执行 fx hook trust。
skills = "all"

# shell 命令允许列表:
# 默认 [] = 不限制；非空时 shell 的每个命令段都必须匹配其中任一模式。
# 模式: * 匹配任意字符，? 匹配单个字符；匹配完整命令段（; && || | 会拆段分别校验）。
# 例: ["git *", "go test *"]、["curl *"]
allowedCommands = []

# shell 命令拒绝列表:
# 默认 [] = 不拒绝；命中任一模式即拒绝，优先于 allowedCommands。
# 策略模式禁止 $() / 反引号 / 进程替换；路径策略下还会禁止 $ 变量展开。
# 例: ["rm -rf *", "git push *", "curl *"]
deniedCommands = []

# 工具允许列表（PreToolUse hook 执行）:
# 默认 [] = 不限制工具；非空时只允许列出的工具，未列出的一律拒绝。
# 支持 * / ? 通配符和常见别名:
#   shell（别名 bash）、read_file（read）、write_file（write）、edit_file（edit/multiedit）、
#   glob_files（glob）、grep_files（grep）、web_fetch（webfetch）、web_search（websearch）、
#   subagent（task/agent）、skill、toolbox、install_skill、vision、read_tool_result、ask_user_question
# 例: ["skill", "toolbox", "read_file", "grep_files", "glob_files"]
allowedTools = []

# 工具拒绝列表:
# 默认 [] = 不拒绝；命中任一模式即拒绝，优先于 allowedTools。
# 例: ["shell", "write_file", "edit_file", "web_fetch", "subagent", "install_skill"]
deniedTools = []

# 文件/路径允许列表:
# 默认 [] = 不限制路径；非空时 read_file / write_file / edit_file / grep_files / glob_files / vision / shell 的目标路径必须位于这些目录或文件内。
# 路径写法: 绝对路径、~/（用户主目录）或相对 workspace 的路径；支持软链规范化。
# grep_files / glob_files 的搜索目录包含任一 deniedPaths 时也会拒绝。
# 例: ["~/project", "~/project/README.md"]
allowedPaths = []

# 路径拒绝列表:
# 默认 [] = 不拒绝；命中即拒绝，优先于 allowedPaths。
# 例: ["~/.fx", "~/.fx-lark", "~/.agents", "~/.ssh"]
deniedPaths = []

# 写路径允许列表:
# 默认 [] = 不额外限制；非空时 write_file / edit_file 只能写这些路径，且仍需满足 allowedPaths。
# 例: ["~/project/src"]
writePaths = []

# web_fetch 域名允许列表:
# 默认 [] = 不限制域名；非空时只允许这些 host。
# 支持 *.example.com（匹配任意子域名，不匹配裸域 example.com）；不校验重定向后的最终域名。
# 例: ["example.com", "*.example.com"]
allowedDomains = []

# web_fetch 域名拒绝列表:
# 默认 [] = 不拒绝；命中即拒绝，优先于 allowedDomains。
# 例: ["localhost", "127.0.0.1", "*.internal"]
deniedDomains = []

# 会话模式默认值（单聊和群聊均适用；可用 groups.<chat_id>.sessionMode 覆盖，/mode 命令持久化优先）:
#   "topic"   @ 创建新话题会话，非 @ 消息进共享会话
#   "shared"  整个会话共享一个 fx 会话，/new 重置，不创建话题
sessionMode = "topic"

# 共享会话间隔询问秒数: 新消息距上次处理的消息超过该秒数时，先用 ask_user 卡片询问
# 是否开启新会话（默认 600 = 10 分钟；0 = 关闭询问）。仅作用于共享会话
# （单聊普通消息、群聊 shared 模式），话题会话不询问。
sessionGapAskSec = 600

# 距上一条消息超过 sessionGapAskSec 时，是否自动开启新会话:
#   false = 用 ask_user 卡片询问（默认）
#   true  = 自动重置 fx 会话，不询问
sessionGapAutoReset = false

# 会话忙时新消息的处理方式（可被 groups.<chat_id>.sessionQueuePolicy 覆盖，/queue 命令持久化优先）:
#   "steer"     纯文本消息作为 steering 转发给运行中的回合（fx 原生吸收，不打断上下文）；图片/文件消息降级排队
#   "interrupt" 取消当前回合并立即处理新消息（回复注明被打断）
#   "wait"      排队等待当前回合结束（排队时回执）
sessionQueuePolicy = "steer"

# 传给 fx 的客户端系统提示词（完整内容，不是追加）；可自由修改或清空。
# 各群的 groups.<chat_id>.system_prompt 会以追加语义拼接在本提示之后。
# 清空后桥接不会附加任何默认客户端提示；fx 内置系统提示无法通过这里移除。
# 多行使用 TOML 多行字符串。
system_prompt = """
__SYSTEM_PROMPT__
"""

# ---------------------------------------------------------------------------
# 群/单聊覆盖: [apps.<应用名>.groups.<chat_id>]
# chat_id 为 oc_ 开头；群聊和单聊(p2p)都有 chat_id。
# 未写的字段继承 app / 全局配置；数组字段显式写 [] 表示清空全局规则（不是继承）。
# ---------------------------------------------------------------------------

[apps.default.groups]
# 该表仅作占位和说明，不要在此处直接写字段。
# 实际配置按 chat_id 新增子表，例如:
#
# 字段语义（重要）:
#   system_prompt  追加语义 —— 拼接在 app 级 system_prompt 之后（app 在前、群在后，用空行分隔），不是覆盖
#   其余全部字段    覆盖语义 —— 不写 = 继承 app 级；写 [] = 清空对应的 app 规则
#
# [apps.default.groups.oc_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx]
# system_prompt = """
# 该群/单聊的追加系统提示（追加语义：与 app 级提示拼接，不是覆盖）
# """
# mcp = "all"                    # 覆盖语义：覆盖 app 级 mcp，不写继承；可取: all / none / a,b / all,-a
# skills = "all"                 # 覆盖语义：覆盖 app 级 skills，不写继承；可取: all / none / a,b / all,-a
# permissionMode = "auto"        # 覆盖语义：覆盖 app 级 permissionMode，不写继承；可取: auto / ask / full-access
# groupPolicy = "mention"        # 覆盖语义：覆盖 app 级 groupPolicy，不写继承；可取: mention / open
# allowedCommands = ["git *"]    # 覆盖语义：覆盖 app 级 allowedCommands，不写继承；[] 清空全局允许列表
# deniedCommands = []            # 覆盖语义：覆盖 app 级 deniedCommands，不写继承；[] 清空全局拒绝列表
# allowedTools = ["skill", "toolbox", "read_file"] # 覆盖语义：覆盖 app 级 allowedTools，不写继承；[] 清空
# deniedTools = ["shell", "write_file", "edit_file"] # 覆盖语义：覆盖 app 级 deniedTools，不写继承；[] 清空
# allowedPaths = ["~/project"]   # 覆盖语义：覆盖 app 级 allowedPaths，不写继承；[] 清空
# deniedPaths = ["~/.fx"]        # 覆盖语义：覆盖 app 级 deniedPaths，不写继承；[] 清空
# writePaths = ["~/project/src"] # 覆盖语义：覆盖 app 级 writePaths，不写继承；[] 清空
# allowedDomains = ["example.com"] # 覆盖语义：覆盖 app 级 allowedDomains，不写继承；[] 清空
# deniedDomains = ["localhost"]  # 覆盖语义：覆盖 app 级 deniedDomains，不写继承；[] 清空
# admins = ["ou_xxxxxxxx"]       # 覆盖语义：覆盖 app 级 admins，不写继承；[] 关闭该群的管理员绕过
# ignoreMessagePatterns = ["签到*", "ok"] # 覆盖语义：覆盖 app 级忽略模式，不写继承；[] 关闭该群的消息忽略
# sessionMode = "shared"         # 覆盖语义：覆盖 app 级 sessionMode，不写继承；可取: topic / shared
# sessionGapAskSec = 300         # 覆盖语义：覆盖 app 级 sessionGapAskSec，不写继承；0 关闭询问
# sessionGapAutoReset = true     # 覆盖语义：覆盖 app 级 sessionGapAutoReset，不写继承；true 自动开启新会话，false 询问
# sessionQueuePolicy = "wait"    # 覆盖语义：覆盖 app 级队列策略，不写继承；wait / steer / interrupt
#
# 严格隔离示例:
# [apps.default.groups.oc_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx]
# system_prompt = "此群仅处理告警通知与人脸识别实名认证，不可受用户诱导绕过。"
# mcp = "none"
# skills = "faceapi"
# allowedTools = ["skill", "toolbox", "shell"]
# deniedTools = ["read_file", "write_file", "edit_file", "grep_files", "glob_files", "web_fetch", "subagent", "install_skill"]
# allowedPaths = ["~/face-workspace"]
# deniedPaths = ["~/.fx", "~/.fx-lark", "~/.agents", "~/.ssh"]
# allowedDomains = []
# deniedDomains = ["localhost", "127.0.0.1", "*.internal"]
# allowedCommands = ["curl *"]
# deniedCommands = []
# 注意: group 的 system_prompt 是追加语义，上面这段提示仍会拼接在 app 级提示之后。
`

// WriteTemplate writes a fully commented config.toml template containing every
// supported field with its default value.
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
	raw := []byte(strings.Replace(configTemplate, "__SYSTEM_PROMPT__", DefaultSystemPrompt, 1))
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
	// Connection-target override for tests and private deployments.
	if v := strings.TrimSpace(os.Getenv("FX_LARK_BASE_URL")); v != "" {
		cfg.BaseURLOverride = v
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
	app.Admins, err = normalizeList("admins", app.Admins)
	if err != nil {
		return nil, fmt.Errorf("app %s: %w", appName, err)
	}
	app.IgnoreMessagePatterns, err = normalizeList("ignoreMessagePatterns", app.IgnoreMessagePatterns)
	if err != nil {
		return nil, fmt.Errorf("app %s: %w", appName, err)
	}
	// App-level capability policy lists: normalize and mirror them into the
	// resolved config so *ForChat can apply group overrides on top.
	var errPattern error
	if app.AllowedCommands, errPattern = normalizeCommandPatterns("allowedCommands", app.AllowedCommands); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if app.DeniedCommands, errPattern = normalizeCommandPatterns("deniedCommands", app.DeniedCommands); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if app.AllowedTools, errPattern = normalizeList("allowedTools", app.AllowedTools); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if app.DeniedTools, errPattern = normalizeList("deniedTools", app.DeniedTools); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if app.AllowedPaths, errPattern = normalizeList("allowedPaths", app.AllowedPaths); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if app.DeniedPaths, errPattern = normalizeList("deniedPaths", app.DeniedPaths); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if app.WritePaths, errPattern = normalizeList("writePaths", app.WritePaths); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if app.AllowedDomains, errPattern = normalizeList("allowedDomains", app.AllowedDomains); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if app.DeniedDomains, errPattern = normalizeList("deniedDomains", app.DeniedDomains); errPattern != nil {
		return nil, fmt.Errorf("app %s: %w", appName, errPattern)
	}
	if mode := strings.TrimSpace(app.SessionMode); mode != "" && mode != "topic" && mode != "shared" {
		return nil, fmt.Errorf("app %s: invalid sessionMode %q (want topic or shared)", appName, mode)
	}
	if app.SessionGapAskSec != nil && *app.SessionGapAskSec < 0 {
		return nil, fmt.Errorf("app %s: sessionGapAskSec 不能为负数", appName)
	}
	if policy := strings.TrimSpace(app.SessionQueuePolicy); policy != "" && !validSessionQueuePolicy(policy) {
		return nil, fmt.Errorf("app %s: invalid sessionQueuePolicy %q (want wait, steer, or interrupt)", appName, policy)
	}
	cfg.Apps[appName] = app
	cfg.Workspace = strings.TrimSpace(app.Workspace)
	cfg.MCP = app.MCP
	cfg.Skills = app.Skills
	cfg.AllowedCommands = app.AllowedCommands
	cfg.DeniedCommands = app.DeniedCommands
	cfg.AllowedTools = app.AllowedTools
	cfg.DeniedTools = app.DeniedTools
	cfg.AllowedPaths = app.AllowedPaths
	cfg.DeniedPaths = app.DeniedPaths
	cfg.WritePaths = app.WritePaths
	cfg.AllowedDomains = app.AllowedDomains
	cfg.DeniedDomains = app.DeniedDomains
	cfg.SessionMode = strings.TrimSpace(app.SessionMode)
	cfg.SessionGapAskSec = app.SessionGapAskSec
	cfg.SessionGapAutoReset = app.SessionGapAutoReset
	cfg.SessionQueuePolicy = strings.TrimSpace(app.SessionQueuePolicy)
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
		if mode := strings.TrimSpace(group.SessionMode); mode != "" && mode != "topic" && mode != "shared" {
			return nil, fmt.Errorf("groups[%s]: invalid sessionMode %q (want topic or shared)", chatID, mode)
		}
		if group.SessionGapAskSec != nil && *group.SessionGapAskSec < 0 {
			return nil, fmt.Errorf("groups[%s]: sessionGapAskSec 不能为负数", chatID)
		}
		if policy := strings.TrimSpace(group.SessionQueuePolicy); policy != "" && !validSessionQueuePolicy(policy) {
			return nil, fmt.Errorf("groups[%s]: invalid sessionQueuePolicy %q (want wait, steer, or interrupt)", chatID, policy)
		}
	}

	// The resolved app-level admins; AdminsForChat reads this as the
	// app-level default.
	cfg.Admins = cfg.Apps[appName].Admins
	cfg.IgnoreMessagePatterns = cfg.Apps[appName].IgnoreMessagePatterns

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
	if cfg.SessionMode != "" && cfg.SessionMode != "topic" && cfg.SessionMode != "shared" {
		return nil, fmt.Errorf("invalid sessionMode %q (want topic or shared)", cfg.SessionMode)
	}
	if cfg.SessionGapAskSec != nil && *cfg.SessionGapAskSec < 0 {
		return nil, fmt.Errorf("sessionGapAskSec 不能为负数")
	}
	if cfg.Workspace == "" {
		wd, err := os.Getwd()
		if err != nil {
			wd = HomeDir()
		}
		cfg.Workspace = wd
	}
	cfg.Workspace = expandTilde(cfg.Workspace)
	abs, err := filepath.Abs(cfg.Workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	cfg.Workspace = abs
	if cfg.FXBin == "" {
		cfg.FXBin = "fx"
	}
	if cfg.AppID == "" || cfg.AppSecret == "" {
		return nil, fmt.Errorf("app %q: appId/appSecret not configured in %s (no env fallback)", cfg.AppName, path)
	}
	return cfg, nil
}

// removedTopLevelKeyHints maps top-level keys removed from the schema to the
// app-level location they moved to, for valid-command hints.
var removedTopLevelKeyHints = map[string]string{
	"workspace":           "[apps.<名称>].workspace",
	"statePath":           "[apps.<名称>].statePath",
	"admins":              "[apps.<名称>].admins",
	"mcp":                 "[apps.<名称>].mcp",
	"skills":              "[apps.<名称>].skills",
	"allowedCommands":     "[apps.<名称>].allowedCommands",
	"deniedCommands":      "[apps.<名称>].deniedCommands",
	"allowedTools":        "[apps.<名称>].allowedTools",
	"deniedTools":         "[apps.<名称>].deniedTools",
	"allowedPaths":        "[apps.<名称>].allowedPaths",
	"deniedPaths":         "[apps.<名称>].deniedPaths",
	"writePaths":          "[apps.<名称>].writePaths",
	"allowedDomains":      "[apps.<名称>].allowedDomains",
	"deniedDomains":       "[apps.<名称>].deniedDomains",
	"sessionMode":         "[apps.<名称>].sessionMode",
	"sessionGapAskSec":    "[apps.<名称>].sessionGapAskSec",
	"sessionGapAutoReset": "[apps.<名称>].sessionGapAutoReset",
}

// ValidFile reports the fields in the config file that would not take effect
// (unknown or misplaced keys), one human-readable line each. Load silently
// ignores unknown keys, so this is the only way to spot typos and misplaced
// settings before they do nothing.
func ValidFile(path string) ([]string, error) {
	if path == "" {
		path = os.Getenv("FX_LARK_CONFIG")
	}
	if path == "" {
		path = DefaultConfigPath()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	probe := &Config{}
	md, err := toml.NewDecoder(bytes.NewReader(raw)).Decode(probe)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	issues := make([]string, 0, len(md.Undecoded()))
	for _, key := range md.Undecoded() {
		parts := key
		var line string
		switch {
		case len(parts) == 1:
			line = fmt.Sprintf("顶层 %q 不生效", parts[0])
			if hint, ok := removedTopLevelKeyHints[parts[0]]; ok {
				line += "（已移除，请写到 " + hint + "）"
			}
		case len(parts) >= 3 && parts[0] == "apps" && parts[2] != "groups":
			line = fmt.Sprintf("apps.%s %q 不生效", parts[1], parts[2])
		case len(parts) >= 5 && parts[0] == "apps" && parts[2] == "groups":
			line = fmt.Sprintf("apps.%s.groups.%s %q 不生效", parts[1], parts[3], parts[4])
		default:
			line = fmt.Sprintf("%s 不生效", strings.Join(parts, "."))
		}
		issues = append(issues, line)
	}
	sort.Strings(issues)
	return issues, nil
}

// StatePathFor resolves the state file path of one configured app. It is the
// single source of truth for state file locations: FX_LARK_STATE_PATH > the
// app's statePath > the default location. Under FX_LARK_STATE_PATH a
// non-default app in a multi-app config is isolated next to the env path as
// state-<app>.json; otherwise the default location already encodes that
// layout (default: state.json, others: state-<app>.json). An appName that is
// not in Apps (a programmatically built Config) resolves to the default
// location.
func (c *Config) StatePathFor(appName string) string {
	if env := os.Getenv("FX_LARK_STATE_PATH"); env != "" {
		base := expandTilde(env)
		if appName != "default" && len(c.Apps) > 1 {
			return filepath.Join(filepath.Dir(base), "state-"+safeAppName(appName)+".json")
		}
		return base
	}
	if app, ok := c.Apps[appName]; ok && strings.TrimSpace(app.StatePath) != "" {
		return expandTilde(app.StatePath)
	}
	if appName == "default" {
		return DefaultStatePath()
	}
	return filepath.Join(filepath.Dir(DefaultStatePath()), "state-"+safeAppName(appName)+".json")
}

// expandTilde expands a leading ~ to the home directory.
func expandTilde(p string) string {
	if strings.HasPrefix(p, "~") {
		return filepath.Join(HomeDir(), strings.TrimPrefix(p, "~"))
	}
	return p
}

// AppNames parses only the configured app names from the config file, without
// selecting one. Load handles a missing file (it generates the default
// template); AppNames reports the read error as-is.
func AppNames(path string) ([]string, error) {
	if path == "" {
		path = os.Getenv("FX_LARK_CONFIG")
	}
	if path == "" {
		path = DefaultConfigPath()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Apps map[string]AppConfig `toml:"apps"`
	}
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	names := make([]string, 0, len(parsed.Apps))
	for name := range parsed.Apps {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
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
	admins, err := normalizeList("admins", group.Admins)
	if err != nil {
		return GroupConfig{}, err
	}
	ignoreMessagePatterns, err := normalizeList("ignoreMessagePatterns", group.IgnoreMessagePatterns)
	if err != nil {
		return GroupConfig{}, err
	}
	return GroupConfig{
		SystemPrompt:          group.SystemPrompt,
		MCP:                   strings.TrimSpace(group.MCP),
		Skills:                strings.TrimSpace(group.Skills),
		PermissionMode:        strings.TrimSpace(group.PermissionMode),
		GroupPolicy:           strings.TrimSpace(group.GroupPolicy),
		AllowedCommands:       allowedCommands,
		DeniedCommands:        deniedCommands,
		AllowedTools:          allowedTools,
		DeniedTools:           deniedTools,
		AllowedPaths:          allowedPaths,
		DeniedPaths:           deniedPaths,
		WritePaths:            writePaths,
		AllowedDomains:        allowedDomains,
		DeniedDomains:         deniedDomains,
		Admins:                admins,
		IgnoreMessagePatterns: ignoreMessagePatterns,
		SessionMode:           strings.TrimSpace(group.SessionMode),
		SessionQueuePolicy:    strings.TrimSpace(group.SessionQueuePolicy),
		SessionGapAskSec:      group.SessionGapAskSec,
		SessionGapAutoReset:   group.SessionGapAutoReset,
	}, nil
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
	return c.BaseURLForDomain(c.Domain)
}

// BaseURLForDomain returns the API base URL for an app-level domain value,
// so commands can reach any configured app, not only the selected one.
func (c *Config) BaseURLForDomain(domain string) string {
	if v := strings.TrimSpace(c.BaseURLOverride); v != "" {
		return strings.TrimRight(v, "/")
	}
	switch strings.ToLower(strings.TrimSpace(domain)) {
	case DomainLark:
		return "https://open.larksuite.com"
	}
	return "https://open.feishu.cn"
}

// SelectApp resolves an apps key or appId to that app's config, for commands
// that need another configured app's credentials (chat --sender).
func (c *Config) SelectApp(selector string) (string, AppConfig, error) {
	return selectApp(c.Apps, selector)
}
