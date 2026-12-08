# agent-monitor 设计文档

日期：2026-11-11
状态：待用户审阅

## 1. 背景与意图

每天在命令行使用 Claude Code，但看不到它内部是怎么跑的：一轮对话里调了几次模型、用了哪个模型、上下文多大、token 花了多少、调了哪些工具 / Skill / MCP / 子 Agent、各花了多长时间。

目标：建立一套旁路采集机制，把 Claude Code 的执行流程**实时**、**完整**地呈现在 Langfuse 中，按仓库与会话串联聚合，用来评估模型、Skill、MCP 的执行情况。架构上为以后接入 CodeX 等其他 Agent 预留扩展点。

## 2. 目标 / 非目标 / 反目标

**目标**
- 实时：会话进行中，Langfuse 里按"步"动态出现数据：每次模型回复、每次工具调用在**完成时**出现，延迟约 1 秒级；一轮的根 span 在该轮结束时出现（OTLP 的 span 只能在结束后发送一次，见 4.2）。
- 完整的层级：Session → 每轮 Trace → Generation（模型调用）/ Span（工具、子 Agent、Skill、MCP），子 Agent 嵌套在父级 Task 工具调用之下。
- 可度量：模型、各类 token（input / output / cache_read / cache_creation / thinking）、耗时、上下文规模。
- 可聚合：按仓库、会话、用户、Agent 类型、模型筛选和对比。
- 离线导入：已有的历史 Claude Code 会话可以通过独立命令批量导入，与实时上报不会产生重复。
- 低侵入：不修改 Claude Code 本身，只使用其开放扩展能力（插件 / Hooks）和本地会话文件。

**非目标（第一版）**
- 不做自己的 UI，完全依赖 Langfuse。
- 不做逐 token 的流式展示（transcript 是一条消息写完才落盘）。
- 不实现 CodeX 适配器，只预留目录与接口。
- 不做费用计算（交给 Langfuse 的模型价格配置）。

**反目标（出现即视为失败，即使功能可用）**
- 拖慢或卡住 Claude Code 命令行：Hook 必须快速返回；Langfuse 不可达时 Claude Code 照常工作。
- 改变 Claude Code 的行为：Hook 不得阻断、修改或注入任何内容。
- 重复数据：实时上报、重启、补传、离线导入多次执行后，Langfuse 里每个对象只有一份。
- 密钥明文泄漏到共享 Langfuse（脱敏为尽力而为，但默认开启）。

## 3. 约束

- 语言：Go（采集器、守护进程、上报、导入工具全部用 Go）。本机 go1.26.1。
- 运行环境：macOS（开发者本机）。
- 使用者：第一版只给开发者本人在自己的 Mac 上使用，本地编译、手写配置、本地安装插件；暂不考虑分发和多人发放 Key（实现者的决定）。
- Langfuse 版本：远程服务器上是 docker 部署的 Langfuse v3（`langfuse/langfuse-worker:3`），允许升级到最新稳定版，即 **v4**。v4 中旧的 `POST /api/public/ingestion` 已弃用：默认的 `events_only` 模式下，trace 和 observation 事件会被拒绝。**因此唯一写入通道是 OTLP/HTTP**（`/api/public/otel/v1/traces`，Basic Auth，并带 header `x-langfuse-ingestion-version: 4`）。OTLP 在 v3 上同样可用，所以远程服务器升级不阻塞开发。本地 colima 环境使用 v4。
- Langfuse：正式环境是局域网服务器 上已经在跑的自建实例；开发验证在 Mac 上用 colima + docker compose 起一套本地 Langfuse。
- Claude Code 配置目录不止一个：本机同时存在 `~/.claude` 和 `~/.claude-work`（通过 `CLAUDE_CONFIG_DIR` 切换），必须支持多个根目录。
- 多个 Agent 项目共用这台 Langfuse 服务。

## 4. 已决定的方案

### 4.1 总体架构

```
 Claude Code ──写入──> <config_dir>/projects/<cwd-slug>/<session>.jsonl
      │                     <session>/subagents/agent-*.jsonl (+ .meta.json)
      │ Hooks（插件）                        │
      ▼                                     ▼ fsnotify + 读取位置
 agent-monitor hook ──unix socket──> agent-monitord（常驻，launchd）
   (快速返回，                        ├─ adapters/claudecode：解析 → 统一事件
    只投递信号/元数据)                ├─ pipeline：脱敏、截断、确定性 ID
                                     ├─ spool：本地持久化队列（失败重试）
                                     └─ sink/langfuse：OTLP/HTTP 批量导出 span
                                                   │
 agent-monitor import ─(同一套解析与上报)──────────┘
```

