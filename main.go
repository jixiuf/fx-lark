package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"fx-lark/internal/bridge"
	"fx-lark/internal/caps"
	"fx-lark/internal/config"
	"fx-lark/internal/feishu"
	"fx-lark/internal/fxhook"
	"fx-lark/internal/skillhook"
	"fx-lark/internal/state"
)

const version = "0.1.0"

const rootUsage = `fx-lark — 把飞书机器人接到本机 fx 的桥接程序

用法:
  fx-lark <command> [flags]

Commands:
  init           生成包含所有默认字段的配置文件模板
  serve          启动飞书 ↔ fx 桥接
  chat           用所选应用（appId）的机器人主动发消息
  bot-info       查看机器人（appId）的 open_id，--all 列出全部应用
  topics         列出会话及话题根 ID（chat --root 的参数来源）
  list-mcp       列出 MCP servers 及当前启用状态
  list-skills    列出 skills 及当前启用状态
  hooks          安装/卸载 fx skill guard hook
  version        打印版本
  help [command] 显示帮助

通用 flags（serve / list-mcp / list-skills）:
  --config <path>       配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）
  --lark-appid <name>   选择 apps 中的应用（默认 default；也可填 appId）
  -h, --help            显示帮助

MCP / Skills 过滤语法（通过 config.toml 的 mcp / skills 字段配置，大小写不敏感）:
  all 或留空          全部启用（默认）
  none                全部禁用
  a,b                 只启用 a、b
  all,-a 或 -a        启用除 a 外的全部

示例:
  fx-lark init
  fx-lark serve
  fx-lark serve --lark-appid default
  fx-lark serve --lark-appid helper
  fx-lark list-mcp
  fx-lark list-skills
  fx-lark help list-mcp
  fx-lark hooks install
  fx-lark hooks uninstall
  fx-lark version

说明:
  MCP 的 "feishu" 是桥接内置的 ask_user 交互卡片 MCP；mcp = "none" 会一并禁用。
  skills 过滤通过 fx PreToolUse hook 拦截 skill / toolbox open 和技能目录直接访问实现：
    1. 运行 fx-lark hooks install 写入 ~/.fx/hooks.json 并启用 experimental.hooks
    2. 在运行 fx-lark 的工作区执行 fx hook trust 信任 hook
    3. 重启 fx-lark serve；已有会话建议发送 /new
  hook 使用 matcher "*" 覆盖所有工具，且不会隐藏 skill 目录/描述，也不是完整沙箱。
  allowedCommands / deniedCommands 可按全局或群配置限制 shell 命令（* 任意字符，? 单字符）：
    allowedCommands 非空时命令的每个命令段都必须匹配任一模式；deniedCommands 命中任一模式即拒绝（优先）。
    策略模式禁止 $()、反引号、进程替换；; && || | 会拆成多个命令段分别校验。
  allowedTools / deniedTools：工具级允许/拒绝列表，支持通配符和常见别名（如 bash/read/grep/glob/webfetch）。
  allowedPaths / deniedPaths / writePaths：文件类工具路径限制；支持相对 workspace、~、软链规范化；grep/glob 搜索目录内包含 deniedPath 时拒绝；glob 模式的 .. 逃逸会被拒绝；
    shell 检查 cwd、绝对路径、含 / 的相对路径、相对 cwd 存在的裸名字、file://、--opt=/path、-o/path 与重定向目标；路径策略下禁止 $ 与反引号展开。
  allowedDomains / deniedDomains：web_fetch 域名限制（支持 *.example.com）。
  admins：管理员 open_id（ou_ 开头）列表；其消息绕过 skills/工具/路径/域名/命令策略并按 mcp=all 加载 MCP。
    可在 app / 群级覆盖；群级 [] 关闭该群绕过。切换身份时会重置 fx 会话（上下文清空，工作区保留）。
  非管理员可由 Agent 调用 request_bypass（loopback MCP）发起审批卡片，仅 admins 点「允许」生效：
    restriction 取 all/skills/tools/paths/domains/commands；scope=topic 仅当前话题（内存），scope=group 写入
    ~/.fx-lark/bypasses.toml 重启仍生效；授权按发送者 open_id 生效，从下一条消息开始应用。
  toolbox run 会递归（最多 5 层）检查嵌套调用的工具、参数、命令与 skill。
  所有策略均通过 PreToolUse hook 执行，需要 fx-lark hooks install 和 fx hook trust。
  list-mcp / list-skills 会按 config.toml 中的 mcp / skills 显示启用状态。
  工作区 .mcp.json 不受 mcp 过滤；skills 过滤由 hook 对全局和工作区 skill 调用生效。
  修改过滤后请重启 serve 并对已有会话发送 /new。

配置与环境变量:
  ~/.fx-lark/config.toml（TOML；多行 system_prompt 用 """..."""）例如:
    allowedCommands = ["git *", "go test *"]   # 可选；空数组表示不限制
    deniedCommands = ["rm -rf *", "git push *"] # 可选；命中即拒绝
    allowedTools = ["skill", "toolbox", "read_file", "grep_files"] # 可选；非空时仅允许这些工具
    deniedTools = ["shell", "write_file", "edit_file", "web_fetch", "subagent"]
    allowedPaths = ["~/project"]                # 可选；文件类工具只能访问这些路径
    deniedPaths = ["~/.fx", "~/.fx-lark", "~/.agents"]
    writePaths = ["~/project/src"]              # 可选；写文件进一步限制
    allowedDomains = ["example.com", "*.example.com"] # 可选；web_fetch 域名白名单
    deniedDomains = ["localhost", "*.internal"]
    sessionIdleTimeoutSec = 172800   # 可选；fx acp 空闲回收秒数，默认 2 天，0 关闭

    [apps.default]
    appId = "cli_xxx"
    appSecret = "..."
    domain = "feishu"                 # feishu | lark
    admins = ["ou_your_open_id"]      # 可选；管理员消息绕过限制
    workspace = "~/proj-default"      # 可选；该应用的工作区（FX_LARK_WORKSPACE 优先）
    statePath = "~/.fx-lark/state-default.json" # 可选；该应用独立的会话绑定文件
    permissionMode = "auto"           # auto | ask | full-access
    groupPolicy = "mention"           # mention | open
    system_prompt = """桥接注入的完整系统提示（默认模板已写入飞书提示，可自由修改或清空）"""

    [apps.default.groups.oc_xxx]      # 按 chat_id 覆盖/追加，群聊和单聊都有 oc_ 开头 chat_id
    system_prompt = """该群的追加系统提示"""   # 追加到 app 级提示后
    mcp = "all"                       # all | none | a,b | all,-a；留空继承全局
    skills = "all"                    # all | none | a,b | all,-a；留空继承全局
    permissionMode = "auto"           # auto | ask | full-access；留空继承 app
    groupPolicy = "mention"           # mention | open；留空继承 app
    allowedCommands = ["go test *"]   # 覆盖全局 allowedCommands；[] 清空全局允许列表
    deniedCommands = ["curl *"]       # 覆盖全局 deniedCommands；[] 清空全局拒绝列表
    allowedTools = ["skill", "toolbox", "read_file"] # 覆盖全局 allowedTools；[] 清空
    deniedTools = ["shell", "write_file", "edit_file"]
    allowedPaths = ["~/project"]      # 覆盖全局 allowedPaths；[] 清空
    deniedPaths = ["~/.fx", "~/.fx-lark"]
    writePaths = ["~/project/src"]
    allowedDomains = ["docs.example.com"]
    deniedDomains = ["bad.example.com"]
    admins = ["ou_your_open_id"]      # 覆盖 app 级 admins；[] 关闭该群绕过
  permissionMode / groupPolicy / domain / workspace / statePath / system_prompt / groups 跟随各自 app 配置。
  groups 按 chat_id（oc_ 开头）覆盖 mcp / skills / permissionMode / groupPolicy / allowedCommands / deniedCommands / 工具路径域名策略 / admins，并追加 system_prompt。
  app 级 system_prompt 与 groups.<chat_id>.system_prompt 按顺序拼接，不是覆盖。
  groups 中留空的字段继承 app / 全局配置；其他未写字段同样继承。
  mcp / skills 过滤语法: all（默认）/ none / a,b / all,-a；只能通过 config.toml 配置。
  桥接不再自动附加隐藏的飞书默认提示；system_prompt 为空则不向 fx 追加 client 提示。
  fx 自身内置的系统提示无法通过 config 移除（ACP 仅支持 append）。
  --lark-appid 选择 apps 中的 key（默认 default），也可直接填 appId。
  FX_LARK_APP_ID / FX_LARK_APP_SECRET 可覆盖所选 app 的凭证。flag 优先级最高。
`

