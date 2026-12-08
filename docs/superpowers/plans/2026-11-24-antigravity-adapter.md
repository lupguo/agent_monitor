# Antigravity CLI (agy) 接入 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `agent-monitor plugin install antigravity` 一键安装 agy hook 插件，agy 的会话（轮次、模型调用与 token、工具、子 agent）实时上报到 Langfuse，与 Claude Code 对齐。

**Architecture:** 新增 `internal/adapter/antigravity` 适配器（解析 `brain/<cid>/.system_generated/logs/transcript_full.jsonl`），复用 collector / pipeline / sink / store；守护进程从 agy hook 信号记录 cid→cwd；新增 `plugin` 子命令在临时目录组装插件并调用 `agy plugin install`。

**Tech Stack:** Go 1.26，现有依赖（fsnotify、yaml.v3、OTLP proto），无新依赖。

**Spec:** `docs/superpowers/specs/2026-11-24-antigravity-adapter-design.md`

## Global Constraints

- Agent 名 `antigravity`；`Session.Client = "agy"`；插件名 `agent-monitor`。
- 观测 key：trace `<cid>#<step>`、`turn:<trace>`、`gen:<cid>#<step>`、`tool:<cid>#<结果step>`（无结果 `tool:<cid>#<模型step>.<i>`）、`agent:<子cid>`。
- 子 agent 的 `Session.SessionID` = 根会话 cid。
- hook `--agent antigravity` 永远只向 stdout 写 `{}\n`、退出码 0；插件**不注册** `PreToolUse` / `PreInvocation`。
- 工作目录等待上限 15s，子 agent 关联只在 Flush 时放弃；generation 墙钟结束时间上限 10min；父链递归上限 8。
- 调用 agy 的子进程超时 30s。
- 不做 git commit（工作区里有用户未提交的改动）；每个任务结束时跑 `go test ./...` 代替 commit。

## Review Focus

- transcript 最后一行不完整（agy 正在写）→ Tailer 只交付完整行，parser 不得因半行报错（collector 已保证，parser 对坏 JSON 计入 skipped）。
- agy 未安装插件、守护进程从未收到该会话的 hook（`-p` 模式无 history）→ 15s 后仍以空 cwd 上报，不能永远卡住（Task 4 测试 `TestHoldReleasesAfterTimeout`）。
- 子会话先于父会话的链接文件落盘 → 先缓存，链接出现后挂到正确 trace（Task 5 测试 `TestChildWaitsForLink`）。
- 重复安装（升级）→ 先卸载再装，最终只有一个 `agent-monitor` 插件（Task 7 测试 `TestInstallReinstalls`）。
- `agy plugin uninstall` 对不存在的插件返回 0 → 用 `list --json` 核对（Task 7 测试 `TestUninstallNotInstalled`、`TestUninstallStillListed`）。

---

### Task 1: 配置 `agents.antigravity`

**Files:** Modify `internal/config/config.go`, `internal/config/config_test.go`, `configs/agent-monitor.example.yaml`

**Interfaces:**
- Produces: `type Antigravity struct { Enabled bool \`yaml:"enabled"\`; DataDir string \`yaml:"data_dir"\` }`；`Config.Agents.Antigravity`；`(*Config).WorkspacesPath() string` = `<state_dir>/antigravity-workspaces.json`。

- [ ] Test `TestLoadMissingFileGivesDefaults` 追加断言：`Antigravity{Enabled: true, DataDir: <home>/.gemini/antigravity-cli}`；新增 `TestLoadAntigravity`：yaml `agents: {antigravity: {enabled: false, data_dir: ~/x}}` → `Enabled=false`、`DataDir=<home>/x`。
- [ ] 跑 `go test ./internal/config/` 确认失败；实现（默认值、`expand`、`WorkspacesPath`）；再跑通过。example yaml 增加注释段。

### Task 2: 适配器骨架（路径、hook、行模型、辅助函数）

**Files:** Create `internal/adapter/antigravity/{adapter.go,line.go,adapter_test.go,line_test.go}`

