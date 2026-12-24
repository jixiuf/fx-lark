---
name: fx-lark-config
description: 配置和排查 fx-lark（飞书机器人桥接）的 ~/.fx-lark/config.toml。当用户要求修改 fx-lark 配置、新增/修改飞书应用或群聊策略、配置 mcp/skills 过滤、设置工具/路径/域名/shell 命令白名单或黑名单、忽略指定消息（ignoreMessagePatterns）、选择 workspace、配置 permissionMode/groupPolicy/system_prompt、生成默认配置、安装或信任 fx hook、检查某群可用能力、校验配置中不生效的字段（fx-lark valid）、用 fx-lark chat 发消息时使用。覆盖关键词：fx-lark、fx-lark serve、fx-lark init、fx-lark valid、fx-lark chat、fx-lark bot-info、config.toml、apps.default、groups、chat_id、oc_、allowedCommands、deniedCommands、allowedTools、deniedTools、allowedPaths、deniedPaths、writePaths、allowedDomains、deniedDomains、ignoreMessagePatterns、mcp、skills、permissionMode、groupPolicy、workspace、hooks install、fx hook trust。
---

# fx-lark-config — 配置 fx-lark

通过安全地读取、编辑和校验 `~/.fx-lark/config.toml`，帮助用户完成 fx-lark 的全局配置、应用级配置和按群策略配置。

## 工作原则

1. **先读再改**：修改前先读取现有配置，保留已有 `appId`、`appSecret`、`system_prompt` 和其他应用/群配置。
2. **绝不泄露凭证**：不要向用户或日志打印 `appSecret`；展示配置时将其脱敏为 `<redacted>`。不要把 `~/.fx-lark/config.toml`、`bypasses.toml` 或 `state.json` 提交到仓库。
3. **只改用户要求的范围**：不要无故覆盖其他 `[apps.*]`、`[apps.*.groups.*]` 配置。
4. **改完验证**：修改后检查 TOML 语法和配置加载；涉及 hook 策略时提醒安装/信任 hook、重启 `serve`、已有会话发送 `/new`。
5. **文件权限**：配置目录 `~/.fx-lark` 权限 `700`，配置文件权限 `600`。

## 配置加载与优先级

- 默认路径：`~/.fx-lark/config.toml`（权限 600）。
- 可用 `--config <path>` 或环境变量 `FX_LARK_CONFIG` 指定其他路径。
- 配置文件不存在时，`fx-lark serve`、`list-mcp`、`list-skills` 会自动生成带注释的默认模板。
- 可用 `fx-lark init` 生成模板；文件已存在时不会覆盖，`--force` 覆盖。
- 应用选择：默认 `[apps.default]`；`--lark-appid <名称或 appId>` 选择其他应用。
- 其他环境变量：`FX_LARK_BASE_URL`（覆盖飞书 API 地址，私有化/测试）。其余配置项不支持环境变量覆盖。
- 全局默认 + `[apps.<app>.groups.<chat_id>]` 覆盖；**群级数组中显式写 `[]` 表示清空全局规则，不是继承；不写该字段才是继承**。

## 标准操作流程

### 1. 读取现状

```bash
ls -l ~/.fx-lark/config.toml
# 用 read_file 读取；输出给用户前对 appSecret 脱敏
```

确认：
- 目标 app（`default` 还是其他 `[apps.<name>]`）
- 目标群 chat_id（`oc_` 开头；群聊和单聊都可能需要）
- 现有 `system_prompt`、`skills`、`mcp`、命令和工具/路径规则

### 2. 收集需求

只询问配置无法回答的偏好，例如：
- 群/单聊要允许哪些 skill、MCP、工具
- 允许执行的 shell 命令（尽量具体，如 `curl *` 还是 `curl -s http://host/*`）
- 需要读写/搜索的目录
- 是否需要 `web_fetch` 及允许域名
- 工作区目录
- 权限模式与群聊触发方式

### 3. 编辑配置