const initUsage = `用法:
  fx-lark init [flags]

生成包含所有默认字段（即使为空）的配置文件模板，方便手动编辑。
默认写入 ~/.fx-lark/config.toml（TOML）；文件已存在时不覆盖。
serve / list-mcp / list-skills 在配置文件不存在时也会自动生成默认配置。

Flags:
  --config <path>   目标配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）
  --force           覆盖已存在的配置文件
  -h, --help        显示帮助
`

const chatUsage = `用法:
  fx-lark chat [flags]

用配置中应用的机器人（appId 对应）主动发消息。机器人需要拥有相应
消息发送权限（单聊 im:message:send_as_bot 等）。

目标（三选一）:
  --root <id>      om_ 开头 = 话题根消息（在该话题内发送/注入）；
                   omt_ 开头 = 话题 ID（自动解析出根消息）
  --to <id>        ou_ 开头 = 给该用户发单聊；oc_ 开头 = 发到该群
  --admin          给配置的所有 admins（ou_ 列表）逐个发单聊

群内 @：文本消息中直接写 <at user_id="ou_xxx"></at> @ 指定成员，
或 <at user_id="all"></at> @ 所有人（需开放平台对应权限），标签原样透传。

内容:
  --text <text>    文本内容；省略或为 - 时从 stdin 读取（支持管道多行）

交给助手处理:
  --agent          与 --root 搭配：先把内容以机器人身份发到话题内作为记录，
                   再注入该话题绑定的 fx 会话触发助手，回复卡片跟随该消息；
                   不带 --agent 时仅以机器人身份发通知，不会触发助手
                   （飞书不会把机器人自己发的消息推回给机器人）
  --sender <ou_..> --agent 可选：注入消息的发送者 open_id；默认用该群第一个
                   admin（能力计划随之：管理员/绕过授权正常生效）
  --no-post        --agent 时跳过外发，只注入（话题内看不到提问内容）
  --timeout <sec>  --agent 等待处理的秒数（默认 600；超时退出会中断本轮）

Flags:
  --config <path>       配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）
  --lark-appid <name>   选择 apps 中的应用（默认 default；也可填 appId）
  -h, --help            显示帮助

示例:
  fx-lark chat --admin --text "部署完成"
  fx-lark chat --to ou_xxxxxxxx --text "今晚发布"
  fx-lark chat --to oc_xxxxxxxx --text "告警恢复"
  fx-lark chat --root om_xxxxxxxx --text "补充说明"
  fx-lark chat --root omt_xxxxxxxx --text "补充说明"
  echo "多行内容" | fx-lark chat --to ou_xxxxxxxx
  fx-lark chat --root om_xxx --agent --text "分析刚才的告警"
`

