# Grok CLI 接入 Implementation Plan

**Goal:** `agent-monitor plugin install grok` 一键安装 grok 插件，grok 的会话（轮次、模型与 token、工具/MCP/Skill）实时上报到 Langfuse，与 Claude Code、agy 对齐。

**Architecture:** 新增 `internal/adapter/grok` 解析 `~/.grok/sessions/<cwd>/<sid>/updates.jsonl`；复用 collector / pipeline / sink / store；`plugin` 子命令在临时目录组装插件并调用 `grok plugin install --trust`。

**Tech Stack:** Go，现有依赖（fsnotify、yaml.v3、OTLP proto、sqlite），无新依赖。

**Spec:** `docs/superpowers/specs/2026-12-11-grok-adapter-design.md`

## Global Constraints

- Agent 名 `grok`；`Session.Client = "grok"`；插件名 `agent-monitor`。
- trace key = `_meta.promptId`（缺失退化 `prompt-<promptIndex>`）；turn key = `turn:<traceKey>`；generation key = `gen:<traceKey>`；tool key = `tool:<toolCallId>`。
- 每轮一个 Generation，usage 来自 `turn_completed.usage`；费用由 Langfuse 价格表算，`costUsdTicks` 只进 metadata。
- hook `--agent grok` 不向 stdout 写任何内容，退出码 0；插件**不注册** `PreToolUse`。
- 不注册 `Notification`（grok 通知与 claude-code 语义不同，sapaude-msgs 只覆盖 claude-code）。
- 每个任务结束跑 `go test ./...`；不做 git commit（工作区有用户未提交改动）。

## Review Focus

- `user_message_chunk` 行没有 `promptId` → 先暂存用户文本，等首条带 `promptId` 的行开轮（Task 3 测试 `TestPendingPromptAttachesToTurn`）。
- 半行写入 → Tailer 只交付完整行；坏 JSON 计入 skipped。
- 工具只有 `tool_call` 无 completed update → 轮结束时 `WARNING` + `incomplete: no tool result`。
- 同一 `toolCallId` 多个 `tool_call_update` → 只产出一个 span（Task 5 测试）。
- 升级安装 → 先卸载再装，最终只有一个 `agent-monitor`（Task 8 测试 `TestInstallReinstalls`）。

---

### Task 1: 配置 `agents.grok`

**Files:** `internal/config/config.go`, `internal/config/config_test.go`, `configs/agent-monitor.example.yaml`

- [ ] 测试：默认值 `Grok{Enabled:true, DataDir:<home>/.grok}`；yaml `agents: {grok: {enabled: false, data_dir: ~/x}}` → 解析与展开。
- [ ] 实现 `type Grok struct{ Enabled bool; DataDir string }`、defaults、`Load` 中 expand。

### Task 2: 适配器骨架（路径、hook、行模型）

**Files:** Create `internal/adapter/grok/{adapter.go,line.go,adapter_test.go,line_test.go}`

- `AgentName = "grok"`、`ClientName = "grok"`；`New(dataDir string) adapter.Adapter`；`splitPath` 匹配 `…/sessions/<组>/<sid>/updates.jsonl`；`ParseHook` 兼容两种键名，Event 取 PascalCase。
- 测试：路径匹配/拒绝、SessionOf、ParseHook（SessionStart / Stop / SessionEnd 真实样本）。

### Task 3: parser 轮次与 generation

**Files:** Create `internal/adapter/grok/parser.go`, `parser_test.go`

- 状态机：pending user text → 首条带 promptId 的行开轮 → thought/message 累积 → `turn_completed` 产 turn 根 + generation。
- 测试：单轮无工具、promptId 缺失退化、未完成行 Flush、多轮分 trace。

### Task 4: 工具 Span、MCP、Skill、子 agent

**Files:** Modify `parser.go`, `line.go`；新增 `naming.go`、`naming_test.go`

- `tool_call` + completed `tool_call_update` → 工具 span；`use_tool` → `mcp:<server>/<tool>`；skill 工具 → `skill:<name>`；`spawn_subagent` → metadata `subagent_session_id`；无结果 → WARNING。
- 测试：三种命名、状态 ERROR、incomplete、重复 update 只出一个 span。

### Task 5: 接入 agents / hook 命令

**Files:** `internal/agents/agents.go`, `cmd/agent-monitor/hook.go`（+测试）

- `Enabled` 追加 grok；`hookAdapter` 加 `grok`；`writeHookAck` 对 grok 不输出。
- 测试：`--agent grok` 时 stdout 为空。

### Task 6: 插件安装命令 `plugin install grok`

**Files:** `cmd/agent-monitor/plugincmd.go`（+测试）、`plugins/grok/`、`Makefile`、`scripts/sync-version.sh`

- staging：`plugin.json` + `hooks/hooks.json`（SessionStart/UserPromptSubmit/PostToolUse/Stop/SessionEnd/SubagentStop）+ `bin/agent-monitor`；调用 `grok plugin validate` → 卸载旧版 → `install --trust` → `plugin list --json` 核对启用 → ensureDaemon。
- 测试：fake grok CLI，覆盖成功/重装/装失败/卸载/status/未启用。

### Task 7: 版本与文档

- `./scripts/bump-version.sh minor` → 0.2.0，同步 `plugins/claude-code` 与 `plugins/grok` 的 manifest；README 增加 grok 段。

### Task 8: 真机验收

- `make release LEVEL=minor`；`./bin/agent-monitor plugin install grok`；`grok -p "…"` 跑一次带工具的会话；查 Langfuse（localhost:3000）确认 `agent:grok` 的 trace / generation / tool span。