**Interfaces:**
- Produces:
  - `const AgentName = "antigravity"`, `ClientName = "agy"`
  - `func New(dataDir string, ws *Workspaces) adapter.Adapter`（`ws` 可为 nil）
  - `func TranscriptPath(dataDir, cid string) string`
  - `func cidOf(path string) (string, bool)`（匹配 `<x>/brain/<cid>/.system_generated/logs/transcript_full.jsonl`，不要求 dataDir 前缀，便于测试）
  - `type line struct{ StepIndex int; Source, Type, Status, CreatedAt, Content, Model, Thinking string; InputTokens, CacheReadTokens, OutputTokens int64; ToolCalls []toolCall }`，`type toolCall struct{ Name string; Args json.RawMessage }`
  - `func userRequest(content string) string`（取 `<USER_REQUEST>` 内文本并 TrimSpace；无标签返回 TrimSpace(content)）
  - `func toolTimes(content string) (start, end time.Time)`（解析前两行 `Created At:` / `Completed At:`，RFC3339）
  - `func stripTimes(content string) string`（去掉开头连续的 `Created At:` / `Completed At:` 行）
  - `func skillName(tool string, args json.RawMessage) string`（`read_file`/`view_file` 的 `Path`/`AbsolutePath` 匹配 `/skills/<name>/SKILL.md` → name）
  - `func senderOf(content string) string`（`sender=<uuid>`）
- ParseHook：camelCase 字段 → `Signal{Agent: "antigravity", Event: hookEventName, SessionID: conversationId, TranscriptPath, Cwd: cwd（空则 workspacePaths[0]）, Reason: terminationReason, LastAssistantMessage: ""}`。

- [ ] Tests：`TestMatch`（transcript_full 匹配；transcript.jsonl、steps/…/output.txt 不匹配）、`TestSessionOf`、`TestParseHook`（用 spike 实测的 Stop payload）、`TestUserRequest`、`TestToolTimes`（`+08:00` 偏移）、`TestStripTimes`、`TestSkillName`、`TestSenderOf`。
- [ ] 失败 → 实现 → 通过（`NewParser` 先返回 Task 3 的 parser，本任务可用占位返回错误）。

### Task 3: 主会话 parser（轮次、generation、工具）

**Files:** Create `internal/adapter/antigravity/{parser.go,segment.go,parser_test.go}`, testdata `internal/adapter/antigravity/testdata/brain/<cid>/.system_generated/logs/transcript_full.jsonl`（手写小样本）

**Interfaces:**
- Produces: `type segmenter struct{...}`，`func (s *segmenter) next(l *line, cid string) (opened string)` —— 返回本行开启的新轮 key（`<cid>#<step>`），以及 `s.key` 当前轮；`func (s *segmenter) endAfter(l *line) bool`（无 tool_calls 的 PLANNER_RESPONSE）。`func turnKeyAt(path, cid string, step int) (string, bool)`（读父 transcript 定位轮次，Task 5 用）。
- Parser 实现 `adapter.Parser`；`newParser(cid, path string, a *agyAdapter) *Parser`。

- [ ] Tests（每个都断言 Key/ParentKey/Name/Usage/Level 的确切值）：
  - `TestTurnGenTool`：USER_INPUT → PLANNER(2 tool_calls) → GENERIC → GENERIC → PLANNER(无工具) 产出 2 条 gen + 2 条 tool + 1 turn；gen1 key `gen:c1#1`、usage `{input:13230, output:357, cache_read_input_tokens:0, cache_creation_input_tokens:0, total:13587}`、end = 第 2 行 created_at；tool key `tool:c1#2`、`tool:c1#3`，name `tool:read_file`，起止取 Created/Completed；turn key `turn:c1#0`、TraceName = 用户请求、Output = 最后回复、Tags 含 `model:gemini-x`。
  - `TestToolError`：GENERIC status ERROR → Level `ERROR`、StatusMessage 为去掉时间行的内容。
  - `TestFollowUpLoopJoinsTurn`：轮次结束后出现 SYSTEM_MESSAGE+PLANNER → 仍属 trace `c1#0`，根 span 只发一次；会话首步不是 USER_INPUT 时开启续轮、TraceName `(continuation)`。
  - `TestFlushIncompleteTool`：PLANNER(1 tool) 后 Flush → tool `tool:c1#1.0` Level `WARNING`、StatusMessage `incomplete: no tool result`，turn 关闭。
  - `TestSkillSpan`：read_file 读 `.../skills/brainstorming/SKILL.md` → name `skill:brainstorming`、turn Tags 含 `skill:brainstorming`。
  - `TestFinalGenWallClock`：最后一次回复 now 在 10min 内 → End=now；超过 → End=Start。
  - `TestBadLineSkipped`：坏 JSON 不 panic、不产出。