const botInfoUsage = `用法:
  fx-lark bot-info [flags]

查看机器人的 open_id（bot/v3/info）。
机器人的 open_id 可用于 <at user_id="..."></at> 在群里 @ 机器人、
以及区分多台机器人。输出格式: 应用名 <TAB> appId <TAB> open_id。

Flags:
  --config <path>       配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）
  --lark-appid <name>   选择 apps 中的应用（默认 default；也可填 appId）
  --all                 遍历配置中的所有应用，逐一列出
  -h, --help            显示帮助
`

const topicsUsage = `用法:
  fx-lark topics [flags]

列出桥接已绑定的会话及其话题根消息 ID（om_ 开头）。
话题根 ID 即 ` + "`fx-lark chat --root`" + ` 的参数；
` + "`chat --root <om_...>`" + ` 会把消息回复进该话题线程，` + "`--agent`" + ` 会把内容注入该话题的助手会话。

默认只列出有话题根的会话；--all-conv 列出全部（含单聊和无话题群会话）。

Flags:
  --config <path>       配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）
  --lark-appid <name>   选择 apps 中的应用（默认 default；决定读取哪个 statePath）
  --chat <oc_...>       只列出该群的会话
  --all-conv            列出全部会话（默认只列有话题根的）
  -h, --help            显示帮助

输出列: 话题根 ID <TAB> 群/会话 <TAB> fx 会话 ID <TAB> 最近更新时间
`

const serveUsage = `用法:
  fx-lark serve [flags]

启动飞书长连接，把消息交给本机 fx acp 处理。
不带 --lark-appid 时服务配置中的所有应用（每个应用一个独立的
长连接与会话队列，state 文件按应用隔离）；--lark-appid 只服务一个。

Flags:
  --config <path>       配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）
  --lark-appid <name>   只服务指定的应用（默认 default；也可填 appId）
  -h, --help            显示帮助
`

const listMCPUsage = `用法:
  fx-lark list-mcp [flags]

列出内置 feishu MCP、~/.fx/mcp.json 的 profile servers 和当前工作区 .mcp.json
的项目 servers，并按当前过滤显示 [x]/[ ] 启用状态。

Flags:
  --config <path>       配置文件路径（默认 ~/.fx-lark/config.toml）
  --lark-appid <name>   选择 apps 中的应用（默认 default）
  -h, --help            显示帮助
`

const listSkillsUsage = `用法:
  fx-lark list-skills [flags]

列出全局 skill 根及工作区项目 skills，并按当前过滤显示 [x]/[ ] 启用状态。
skills 过滤由 fx PreToolUse hook 在调用 skill / toolbox open 及直接访问技能目录时拦截（见 fx-lark hooks install）。

Flags:
  --config <path>       配置文件路径（默认 ~/.fx-lark/config.toml）
  --lark-appid <name>   选择 apps 中的应用（默认 default）
  -h, --help            显示帮助
`

