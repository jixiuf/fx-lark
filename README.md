# fx-lark

把飞书机器人接到本机 **fx** 的轻量桥接程序（Go 实现）：在飞书里给机器人发消息，本机 `fx` 收到并用 ACP 协议处理，结果以流式卡片回复到飞书。

参考实现：

- `../ax-feishu-bridge`：Pi / DeepSeek Harness 的飞书桥接（长连接、会话 key、CardKit 流式卡、群聊触发等交互逻辑）
- `../fx`：fx 本体，使用其 `fx acp`（JSON-RPC over stdio）作为 Agent 运行时

## 架构

```text
飞书客户端
   │  长连接事件 im.message.receive_v1（无需公网地址）
   ▼
fx-lark（Go 进程）
   ├─ feishu：tenant_access_token / 回复消息 / 卡片 / CardKit 流式接口
   ├─ bridge：消息去重、群聊 @ 判定、命令、按会话排队
   └─ fxsession：为每个飞书会话维护一个 `fx acp` 子进程
          ├─ session/new 或 session/load（会话 ID 持久化在 ~/.fx-lark/state.json）
          ├─ session/prompt → 流式 agent_message_chunk
          ├─ session/cancel → /stop 或卡片「停止」按钮
          └─ session/request_permission → 自动放行（使用 --auto / --full-access）
   ▼
fx（本机 Agent，原生 Zig，走你已登录的模型）
   ▼
飞书流式卡片（CardKit streaming_mode，失败回退普通 interactive / 文本消息）
```

为什么用 ACP 而不是 `fx ask`：`fx ask --stream-events` 只给工具调用/最终结果，没有正文增量；`fx acp` 提供 `agent_message_chunk` 增量、`session/load` 续会话、`session/cancel` 中止，适合聊天桥接。

会话划分（与 ax-feishu-bridge 一致）：

| 场景 | 会话 key |
| --- | --- |
| 单聊 | `p2p:<sender_open_id>`；单聊里 @机器人 的顶层消息与其话题/回复串为 `p2p:<sender_open_id>:thread:<message_id / root_id>` |
| 群聊普通消息（未 @机器人，open 策略） | `group:<chat_id>` |
| 群聊里 @机器人的顶层消息（潜在话题首句） | `group:<chat_id>:thread:<message_id>` |
| 群聊话题 / 回复串 | `group:<chat_id>:thread:<thread_id / root_id / parent_id>` |

引用/回复消息：事件本身不包含被引用正文，只有 `parent_id` / `root_id`；桥接收到后调用飞书获取消息接口拉取被引用消息内容，并以 `[引用消息] ... [当前消息] ...` 的形式附在 prompt 前传给 fx（拉取失败时退回原消息文本），引用消息里的图片和文件也会一并拉取。

话题根消息注入：话题形式群中，话题根消息的事件可能不带 `thread_id`/`root_id`/`parent_id`（会被归到群会话），而首条回复才带话题/根消息 ID 并创建话题会话。桥接在话题会话首轮会自动根据 `root_id`（或 `thread_id` 查询话题首条消息、`parent_id` 兜底）拉取并注入 `[话题根消息]`，已注入状态记录在 `state.json` 的 `topicRootId`，`/new` 后会重新注入。可通过日志 `inject topic root message ...` 观察。

话题内补足上下文：话题会话每轮处理时，桥接会拉取该话题内「上次处理的消息之后」新产生的消息（mention-only 下未 @ 的闲聊、自动化通知等），剔除机器人自己的回复、话题根和被引用消息后，以 `[话题内未处理的消息]` 注入本轮 prompt（最多 20 条、约 6000 字符）。水位记录在 `state.json` 的 `lastTopicMsgID`，按成功处理的轮次推进；`/new` 重置会话但保留水位，重置后的第一轮会补足 `/new` 之后的增量。可通过日志 `inject N missed topic messages` 观察。

消息上下文与卡片缓存：每条发给 fx 的 prompt 前会附带 `[飞书消息上下文]`，包含 `message_id`、`chat_id`、`chat_name`、`chat_mode`、`chat_type`、`sender_open_id`、`thread_id`、`root_id`、`parent_id`、`quoted_message_id`、`topic_root_id`，方便 fx 直接用这些 ID 调飞书接口或 lark-cli 拉上下文。桥接还会在内存中缓存自己发送的消息/卡片 `message_id -> 正文`；当用户引用机器人此前的回复卡片时，直接还原缓存的真实正文，而不是消息接口返回的“请升级至最新版本客户端”卡片占位。

合并转发消息：支持直接发送或引用 `merge_forward` 消息。飞书获取消息详情接口会返回 1 条合并转发消息和 N 条子消息，桥接按 `upper_message_id` 组装层级，展开为文本列表（含发送者消息文本、图片/文件占位及附件），嵌套合并转发也会继续展开；子消息里的图片和文件通过对应的子消息 ID 下载。

图片消息：支持直接发送 `image` 消息以及富文本 `post` 中的图片。桥接通过 `GET /open-apis/im/v1/messages/{message_id}/resources/{file_key}?type=image` 下载图片，转换成 ACP 的 `image` content block（base64 + MIME）传给 fx。需要机器人具备读取消息资源的权限；下载失败或不是图片会跳过并记录 debug 日志。

文件消息：支持直接发送 `file` 消息、富文本 `post` 中的文件节点、引用消息中的文件以及合并转发子消息中的文件。桥接通过 `GET /open-apis/im/v1/messages/{message_id}/resources/{file_key}?type=file` 下载文件到当前会话工作区的 `.fx-lark-files/<message_id>/<文件名>`，并通过 ACP `resource` content block（`file://` URI + 文件内容/说明）传给 fx：
- 文本文件会直接在 `resource.text` 中附带内容（最大约 64 KB，超出会截断并保留本地路径）
- 二进制文件（如 PDF、docx、压缩包）会在 prompt 中提供文件名、MIME、大小和本地路径，fx 可使用文件/命令工具进一步读取
- 单个文件下载上限为 20 MB；下载失败会记录 debug 日志并在 prompt 中标记 `[文件] ...（下载失败）`
- 需要机器人具备读取消息资源的权限

