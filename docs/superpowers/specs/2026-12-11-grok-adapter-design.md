# agent-monitor：Grok CLI 接入设计

日期：2026-12-11
状态：已确认方向，按此实现

## 1. 背景与意图

agent-monitor 已经能把 Claude Code、Antigravity CLI（agy）的执行过程上报到 Langfuse。本机新增了 xAI 的 Grok CLI（`grok` 1.0.106），既用于问答也用于编码，日常还有 Orca 机器人在后台调用它。目标同样是：装上 agent-monitor 的 grok 插件后，正常用 grok 跑任务，就能在 Langfuse 里看到会话、每轮对话、模型 token 与工具调用。

用户的期望："grok 也像 claudecode / agy 一样，通过 hook 把整个 Agent 会话上报到 Langfuse，主要是新增一个 adapter；插件用 grok 自己的机制装。"

## 2. 目标 / 非目标 / 反目标

**目标**

- `agent-monitor plugin install grok` 一条命令完成 grok 插件安装并保证守护进程在运行；`status` / `uninstall` 同理。
- 装好后用 grok 跑一个任务，Langfuse 里能看到：Session → 每轮 Trace → Generation（模型、token）/ 工具 Span / Skill / MCP 调用。
- 与其他 agent 的层级、命名、tag 保持一致，只把 `agent:` tag 换成 `grok`。
- 插件版本随项目 VERSION 升一个次版本（0.1.1 → 0.2.0）。
- `agent-monitor import` 能补传历史 grok 会话。

**非目标（本版）**

- 不追求每次模型调用一个 Generation：grok 只按轮落盘 usage（见 3.3），本版每轮一个 Generation。
- 不做 grok 与 Claude Code 的 hook 去重联动（不修改 `~/.claude/settings.json` 相关行为）；grok 读 Claude 配置是其兼容特性，默认关闭与否不影响本插件。
- 子 agent 暂不做嵌套树：`spawn_subagent` 只记一个工具 Span 和子会话 id，子会话按独立 Session 上报（见 6）。
- 不解析 `events.jsonl`（其中 `loop_started` 无 token 数据）、`chat_history.jsonl`（无 usage）。

**反目标（出现即视为失败）**

- 改变 grok 的行为：hook 不得阻塞、拦截、改写工具调用，不得向模型注入内容。
- 重复上报：实时、重启补读、import 多次执行后 Langfuse 中每个对象只有一份。
- 链路断裂：同一轮的用户消息、模型输出、工具调用散落在不同 trace 里。

## 3. 调研结论（grok 1.0.106，本机实测）

### 3.1 hook

- hook 来源：`~/.grok/hooks/*.json`、项目 `.grok/hooks/`、插件内 `hooks/hooks.json`、`config.toml`，以及兼容来源 `~/.claude/settings.json`。本方案用**插件内 hooks**。
- 插件：目录内 `plugin.json`（`name`/`version`/`description`）+ 标准组件目录（`hooks/hooks.json`、`skills/`、`commands/`…）。`grok plugin validate <dir>` 可校验通过；`grok plugin install <dir|git> --trust` 安装；`grok plugin list --json` 列出；`grok plugin uninstall/enable/disable <name>`。
- 事件：`SessionStart`、`UserPromptSubmit`、`PreToolUse`、`PostToolUse`、`PostToolUseFailure`、`Stop`、`StopCancelled`、`SubagentStart`、`SubagentStop`、`Notification`、`SessionEnd` 等。
- stdin 是 JSON 信封：顶层同时给出 camelCase 和 snake_case 两种键。`hook_event_name` 是 **PascalCase**（`SessionStart`），`hookEventName` 是 **snake_case**（`session_start`）；`session_id`/`sessionId`、`cwd`、`transcriptPath`/`transcript_path` 等。
- 实测各事件带什么：`SessionStart` 只有 `session_id`/`cwd`/`source`；`UserPromptSubmit` 多 `prompt`/`promptId`；`Stop` 带 `transcript_path`（直接指向 `updates.jsonl`）、`last_assistant_message`、`promptId`；`SessionEnd` 带 `transcript_path`。
- 输出：非阻塞 hook 无需输出，exit 0 即视为允许；空输出不改变任何行为。所以本插件**不向 stdout 写任何东西**（与 claude-code 相同，区别于 agy 必须回 `{}`）。

### 3.2 数据位置

```
~/.grok/sessions/<URL编码的cwd>/<session-id>/
  summary.json            # {info:{id,cwd}, created_at, updated_at, num_messages, current_model_id,…}
  updates.jsonl           # 权威事件流（本方案的唯一数据源）
  chat_history.jsonl      # 发给模型的原始消息（无 usage）
  usage.json              # 按轮的 token/费用汇总
  system_prompt.txt / tool_definitions.json / prompt_context.json
  events.jsonl            # 平台事件（28 次工具调用、18 次 loop_started，无 token）
  signals.json / plan.json / rewind_points.jsonl / subagents/
```

### 3.3 updates.jsonl 行格式

每行 `{"timestamp":秒, "timestamp_us":微秒, "method":"session/update", "params":{"sessionId":…, "update":{"sessionUpdate":…, …}, "_meta":{…}}}`。`params._meta` 在被观察的行上带 `promptId`、`turnStartMs`、`streamStartMs`、`totalTokens`。

本方案用到的 `sessionUpdate`：

