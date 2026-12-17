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
| 单聊 | `p2p:<sender_open_id>` |
| 群聊（非话题） | `group:<chat_id>` |
| 群聊话题 / 回复串 | `group:<chat_id>:thread:<thread_id / root_id / parent_id>` |

## 快速开始

### 1. 飞书开发者后台确认

- 事件与回调 → 订阅方式：**长连接**（已确认）
- 已订阅事件：`im.message.receive_v1`（接收消息）
- 已开通权限：读取用户发给机器人的单聊消息、获取群组中用户@机器人消息
- 卡片交互（停止按钮）通过长连接回传，不需要公网 Webhook

### 2. 配置

创建 `~/.fx-lark/config.json`（权限 600）：

```json
{
  "appId": "cli_xxxxxxxx",
  "appSecret": "<从飞书开发者后台 凭证与基础信息 复制>",
  "domain": "feishu",
  "permissionMode": "auto",
  "groupPolicy": "mention",
  "streaming": true,
  "fxBin": "fx"
}
```

也可用环境变量覆盖：`FX_LARK_APP_ID`、`FX_LARK_APP_SECRET`、`FX_LARK_DOMAIN`、`FX_LARK_WORKSPACE`、`FX_LARK_PERMISSION_MODE`、`FX_LARK_GROUP_POLICY`、`FX_LARK_FX_BIN`、`FX_LARK_STATE_PATH`、`FX_LARK_DEBUG=1`。

配置里没有 App Secret 时会回退读取 `~/.pi/agent/feishu/config.pi.json`（当前该文件里的 secret 已失效，建议以 `~/.fx-lark/config.json` 为准）。

配置项：

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `appId` / `appSecret` | - | 飞书应用凭证 |
| `domain` | `feishu` | `feishu` 或 `lark` |
| `workspace` | 启动时当前目录 | `fx acp` 的工作目录；可用 `/workspace` 按会话切换 |
| `permissionMode` | `auto` | 传给 `fx acp`：`auto` / `ask` / `full-access` |
| `groupPolicy` | `mention` | 群聊是否必须 @机器人；`open` 表示群里所有消息都处理（需后台开通“获取群组中所有消息”权限） |
| `streaming` | `true` | CardKit 流式卡片；关闭后完成时一次性回复卡片 |
| `reactEmoji` | `Get` | 收到消息后先点的表情回执（`none`/`off` 关闭） |
| `fxBin` | `fx` | fx 可执行文件路径 |
| `statePath` | `~/.fx-lark/state.json` | 会话绑定持久化文件 |
| `debug` | `false` | 打印 ACP / fx stderr 调试日志 |

### 3. 构建与运行

```bash
go build -o fx-lark .
cd <你希望 fx 默认工作的目录>
/path/to/fx-lark/fx-lark
```

看到以下日志即已连上飞书：

```text
bot open_id: ou_...
feishu long connection ready (app=cli_xxxxxxxx domain=feishu)
```

然后直接在飞书单聊给机器人发消息；群聊里 @它。回复先显示「正在回复…」流式卡片，生成结束后卡片变为正式回复。

## 聊天内命令

| 命令 | 说明 |
| --- | --- |
| 直接发文字 | 发送给当前会话的 fx，队列串行处理 |
| `/stop` | 停止当前正在运行的一轮（卡片上的「停止」按钮等效） |
| `/new` | 结束当前 fx 会话并清除绑定，下一条消息开启新会话 |
| `/status` | 查看会话 key、工作区、fx 会话 ID、模型、是否处理中/排队数 |
| `/workspace <目录>` | 切换该飞书会话的工作区并重置会话 |
| `/help` | 命令列表 |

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
internal/config/              配置加载（config.json / 环境变量 / pi 回退）
internal/state/               conversation → fx session 绑定持久化
internal/feishu/              飞书事件模型、消息解析、开放平台 HTTP 客户端
internal/card/                飞书 2.0 卡片 JSON（运行中/完成/停止/失败）
internal/reply/               CardKit 流式卡片与回退回复
internal/fxsession/           `fx acp` 子进程与 JSON-RPC / 会话管理
internal/bridge/              消息路由、去重、命令、按会话队列、worker
```

## 已知限制 / 后续可扩展

- 目前只处理文本与富文本（post）消息；图片、文件等附件暂不支持，会提示用户改发文本
- 群聊 `open` 策略需要飞书后台额外开通“获取群组中所有消息”权限
- 尚未实现 `/model`、`/thinking`、历史会话卡片选择、卡片按钮交互式回调等
- 长回复写入卡片超过飞书卡片大小上限时会回退为分片文本消息
- 建议不要把 `~/.fx-lark/config.json`、`~/.fx-lark/state.json` 提交到仓库