## 快速开始

### 1. 飞书开发者后台确认

- 事件与回调 → 订阅方式：**长连接**（已确认）
- 已订阅事件：`im.message.receive_v1`（接收消息）
- 已开通权限：读取用户发给机器人的单聊消息、获取群组中用户@机器人消息
- 卡片交互（停止按钮）通过长连接回传，不需要公网 Webhook

### 2. 配置

配置文件为 TOML：`~/.fx-lark/config.toml`（权限 600）。多行 `system_prompt` 可直接使用 TOML 多行字符串 `"""..."""`。

可用 `fx-lark init` 生成包含全部默认字段的配置模板（文件已存在时默认不覆盖，可加 `--force`）；`fx-lark serve`、`list-mcp`、`list-skills` 在配置文件不存在时也会自动生成默认配置；`fx-lark valid` 校验配置并报告不生效的字段（未知/放错位置的键，避免误配）：

```bash
fx-lark init
# 或指定路径
fx-lark init --config ~/.fx-lark/config.toml
```

模板生成的 `~/.fx-lark/config.toml` 结构如下，所有字段即使为空也会显式列出，方便手动编辑：

```toml
streaming = true
reactEmoji = "Get"
questionTimeoutSec = 600
sessionIdleTimeoutSec = 172800
fxBin = "fx"
debug = false

[apps.default]
appId = "cli_xxxxxxxx"
appSecret = "<从飞书开发者后台 凭证与基础信息 复制>"
admins = ["ou_xxxxxxxx"]   # 可选；管理员消息绕过限制
# workspace 可取: 该应用的工作区；不写则用启动 serve 的当前目录
# statePath 可取: 该应用的会话绑定文件；不写则默认 ~/.fx-lark/state.json（多 app 自动隔离）
# domain 可取: feishu / lark
domain = "feishu"
# permissionMode 可取: auto（自动）/ ask（询问）/ full-access（完全权限）
permissionMode = "auto"
# groupPolicy 可取: mention（群聊必须 @机器人）/ open（处理群内所有消息）
groupPolicy = "mention"
mcp = "all"
skills = "all"
# allowedCommands 非空时，shell 命令必须匹配其中任一模式（* 任意字符，? 单字符）
# deniedCommands 命中任一模式即拒绝，优先于 allowedCommands
# 模式示例：["git *", "go test *"] / ["rm -rf *", "git push *"]
allowedCommands = []
deniedCommands = []
system_prompt = """
你在飞书聊天中与用户对话……
（模板会写入完整的默认飞书提示，可自由修改或清空）
"""

# 按 chat_id 覆盖/追加；群聊和单聊（p2p）都有 oc_ 开头的 chat_id，都可以放这里
[apps.default.groups.oc_group_chat_id]
system_prompt = """
这是测试群，额外说明……
"""
mcp = "all"               # all / none / a,b / all,-a；留空继承 app
skills = "all"            # all / none / a,b / all,-a；留空继承 app
permissionMode = "auto"   # auto / ask / full-access；留空继承 app
groupPolicy = "mention"   # mention / open；留空继承 app
allowedCommands = ["git *", "go test *"]       # 覆盖 app 级 allowedCommands；[] 清空
deniedCommands = ["rm -rf *", "git push *"]    # 覆盖 app 级 deniedCommands；[] 清空

[apps.default.groups.oc_p2p_chat_id]
system_prompt = """
这是与助手的单聊，额外说明……
"""

[apps.helper]
appId = "cli_yyyyyyyy"
appSecret = "<另一个应用的 secret>"
domain = "feishu"
permissionMode = "ask"
groupPolicy = "open"
system_prompt = ""
```

默认使用 `apps.default`；可用 `--lark-appid helper` 指定 `apps` 中的 key，也可直接填 `appId`（如 `--lark-appid cli_xxxxxxxx`）。`domain`、`permissionMode`、`groupPolicy`、`mcp`、`skills`、命令/工具/路径/域名策略、`system_prompt`、`groups` 都在各自 app 配置内。

也可用环境变量：`FX_LARK_CONFIG`（配置文件路径）、`FX_LARK_STATE_PATH`（state 文件路径）、`FX_LARK_BASE_URL`（飞书 API 地址，测试/私有化）。其余配置项不支持环境变量覆盖。