| 类型 | 含义 | 关键字段 |
|---|---|---|
| `user_message_chunk` | 用户输入分片 | `content.text`；`_meta.modelId`、`_meta.promptIndex` |
| `agent_thought_chunk` | 思考分片 | `content.text`；`_meta.promptId` |
| `agent_message_chunk` | 模型回复分片 | `content.text`；`_meta.promptId` |
| `tool_call` | 工具调用开始 | `toolCallId`、`title`、`rawInput`、`_meta["x.ai/tool"].name/kind` |
| `tool_call_update` | 工具进度/结果 | `toolCallId`、`status`（`completed` 等）、`content[].content.text`、`rawOutput.output_for_prompt` |
| `turn_completed` | 一轮结束 | `prompt_id`、`stop_reason`、`usage{inputTokens,outputTokens,cachedReadTokens,cacheCreationTokens,reasoningTokens,modelCalls,costUsdTicks,modelUsage{model:…}}` |
| `hook_execution` | hook 执行记录 | 忽略 |

**token 粒度**：只有 `turn_completed`（及 `usage.json`）有数值，且是"轮"合计（例如 `modelCalls: 3` 但只有一个 `inputTokens`）。`chat_history.jsonl` 每条消息无 usage，`events.jsonl` 的 `loop_started` 无 token，`params._meta.totalTokens` 是上下文大小而非消耗。结论：本版按轮上报一个 Generation。

**工具结果**：`tool_call`（Pending）→ 若干 `tool_call_update`（先补充 title/rawInput）→ 一个 `status: completed` 的 update 带 `content` 或 `rawOutput`。同一 `toolCallId` 关联。

**MCP 与 Skill**：MCP 统一经 `use_tool` 元工具调用，参数带完整 `server__tool` 键；skill 通过 skill 工具加载（本机历史会话尚未出现，字段以真实运行验证为准）。命名规则沿用 claude-code：`mcp:<server>/<tool>`、`skill:<name>`，其余 `tool:<name>`。

## 4. 方案

### 4.1 总体

```
grok ──追加写──> ~/.grok/sessions/<cwd>/<sid>/updates.jsonl
 │                              │ fsnotify + 定期扫描
 └─ hook（插件，无输出）─unix socket─> agent-monitor daemon ──pipeline──> Langfuse
```

hook 只负责"叫醒"守护进程去读文件；真正的数据全部来自 `updates.jsonl`。所以即使某个事件没注册，数据也不丢，只是到达得晚。

### 4.2 新增/修改的部件

- `internal/adapter/grok`：新 adapter 包。
  - `Roots()` = `<data_dir>/sessions`，`data_dir` 默认 `~/.grok` 可配。
  - `Match(path)`：`…/sessions/<组>/<sessionID>/updates.jsonl`。
  - `SessionOf` = `<sessionID>`。
  - `ParseHook`：读 `session_id`/`sessionId`、`transcript_path`/`transcriptPath`、`cwd`、`hook_event_name`/`hookEventName`、`promptId`、`last_assistant_message`。
- `internal/config`：新增 `agents.grok { enabled, data_dir }`，默认 `{enabled: true, data_dir: ~/.grok}`。
- `internal/agents`：`Enabled` 追加 grok。
- `cmd/agent-monitor/hook.go`：`--agent grok` 分支；`writeHookAck` 对 grok 不输出。
- `cmd/agent-monitor/plugincmd.go`：`plugin install|status|uninstall grok`，复用 agy 的结构，staging 出 `plugin.json` + `hooks/hooks.json` + `bin/agent-monitor`，调用 `grok plugin validate/install --trust/list --json/uninstall`。
- `plugins/grok/`：仓库内可直接安装的 grok 插件模板（`plugin.json`、`hooks/hooks.json`、`bin/agent-monitor`），Makefile 增加 `plugin` 目标同步二进制；`scripts/sync-version.sh` 同步两份 manifest。
- 版本：`0.1.1 → 0.2.0`。

### 4.3 层级映射

```
session  grok / <session-id>
└ trace  <prompt_id>                       一轮 = 一次 agent loop
   └ turn   （根 span，名字取首条用户消息）
      ├ generation: <model>               usage = 该轮汇总
      ├ tool: run_terminal_command
      ├ mcp: github/create_issue
      └ skill: commit
```

- traceKey = `_meta.promptId`（`turn_completed.prompt_id` 是同一值）；缺失时退化为 `prompt-<promptIndex>`。
- 工具与 Generation 都直接挂在 turn 根下（grok 不记录某次模型调用发起了哪个工具，无法再嵌套一层）。
- Generation 在 `turn_completed` 时产出：`Model` 取 `modelUsage` 中 token 占比最大的模型；metadata 记 `model_calls`、`reasoning_tokens`、`models`、`cost_usd_ticks`（仅对账用，费用仍由 Langfuse 价格表算）。
- 工具 Span 在对应 `status: completed` 的 `tool_call_update` 时产出；没有结果的调用在轮结束时以 `WARNING` + `incomplete: no tool result` 收尾。
- 子 agent：`spawn_subagent` 记工具 Span，metadata 带 `subagent_session_id`；子会话按独立 Session 上报，metadata 记 `parent_session_id`（本版不做父子 span 嵌套）。

## 5. 验收标准

1. 插件版本升到新的次版本（0.2.0），`make release LEVEL=minor` 可复现。
2. `agent-monitor plugin install grok` 在本机成功：`grok plugin list` 显示 `agent-monitor` 且 enabled，守护进程在运行。
3. 用 grok 跑一个简单任务（含至少一次工具调用）后，Langfuse 里能按 `agent:grok` 找到该会话：Session、每轮 Trace、Generation（模型名 + token 数）、工具 Span 齐全。
4. `go test ./...` 全绿。