const hooksUsage = `用法:
  fx-lark hooks install [flags]
  fx-lark hooks uninstall [flags]

install:
  把 fx-lark skill guard 合并写入 fx profile 的 hooks.json（默认 ~/.fx/hooks.json，
  或 $FX_HOME/hooks.json），并在 settings.json 中启用 experimental.hooks。
  安装后需要在运行 fx-lark 的工作区执行 fx hook trust 信任 hook。

uninstall:
  只移除 fx-lark skill guard hook，不删除其他 hooks。

skill guard:
  桥接为每个 fx acp 会话设置环境变量 FX_LARK_SKILLS_FILTER，以及可选策略环境变量
  FX_LARK_ALLOWED_COMMANDS / FX_LARK_DENIED_COMMANDS / FX_LARK_ALLOWED_TOOLS / FX_LARK_DENIED_TOOLS /
  FX_LARK_ALLOWED_PATHS / FX_LARK_DENIED_PATHS / FX_LARK_WRITE_PATHS /
  FX_LARK_ALLOWED_DOMAINS / FX_LARK_DENIED_DOMAINS（JSON 字符串数组）。
  hook 命令 fx-lark hook-skill-guard 以 matcher "*" 在 PreToolUse 阶段拦截所有工具，
  执行技能过滤、工具策略、路径策略、域名策略、shell 命令策略和 toolbox run 嵌套调用检查。

Flags:
  -h, --help            显示帮助
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, rootUsage)
		return 0
	}
	cmd := args[0]
	rest := args[1:]
	switch cmd {
	case "init":
		return runInit(rest, stdout, stderr)
	case "serve":
		return runServe(rest, stdout, stderr)
	case "chat":
		return runChat(rest, stdout, stderr)
	case "topics":
		return runTopics(rest, stdout, stderr)
	case "bot-info":
		return runBotInfo(rest, stdout, stderr)
	case "list-mcp":
		return runListMCP(rest, stdout, stderr)
	case "list-skills":
		return runListSkills(rest, stdout, stderr)
	case "hooks":
		return runHooks(rest, stdout, stderr)
	case "hook-skill-guard":
		return skillhook.Main()
	case "version":
		if code := parseSimpleHelp("version", rest, stdout, stderr, "用法:\n  fx-lark version\n"); code >= 0 {
			return code
		}
		fmt.Fprintln(stdout, "fx-lark "+version)
		return 0
	case "help", "-h", "--help":
		return runHelp(rest, stdout, stderr)
	}
	fmt.Fprintf(stderr, "未知命令: %s\n\n%s", cmd, rootUsage)
	return 2
}

// parseSimpleHelp handles -h/--help for flag-less commands; returns -1 when
// help was not requested.
func parseSimpleHelp(name string, args []string, stdout, stderr io.Writer, usage string) int {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			fmt.Fprint(stdout, usage)
			return 0
		}
	}
	if len(args) > 0 {
		fmt.Fprintf(stderr, "%s 不接受参数: %s\n\n%s", name, strings.Join(args, " "), usage)
		return 2
	}
	return -1
}

func runHelp(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, rootUsage)
		return 0
	}
	switch args[0] {
	case "init":
		fmt.Fprint(stdout, initUsage)
	case "serve":
		fmt.Fprint(stdout, serveUsage)
	case "chat":
		fmt.Fprint(stdout, chatUsage)
	case "topics":
		fmt.Fprint(stdout, topicsUsage)
	case "bot-info":
		fmt.Fprint(stdout, botInfoUsage)
	case "list-mcp":
		fmt.Fprint(stdout, listMCPUsage)
	case "list-skills":
		fmt.Fprint(stdout, listSkillsUsage)
	case "hooks":
		fmt.Fprint(stdout, hooksUsage)
	case "version":
		fmt.Fprint(stdout, "用法:\n  fx-lark version\n")
	case "help":
		fmt.Fprint(stdout, rootUsage)
	default:
		fmt.Fprintf(stderr, "未知命令: %s\n\n%s", args[0], rootUsage)
		return 2
	}
	return 0
}

type commonFlags struct {
	config    string
	larkAppID string
}

func (o *commonFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&o.config, "config", "", "配置文件路径")
	fs.StringVar(&o.larkAppID, "lark-appid", "", "选择 apps 中的应用")
}

func (o *commonFlags) parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("多余参数: %s", strings.Join(fs.Args(), " "))
	}
	return nil
}

func (o *commonFlags) loadConfig() (*config.Config, error) {
	cfg, err := config.Load(o.config, o.larkAppID)
	if err != nil {
		return nil, err
	}
	printConfigWarnings(cfg, os.Stderr)
	return cfg, nil
}

// printConfigWarnings surfaces migration notes from Load, such as removed
// top-level keys that are now ignored.
func printConfigWarnings(cfg *config.Config, stderr io.Writer) {
	for _, warning := range cfg.Warnings {
		fmt.Fprintf(stderr, "警告: %s\n", warning)
	}
}

func newFlagSet(name, usage string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	return fs
}

func wantsHelp(args []string) bool {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

func runInit(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprint(stdout, initUsage)
		return 0
	}
	fs := newFlagSet("init", initUsage, stderr)
	configPath := fs.String("config", "", "配置文件路径（默认 ~/.fx-lark/config.toml）")
	force := fs.Bool("force", false, "覆盖已存在的配置文件")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "参数错误: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "参数错误: 多余参数: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	path, err := config.WriteTemplate(*configPath, *force)
	if err != nil {
		fmt.Fprintf(stderr, "init: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "已生成配置模板: %s\n请填写 apps.default.appId / appSecret 等字段后运行 fx-lark serve\n", path)
	return 0
}

// serveTarget is one app instance of `fx-lark serve`.
type serveTarget struct {
	name string
	cfg  *config.Config
}

// resolveServeTargets resolves the apps a serve run should host: every
// configured app by default, or the one picked by --lark-appid. Apps whose
// config cannot load are reported and skipped. A config without a usable
// "default" app can still host its other apps, so all-apps mode falls back to
// listing app names instead of relying on the default-app selection.
func resolveServeTargets(configPath, larkAppID string, stderr io.Writer) ([]serveTarget, error) {
	cfg, loadErr := config.Load(configPath, larkAppID)
	if larkAppID != "" {
		if loadErr != nil {
			return nil, loadErr
		}
		return []serveTarget{{name: cfg.AppName, cfg: cfg}}, nil
	}
	var names []string
	if loadErr == nil {
		names = make([]string, 0, len(cfg.Apps))
		for name := range cfg.Apps {
			names = append(names, name)
		}
	} else {
		var err error
		if names, err = config.AppNames(configPath); err != nil || len(names) == 0 {
			return nil, loadErr
		}
	}
	sort.Strings(names)
	targets := make([]serveTarget, 0, len(names))
	for _, name := range names {
		appCfg, err := config.Load(configPath, name)
		if err != nil {
			fmt.Fprintf(stderr, "跳过应用 %s: %v\n", name, err)
			continue
		}
		printConfigWarnings(appCfg, stderr)
		targets = append(targets, serveTarget{name: appCfg.AppName, cfg: appCfg})
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("配置中没有可服务的应用")
	}
	return targets, nil
}

// acquireServeLock takes an exclusive machine-level flock on serve.lock so
// only one fx-lark serve runs per machine (duplicate serves mean duplicate
// Feishu long connections and state races). The kernel releases the lock when
// the holder exits or crashes, so no stale-lock cleanup is needed.
func acquireServeLock() (*os.File, error) {
	lockPath := config.ServeLockPath()
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return nil, fmt.Errorf("创建锁目录失败: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("创建锁文件 %s 失败: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("另一个 fx-lark serve 正在运行（锁: %s）；同一台机器只允许一个 serve 进程，请先停止旧进程再启动", lockPath)
	}
	f.Truncate(0)
	f.Seek(0, 0)
	fmt.Fprintf(f, "%d\n", os.Getpid())
	return f, nil
}

// serveOneApp runs one bridge instance (one Feishu long connection, its own
// conversations and state file) until ctx is canceled.
func serveOneApp(ctx context.Context, target serveTarget, stdout, stderr io.Writer) {
	logger := log.New(stderr, "fx-lark["+target.name+"] ", log.LstdFlags)
	store, err := state.Open(target.cfg.StatePathFor(target.name))
	if err != nil {
		// log.Fatalf would kill every other app's bridge with it; this app
		// stays down and the rest keep running.
		logger.Printf("state: %v（该应用未启动，其他应用继续运行）", err)
		return
	}
	fc := feishu.NewClient(target.cfg.AppID, target.cfg.AppSecret, target.cfg.BaseURL())
	b := bridge.New(target.cfg, fc, store, logger)

	logger.Printf("starting: app=%s (%s) domain=%s workspace=%s permission=%s group=%s streaming=%v mcp=%s skills=%s",
		target.cfg.AppID, target.cfg.AppName, target.cfg.Domain, target.cfg.Workspace,
		target.cfg.PermissionMode, target.cfg.GroupPolicy, target.cfg.StreamingEnabled(), target.cfg.MCP, target.cfg.Skills)

	if err := b.Run(ctx); err != nil && ctx.Err() == nil {
		logger.Printf("run: %v", err)
	}
	logger.Printf("stopped")
}

func runServe(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprint(stdout, serveUsage)
		return 0
	}
	fs := newFlagSet("serve", serveUsage, stderr)
	var configPath, larkAppID string
	fs.StringVar(&configPath, "config", "", "配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）")
	fs.StringVar(&larkAppID, "lark-appid", "", "只服务指定的应用（默认服务配置中的所有应用）")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "参数错误: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "参数错误: 多余参数: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	targets, err := resolveServeTargets(configPath, larkAppID, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 1
	}

	// One serve per machine: the lock guards the whole process and is held
	// until this function returns.
	lock, err := acquireServeLock()
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	defer lock.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	for _, target := range targets {
		wg.Add(1)
		go func(t serveTarget) {
			defer wg.Done()
			serveOneApp(ctx, t, stdout, stderr)
		}(target)
	}
	wg.Wait()
	fmt.Fprintln(stdout, "stopped")
	return 0
}

// marshalTextContent encodes a text message; HTML characters such as the
// <at ...> mention tags stay verbatim instead of \u003c escapes.
func marshalTextContent(text string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]string{"text": text}); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

type chatOptions struct {
	config    string
	larkAppID string
	to        string
	root      string
	admin     bool
	agent     bool
	sender    string
	timeout   int
	text      string
}

// runChat implements `fx-lark chat`: send a message as the selected app's bot
// to an admin, a user, a chat, or into an existing topic thread.
func runChat(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprint(stdout, chatUsage)
		return 0
	}
	fs := newFlagSet("chat", chatUsage, stderr)
	opts := &chatOptions{}
	fs.StringVar(&opts.config, "config", "", "配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）")
	fs.StringVar(&opts.larkAppID, "lark-appid", "", "选择 apps 中的应用（默认 default；也可填 appId）")
	fs.StringVar(&opts.to, "to", "", "目标：ou_ 开头 = 给该用户发单聊；oc_ 开头 = 发到该群")
	fs.StringVar(&opts.root, "root", "", "话题根消息 ID（om_）或话题 ID（omt_，自动解析），在该话题内发送/注入")
	fs.BoolVar(&opts.admin, "admin", false, "发给配置的所有 admins（单聊）")
	fs.BoolVar(&opts.agent, "agent", false, "把内容交给该话题绑定的助手会话处理（需与 --root 搭配）")
	fs.StringVar(&opts.sender, "sender", "", "--agent 可选：注入消息的发送者 open_id；默认用该群第一个 admin")
	fs.IntVar(&opts.timeout, "timeout", 600, "--agent 等待助手完成处理的秒数")
	fs.StringVar(&opts.text, "text", "", "文本内容；省略或为 - 时从 stdin 读取")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "参数错误: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "参数错误: 多余参数: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if opts.agent && opts.root == "" {
		fmt.Fprintln(stderr, "--agent 需要 --root <om_|omt_> 指定要注入的话题")
		return 2
	}
	if opts.sender != "" && !opts.agent {
		fmt.Fprintln(stderr, "--sender 仅与 --agent 搭配使用")
		return 2
	}

	targets := 0
	if opts.to != "" {
		targets++
	}
	if opts.root != "" {
		targets++
	}
	if opts.admin {
		targets++
	}
	if targets != 1 {
		fmt.Fprintln(stderr, "目标只能指定一个：--to / --root / --admin")
		return 2
	}

	text := strings.TrimSpace(opts.text)
	if text == "" || opts.text == "-" {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			fmt.Fprintf(stderr, "读取 stdin 失败: %v\n", err)
			return 1
		}
		text = strings.TrimSpace(string(data))
	}
	if text == "" {
		fmt.Fprintln(stderr, "缺少消息内容：用 --text 提供或通过 stdin 输入")
		return 2
	}

	cfg, err := config.Load(opts.config, opts.larkAppID)
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 1
	}

	content, err := marshalTextContent(text)
	if err != nil {
		fmt.Fprintf(stderr, "编码消息失败: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fc := feishu.NewClient(cfg.AppID, cfg.AppSecret, cfg.BaseURL())

	if opts.agent {
		root, err := resolveTopicRoot(ctx, fc, opts.root)
		if err != nil {
			fmt.Fprintf(stderr, "解析话题失败: %v\n", err)
			return 1
		}
		return runChatAgent(opts, cfg, fc, root, text, stdout, stderr)
	}

	send := func(receiveIDType, receiveID string) int {
		messageID, err := fc.Send(ctx, receiveIDType, receiveID, "text", string(content))
		if err != nil {
			fmt.Fprintf(stderr, "发送到 %s 失败: %v\n", receiveID, err)
			return 1
		}
		fmt.Fprintf(stdout, "已发送到 %s: %s\n", receiveID, messageID)
		return 0
	}

	switch {
	case opts.root != "":
		root, err := resolveTopicRoot(ctx, fc, opts.root)
		if err != nil {
			fmt.Fprintf(stderr, "解析话题失败: %v\n", err)
			return 1
		}
		messageID, err := fc.Reply(ctx, root, "text", string(content))
		if err != nil {
			fmt.Fprintf(stderr, "发送到话题 %s 失败: %v\n", root, err)
			return 1
		}
		fmt.Fprintf(stdout, "已发送到话题 %s: %s\n", root, messageID)
		return 0
	case opts.admin:
		admins := cfg.AdminsForChat("")
		if len(admins) == 0 {
			fmt.Fprintln(stderr, "配置中未设置 admins，无法使用 --admin")
			return 1
		}
		code := 0
		for _, admin := range admins {
			if send("open_id", admin) != 0 {
				code = 1
			}
		}
		return code
	default:
		switch {
		case strings.HasPrefix(opts.to, "ou_"):
			return send("open_id", opts.to)
		case strings.HasPrefix(opts.to, "oc_"):
			return send("chat_id", opts.to)
		default:
			fmt.Fprintln(stderr, "--to 需要 ou_ 开头（单聊用户）或 oc_ 开头（群聊）的 ID")
			return 2
		}
	}
}

// runBotInfo implements `fx-lark bot-info`: print the bot open_id of the
// selected app, or of every configured app with --all.
func runBotInfo(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprint(stdout, botInfoUsage)
		return 0
	}
	fs := newFlagSet("bot-info", botInfoUsage, stderr)
	var configPath, larkAppID string
	var all bool
	fs.StringVar(&configPath, "config", "", "配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）")
	fs.StringVar(&larkAppID, "lark-appid", "", "选择 apps 中的应用（默认 default；也可填 appId）")
	fs.BoolVar(&all, "all", false, "遍历配置中的所有应用，逐一列出")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "参数错误: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "参数错误: 多余参数: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	cfg, err := config.Load(configPath, larkAppID)
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 1
	}

	type appEntry struct {
		name   string
		appID  string
		secret string
	}
	entries := make([]appEntry, 0, 1)
	if all {
		names := make([]string, 0, len(cfg.Apps))
		for name := range cfg.Apps {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			app := cfg.Apps[name]
			entries = append(entries, appEntry{name: name, appID: app.AppID, secret: app.AppSecret})
		}
	} else {
		entries = append(entries, appEntry{name: cfg.AppName, appID: cfg.AppID, secret: cfg.AppSecret})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code := 0
	rows := make([][]string, 0, len(entries))
	for _, entry := range entries {
		fc := feishu.NewClient(entry.appID, entry.secret, cfg.BaseURL())
		openID, err := fc.BotOpenID(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "%s (%s): 获取 open_id 失败: %v\n", entry.name, entry.appID, err)
			code = 1
			continue
		}
		rows = append(rows, []string{entry.name, entry.appID, openID})
	}
	fmt.Fprint(stdout, renderTable([]string{"应用", "appId", "open_id"}, rows))
	return code
}

// displayWidth returns the terminal column width of s: CJK and other wide
// runes count as two columns.
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r > 0x2E7F {
			w += 2
		} else {
			w++
		}
	}
	return w
}

// renderTable renders a header and rows as space-aligned columns sized by
// display width, separated by two spaces.
func renderTable(header []string, rows [][]string) string {
	cols := make([][]string, 0, len(rows)+1)
	cols = append(cols, header)
	cols = append(cols, rows...)
	widths := make([]int, len(header))
	for _, row := range cols {
		for i, cell := range row {
			if i < len(widths) && displayWidth(cell) > widths[i] {
				widths[i] = displayWidth(cell)
			}
		}
	}
	var b strings.Builder
	for _, row := range cols {
		var line strings.Builder
		for i, cell := range row {
			line.WriteString(cell)
			if i < len(widths) {
				line.WriteString(strings.Repeat(" ", widths[i]-displayWidth(cell)+2))
			}
		}
		b.WriteString(strings.TrimRight(line.String(), " "))
		b.WriteString("\n")
	}
	return b.String()
}

// runTopics implements `fx-lark topics`: list conversation bindings and their
// topic root message ids, which feed `fx-lark chat --root`.
func runTopics(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprint(stdout, topicsUsage)
		return 0
	}
	fs := newFlagSet("topics", topicsUsage, stderr)
	var configPath, larkAppID, chatFilter string
	var allConv bool
	fs.StringVar(&configPath, "config", "", "配置文件路径（默认 ~/.fx-lark/config.toml 或 FX_LARK_CONFIG）")
	fs.StringVar(&larkAppID, "lark-appid", "", "选择 apps 中的应用（默认 default；决定读取哪个 statePath）")
	fs.StringVar(&chatFilter, "chat", "", "只列出该群的会话（oc_ 开头）")
	fs.BoolVar(&allConv, "all-conv", false, "列出全部会话（默认只列有话题根的）")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "参数错误: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "参数错误: 多余参数: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if chatFilter != "" && !strings.HasPrefix(chatFilter, "oc_") {
		fmt.Fprintln(stderr, "--chat 需要 oc_ 开头的 chat_id")
		return 2
	}
	cfg, err := config.Load(configPath, larkAppID)
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 1
	}

	header := []string{"话题根 ID", "群/会话", "fx 会话 ID", "归属应用", "最近更新"}
	rows := make([][]string, 0)
	for _, entry := range scanAppStates(cfg) {
		conv := entry.Conv
		if !allConv && conv.TopicRootID == "" {
			continue
		}
		// Conversation keys look like group:oc_x[:thread:om_root] or p2p:ou_x.
		chatID := ""
		if parts := strings.Split(entry.Key, ":"); len(parts) >= 2 {
			chatID = parts[1]
		}
		if chatFilter != "" && chatID != chatFilter {
			continue
		}
		updated := "-"
		if conv.UpdatedAt > 0 {
			updated = time.UnixMilli(conv.UpdatedAt).Format("2006-01-02 15:04:05")
		}
		app := conv.App
		if app == "" {
			app = entry.App
		}
		rows = append(rows, []string{conv.TopicRootID, chatID, conv.SessionID, app, updated})
	}
	fmt.Fprint(stdout, renderTable(header, rows))
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "（无匹配会话）")
	}
	return 0
}

// runChatAgent injects the text into a fresh fx session inside this process
// (as if the sender had typed it in Feishu) and waits for the turn to finish.
// The prompt text is first posted into the topic as the selected app's bot; the
// agent's response card follows it. The fresh session shares nothing with a
// running serve, so there is no cross-process state or fx session contention;
// thread history is fetched and attached to the prompt as background context.
func runChatAgent(opts *chatOptions, cfg *config.Config, fc *feishu.Client, root, text string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rootInfo, err := fc.GetMessage(ctx, root)
	if err != nil {
		fmt.Fprintf(stderr, "获取话题根消息 %s 失败: %v\n", root, err)
		return 1
	}
	chatID := rootInfo.ChatID
	if chatID == "" {
		fmt.Fprintf(stderr, "无法从根消息确定所属群的 chat_id\n")
		return 1
	}
	sender := strings.TrimSpace(opts.sender)
	if sender == "" {
		if admins := cfg.AdminsForChat(chatID); len(admins) > 0 {
			sender = admins[0]
		}
	}

	// Post the prompt text into the thread as the selected app's bot; the
	// agent's response card anchors on this message. On failure fall back to
	// anchoring on the topic root.
	anchor := root
	postCtx, cancelPost := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelPost()
	content, err := marshalTextContent(text)
	if err != nil {
		fmt.Fprintf(stderr, "编码消息失败: %v\n", err)
		return 1
	}
	if messageID, err := fc.Reply(postCtx, root, "text", content); err != nil {
		fmt.Fprintf(stderr, "外发提问内容到话题失败（继续注入，回复将直接跟随话题根消息）: %v\n", err)
	} else {
		anchor = messageID
	}

	// Thread history as background context for the fresh session.
	var contextLines []string
	if rootInfo.ThreadID != "" {
		if msgs, err := fc.GetThreadMessages(ctx, rootInfo.ThreadID, 20); err == nil {
			for _, m := range msgs {
				if m.Deleted || m.MsgType != "text" || m.MessageID == anchor {
					continue
				}
				if t := extractTextContent(m.Content); t != "" {
					contextLines = append(contextLines, "- "+t)
				}
			}
		}
	}
	prompt := text
	if len(contextLines) > 0 {
		prompt = "[话题上下文（最近消息）]\n" + strings.Join(contextLines, "\n") + "\n\n" + text
	}

	// Run the turn in a fresh fx session with a throwaway state store: nothing
	// is shared with a running serve's sessions or state file.
	tmpDir, err := os.MkdirTemp("", "fx-lark-chat-agent-")
	if err != nil {
		fmt.Fprintf(stderr, "创建临时目录失败: %v\n", err)
		return 1
	}
	defer os.RemoveAll(tmpDir)
	ephStore, err := state.Open(filepath.Join(tmpDir, "state.json"))
	if err != nil {
		fmt.Fprintf(stderr, "state: %v\n", err)
		return 1
	}
	msg := &feishu.Message{
		MessageID:    anchor,
		ChatID:       chatID,
		ChatType:     "group",
		RootID:       root,
		SenderOpenID: sender,
		SenderType:   "user",
		MsgType:      "text",
		Content:      content,
	}
	logger := log.New(stderr, "fx-lark chat ", log.LstdFlags)
	b := bridge.New(cfg, fc, ephStore, logger)
	if err := b.InitErr(); err != nil {
		fmt.Fprintf(stderr, "bridge: %v\n", err)
		return 1
	}
	b.UseContext(context.Background())
	key := feishu.ConversationKey(msg)
	base := b.CompletedTurns(key)
	if _, err := b.InjectUserPrompt(msg, prompt); err != nil {
		fmt.Fprintf(stderr, "注入会话失败: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "已注入话题会话（全新会话，发送者 %s），回复将以 %s 的机器人身份流式发送到话题 %s\n", sender, cfg.AppName, root)
	timeout := time.Duration(opts.timeout) * time.Second
	if opts.timeout <= 0 {
		timeout = 10 * time.Minute
	}
	if !b.WaitTurns(key, base, timeout) {
		fmt.Fprintf(stderr, "等待超时（%s）：本轮仍在处理，CLI 退出将中断本轮\n", timeout)
		return 1
	}
	fmt.Fprintln(stdout, "处理完成")
	return 0
}

// extractTextContent extracts the text field of a text-message content JSON.
func extractTextContent(content string) string {
	var m map[string]string
	if err := json.Unmarshal([]byte(content), &m); err != nil {
		return ""
	}
	return strings.TrimSpace(m["text"])
}

// resolveTopicRoot turns a topic root message id (om_) or a thread id (omt_)
// into the root message id used for replies and session anchoring.
func resolveTopicRoot(ctx context.Context, fc *feishu.Client, id string) (string, error) {
	switch {
	case strings.HasPrefix(id, "om_"):
		return id, nil
	case strings.HasPrefix(id, "omt_"):
		info, err := fc.GetThreadRootMessage(ctx, id)
		if err != nil {
			return "", err
		}
		if info.Deleted {
			return "", fmt.Errorf("话题根消息已被撤回")
		}
		return info.MessageID, nil
	default:
		return "", fmt.Errorf("--root 需要 om_（话题根消息）或 omt_（话题 ID）开头")
	}
}

// findConversationByTopicRoot locates the conversation bound to a topic root
// message; returns the conversation key and its chat id.
func findConversationByTopicRoot(store *state.Store, rootID string) (string, string) {
	for key, conv := range store.List() {
		if conv.TopicRootID == rootID {
			chatID := ""
			if parts := strings.Split(key, ":"); len(parts) >= 2 {
				chatID = parts[1]
			}
			return key, chatID
		}
	}
	return "", ""
}

// appStateRow is one conversation binding from any configured app's state file.
type appStateRow struct {
	App  string
	Key  string
	Conv state.Conversation
}

// scanAppStates lists every configured app's conversation bindings, newest
// activity first. Used by `fx-lark topics` to cover all apps' state files.
func scanAppStates(cfg *config.Config) []appStateRow {
	var out []appStateRow
	names := make([]string, 0, len(cfg.Apps))
	for name := range cfg.Apps {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		store, err := state.Open(cfg.StatePathFor(name))
		if err != nil {
			continue
		}
		for key, conv := range store.List() {
			out = append(out, appStateRow{App: name, Key: key, Conv: conv})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Conv.UpdatedAt > out[j].Conv.UpdatedAt
	})
	return out
}

func runListMCP(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprint(stdout, listMCPUsage)
		return 0
	}
	var opts commonFlags
	fs := newFlagSet("list-mcp", listMCPUsage, stderr)
	opts.register(fs)
	if err := opts.parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "参数错误: %v\n", err)
		return 2
	}
	cfg, err := opts.loadConfig()
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 1
	}
	printMCP(stdout, cfg)
	return 0
}

func runListSkills(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		fmt.Fprint(stdout, listSkillsUsage)
		return 0
	}
	var opts commonFlags
	fs := newFlagSet("list-skills", listSkillsUsage, stderr)
	opts.register(fs)
	if err := opts.parse(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "参数错误: %v\n", err)
		return 2
	}
	cfg, err := opts.loadConfig()
	if err != nil {
		fmt.Fprintf(stderr, "config: %v\n", err)
		return 1
	}
	printSkills(stdout, cfg)
	return 0
}

func runHooks(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || wantsHelp(args) && (len(args) == 1 || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, hooksUsage)
		return 0
	}
	sub := args[0]
	rest := args[1:]
	if wantsHelp(rest) {
		fmt.Fprint(stdout, hooksUsage)
		return 0
	}
	if len(rest) > 0 {
		fmt.Fprintf(stderr, "参数错误: hooks %s 不接受参数: %s\n", sub, strings.Join(rest, " "))
		return 2
	}
	profileDir := fxhook.ProfileDir()
	switch sub {
	case "install":
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "hooks install: %v\n", err)
			return 1
		}
		hookPath, settingsPath, err := fxhook.Install(profileDir, exe)
		if err != nil {
			fmt.Fprintf(stderr, "hooks install: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "已安装 skill guard hook: %s\n已启用 experimental.hooks: %s\n", hookPath, settingsPath)
		fmt.Fprintln(stdout, "下一步：在运行 fx-lark 的工作区执行 `fx hook trust`，然后重启 fx-lark serve。")
		return 0
	case "uninstall":
		hookPath, changed, err := fxhook.Uninstall(profileDir)
		if err != nil {
			fmt.Fprintf(stderr, "hooks uninstall: %v\n", err)
			return 1
		}
		if changed {
			fmt.Fprintf(stdout, "已移除 skill guard hook: %s\n", hookPath)
		} else {
			fmt.Fprintf(stdout, "未找到已安装的 skill guard hook: %s\n", hookPath)
		}
		return 0
	default:
		fmt.Fprintf(stderr, "未知 hooks 子命令: %s\n\n%s", sub, hooksUsage)
		return 2
	}
}

func printMCP(w io.Writer, cfg *config.Config) {
	filter := caps.Parse(cfg.MCP)
	servers, notes := caps.ListMCP(config.HomeDir(), cfg.Workspace)
	fmt.Fprintf(w, "MCP servers (filter: %s):\n", filter.String())
	for _, server := range servers {
		enabled := server.Source == "workspace" || filter.Allows(server.Name)
		mark := "[ ]"
		if enabled {
			mark = "[x]"
		}
		scope := server.Source
		if server.Source == "workspace" {
			scope += ", unfiltered"
		}
		target := server.Target
		if server.Transport != "" {
			target = server.Transport + ": " + target
		}
		if target == "" {
			target = "-"
		}
		fmt.Fprintf(w, "  %s %-24s %-22s %s\n", mark, server.Name, scope, strings.TrimSpace(target))
	}
	for _, note := range notes {
		fmt.Fprintf(w, "  ! %s\n", note)
	}
}

func printSkills(w io.Writer, cfg *config.Config) {
	filter := caps.Parse(cfg.Skills)
	skills := caps.DiscoverSkills(config.HomeDir(), cfg.Workspace)
	fmt.Fprintf(w, "Skills (filter: %s):\n", filter.String())
	if len(skills) == 0 {
		fmt.Fprintln(w, "  (none found)")
		return
	}
	for _, skill := range skills {
		enabled := skill.Workspace || filter.AllowsAny(skill.Name, skill.DirName)
		mark := "[ ]"
		if enabled {
			mark = "[x]"
		}
		name := skill.Name
		if skill.DirName != "" && !strings.EqualFold(skill.Name, skill.DirName) {
			name += " (" + skill.DirName + ")"
		}
		scope := "global"
		if skill.Workspace {
			scope = "workspace, unfiltered"
		}
		fmt.Fprintf(w, "  %s %-30s %-22s %s\n", mark, name, scope, skill.Path)
	}
}