配置项：

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `apps`（表） | - | 多应用配置，如 `[apps.default]` / `[apps.helper]`，key 为应用名（默认使用 `default`）；能力策略字段（mcp / skills / 命令 / 工具 / 路径 / 域名 / 会话模式等）都在 app 级 |
| `streaming` | `true` | CardKit 流式卡片；关闭后完成时一次性回复卡片 |
| `reactEmoji` | `Get` | 收到消息后先点的表情回执（`none`/`off` 关闭） |
| `questionTimeoutSec` | `600` | 交互问题卡片等待回答的超时秒数 |
| `sessionIdleTimeoutSec` | `172800` | fx acp 会话空闲回收秒数（默认 2 天）；超时自动关闭进程，下次消息新建会话；`0` 关闭 |
| `fxBin` | `fx` | fx 可执行文件路径 |
| `debug` | `false` | 打印 ACP / fx stderr 调试日志 |
| `domain`（app 内） | `feishu` | `feishu` 或 `lark` |
| `admins`（app 内） | `[]` | 管理员 open_id（`ou_` 开头）列表；其消息绕过 skills / 工具 / 路径 / 域名 / 命令策略并按 `mcp = "all"` 加载 MCP；群级 `[]` 关闭 |
| `workspace`（app 内） | 启动时当前目录 | 该应用的工作区；相对路径按启动目录解析，支持 `~`；可用 `/workspace` 按会话切换 |
| `statePath`（app 内） | `~/.fx-lark/state.json`（多 app 自动隔离） | 该应用独立的会话绑定文件；`FX_LARK_STATE_PATH` 优先 |
| `permissionMode`（app 内） | `auto` | 传给 `fx acp`：`auto`（自动）/ `ask`（询问）/ `full-access`（完全权限） |
| `groupPolicy`（app 内） | `mention` | 群聊是否必须 @机器人：`mention`（必须 @）/ `open`（处理群里所有消息，需后台开通“获取群组中所有消息”权限） |
| `mcp`（app 内） | `all` | 可用 MCP 过滤：`all` / `none` / `a,b` / `all,-a`（见下文“能力过滤”） |
| `skills`（app 内） | `all` | 可用 skills 过滤：`all` / `none` / `a,b` / `all,-a`（通过 fx `PreToolUse` hook 拦截，见下文“能力过滤”） |
| `allowedCommands`（app 内） | `[]` | 可选 shell 命令允许列表；非空时 `shell` 命令必须匹配其中任一模式；模式支持 `*` / `?` |
| `deniedCommands`（app 内） | `[]` | 可选 shell 命令拒绝列表；命中任一模式即拒绝，优先于 `allowedCommands` |
| `allowedTools`（app 内） | `[]` | 可选工具允许列表；非空时只允许列出的工具，支持 `*` / `?` 及 `bash`/`read`/`grep`/`glob`/`webfetch` 等别名 |
| `deniedTools`（app 内） | `[]` | 可选工具拒绝列表；命中即拒绝，优先于 `allowedTools` |
| `allowedPaths`（app 内） | `[]` | 可选路径允许列表；非空时文件类工具目标必须位于这些目录/文件内（相对路径按 workspace，支持 `~` 和软链规范化） |
| `deniedPaths`（app 内） | `[]` | 可选路径拒绝列表；命中即拒绝，优先于 `allowedPaths` |
| `writePaths`（app 内） | `[]` | 可选写路径允许列表；非空时 `write_file` / `edit_file` 只能写这些路径（仍需满足 `allowedPaths`） |
| `allowedDomains`（app 内） | `[]` | 可选 `web_fetch` 域名允许列表，支持 `*.example.com` |
| `deniedDomains`（app 内） | `[]` | 可选 `web_fetch` 域名拒绝列表；命中即拒绝，优先于 `allowedDomains` |
| `ignoreMessagePatterns`（app 内） | `[]` | 消息忽略模式列表：`*` 任意字符、`?` 单字符，不区分大小写，匹配整条消息文本；命中任一模式的消息被静默忽略（不回复、不加表情回执、不进会话），群聊和单聊生效，管理员消息同样忽略。可在 `groups.<chat_id>` 覆盖，群级 `[]` 关闭 |
| `sessionMode`（app 内） | `topic` | `topic` / `shared` | 会话组织方式：`topic`=每次 @ 创建新话题会话（非 @ 消息进共享会话）；`shared`=所有消息共享一个 fx 会话（`/new` 重置，不创建话题）。群聊和单聊均可配置；`/mode` 命令持久化优先于配置 |
| `sessionGapAskSec`（app 内） | `600` | 整数秒 / `0` | 共享会话间隔询问：新消息距上次处理超过该秒数时，先用卡片询问是否开启新会话（仅接受卡片按钮，期间到达的其他消息排队等待，不会被视为回答）；仅作用于共享会话（单聊普通消息、群聊 `shared` 模式），`0` 关闭 |
| `sessionGapAutoReset`（app 内） | `false` | `true` / `false` | 距上一条消息超过 `sessionGapAskSec` 时是否自动开启新会话：`false`=ask_user 卡片询问（默认），`true`=自动重置并在回复中注明，不询问 |
| `sessionQueuePolicy`（app 内） | `steer` | `wait` / `steer` / `interrupt` | 会话忙时新消息的处理：`steer`=消息（含图片/文件附件，附件随消息下载并入回合上下文）作为 steering 转发给运行中的回合（fx 原生吸收，不打断上下文）；卡片上回执行（加大字号）与说明文字以浅灰底色块钉在其插入位置、与 AI 内容区分，不随后续输出漂移；图片/文件不在卡片内渲染（回执行注明数量），附件内容已进入回合上下文；插入回执后该卡片改为整体刷新以保持后续输出可见；话题内回复正在回答其根消息的会话时同样 steer 进该会话。权限：管理员或获全部 bypass 授权者可 steer 进任何回合（文本以运行中回合的限制执行），其他发送者仅限计划完全相同的回合，否则降级排队；`interrupt`=取消当前回合并立即处理新消息；`wait`=排队等待（排队时回执）。可用 `/queue` 命令切换，命令持久化优先 |
| `system_prompt`（app 内） | 模板写入飞书默认提示 | 桥接传给 fx 的 client system prompt 完整内容；`fx-lark init` 会把默认飞书提示写入这里，可直接修改或清空。桥接**不会**再额外附加隐藏的默认提示；清空后不会向 fx 追加任何 client 提示。多行内容使用 TOML `"""..."""` |
| `groups`（app 表内） | - | `[apps.<app>.groups.<chat_id>]`，按 `chat_id` 覆盖/追加配置。**群聊和单聊（p2p）都有 `chat_id`（`oc_` 开头）**。支持字段：`system_prompt`（追加）、`mcp`、`skills`、`permissionMode`、`groupPolicy`、`allowedCommands`、`deniedCommands`、`allowedTools`、`deniedTools`、`allowedPaths`、`deniedPaths`、`writePaths`、`allowedDomains`、`deniedDomains`、`ignoreMessagePatterns`、`sessionMode`、`sessionGapAskSec`、`sessionGapAutoReset`、`sessionQueuePolicy`；未写或留空的字段继承 app 级配置 |

群级 `groups.<chat_id>` 可用字段汇总：