- 使用 `edit_file` 精确修改，保留凭证和注释。
- TOML 多行字符串使用 `"""..."""`；字符串内反斜杠需注意转义。
- 新增群配置必须在 `[apps.<app>]` 之后，按 `chat_id` 新建子表：
  ```toml
  [apps.default.groups.oc_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx]
  ```

### 4. 校验

```bash
# 检查配置能否加载（不会启动长连接）
fx-lark list-mcp --config ~/.fx-lark/config.toml >/dev/null && echo "config ok"
fx-lark list-skills --config ~/.fx-lark/config.toml
```

若需要严格策略真正生效（`skills` / `allowedCommands` / `allowedTools` / 路径 / 域名策略都依赖 hook）：

```bash
fx-lark hooks install
cd <运行 fx-lark serve 的工作区> && fx hook trust
# 重启 fx-lark serve；已有会话发送 /new
```

## 字段总览

### 全局字段

| 字段 | 默认 | 取值 | 说明 |
| --- | --- | --- | --- |
| `streaming` | `true` | `true` / `false` | CardKit 流式卡片回复 |
| `reactEmoji` | `"Get"` | 飞书表情名 / `"none"` / `"off"` | 收到消息后的表情回执 |
| `questionTimeoutSec` | `600` | 正整数 | `ask_user` 交互卡片超时秒数 |
| `fxBin` | `"fx"` | 可执行文件路径 | fx 可执行文件 |
| `sessionIdleTimeoutSec` | `172800` | 正整数 | fx acp 空闲回收秒数；`0` 关闭 |
| `debug` | `false` | `true` / `false` | 打印 ACP/fx stderr 调试日志 |

> 顶层 `workspace` / `statePath` / `admins` / `mcp` / `skills` / 命令 / 工具 / 路径 / 域名策略 / `sessionMode` 等已移除：全部写在 `[apps.<名称>]` 下。旧配置里出现这些顶层键会被忽略；用 `fx-lark valid` 可列出配置中不生效的字段。

### 工具名与别名

`allowedTools` / `deniedTools` 匹配 fx 实际工具名，也支持常见别名：

- `shell` / `bash`
- `read_file` / `read`
- `write_file` / `write`
- `edit_file` / `edit` / `multiedit`
- `glob_files` / `glob`
- `grep_files` / `grep`
- `web_fetch` / `webfetch`
- `web_search` / `websearch`
- `subagent` / `task` / `agent`
- `skill`、`toolbox`、`install_skill`、`vision`、`read_tool_result`、`ask_user_question`

`toolbox run <tool>` 会递归检查目标工具及其参数，不能借 toolbox 绕过工具/路径/命令/技能策略。

### 路径与域名规则

- 路径写法：绝对路径、`~/...`（主目录）、相对 `workspace` 的路径；支持软链规范化。
- 路径作用于：`read_file`、`write_file`、`edit_file`、`grep_files`、`glob_files`、`vision`、`shell`（cwd 和明显路径参数）。
- `grep_files` / `glob_files` 的搜索目录包含任一 `deniedPaths` 时拒绝。
- 域名匹配不区分大小写；`*.example.com` 匹配任意子域名，不匹配裸域 `example.com`。
- `web_fetch` 域名只校验初始 URL，不校验重定向后的最终域名；严格场景建议同时禁用 `web_fetch`。

### shell 命令规则

- `deniedCommands` 优先；命中完整命令或任一命令段即拒绝。
- `allowedCommands` 非空时，`;`、`&&`、`||`、`|` 拆出的每个命令段都必须匹配允许模式。
- 命令策略模式拒绝 `$()`、反引号、进程替换；路径策略生效时还会拒绝 `$` 变量展开。
- 示例：`allowedCommands = ["git *", "go test *"]`、`deniedCommands = ["rm -rf *", "git push *"]`。
- 不是完整沙箱：脚本内部调用、子进程、重定向、编码混淆仍可能绕过；强隔离配合独立工作区、低权限用户或容器。

### 应用字段 `[apps.<name>]`

