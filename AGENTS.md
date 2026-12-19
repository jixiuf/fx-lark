# AGENTS.md · fx-lark 项目规则

本文件约束在本仓库内工作的 AI Agent。与 `~/.fx/AGENTS.md` 全局安全准则叠加，冲突时以全局准则为准。

## 项目概述

fx-lark 是飞书（Feishu/Lark）与本机 fx Agent 之间的桥接：飞书长连接收消息 → 按飞书会话维护 `fx acp` 子进程 → 回复写回流式卡片。每个应用（`[apps.<名称>]`）、每个群/单聊（`groups.<chat_id>`）都有独立的能力策略（mcp / skills / 工具 / 路径 / 域名 / shell 命令），通过 fx `PreToolUse` hook 强制执行。完整功能与配置说明见 `README.md` 和 `examples/skills/fx-lark-config/SKILL.md`，不要在本文重复。

## 常用命令

```bash
go build -o fx-lark .        # 构建
go vet ./... && go test ./... # 提交前必须全部通过
gofmt -w <文件>               # gofmt 干净是硬性要求
make install                 # 复制到 /usr/local/bin —— 系统级变更，先征得用户同意
FX_LARK_LIVE_TEST=1 go test ./internal/fxsession -run TestLivePrompt -v  # 真实模型联测，消耗额度，仅在用户要求时跑
```

## 目录职责

- `main.go` — CLI 入口：`serve`（不带 `--lark-appid` 服务所有应用）/ `chat` / `topics` / `bot-info` / `list-mcp` / `list-skills` / `hooks install|uninstall` / `hook-skill-guard` / `init` / `version`
- `internal/config/` — config.toml 解析；多应用、群级覆盖、`StatePathFor`（state 文件路径的唯一来源）、迁移警告（`Warnings`）
- `internal/bridge/` — 消息路由、按会话串行 worker、能力计划（capabilityPlan）、ask_user / request_bypass 卡片、空闲回收
- `internal/fxsession/` — `fx acp` JSON-RPC 子进程与会话生命周期
- `internal/skillhook/` + `internal/fxhook/` — PreToolUse hook：matcher `*` 覆盖所有工具，执行技能 / 工具 / 路径 / 域名 / shell 命令策略
- `internal/feishu/` / `internal/state/` / `internal/card/` / `internal/reply/` / `internal/ask/` / `internal/mcphttp/` / `internal/bypass/` / `internal/caps/` — 各自单一职责

## 关键不变量（改代码前先读）

1. **能力策略经环境变量 + hook 生效**：桥接为每个 `fx acp` 进程设置 `FX_LARK_SKILLS_FILTER` 与 `FX_LARK_*` 策略变量；hook 命令 `fx-lark hook-skill-guard` 拒绝时返回 `permissionDecision: deny`。环境变量随进程创建固化，因此**切换能力计划必须重建 fx 会话**（见 `applyCapabilities`）——禁止试图热更新已运行会话的策略。
2. **上下文隔离优先于便利**：管理员 / 普通用户 / bypass 授权切换计划时丢弃旧 fx 会话（旧上下文不带入新计划），这是有意的安全行为，不要"优化"掉。
3. **`system_prompt` 是追加语义**：app 级在前、`groups.<chat_id>.system_prompt` 在后，`\n\n` 拼接（`SystemPromptForChat`）。其余所有群级字段（mcp / skills / allowedTools / deniedTools / allowedPaths / deniedPaths / writePaths / allowedDomains / deniedDomains / allowedCommands / deniedCommands / admins / permissionMode / groupPolicy）是**覆盖语义**：不写继承，写 `[]` 显式清空。两者语义不同，不要混用实现。
4. **meta 工具豁免是精确匹配**：`ask_user` / `ask_user_question` / `request_bypass` / `mcp_feishu_ask_user` / `mcp_feishu_request_bypass`（见 `checkCallPolicy`）。禁止改成子串或后缀匹配——任何放宽都会让仿冒工具名绕过整个策略。
5. **`StatePathFor` 是 state 文件路径的唯一来源**：不要为 state 路径引入第二处推导；`FX_LARK_STATE_PATH` 只在该函数处理。
6. **hook 是策略门，不是沙箱**：shell 解析是尽力而为（禁止 `$()` / 反引号 / 变量展开，拆段校验），文档中所有"不是完整沙箱"的表述都要保留，不要删除这些免责说明。
7. **toolbox run 递归检查**：`toolbox run <tool>` 的目标工具走同一套策略，嵌套深度上限 `maxToolboxRunDepth`（超限拒绝而非跳过）。

## 新增配置字段的完整清单

新增一个可配置字段必须同步以下位置，缺一不可（有测试锁住模板字段）：

1. `internal/config/config.go`：`AppConfig` 或 `GroupConfig` 结构体 tag、`Load` / `normalizeGroupPolicy`、`XxxForChat` 方法、`configTemplate` 注释
2. `internal/config/*_test.go`、`internal/bridge/new_test.go`
3. `internal/config/template_test.go`（模板字段断言）
4. `README.md` 配置表、`examples/skills/fx-lark-config/SKILL.md`、`main.go` 帮助文本（rootUsage）

## 安全红线

- `appId` / `appSecret` 只存在于用户本机 `~/.fx-lark/config.toml`（权限 600），**严禁**写入仓库、测试夹具、文档或提交信息；测试一律用 `cli_test` / `sec` 这类假值。
- `~/.fx-lark/config.toml` 是用户生产配置：**禁止**对它运行 `fx-lark init --force`、覆盖写或任何未要求的修改（历史上发生过覆盖事故，靠 fx 会话日志才恢复）。
- `.gitignore` 已忽略 `/fx-lark` 二进制与 workspace 内 `.fx-lark/` state 目录；不要提交两者。
- 修改策略 / hook 逻辑必须带对应 `internal/skillhook` 测试，且新增绕过路径（如新的嵌套调用形式）要先写"应被拒绝"的测试再实现。
- 对真实飞书应用发消息的联测（`fx-lark chat`）需要用户明确指示。

## 提交与风格

- 提交信息用英文 Conventional Commits：`feat:` / `fix:` / `refactor:` / `docs:` / `chore:` / `style:`，一行主题即可；提交信息必须与 diff 内容一致（不要把未包含的改动写进消息）。
- 提交前：`gofmt` 干净、`go vet ./...`、`go test ./...` 全绿。
- 用户可见字符串（回复、卡片、拒绝原因）用中文；代码注释与标识符用英文，解释"为什么"而非"是什么"。
- 测试用表驱动 + `t.TempDir()` + `t.Setenv`；涉及真实模型或真实飞书的测试必须由环境变量门控（如 `FX_LARK_LIVE_TEST`）默认跳过。
- 单一 `master` 分支；除非用户明确要求，不要 push、不要建 tag。
- 目前为快速迭代阶段，重构要求干净、不兼容老行为、旧配置,废弃代码、逻辑、变量要及时清除,避免代码臃肿
- 重构时要从架构层面思考方案是否合适，不要workaround,要从根源上解决问题、设计架构