- **以 transcript 为主数据源**：模型、usage、tool_use、tool_result、时间戳、cwd、gitBranch、`attributionSkill`、`attributionMcpServer` 等都在 JSONL 中。守护进程用 fsnotify 监听各个配置根目录下的 `projects/**/*.jsonl`，按文件记录读取位置，增量解析。
- **Hooks 只作为辅助**，打包成 Claude Code 插件，职责是：
  1. `SessionStart`：确保守护进程在运行（不在就拉起），告知会话开始以及 transcript_path；
  2. 各事件（`UserPromptSubmit`、`PreToolUse`、`PostToolUse`、`Stop`、`SubagentStop`、`SessionEnd` 等）：通过 unix socket 给守护进程发信号，触发立即读取，并补充 transcript 中没有的元数据（如 SessionEnd 的原因）；
  3. Hook 进程必须在毫秒级退出、永远返回 0、不输出任何会影响 Claude Code 的内容；守护进程不在时静默丢弃。
- **即使没装插件也能工作**：守护进程单靠 fsnotify 也能实时采集，Hooks 只是让数据更及时、元数据更完整。这是"低侵入、不怕升级"的兜底。
- **Claude Code 格式变化只影响 `adapters/claudecode`**：解析器遇到未知 entry 类型或字段时跳过并记日志计数，不崩溃。

### 4.2 Langfuse 数据组织

| 概念 | Langfuse 映射 |
|---|---|
| 所有编程 Agent | **一个共享 Langfuse Project**（如 `coding-agents`），一对 API Key |
| Agent 类型 | tag `agent:claude-code`（以后 `agent:codex`） |
| 代码仓库 | tag `repo:<name>`，`metadata.repo / cwd / git_branch`；不为每个仓库单独建 Project |
| Claude Code 会话 | Session，`sessionId` = Claude 的 session_id |
| 一轮（用户提问 → 本轮结束） | 一个 OTel trace。根 span 的 `langfuse.observation.type=agent`，名为 `turn`；trace name `langfuse.trace.name` = `<repo>: <提示词前 60 字>`；根 span 的 input = 用户提示词（截断后），output = 本轮最后的助手文本（v4 中 trace 的 input/output 取自根 observation） |
| 模型调用 | `type=generation`：`langfuse.observation.model.name`、`langfuse.observation.usage_details`（JSON：input、output、cache_read_input_tokens、cache_creation_input_tokens、total；thinking token 是 output 的子集，放在 metadata `thinking_tokens` 中，避免总数被重复计算），起止时间 |
| 工具调用 | `type=tool`，时间从 tool_use 到 tool_result，input/output 截断，错误时 `langfuse.observation.level=ERROR` |
| Skill / MCP | **独立的 Span，名称稳定**，以支持逐次调用的对比（耗时、错误率、token）：MCP 工具调用的 Span 名为 `mcp:<server>/<tool>`；Skill 调用的 Span 名为 `skill:<name>`；普通工具名为 `tool:<ToolName>`。受 Skill / MCP 影响的 Generation 在 metadata 中带 `skill` / `mcp_server`（来自 `attributionSkill` / `attributionMcpServer`）。另外在 Trace 上加 tag `skill:<name>`、`mcp:<server>`，用来筛选轮次。（实现者的决定：命名一旦确定，后续改动就要重新导入，所以第一版就要固定下来） |
| 子 Agent | `type=agent`，挂在父级 Task/Agent 工具调用之下，内部再嵌套自己的 Generation / 工具 Span；关联方式是 `subagents/*.meta.json` 中的 `toolUseId`；子 Agent transcript 的 `promptId` 与父轮次相同，所以 trace 由 `session_id + promptId` 确定 |
| 用户 | `userId` = git email（取不到时用系统用户名） |
| 环境 | `environment` = `dev`（colima 本地）/ `prod`（远程服务器） |

**上下文处理**：Generation 的 input **只放本次调用相比上次新增的消息**，不放完整历史（否则数据量随轮数按平方增长）；在 metadata 中记录 `context_tokens = input + cache_read + cache_creation`，用于观察上下文膨胀。

**usage 去重**：同一次 API 回复在 transcript 中会被拆成多行（多个 content block，`message.id` 相同），按 `message.id` 合并成一个 Generation，usage 只计一次。

**trace 级属性要复制到每个 span**（Langfuse 的筛选和聚合要求如此）：`langfuse.session.id`、`langfuse.user.id`、`langfuse.trace.tags`、`langfuse.trace.name`、`langfuse.environment`、`langfuse.trace.metadata.repo/cwd/git_branch`。

**确定性 ID 与去重**：trace ID（16 字节）和 span ID（8 字节）由 `agent + session_id + 源 uuid / message.id / tool_use_id` 哈希生成，所以子 span 在根 span 发出之前就能引用它作为父级。OTLP 的 span **只能在结束后发送一次**，重复发送会在 Langfuse 中产生重复数据，所以本地持久化一份"已导出 span ID"台账：实时上报、重启补读、离线导入发送前都先查台账，已经发过的跳过。工具 span 在 tool_result 到达后才发出；如果会话中断导致始终没有结果，会话结束（或空闲超时）时以 level=WARNING、status `incomplete` 补发。

### 4.3 内容裁剪与脱敏（可配置）