| 字段 | 取值 | 行为 |
| --- | --- | --- |
| `system_prompt` | 字符串 / 多行 `"""..."""` | 追加在 app 级 `system_prompt` 之后，不是覆盖 |
| `mcp` | `all` / `none` / `a,b` / `all,-a` | 覆盖 app 级 `mcp`；留空继承 |
| `skills` | `all` / `none` / `a,b` / `all,-a` | 覆盖 app 级 `skills`；留空继承 |
| `permissionMode` | `auto` / `ask` / `full-access` | 覆盖 app 级 `permissionMode`；留空继承 |
| `groupPolicy` | `mention` / `open` | 覆盖 app 级 `groupPolicy`；留空继承 |
| `allowedCommands` | 字符串数组 / `[]` | 覆盖 app 级 `allowedCommands`；未写继承，显式 `[]` 清空 app 允许列表 |
| `deniedCommands` | 字符串数组 / `[]` | 覆盖 app 级 `deniedCommands`；未写继承，显式 `[]` 清空 app 拒绝列表 |
| `allowedTools` / `deniedTools` | 字符串数组 / `[]` | 覆盖 app 级工具策略；未写继承，显式 `[]` 清空 |
| `allowedPaths` / `deniedPaths` / `writePaths` | 字符串数组 / `[]` | 覆盖 app 级路径策略；未写继承，显式 `[]` 清空 |
| `allowedDomains` / `deniedDomains` | 字符串数组 / `[]` | 覆盖 app 级 `web_fetch` 域名策略；未写继承，显式 `[]` 清空 |
| `admins` | open_id 数组 / `[]` | 覆盖 app 级管理员；未写继承，显式 `[]` 关闭该群的管理员绕过 |
| `ignoreMessagePatterns` | 字符串数组 / `[]` | 覆盖 app 级消息忽略模式（通配符匹配整条消息文本，命中即静默忽略）；未写继承，显式 `[]` 关闭该群的消息忽略 |
| `sessionMode` | `topic` / `shared` | 覆盖 app 级会话模式（群聊与单聊均可）；未写继承，`/mode` 命令持久化优先 |
| `sessionGapAskSec` | 整数秒 / `0` | 覆盖 app 级共享会话间隔询问秒数；未写继承，`0` 关闭询问 |
| `sessionGapAutoReset` | `true` / `false` | 覆盖 app 级自动重置开关；未写继承 |
| `sessionQueuePolicy` | `wait` / `steer` / `interrupt` | 覆盖 app 级队列策略；未写继承，`/queue` 命令持久化优先 |

关于“两层”系统提示词：

1. **fx 自身内置提示词**：由 fx 本体提供（编码助手身份、工具规则、安全规则等），ACP 的 `systemPromptMode` 目前只支持 `append`，桥接无法覆盖或删除它。
2. **桥接注入的 client prompt**：即本配置里的 `system_prompt`（加上当前 chat 的 `groups.<chat_id>.system_prompt`）。这部分现在完全由配置决定，桥接不再自动追加任何默认内容；你修改或清空配置即可完全控制这一层。新的 client prompt 在创建新 fx session 时生效，已有会话需 `/new`。

说明：飞书的单聊同样有 `chat_id`。每条消息的 `[飞书消息上下文]` 里会显示 `chat_type=p2p` 和对应的 `chat_id=oc_...`；如果要给与某助手的单聊加专属提示，就把这个 `oc_...` 作为 key 放进 `groups`（例如 `[apps.default.groups.oc_p2p_chat_id]`），效果与群聊配置完全相同。

### 3. 构建与运行

```bash
go build -o fx-lark .
cd <你希望 fx 默认工作的目录>
/path/to/fx-lark/fx-lark serve
# 或选择配置中的其他应用
/path/to/fx-lark/fx-lark serve --lark-appid helper
```

看到以下日志即已连上飞书：

```text
bot open_id: ou_...
feishu long connection ready (app=cli_xxxxxxxx domain=feishu)
```

然后直接在飞书单聊给机器人发消息；群聊里 @它。回复先显示「正在回复…」流式卡片，生成结束后卡片变为正式回复。

也可以启动时用 subcommand / flag 覆盖配置：

```bash
./fx-lark serve --lark-appid helper
# MCP / skills 过滤请在 ~/.fx-lark/config.toml 中配置（mcp / skills 字段，可按 group 覆盖）
./fx-lark list-mcp     # 列出 MCP servers 和当前启用状态
./fx-lark list-skills  # 列出 skills 和当前启用状态
./fx-lark help         # 完整用法、过滤语法和示例
```

```text
fx-lark <command> [flags]

  serve          启动桥接（不带 --lark-appid 时服务所有应用）
  chat           用应用的机器人主动发消息
  bot-info       查看机器人 open_id（--all 列出全部应用）
  topics         列出会话及话题根 ID
  list-mcp       列出 MCP servers 及启用状态
  list-skills    列出 skills 及启用状态
  hooks          安装/卸载 fx skill guard hook
  version        打印版本
  help [command] 显示帮助
```

## 多应用服务模式

`fx-lark serve`（不带 `--lark-appid`）会在**同一进程**内为配置中的每个应用各起一个
独立的桥接实例（各自的飞书长连接、会话队列、state 文件），日志带 `[应用名]` 前缀。
只想服务一个应用时用 `--lark-appid`。两个应用的机器人同时在一个群里时，
各自只处理 @ 自己的消息（groupPolicy=mention），互不干扰。
某个应用配置无法加载时会在启动日志中跳过并继续服务其他应用。

**运行锁**：同一台机器只允许一个 `fx-lark serve` 进程。serve 启动时对
`~/.fx-lark/serve.lock` 加 flock，重复启动直接报错退出（exit 1），提示先停止旧进程。
锁由内核在进程退出/崩溃时自动释放，无需清理残留锁文件。`fx-lark chat` / `topics`
等只读或一次性命令不受锁影响。

### fx-lark chat：机器人主动发消息

用配置中应用（appId 对应）的机器人向管理员、用户、群或话题发文本消息：