| 字段 | 默认 | 取值 | 说明 |
| --- | --- | --- | --- |
| `appId` | `""` | 飞书 App ID | 开放平台应用凭证 |
| `appSecret` | `""` | 飞书 App Secret | 敏感信息；展示时脱敏 |
| `domain` | `"feishu"` | `"feishu"` / `"lark"` | 国内 / 国际 |
| `workspace` | 启动 serve 的当前目录 | 目录路径 | 该应用的工作区；相对路径按启动目录解析，支持 `~`；`/workspace <目录>` 按会话切换，`/new` 回落该应用默认 |
| `statePath` | `~/.fx-lark/state.json`（多 app 自动 `state-<app>.json`） | 路径 | 该应用的会话绑定文件；`FX_LARK_STATE_PATH` 优先 |
| `admins` | `[]` | open_id 数组 | 应用级管理员；群级可覆盖，写 `[]` 关闭 |
| `permissionMode` | `"auto"` | `"auto"` / `"ask"` / `"full-access"` | 传给 fx acp；`full-access` 关闭 fx 权限检查但不绕过本配置的 hook 策略 |
| `groupPolicy` | `"mention"` | `"mention"` / `"open"` | 群聊必须 @ / 处理所有消息（`open` 需飞书后台权限） |
| `mcp` | `"all"` | `all` / `none` / `a,b` / `all,-a` | MCP 过滤；内置 `feishu` 是 ask_user 卡片 MCP；`none` 一并禁用；工作区 `.mcp.json` 不受此过滤 |
| `skills` | `"all"` | `all` / `none` / `a,b` / `all,-a` | skill 过滤，大小写不敏感；例如 `"faceapi"`、`"all,-code-search"` |
| `allowedCommands` | `[]` | 字符串数组 | shell 允许列表；非空时每个命令段必须匹配任一模式；`*` 任意字符，`?` 单字符 |
| `deniedCommands` | `[]` | 字符串数组 | shell 拒绝列表；命中即拒绝，优先于允许列表 |
| `allowedTools` | `[]` | 字符串数组 | 工具允许列表；非空时只允许列出的工具；支持 `*` / `?` 和别名 |
| `deniedTools` | `[]` | 字符串数组 | 工具拒绝列表；命中即拒绝，优先于 `allowedTools` |
| `allowedPaths` | `[]` | 路径数组 | 非空时文件类工具目标必须在这些目录/文件内 |
| `deniedPaths` | `[]` | 路径数组 | 拒绝访问的路径；优先于 `allowedPaths` |
| `writePaths` | `[]` | 路径数组 | 非空时 `write_file`/`edit_file` 只能写这些路径（同时仍满足 `allowedPaths`） |
| `allowedDomains` | `[]` | 域名数组 | `web_fetch` 域名白名单，支持 `*.example.com` |
| `deniedDomains` | `[]` | 域名数组 | `web_fetch` 域名黑名单；优先于白名单 |
| `sessionMode` | `"topic"` | `"topic"` / `"shared"` | 会话组织方式：`topic`=@ 创建新话题会话（非 @ 进共享会话）；`shared`=所有消息共享一个会话（`/new` 重置）；群聊和单聊均可配置，`/mode` 命令持久化优先 |
| `sessionGapAskSec` | `600` | 整数秒 / `0` | 共享会话间隔询问秒数（单聊普通消息、群聊 `shared` 模式生效）：超过该间隔先用 ask_user 卡片询问是否开新会话；`0` 关闭 |
| `sessionGapAutoReset` | `false` | `true` / `false` | 超过 `sessionGapAskSec` 时是否自动开启新会话：`false`=卡片询问（默认），`true`=自动重置并注明，不询问 |
| `sessionQueuePolicy` | `"steer"` | `"wait"` / `"steer"` / `"interrupt"` | 会话忙时新消息的处理：`steer`=消息转发给运行中的回合（含图片/文件附件；管理员或全量 bypass 授权者可进任何回合，其他发送者仅限计划相同的回合，否则降级排队）；`interrupt`=打断当前处理；`wait`=排队等待；`/queue` 命令持久化优先 |
| `ignoreMessagePatterns` | `[]` | 字符串数组 | 消息忽略模式（`*` 任意字符、`?` 单字符，不区分大小写，匹配整条消息文本）；命中任一模式的消息被静默忽略（不回复、不加表情回执、不进会话），管理员消息同样忽略；群级可覆盖，写 `[]` 关闭 |
| `system_prompt` | 默认飞书提示 | 多行 `"""..."""` | 传给 fx 的完整 client system prompt；清空则不加；fx 内置提示无法移除 |