- [ ] 失败 → 实现 → 通过。本任务 parser 对主会话直接产出（cwd 解析在 Task 4 接入）。

### Task 4: 工作目录解析与缓冲等待

**Files:** Create `internal/adapter/antigravity/{workspaces.go,workspaces_test.go}`; Modify `parser.go`, `adapter.go`

**Interfaces:**
- Produces: `type Workspaces struct`；`func LoadWorkspaces(path string) *Workspaces`（文件不存在 / 损坏 → 空表；`path==""` 只存内存）；`func (w *Workspaces) Get(cid string) string`；`func (w *Workspaces) Record(cid, cwd string) error`（值变化才写文件，tmp+rename，0600；goroutine-safe）。
- `adapter.SignalObserver` 接口（加在 `internal/adapter/adapter.go`）：`ObserveSignal(adapter.Signal)`；antigravity 适配器实现：`Record(SessionID, Cwd)`。
- `func (a *agyAdapter) cwdOf(cid string) string`：Workspaces → `history.jsonl`（最后一条匹配）→ ""。
- Parser：未解析时 `held [][]byte` 缓存原始行，`holdSince` 记首行 now；Feed/Tick 重试；超过 15s 或 Flush 时放行。
- [ ] Tests：`TestWorkspacesPersist`（Record 后新 Load 能读到）、`TestCwdFromHistory`、`TestHoldUntilCwdKnown`（先 Feed 无产出，Record 后 Tick 产出且 `Session.Cwd` 正确）、`TestHoldReleasesAfterTimeout`（16s 后 Tick 放行，Cwd 空）、`TestFlushReleasesHeld`。
- [ ] 失败 → 实现 → 通过。

### Task 5: 子 agent 关联

**Files:** Modify `parser.go`; Create `internal/adapter/antigravity/{subagent.go,subagent_test.go}`

**Interfaces:**
- Produces: `type placement struct{ root, traceKey, parentCID string; spawnStep int; typeName, role, workspace string }`；`func (a *agyAdapter) placementOf(cid string, first *line, depth int) (placement, bool, error)` —— `ok=false` 表示不是子 agent；返回 error 表示"可能是但还不能确定"（继续等待）。
- [ ] Tests（在 t.TempDir() 下构造 brain/父、brain/子 与 subagents 链接文件）：
  - `TestChildPlacedUnderParentTool`：子会话所有 gen/tool 的 Session.SessionID = 父 cid、TraceKey = 父轮 key `p#0`；agent span key `agent:c`、ParentKey `tool:p#3`、name `agent:research`、metadata `role`；子 gen 的 ParentKey `agent:c`。
  - `TestGrandchild`：孙会话 TraceKey 与根轮一致、Session 为根 cid。
  - `TestChildWaitsForLink`：链接文件不存在时无产出；写入链接后 Tick 产出挂到父 trace。
  - `TestChildFallbackOnFlush`：长时间无链接时 Tick 不放行；Flush 时按主会话产出（自己的 cid 为 session、续轮 trace）。
  - `TestInvokeSubagentMetadata`：父会话 `invoke_subagent` 结果中解析出 `subagent_conversation_id`。
- [ ] 失败 → 实现 → 通过。

### Task 6: 接入守护进程、hook、import

**Files:** Modify `internal/agents/agents.go`, `cmd/agent-monitor/hook.go`, `cmd/agent-monitor/main.go`, `cmd/agent-monitor/daemon.go`, `cmd/agent-monitor/hook_test.go`, `cmd/agent-monitor/daemon_test.go`