```bash
# 发给配置的所有 admins（每人一条单聊）
fx-lark chat --admin --text "部署完成"
# 给某用户发单聊（ou_ 开头）
fx-lark chat --to ou_xxxxxxxx --text "今晚发布"
# 发到某群（oc_ 开头）
fx-lark chat --to oc_xxxxxxxx --text "告警恢复"
# 在某话题（om_ 开头的根消息）内发送；omt_ 开头的话题 ID 也可
fx-lark chat --root om_xxxxxxxx --text "补充说明"
# 话题根 ID 从哪拿：fx-lark topics 列出桥接绑定的所有话题（含表头）
fx-lark topics
# 以另一个配置应用的机器人身份发送（alias 即 apps.<名称> 的 key），触发助手处理
fx-lark chat --root om_xxx --sender public --text "分析刚才的告警"
# 以某用户的身份发进话题（需该用户的 user_access_token）
fx-lark chat --root om_xxx --sender ou_xxx --token "$USER_TOKEN" --text "以该用户身份发送"
# 群内 @ 某人 / @ 所有人（文本消息用 <at> 标签，原样透传）
fx-lark chat --to oc_xxxxxxxx --text '<at user_id="ou_xxxxxxxx"></at> 请查看'
fx-lark chat --to oc_xxxxxxxx --text '<at user_id="all"></at> 全员注意'
# 管道输入多行内容
echo "多行内容" | fx-lark chat --to ou_xxxxxxxx
```

说明：

- 目标三选一：`--to`（ou_/oc_）、`--root`（om_ 话题根消息 / omt_ 话题 ID，自动解析出根消息）、`--admin`（配置的 `admins` 列表逐个单聊）。
- `--root` 的 om_ ID 来源：`fx-lark topics` 列出（来自 state.json 的 topicRootId，输出含表头）；或 `debug = true` 时消息日志的 `root=` 字段；或成员消息的 `[飞书消息上下文]` 中 `root_id` / `thread_id`。
- **`--sender`（以其他配置应用的机器人发送）**：取值为 `apps.<名称>` 的 key（如 `default`/`public`）、appId、或该应用机器人 open_id（`bot-info --all` 查看）。消息由那个应用的机器人真实发出，serve 收到的是 `sender_type=bot` 的消息并按正常逻辑处理（群聊 @ / 话题规则、能力计划按 chat 配置生效）——这是自动化触发助手的推荐方式，无需任何 token。该应用机器人必须在目标群里。`--sender ou_xxx` + `--token`（用户 `user_access_token`）可以人类用户身份发送，token 约 2 小时过期。两者都不带时以 `--lark-appid` 应用的机器人发送（不会触发助手）。
- **多应用与状态文件隔离**：一台机器只运行一个 serve（有运行锁），它服务所有应用；**state 文件按应用隔离**——`default` 应用使用 `~/.fx-lark/state.json`，其他应用自动使用 `state-<应用名>.json`（同目录）；`[apps.<名称>].statePath` 可显式覆盖（`FX_LARK_STATE_PATH` 优先）。workspace 同样是 app 级：`[apps.<名称>].workspace`。
- 内容用 `--text` 提供；省略或为 `-` 时从 stdin 读取。
- **群内 @**：文本消息用 `<at user_id="ou_xxx"></at>` @ 指定成员（填 open_id），`<at user_id="all"></at>` 为 @所有人（需在飞书开放平台给机器人开通相应权限）；标签原样透传，仅群聊有意义。`user_id` 也可以填已配置应用的别名（`default`/`public`）或 appId，发送时自动解析成该应用的机器人 open_id，例如 `<at user_id="default"></at>` 直接 @ 助手。
- `--lark-appid` 选择 `apps` 中的应用；机器人需要相应消息权限（如 `im:message:send_as_bot`）。
- 群级绕过授权（`scope=group` 的 request_bypass）也可以直接手写进 `~/.fx-lark/bypasses.toml`。
- `FX_LARK_BASE_URL` 可覆盖飞书 API 地址（私有化/测试）。

## 能力过滤（MCP / Skills）

`mcp`、`skills`（在 `~/.fx-lark/config.toml` 顶层或 `[apps.<app>.groups.<chat_id>]` 中配置）使用同一套过滤语法，大小写不敏感：

| 写法 | 含义 |
| --- | --- |
| `all` 或留空 | 全部可用（默认） |
| `none` | 全部禁用 |
| `a,b` | 仅启用 `a`、`b` |
| `all,-a` 或 `-a` | 启用除 `a` 外的全部 |

### MCP

- 内置 `feishu` 指桥接自己的 loopback MCP（`ask_user` 交互卡片）；`mcp = "none"` 会一并禁用，此时 Agent 只能用纯文本提问
- 对 `~/.fx/mcp.json` 做过滤：未限制时继续让 fx 原生加载；限制时桥接读取并转换选中的 profile server，作为 ACP `mcpServers` 传入（`profileMcpServers=false`）
- 支持 `stdio`（`command`/`args`/`env`）与 `http`/`sse`（`url`/`headers`），`${VAR}` 会展开
- 注意：fx 的 ACP 始终会额外加载工作区 `.mcp.json` 的项目级 MCP，不受 `mcp` 过滤
- 被跳过的无效 profile server 会在启动日志 `capabilities:` 中说明

### Skills（通过 fx hook 限制）

fx 目前没有 ACP 级 skills 过滤参数，桥接改为使用 fx 的 `PreToolUse` hook 拦截 `skill` 工具调用：

1. 安装 hook（合并写入 `~/.fx/hooks.json`，并在 `~/.fx/settings.json` 启用 `experimental.hooks`）：
   ```bash
   fx-lark hooks install
   # 或在自定义 fx profile 下：FX_HOME=/path/to/fx-home fx-lark hooks install
   ```
2. 在运行 `fx-lark serve` 的工作区信任 hook（fx 要求人工批准）：
   ```bash
   cd <工作区>
   fx hook trust
   ```