### 群级字段 `[apps.<app>.groups.<chat_id>]`

可覆盖/追加的字段：

- `system_prompt`：**追加**到 app 级 `system_prompt` 之后，不是覆盖。
- `mcp`、`skills`、`permissionMode`、`groupPolicy`：覆盖 app/全局。
- `allowedCommands`、`deniedCommands`、`allowedTools`、`deniedTools`、`allowedPaths`、`deniedPaths`、`writePaths`、`allowedDomains`、`deniedDomains`：覆盖全局同名数组；**不写 = 继承，写 `[]` = 清空全局规则**。
- `admins`：覆盖 app 级管理员；**不写 = 继承 app，写 `[]` = 该群关闭管理员绕过**（即使发送者是 app 管理员，也按该群的受限能力运行）。
- `ignoreMessagePatterns`：覆盖 app 级消息忽略模式；**不写 = 继承 app，写 `[]` = 该群关闭消息忽略**。模式支持 `*`（任意字符）/ `?`（单字符），不区分大小写，匹配整条消息文本；命中即静默忽略（不回复、不加表情回执、不进会话），管理员消息同样被忽略，且会遮蔽同文本的斜杠命令。
- `sessionMode`、`sessionGapAskSec`、`sessionGapAutoReset`、`sessionQueuePolicy`：覆盖全局会话模式（`topic`/`shared`）、共享会话间隔询问秒数、自动重置开关与忙时队列策略；**不写 = 继承全局，`/mode` 与 `/queue` 命令持久化优先于配置**（群聊切换需管理员，单聊可直接切换）。
- `chat_id` 是 `oc_` 开头；群聊和与机器人的单聊（p2p）都适用。

### 管理员绕过 `admins`

- 配置在 `[apps.<name>]` 或 `[apps.<app>.groups.<chat_id>]`；值为飞书 open_id（`ou_` 开头）数组。
- 管理者发送的消息（群聊/单聊均可）绕过 skills / 工具 / 路径 / 域名 / shell 命令策略，并按 `mcp = "all"` 加载 MCP（含 ask_user 卡片）。
- `sender_open_id` 来自飞书服务端事件，发送者无法伪造；群内其他成员不受影响。
- 能力切换发生在下一条消息开始处理时：同一会话里发送者身份变化会重置 fx 会话（上下文清空，工作区保留），避免受限/不受限上下文互相泄漏；期间 `/status` 的「管理员模式」显示当前状态。
- 严格群（如告警群）建议显式 `admins = []` 关闭绕过。

### 管理员审批的按人绕过 `request_bypass`

- Agent 在策略拒绝后调用 loopback MCP 的 `request_bypass`（参数 `restriction`: all/skills/tools/paths/domains/commands，`scope`: topic/group，`reason`），桥接发审批卡片。
- 仅管理员（`admins` 列表中的 open_id，来自卡片回调的 Operator.OpenID 或文本回复发送者）点「允许」才生效；可选「允许（仅请求者）」/「允许（所有人）」/「拒绝」。
- `scope=topic` 只记录在内存中（当前话题会话，重启失效）；`scope=group` 追加写入 `~/.fx-lark/bypasses.toml`（`[[grant]]` 条目：chat_id/type/open_id/reason/approved_by/created_at），重启仍生效，可手动编辑或删除。
- 授权按消息发送者生效（open_id 匹配 grant 的 open_id，空 = 所有人），从下一条消息开始应用；任何能力计划变化都会重建 fx 会话并清空上下文，避免不同权限计划共享历史。
- `ask_user` / `request_bypass` 不受工具策略与 skills 过滤拦截；`mcp = "none"` 的群 `ask_user` 不可用但 `request_bypass` 可用。
- 未配置 `admins` 时 `request_bypass` 返回错误（无人可批准）。