- **截断**：按字段类别（prompt、assistant 文本、thinking、工具输入、工具输出）分别设置最大字符数；超长时保留开头和结尾，中间替换为 `…[truncated N chars]…`，并在 metadata 中记录原始长度。任一类可以设为 0，表示不截断。
- **脱敏**：默认开启；内置一组正则（常见云厂商 / GitHub / OpenAI / Anthropic 等 token 格式、PEM 私钥块、JWT、`password|secret|token|api_key` 等键值），支持在配置中增删规则。只做尽力而为。
- 默认长度（实现者的决定，可配置）：prompt 4000、assistant 文本 4000、thinking 2000、工具输入 2000、工具输出 2000 字符。
- 支持按仓库排除：配置中可以列出不上报的仓库或路径（glob），命中的会话完全不采集（实现者的决定）。
- 截断和脱敏不影响 token 统计（统计取自 usage 字段）。

### 4.4 可靠性

- 守护进程把待上报的 span 先写入本地 spool，然后批量发送（按条数 / 时间刷新），失败时指数退避重试；Langfuse 长时间不可达时 spool 设置上限，超出后丢弃最旧的数据并记日志。
- 读取位置只保存在内存中，不持久化。守护进程启动时，把最近 `startup_lookback`（默认 24h）内修改过的 transcript 从头重放一遍，借此重建解析状态（未结束的轮次、未完成的工具调用）；已经导出过的 span 会被"已导出 span"台账跳过（实现者的决定：这比持久化每个解析器的中间状态更简单，也更可靠）。
- 守护进程由 launchd 管理（提供 `agent-monitor daemon install/uninstall`），同时 SessionStart Hook 也会兜底拉起。

### 4.5 离线导入

`agent-monitor import [--config-dir ...] [--since ...] [--repo ...] [--session ...] [--dry-run]`：扫描历史 JSONL，复用同一套适配器、处理流水线和上报模块，批量上报。通过共享的"已导出 span"台账跳过已经实时上报过的 span，不会产生重复；`--force` 可以忽略台账（会产生重复数据，需要用户自己承担）。

### 4.6 目录布局（为多 Agent 预留）

```
agent_monitor/
├── cmd/
│   └── agent-monitor/        # 单一二进制：daemon / hook / import / status 子命令
├── internal/
│   ├── event/                # 统一事件模型（与 Agent、与 Langfuse 均无关）
│   ├── adapter/
│   │   ├── adapter.go        # Adapter 接口：发现会话文件、增量解析、hook 载荷解析
│   │   ├── claudecode/       # Claude Code transcript + hooks 解析
│   │   └── codex/            # 预留（第一版只有接口桩）
│   ├── pipeline/             # 轮次组装、ID 生成、截断、脱敏
│   ├── sink/
│   │   └── langfuse/         # Langfuse OTLP/HTTP 导出器（批量、重试）
│   ├── spool/                # 本地持久化队列 + 读取位置存储
│   ├── watcher/              # fsnotify 多根目录监听
│   └── config/
├── plugins/
│   └── claude-code/          # Claude Code 插件（hooks.json 调用 agent-monitor hook）
├── deploy/
│   ├── langfuse-dev/         # colima 本地 Langfuse 的 docker-compose 与说明
│   └── launchd/              # plist 模板
├── configs/agent-monitor.example.yaml
└── docs/
```

CodeX 接入方式：实现 `adapter/codex`（解析 `~/.codex/sessions/**`，可选用 CodeX 的 hooks 发信号），再加 `plugins/codex/` 下的 hooks 配置；`event`、`pipeline`、`sink` 不需要改动。

### 4.7 配置（示例字段）

Langfuse host / public key / secret key / environment；监听的配置根目录列表（默认 `~/.claude`，可以追加 `~/.claude-work`）；各字段截断长度；脱敏开关与自定义规则；批量大小与刷新间隔；spool 上限；仓库名推导规则；日志级别。

## 5. 第一版范围（已确认）

1. 守护进程实时跟踪 Claude Code transcript（含子 Agent），上报 Langfuse，层级与映射如 4.2 所述。
2. Claude Code 插件：拉起守护进程、发信号、补元数据。
3. 截断与脱敏，可配置。
4. `import` 离线导入命令，ID 幂等。
5. colima 本地 Langfuse 验证环境（docker-compose + 说明）。
6. CodeX 只预留目录与接口。

## 6. 留给实现者决定

- OTLP 编码用 HTTP/protobuf（`go.opentelemetry.io/proto/otlp`），直接构造 span，以便完全控制 ID、时间和父子关系；不使用 OTel SDK 的 tracer（实现者的决定）。
- spool 和读取位置的存储方式（bbolt / SQLite / 文件）、unix socket 协议细节。
- 轮次边界的判定方式（真实用户消息 vs 工具结果 / isMeta 消息 / 压缩摘要），以及 `/compact` 和会话 resume 在 Langfuse 中的表现方式。
- 仓库名推导：优先取 git remote，其次取 git 根目录名，最后取 cwd 目录名；worktree 归到所属仓库。
- 测试策略：以真实 transcript 脱敏后的样本作为解析器的 golden 测试；端到端用本地 Langfuse 验证。