3. 重启 `fx-lark serve`；已有会话发送 `/new`。

工作方式：

- 桥接为每个 `fx acp` 会话设置环境变量 `FX_LARK_SKILLS_FILTER=<生效的过滤值>`（`all` 时不设置）
- hook 命令 `fx-lark hook-skill-guard` 在 `PreToolUse` 阶段使用 matcher `*` 覆盖所有工具，执行技能、工具、路径、域名和 shell 策略
  - `skill` 工具：检查 `tool_input.name` 和 `tool_input.location` 中的目录名（按 frontmatter `name` 或目录名匹配）
  - `toolbox` 工具：当 `{"open":"<skill>"}` 打开的是 skill（包括 `kind = "skill"`、`skill:` location 或本地已发现 skill）时，同样按过滤规则拦截
  - `toolbox search/run` 以及打开 MCP server/普通 tool 不会因为 skill 过滤被阻断
  - `read_file` / `write_file` / `edit_file` / `grep_files` / `glob_files` / `shell`：拦截对被禁 skill 目录的直接路径访问、引用技能名的文件搜索，以及 `shell` 命令中对被禁 skill 目录/`SKILL.md` 的访问
- 不允许时返回 `permissionDecision: deny` 和原因，fx 拒绝该次调用
- `fx-lark hooks uninstall` 只移除 `fx-lark-skill-guard`，保留其他 hooks

限制：

- hook 不能隐藏 skill 目录和描述，模型仍能在 catalog / `toolbox search` 结果中看到技能信息；它拦截的是实际加载和直接文件访问
- hook 会拦截明显的 `shell`/`read_file`/`grep_files`/`glob_files` 访问路径，但不是操作系统沙箱：经过混淆的 shell 命令、子进程、已保存在旧会话上下文中的 token/API 知识或网络请求无法完全拦截
- 需要严格隔离时应给 fx 增加原生 skills filter；已有会话发送 `/new` 后旧的 skill 内容才会从上下文中清除
- hook 只对已信任并启用的 fx hooks 生效；`fx hook list` 可确认状态
- 切换 skills 过滤后需要重启桥接并对已有会话 `/new`（环境变量随新的 `fx acp` 进程生效）

### Shell 命令限制（按群）

在 `[apps.<app>]`（app 级）或 `[apps.<app>.groups.<chat_id>]`（群级）下配置命令白名单/黑名单，桥接会把当前会话生效的规则通过环境变量传给 `fx acp`，由 `PreToolUse` hook 在 `shell` 命令执行前拦截：

```toml
# app 级默认
allowedCommands = ["git *", "go test *"]
deniedCommands = ["rm -rf *", "git push *"]

[apps.default.groups.oc_chat_id]
allowedCommands = ["go test *", "git status"]   # 覆盖 app 级；[] 清空 app 允许列表
deniedCommands = ["curl *"]                     # 覆盖 app 级；[] 清空 app 拒绝列表
```

规则：

- 模式使用 `*` 匹配任意字符、`?` 匹配单个字符，匹配完整命令段
- `deniedCommands` 优先：命中任一模式直接拒绝
- `allowedCommands` 非空时，命令的每一段都必须匹配至少一个允许模式
- 策略模式下会拒绝 `$()`、反引号、进程替换等 shell 展开；`;`、`&&`、`||`、`|` 会拆成多个命令段分别校验（多段命令需每段都满足允许列表）
- 策略通过现有 `fx-lark-skill-guard` hook 执行，需要已安装并信任 hook（`fx-lark hooks install` + `fx hook trust`），修改后需重启 `fx-lark serve` 并对已有会话 `/new`
- 这不是完整沙箱：不匹配列表的绕过方式（如变量展开、脚本内部调用、子进程）无法绝对阻断；需要强隔离时应使用操作系统沙箱/容器
- fx 原生的 `permission` 规则位于 `~/.fx/settings.json`（`"permission": {"bash": {"rm -rf *": "deny"}}`）或工作区 `.fx/settings.json`，作用于全局/工作区，不能按飞书群区分

### 工具 / 路径 / 域名策略（按群严格隔离）

fx-lark 在同一个 `PreToolUse` hook 中统一执行以下策略，可按全局或群覆盖：

```toml
[apps.default.groups.oc_strict]
skills = "faceapi"
mcp = "none"
allowedTools = ["skill", "toolbox", "read_file", "grep_files", "glob_files"]
deniedTools = ["shell", "write_file", "edit_file", "web_fetch", "subagent", "install_skill"]
allowedPaths = ["~/face-workspace"]
deniedPaths = ["~/.fx", "~/.fx-lark", "~/.agents", "~/.ssh"]
writePaths = []
allowedDomains = []
deniedDomains = ["localhost", "127.0.0.1", "*.internal"]
allowedCommands = ["curl *"]
```

规则：

- 工具策略：`deniedTools` 优先；`allowedTools` 非空时，未列出的工具全部拒绝；支持 `*` / `?` 和常见别名（`bash` = `shell`、`read` = `read_file`、`edit` = `edit_file`、`grep`、`glob`、`webfetch`）。
- 路径策略：作用于 `read_file`、`write_file`、`edit_file`、`grep_files`、`glob_files`、`vision` 和 `shell`（cwd + 命令中的明显路径）；路径会做 `~` 展开、相对 workspace 解析和软链规范化。`grep_files` / `glob_files` 搜索目录包含任一 `deniedPaths` 时也会拒绝，防止从父目录间接搜索到被禁路径；glob 模式包含 `..` 逃逸会被拒绝。
- shell 路径检查为尽力而为：绝对路径、`~`、含 `/` 的相对路径、相对 cwd 存在的裸文件/目录名、`file://` URL、`--opt=/path`、`-o/path` 短选项内嵌值、重定向目标都会检查；路径策略模式下禁止 `$` / 反引号展开。不带 `/` 且不存在的裸词（如 `git status`）不视为路径。
- 域名策略：作用于 `web_fetch`，只校验初始 URL 的 host；`*.example.com` 匹配任意子域名，不匹配裸域 `example.com`。
- `toolbox` 本身也受工具策略控制；`toolbox run <tool>` 会递归（最多 5 层，超过即拒绝）用同一套策略检查被调用的目标工具及其 `arguments`，嵌套的 `toolbox run toolbox` 与嵌套 `open` skill 同样被检查，不能通过 toolbox 绕过。
- 所有策略依赖已安装并信任 hook（`fx-lark hooks install` + `fx hook trust`）；修改后需重启 `fx-lark serve` 并对已有会话执行 `/new`。
- 这仍是策略门而非 OS 沙箱：shell 命令解析是尽力而为，重定向、脚本内部调用、子进程、网络重定向和已进入上下文的旧内容无法完全隔离；强隔离请配合独立工作区、低权限用户、容器/沙箱和 fx 原生 `permission` 规则。