**Interfaces:**
- Consumes: Task 1 配置、Task 2/4 `antigravity.New`、`LoadWorkspaces`、`adapter.SignalObserver`。
- `agents.Enabled` 追加 antigravity 适配器（Workspaces 路径 `cfg.WorkspacesPath()`）；`hookAdapter` 支持 `"antigravity"`。
- `hookMain`：`--agent antigravity` 时在退出前向 stdout 写 `{}\n`（defer 中，panic 也写）。
- `daemon.handleSignal`：通知器只处理 `claude-code` 信号；对实现 `SignalObserver` 的适配器调用 `ObserveSignal`（仅 `s.Agent == a.Name()`）；`ensureWatched` 只对 claude-code 生效。
- [ ] Tests：`TestHookAntigravityWritesEmptyJSON`（runHook 路径 + hookMain 输出封装为 `writeHookAck(w io.Writer, agent string)`）、`TestDaemonAntigravityEndToEnd`（假 Langfuse server，写入 brain 下 transcript + 发送 Stop 信号含 cwd，断言收到 `agent:antigravity` 的 span 且 workspaces 文件记录了 cwd）。
- [ ] 失败 → 实现 → `go test ./...` 通过。

### Task 7: `plugin install|uninstall|status antigravity`

**Files:** Create `cmd/agent-monitor/plugincmd.go`, `cmd/agent-monitor/plugincmd_test.go`; Modify `cmd/agent-monitor/main.go`（usage + 分发）

**Interfaces:**
- `func pluginMain(args []string, stdout, stderr io.Writer) int`
- `type agyCLI struct{ path string; timeout time.Duration }`，方法 `run(args ...string) (string, error)`、`list() ([]agyPlugin, error)`；`type agyPlugin struct{ Name string; Enabled bool; Version, Path string }`
- `func findAgy(flagPath string) (string, error)`
- `func stagePlugin(dir, exe, configPath string) error`（写 `plugin.json`、`hooks.json`、复制 `bin/agent-monitor` 0755）
- `func ensureDaemon(cfg *config.Config, configPath string, wait time.Duration) error`
- hooks.json 内容固定为：

```json
{"agent-monitor":{
 "SessionStart":[{"type":"command","command":"./bin/agent-monitor hook --agent antigravity --config '<CFG>'","timeout":5}],
 "PostInvocation":[ 同上 ],
 "Stop":[ 同上 ],
 "PostToolUse":[{"matcher":"*","hooks":[ 同上 ]}]}}
```
（`<CFG>` 为配置文件绝对路径，单引号转义 `'\''`）

- [ ] Tests（用 t.TempDir() 下的假 `agy` shell 脚本，按参数记录调用并模拟 list/validate/install/uninstall 输出与退出码；`ensureDaemon` 通过注入函数替身）：`TestInstallNoAgy`（错误含 "agy not found"，rc 1）、`TestInstallMissingKeys`（含 "public_key"）、`TestInstallValidateFails`（含 agy 输出）、`TestInstallSuccess`（调用序列 validate→install→list；staged hooks.json 无 PreToolUse 且含 `--agent antigravity`）、`TestInstallReinstalls`、`TestInstallEnablesDisabled`、`TestUninstallNotInstalled`（rc 0，"not installed"）、`TestUninstallStillListed`（rc 1）、`TestUnknownTarget`（rc 2）。
- [ ] 失败 → 实现 → 通过。

### Task 8: 文档与真实环境验收

**Files:** Modify `README.md`, `Makefile`（无需改动则跳过）

- [ ] README 增加 "Antigravity CLI（agy）" 一节：安装 / 卸载 / 状态命令、数据来源、与 Claude Code 的差异（子 agent 异步、MCP 未区分）。
- [ ] `make build` → `./bin/agent-monitor plugin install antigravity`，确认 `agy plugin list` 有 `agent-monitor`；故意 `--agy /nonexistent` 看到错误。
- [ ] `agy -p "Run shell 'echo hi' then reply OK."`（在一个 git 仓库目录下），用 Langfuse API（`/api/public/traces?tags=agent:antigravity`）确认出现 trace、generation 带 token、tool span 存在；检查 `~/.agent-monitor/daemon.log` 无错误。
- [ ] `go test ./...`、`go vet ./...` 通过；最后派一个独立 reviewer 审查全部改动。