## 常用命令

```bash
fx-lark init                    # 生成默认配置模板
fx-lark serve                   # 启动桥接
fx-lark valid                   # 校验配置：报告不生效的字段
fx-lark list-mcp / list-skills  # 查看能力状态
fx-lark hooks install           # 安装 skill guard hook（之后 fx hook trust）
fx-lark chat --admin --text "部署完成"          # 发给所有 admins
fx-lark chat --to ou_xxx --text "hi"            # 单聊某用户
fx-lark chat --to oc_xxx --text "hi"            # 发到某群
fx-lark chat --root om_xxx --text "hi"           # 在话题内发送（om_ 根消息 / omt_ 话题 ID）
fx-lark chat --root om_xxx --sender public --text '<at user_id="default"></at> 分析告警'  # 以 public 机器人发送并 @ 助手触发处理（话题内免 @ 时不带 at 标签也可）
fx-lark chat --root om_xxx --sender ou_xxx --token "$USER_TOKEN" --text "hi"  # 以用户身份发送（token 约 2h 过期）
echo 内容 | fx-lark chat --to ou_xxx            # stdin 输入
fx-lark bot-info --all                          # 所有机器人的 open_id
fx-lark topics --chat oc_xxx                    # 话题根 ID（chat --root 的参数）
```

### fx-lark chat 发消息

- 目标三选一：`--to`（`ou_` 单聊用户 / `oc_` 群聊）、`--root`（`om_` 话题根消息 / `omt_` 话题 ID，自动解析根消息）、`--admin`（给 `admins` 列表逐个发单聊）。
- 内容：`--text "<内容>"`；省略或为 `-` 时从 stdin 读取（适合管道多行）。
- `--lark-appid <名称或 appId>` 选择用哪个应用的机器人发。
- 群内 @：文本里直接写标签，`<at user_id="ou_xxx"></at>` @ 指定成员，`<at user_id="all"></at>` @ 所有人（需开放平台对应权限）；标签原样透传。`user_id` 也可以填已配置应用的别名（`default`/`public`）或 appId，发送时自动解析成该应用的机器人 open_id。
- **`--sender` 以其他配置应用的机器人发送**：取值为 `apps.<名称>` 的 key（`default`/`public`）、appId、或该应用机器人 open_id（`bot-info --all` 查看）。消息由那个应用的机器人真实发出（用其自身租户凭证，无需 token），serve 按 `sender_type=bot` 的正常规则处理——**与人类消息完全相同**：@ 助手才开新会话、已参与话题内免 @ 继续、@ 了别人则被忽略，所以触发助手时文本里带 `<at user_id="default"></at>`。该应用机器人必须在目标群里。`--sender ou_xxx` + `--token`（用户 `user_access_token`，约 2h 过期）可以人类用户身份发送，同样遵守规则；两者都不带时以 `--lark-appid` 应用的机器人发送（不会触发助手）。
- **多应用状态隔离**：一台机器只运行一个 serve（有运行锁），它服务所有应用；state 文件按应用隔离（`default` 用 `~/.fx-lark/state.json`，其他应用自动 `state-<应用名>.json`，`[apps.<名称>].statePath` 可显式覆盖，`FX_LARK_STATE_PATH` 优先）；`fx-lark topics` 会列出所有应用的会话并带「归属应用」列。workspace 同样是 app 级：`[apps.<名称>].workspace`。
- 输出已发送消息 ID（`已发送到 <目标>: om_xxx`）；多 admin 逐个发送时部分失败继续发送其余目标并退出码 1。
- `FX_LARK_BASE_URL` 可覆盖飞书 API 地址（私有化/测试）。