### 管理员绕过（admins）

在 app 或群级配置 `admins = ["ou_xxx"]`（飞书 open_id）。管理者的消息即使在受限群里也会绕过上述 skills / 工具 / 路径 / 域名 / shell 命令策略，并按 `mcp = "all"` 加载 MCP（含 ask_user 卡片）；群内其他成员照常受限。

- 身份依据消息事件里的 `sender_open_id`（飞书服务端填充，发送者不可伪造），不是消息文本。
- 同一会话中发送者能力不同（管理员 ↔ 普通成员）时，下一条消息开始处理前会重置 fx 会话：上下文清空、工作区保留，避免受限/不受限上下文互相泄漏；`/status` 中「管理员模式」显示当前状态。
- 群级 `admins = []` 可对个别群（如严格告警群）关闭绕过；未写的群继承 app / 全局列表。
- 修改 `admins` 后需重启 `fx-lark serve`。

### 管理员审批的按人绕过（request_bypass）

非管理员成员也可以申请临时绕过：当工具调用被策略拒绝或用户询问能否解除限制时，Agent 调用 loopback MCP 的 `request_bypass` 工具，桥接发出审批卡片，**仅管理员**点击「允许」才生效：

- Agent 传入 `restriction`（`all` / `skills` / `tools` / `paths` / `domains` / `commands`，对应上面各策略类型）、`scope`（`topic` = 当前话题会话 / `group` = 整个群）、`reason`。
- 卡片选项：「允许（仅请求者）」— 只对发起请求的那个人生效；「允许（所有人）」— 对该范围内所有人生效；「拒绝」。点击者的 `open_id` 来自卡片回调（服务端填充），不是管理员则一律拒绝。
- **`scope = topic`：仅记录在内存中**，重启后失效，且只作用于当前话题会话。
- **`scope = group`：写入 `~/.fx-lark/bypasses.toml`**（自动管理的 TOML，`[[grant]]` 条目含 chat_id / type / open_id / reason / approved_by），重启后仍生效；可手动编辑或删除条目，文件损坏时拒绝追加并告警。
- 授权从**下一条消息**开始应用（能力计划按消息发送者计算）：任何能力计划变化都会重建 fx 会话并**清空上下文**，避免管理员、普通用户或 bypass 计划之间共享历史。批准后 Agent 会提示用户重新发送请求。
- `ask_user` / `request_bypass` 两个元工具不受工具策略和 skills 过滤拦截（否则无法发起审批）；`mcp = "none"` 的群里 `ask_user` 仍不可用，但 `request_bypass` 保持可达，因此仍可发起审批。
- 未配置 `admins` 的聊天无法发起审批（没有人能批准）。

### 如何获取 open_id

- **机器人自己的 open_id**：`fx-lark bot-info`（当前应用）或 `fx-lark bot-info --all`（列出配置中的所有应用，输出 `应用名 <TAB> appId <TAB> open_id`）；`fx-lark serve` 启动日志也会打印当前应用的 bot open_id。机器人的 open_id 可用于群里 `<at user_id="..."></at>` @ 机器人本身，或区分多台机器人。
- **用户（成员）的 open_id**：
  - 让成员给机器人发一条消息，消息的 `[飞书消息上下文]` 块里 `sender_open_id` 即其 open_id（`debug = true` 时桥接日志同样可见）
  - `request_bypass` 审批卡片上会显示请求者的 open_id
  - 飞书管理后台（成员详情）或通讯录 API
- open_id 的用途：`admins` 配置、`fx-lark chat --to ou_xxx`、群内 `<at user_id="..."></at>`。

## 交互式提问（点击/多选）

fx 内置的 `ask_user_question` 在 ACP 模式下不可用，因此桥接在进程内启动了一个仅监听 `127.0.0.1` 的 loopback MCP server（每个飞书会话独立随机路径），通过 `session/new` 的 `mcpServers` 提供给 `fx acp`，并追加系统提示让 Agent 优先调用 `ask_user` 工具：

- **单选**：问题以飞书卡片发出，选项是按钮，点一下即提交
- **多选**：选项按钮显示 `☐/☑`，点击切换后点“提交”
- **自由回答**：等待回答期间，直接回复文字消息即作为答案（不再新起一轮对话）
- **多题**：一次多个问题按顺序逐题发卡片
- **取消/超时**：点“取消”、发 `/stop`、点回复卡“停止”或超时后返回 `(user cancelled the question)`
- **回答后合并**：问题与答案作为一个记录块追加到当前回合的流式卡片上（❓ 问题标题加大字号 + 全部选项罗列、已选项 `☑️` 标记 + `✅ 回答`，浅灰底色与 AI 内容区分），随后的 agent 输出接在其后；单独的问题卡片随即撤回删除，话题里每个回合只留一张卡片。取消/超时不下架（卡片停留在已取消/超时状态）
- 回答后卡片更新为“已回答”并显示所选内容

## 聊天内命令