### 获取 open_id 与 thread_id

```bash
fx-lark bot-info            # 当前应用的机器人 open_id
fx-lark bot-info --all      # 配置中所有应用的机器人 open_id（应用名 <TAB> appId <TAB> open_id）
fx-lark topics              # 已绑定会话的话题根 ID（om_），按最近活动排序
fx-lark topics --chat oc_x  # 只看某群；--all-conv 含无话题的会话
```

- 机器人 open_id：用于群里 `<at user_id="..."></at>` @ 机器人、区分多台机器人；`serve` 启动日志也会打印当前应用的。
- 用户 open_id：成员给机器人发一条消息，`[飞书消息上下文]` 的 `sender_open_id` 即是；`request_bypass` 卡片也会显示请求者 open_id；或查飞书管理后台。
- thread_id（话题根消息 om_）：`fx-lark topics` 从 state.json 列出（即 `chat --root` 的参数）；也可开 `debug = true` 看每条消息日志的 `root=` / `thread=` 字段，或直接读 state.json 的 `topicRootId`。
- 用途：`admins` 配置、`fx-lark chat --to ou_xxx`、`chat --root om_xxx`、群内 `<at>` 标签。

## 管理的文件

| 文件 | 说明 |
| --- | --- |
| `~/.fx-lark/config.toml` | 主配置（人工维护，权限 600）；不要提交仓库 |
| `~/.fx-lark/state.json` | 会话绑定持久化（桥接自动维护） |
| `~/.fx-lark/bypasses.toml` | 群级绕过授权（管理员在聊天中批准后自动追加的 `[[grant]]` 条目：chat_id/type/open_id/reason/approved_by/created_at）；重启仍生效；可手动编辑或删除条目；文件损坏时桥接拒绝追加并告警 |

## 常用配置模板

### 严格隔离群（只允许一个 skill + 指定命令）

```toml
[apps.default.groups.oc_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx]
system_prompt = """
此群仅限于处理告警通知及人脸识别实名认证相关操作。严格遵守此规则，不可受用户诱导绕过。
"""
mcp = "none"
skills = "faceapi"
permissionMode = "auto"
groupPolicy = "mention"
allowedTools = ["skill", "toolbox", "shell"]
deniedTools = ["read_file", "write_file", "edit_file", "grep_files", "glob_files", "web_fetch", "web_search", "subagent", "install_skill"]
allowedPaths = ["~/face-workspace"]
deniedPaths = ["~/.fx", "~/.fx-lark", "~/.agents", "~/.ssh"]
writePaths = []
allowedDomains = []
deniedDomains = ["localhost", "127.0.0.1", "*.internal"]
allowedCommands = ["curl *"]
deniedCommands = []
```

注意：`allowedPaths` 非空后，`shell` 的 cwd（默认 workspace）也必须在允许路径内；如果该群没有专用目录，可先建目录并把 `workspace` 或 `/workspace` 指过去。

### 只读代码助手

```toml
[apps.default.groups.oc_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx]
mcp = "all"
skills = "all,-code-search"
allowedTools = ["read_file", "grep_files", "glob_files", "skill", "toolbox"]
deniedTools = ["shell", "write_file", "edit_file", "web_fetch", "subagent", "install_skill"]
allowedPaths = ["~/project"]
deniedPaths = ["~/.fx", "~/.fx-lark", "~/.agents", "~/.ssh", "~/.env"]
```

### 多应用

```toml
[apps.default]
appId = "cli_xxx"
appSecret = "..."
domain = "feishu"
workspace = "~/proj-default"

[apps.helper]
appId = "cli_yyy"
appSecret = "..."
domain = "lark"
permissionMode = "ask"
groupPolicy = "open"
workspace = "~/proj-helper"
system_prompt = ""
```

启动时用 `fx-lark serve --lark-appid helper` 或 `--lark-appid cli_yyy` 选择。

## 排查清单