| 命令 | 说明 |
| --- | --- |
| 直接发文字 | 发送给当前会话的 fx，队列串行处理 |
| `/stop` | 停止当前会话正在运行的一轮（卡片上的「停止」按钮等效）；在话题外发送时会停止同一群/单聊下所有正在处理的会话 |
| `/new` | 结束当前 fx 会话并立即创建新会话，工作区回落到全局配置的 `workspace`，回复新会话 ID 和工作区 |
| `/mode [topic\|shared]` | 切换群会话模式（管理员，持久化）：`topic`=每次 @ 新建话题会话（默认）；`shared`=整群共享一个会话（p2p 方式，`/new` 重置，间隔超 10 分钟先询问是否开新会话） |
| `/status` | 查看会话 key、工作区、fx 会话 ID、模型、是否处理中/排队数 |
| `/workspace <目录>` | 切换该飞书会话的工作区并重置会话 |
| `/help` | 命令列表 |

## 上下文与话题（群聊 / 单聊）

- **话题内回复不需要 @**：机器人回复后自动创建话题，在该话题内直接发言即可，上下文延续。
- **引用/回复**机器人的消息：同样延续该会话上下文。
- **直接 @** 机器人（不在话题/引用内）：开启**全新会话**并自动创建新话题；机器人回复末尾会附提示。
- **@ 了别人则不打扰**：消息里 @ 了具体成员但不是本机器人（人或机器人发的都一样），机器人忽略该消息，即使话题已参与。
- **需要明确开新话题**：发 `/new` 后，在该话题内直接回复；或在飞书客户端“创建话题”后在该话题内 @ 机器人一次。
- **让机器人安静**：两级回复模式，话题继承群级。
  - 话题级：`/reply mention`（仅 @ 才回）、`/reply always`（恢复）、`/reply default`（清除覆盖），内存内有效；也可让助手调用 `set_reply_mode` 工具（scope=topic）。
  - 群级：`/reply group mention|always|default`，或助手调用 `set_reply_mode`（scope=group）。**持久化**（`replymodes.toml`，重启保留）并**同时调整该群生效的 groupPolicy**：mention=整个群仅 @ 才回、always=回复所有消息；所有话题默认继承群级。仅管理员可调整。
  - `/reply` 查看当前模式；`/status` 的「回复模式」同时显示话题级与群级。
- 单聊（p2p）：普通消息走共享会话（`p2p:<sender_open_id>`），直到 `/new`；在单聊里**主动 @ 助手**会开启全新会话并创建话题（`p2p:<sender>:thread:<message_id>`），在该话题内引用/回复即可延续上下文，各话题之间、话题与共享会话互不影响；机器人回复末尾会附提示。
- **整群共享会话模式**：`sessionMode = "shared"`（配置，全局或按 `chat_id` 覆盖）或管理员 `/mode shared` 切换——即 p2p 方式：所有消息（@ 与否）共享同一上下文，`/new` 重置，机器人不再创建话题；`/mode topic` 切回话题模式，`/mode` 查看当前模式。**间隔处理**：新消息距上次处理的消息超过 `sessionGapAskSec`（默认 600 秒，`0` 关闭；单聊普通消息同样生效）时，按 `sessionGapAutoReset` 自动开启新会话（回复注明“已自动开启新会话”）或先用 ask_user 卡片询问（超时或取消按“继续当前会话”处理，`/new` 会重置计时）。
- 前提：`groupPolicy = "mention"` 时以上规则才生效；“话题内免 @”仅对该机器人已参与过的话题生效（避免响应群里所有无关话题）。

### 机器人（自动化）发来的消息

其他机器人/自动化（`sender_type = "bot"`）发进群或会话的消息与用户消息**遵守完全相同的规则**：@ 机器人才响应（或话题内免 @），@ 了别人则忽略——可以用另一个机器人在群里模拟正常人验证规则。用 `chat --sender <应用别名>` 发送时，消息文本里带 `<at user_id="default"></at>` 即可 @ 助手触发处理。

## 验证与测试

```bash
go vet ./...
go test ./...
# 可选：通过真实模型跑一轮 fx acp（消耗少量额度）
FX_LARK_LIVE_TEST=1 go test ./internal/fxsession -run TestLivePrompt -v
```

测试覆盖：会话 key/群聊 @ 判定/文本与富文本解析、卡片 JSON、连接真实 `fx acp` 创建与重置会话、以及真实模型流式正文。

## 目录结构

```text
main.go                       入口、信号处理
internal/config/              配置加载（apps 多应用 config.toml / 环境变量）
internal/state/               conversation → fx session 绑定持久化
internal/feishu/              飞书事件模型、消息解析、开放平台 HTTP 客户端
internal/card/                飞书 2.0 卡片 JSON（回复卡、问题选择卡）
internal/reply/               CardKit 流式卡片与回退回复
internal/ask/                 ask_user 工具参数校验与答案编码
internal/mcphttp/             loopback MCP Streamable HTTP server
internal/fxsession/           `fx acp` 子进程与 JSON-RPC / 会话管理
internal/bridge/              消息路由、去重、命令、待回答问题、按会话队列
examples/skills/fx-lark-config/ 配置 fx-lark 的 skill（可 ln 到 ~/.agents/skills）
```

## 已知限制 / 后续可扩展

- 目前支持文本、富文本（post）、图片和文件消息；音频、视频、表情等暂不支持，会提示用户改发文本、图片或文件
- 群聊 `open` 策略需要飞书后台额外开通“获取群组中所有消息”权限
- 尚未实现 `/model`、`/thinking`、历史会话卡片选择、卡片按钮交互式回调等
- 长回复写入卡片超过飞书卡片大小上限时会回退为分片文本消息
- 建议不要把 `~/.fx-lark/config.toml`、`~/.fx-lark/state.json` 提交到仓库
- skills 过滤依赖 fx profile 中的 `hooks.json`、`settings.json`（`experimental.hooks`）和 `hooks-trust.json`；不要把信任文件随意复制到其他机器