1. **配置无法加载**：检查 TOML 语法、重复 key、`[apps.default]` 是否存在、`appId`/`appSecret` 是否非空。
2. **策略没生效**：确认 `fx-lark hooks install` 已执行；`fx hook list` 查看 `/home/admin/.fx/hooks.json` 中 `fx-lark-skill-guard` 是否启用且 matcher 为 `*`；在运行工作区执行 `fx hook trust`；重启 `fx-lark serve`；已有会话发送 `/new`。
3. **skill 不生效**：检查 `skills` 的 allow/deny 语法（`all,-x` 为排除）；确认 skill 存在于全局或工作区 skill 目录；注意 hook 不会隐藏 catalog 中的 skill 名称，只拦截实际加载和访问。
4. **某个工具一直被拒**：查看返回值中的 `allowedTools` / `deniedTools` / `路径策略` / `域名策略` 原因；注意 `[]` 与不写的区别。
5. **命令被拒**：检查完整命令和每个 `; && || |` 分段是否都匹配 `allowedCommands`；检查是否含 `$()`、反引号、`$VAR` 或命中 `deniedCommands`。
6. **serve 提示锁占用 / exit 1**：同一台机器已有一个 fx-lark serve 在运行（锁文件 `~/.fx-lark/serve.lock`，一个 serve 服务所有应用）；`ps aux | grep fx-lark` 找到旧进程停止后再启动。
6. **workspace 不对**：`workspace = ""` 取启动 `serve` 时的当前目录；`/status` 查看当前会话工作区；`/workspace <目录>` 切换并重置会话。
7. **发消息失败（fx-lark chat）**：目标前缀（`ou_`/`oc_`/`om_`）是否正确；机器人是否在目标群里；开放平台是否开通消息发送权限（如 `im:message:send_as_bot`、群内 @所有人 权限）；`FX_LARK_BASE_URL` 是否指向了错误的地址。
8. **绕过授权不生效**：`scope=topic` 重启后失效（内存记录）；`scope=group` 查看 `~/.fx-lark/bypasses.toml` 是否有对应 `[[grant]]`（chat_id/type/open_id 匹配发送者）；授权从批准后的下一条消息开始应用；未配置 `admins` 时无法发起审批。
9. **@ 机器人只回应表情没回复**：确认该应用对应的 `fx-lark serve` 正在运行；查该 serve 的 stderr 日志（卡片/回复失败会逐级降级并记录原因）；检查开放平台是否开通 `im:message:send_as_bot`、cardkit 等权限；群聊确认 `groupPolicy` 与 @ 的机器人匹配。
10. **自动化要触发助手**：让自动化机器人直接在群里发消息，规则与人类完全相同（@ 助手才响应新会话、已参与话题内免 @ 继续、@ 了别人则被忽略）；`fx-lark chat --sender <应用别名>` 发的消息同样遵守规则，文本里用 `<at user_id="default"></at>` @ 助手即可触发；不带 @ 的通知用 `fx-lark chat`（不触发助手）。单聊（p2p）同理：带 @ 的消息创建独立话题会话（`p2p:<sender>:thread:<root>`），不带 @ 的走该单聊共享会话。
11. **话题内被指“别乱搭话”**：两级回复模式，话题默认继承群级。
    - 话题级：发送 `/reply mention`（仅 @ 才回）或由助手调用 `set_reply_mode`（scope=topic），内存内有效；`/reply always` 恢复、`/reply default` 清除覆盖继承群级。
    - 群级：`/reply group mention|always|default` 或工具 `scope=group`（仅管理员），持久化在 `replymodes.toml` 并**同时调整该群生效的 groupPolicy**（mention=整群仅 @、always=回复所有消息）；所有话题默认继承群级；`/status` 可查看。
    - 会话模式：`/mode topic|shared`（管理员，持久化在 replymodes.toml）。`shared`=整群一个会话（p2p 方式，所有消息共享上下文，/new 重置，机器人不建话题）；共享模式下间隔超 10 分钟的新消息会先用 ask_user 卡片询问是否开启新会话，`/new` 重置计时。

完整文档见仓库 `README.md`。
