# agent-monitor：Antigravity CLI（agy）接入设计

日期：2026-11-24
状态：已确认方向，按此实现

## 1. 背景与意图

agent-monitor 已经能把 Claude Code 的执行过程实时上报到 Langfuse。现在本机还在用 Google Antigravity CLI（命令 `agy`，1.5.x）。目标是让 agy 内部 agent（含 Orchestrator 派出的子 agent）的执行过程透明化，并且能看出 token 花在了哪些会话上，方便后续优化 agent 的使用方式。

用户的期望："通过 agent-monitor 一条命令装上 agy 的 hook 插件，然后正常用 agy 跑任务，就能在 Langfuse 里观察。"

## 2. 目标 / 非目标 / 反目标

**目标**
- `agent-monitor plugin install antigravity` 一条命令完成 agy 插件的安装，并保证守护进程在运行；`agent-monitor plugin uninstall antigravity` 卸载。任何一步失败都要直接告诉用户原因，退出码非 0。
- 装好以后用 agy 跑一个任务，Langfuse 里能看到这次任务：Session → 每轮 Trace → Generation（模型、token）/ 工具 Span / 子 Agent Span。
- 与 Claude Code 的层级、命名、tag 保持一致，两边的 trace 可以放在一起对比（只把 tag `agent:claude-code` 换成 `agent:antigravity`）。
- 子 agent 的模型调用、工具调用嵌套在父任务的 `invoke_subagent` 工具调用下面，并且**留在同一个 trace 里**。
- `agent-monitor import` 同样能补传历史 agy 会话，和实时上报不重复。

**非目标（本版）**
- Antigravity IDE / Antigravity 2.0（数据目录 `antigravity-ide/`、`antigravity/`）不做，代码中留好扩展口（数据目录可配置）。
- 不解析 `conversations/<id>.db`（SQLite + 私有 protobuf）；以 transcript JSONL 为唯一数据源。
- MCP 工具的专门命名（`mcp:<server>/<tool>`）不做：没有真实样本，统一按 `tool:<name>` 命名。
- 后台任务（`tasks/task-N.log`）和 agent 间消息（`messages/*.json`）不单独建 span。
- sapaude-msgs 介入通知不覆盖 agy：agy 的信号不交给通知器（agy 没有 Notification 事件，Stop 也不带回复文本）。
- Langfuse 的连接配置不在 install 里交互式填写，仍然要求用户先写好 `~/.agent-monitor/config.yaml`。

**反目标（出现即视为失败）**
- **链路不清**：无法通过一个 trace 看清一次任务的执行情况（例如子 agent 跑到另一个 trace 里、轮次被切碎）。
- **信息缺失**：模型、token、工具输入输出、错误等丢失，导致开发者没法据此做决策。
- 改变 agy 的行为：hook 不得阻止、改写工具调用，不得注入内容，不得拖慢 agent（agy 的 hook 是同步阻塞的）。
- 重复数据：实时上报、重启补读、离线导入多次执行，Langfuse 中每个对象只有一份。

## 3. 调研结论（agy 1.5.16，本机实测）

### 3.1 插件与 hook

- 原生插件 = 一个目录，根目录有 `plugin.json`（`name` / `version` / `description`），hook 定义**必须**放在插件根目录的 `hooks.json`（不是 `hooks/hooks.json`）。
- `agy plugin install <目录>` 把目录**复制**到 `~/.gemini/config/plugins/<name>/`；`agy plugin uninstall <name>` 删除；`agy plugin list --json` 列出插件（含 `name` / `enabled` / `version` / `path`）；`agy plugin validate <目录>` 校验。
- `agy plugin uninstall` 对未安装的插件也打印 "Uninstalled" 并返回 0，所以不能只看退出码，必须用 `list --json` 前后核对。
- `hooks.json` 格式：顶层 key 是 hook 名，下面是事件。`SessionStart` / `PreInvocation` / `PostInvocation` / `Stop` 是扁平的 handler 列表；`PreToolUse` / `PostToolUse` 是带 `matcher` 的分组。handler：`{"type":"command","command":"...","timeout":秒}`，命令通过 `sh -c` 执行，**工作目录是插件目录**，环境变量里有 `PLUGIN_ROOT`、`PLUGIN_DATA`。
- hook 的 stdin 是 camelCase JSON，所有事件共有：`conversationId`、`cwd`、`workspacePaths`、`transcriptPath`（直接指向 `transcript_full.jsonl`）、`modelName`、`hookEventName`、`lastUserInput`。`Stop` 另有 `terminationReason`、`fullyIdle`；`PreToolUse` / `PostToolUse` 有 `toolCall{id,name,args}`、`stepIdx`。
- **hook 必须向 stdout 输出 JSON**。实测：`PreToolUse` 输出 `{}`（没有 `decision`）会被当成**拒绝**工具调用。因此插件**不注册 `PreToolUse`**，其余事件一律输出 `{}`。

### 3.2 数据位置

- 数据根目录：`~/.gemini/antigravity-cli/`。
- 每个会话（conversation）：`brain/<conversationId>/.system_generated/logs/transcript_full.jsonl`，边执行边**追加**写入（同一个 inode，一步一行）。另有截断版 `transcript.jsonl`，不用。
- 0 步的空会话不会产生 transcript，忽略即可。
- 子 agent 链接：父会话目录下 `brain/<父id>/.system_generated/subagents/<子id>.json`，内容 `{"conversationId","subagentDescriptor":{"typeName","role"},"spawnStepIndex","workspaceUris"}`。`spawnStepIndex` 是父 transcript 中 `invoke_subagent` 的**结果步**（GENERIC 行）的 `step_index`。
- 子 agent 自己是一个独立会话，有自己的 transcript；它的第 0 步是 `SYSTEM_MESSAGE`，内容里有 `[Message] timestamp=… sender=<父conversationId> …`，后面是父 agent 给的 prompt。
- 交互模式下 `~/.gemini/antigravity-cli/history.jsonl` 每行有 `workspace` 和 `conversationId`（`-p` 模式不一定有）。

### 3.3 transcript 行格式

每行一个 JSON 对象，字段：`step_index`（从 0 连续递增）、`source`（`USER_EXPLICIT` / `MODEL` / `SYSTEM`）、`type`、`status`（`DONE` / `RUNNING` / `ERROR`）、`created_at`（RFC3339 UTC）、`content`，以及模型回复专有的 `model`、`input_tokens`、`cache_read_tokens`、`output_tokens`、`thinking`、`tool_calls`（`[{name,args}]`，**没有 id**）。

`type` 只出现四种：
- `USER_INPUT`：用户输入。`content` 形如 `<USER_REQUEST>\n…\n</USER_REQUEST>\n<ADDITIONAL_METADATA>…`。
- `PLANNER_RESPONSE`：一次模型调用。`created_at` 是**调用开始**的时间；`input_tokens` 不含 `cache_read_tokens`（与 Anthropic 口径一致）。
- `GENERIC`：一次工具调用的结果。`content` 开头有 `Created At: …` / `Completed At: …`（本地时区带偏移），可以拿到工具的真实起止时间。`status=ERROR` 表示失败（如 `Encountered error in step execution: …`）；`RUNNING` 表示已转入后台任务。
- `SYSTEM_MESSAGE`：系统消息（效率提醒、子 agent 回报等）。

**工具调用与结果的配对**：`PLANNER_RESPONSE` 的 `tool_calls[i]` 对应其后、下一个 `PLANNER_RESPONSE` / `USER_INPUT` 之前的第 i 个 `GENERIC` 行。本机全部历史数据 100 次多工具调用全部吻合。

**一轮的结束**：`PLANNER_RESPONSE` 没有 `tool_calls` 时 agent 循环结束（Stop hook 的 `terminationReason=NO_TOOL_CALL`）。子 agent 异步完成后，父会话里会出现一条 `SYSTEM_MESSAGE` 重新触发一轮循环，**没有** `USER_INPUT`。

**模型调用的结束时间**：下一行的 `created_at`。最后一个模型回复（没有工具调用）之后可能很久才有下一行。

## 4. 方案

### 4.1 总体

沿用 agent-monitor 现有架构，只新增 agy 专属部分：

```
agy ──追加写──> ~/.gemini/antigravity-cli/brain/<cid>/.system_generated/logs/transcript_full.jsonl
 │                                    │ fsnotify + 定期扫描
 └─ hook（插件，输出 {}）──unix socket──> agent-monitor daemon
                                       ├─ adapter/antigravity（新增）：transcript → event.Record
                                       ├─ pipeline（复用）：仓库名、排除、脱敏、截断
                                       └─ sink/langfuse（复用）：OTLP + 本地队列 + 去重台账
```

新增 / 修改：
- `internal/adapter/antigravity`：路径识别、hook 解析、transcript 解析、子 agent 关联、工作目录解析。
- 插件内容（`plugin.json`、`hooks.json`、`bin/agent-monitor`）由 `plugin install` 在代码中生成到临时目录，再交给 `agy plugin install`（hooks.json 里要写入配置文件的绝对路径，所以不放静态模板）。
- `cmd/agent-monitor`：新增 `plugin install|uninstall|status antigravity` 子命令；`hook --agent antigravity`；守护进程处理 agy 信号。
- `internal/config`：新增 `agents.antigravity`。

### 4.2 Langfuse 映射（与 Claude Code 对齐）

| agy 概念 | Langfuse | 说明 |
| --- | --- | --- |
| Agent 类型 | tag `agent:antigravity`、`client:agy` | `Session.Agent = "antigravity"`，`Session.Client = "agy"` |
| conversation | Session，`sessionId` = **根会话**的 conversationId | 子 agent 的观测使用根会话的 id，所以出现在同一个 Session 里 |
| 一轮 | 一个 trace；根 span `type=agent`、名为 `turn`；trace 名 `<repo>: <用户请求前 60 字>` | 根 span 的 input = 用户请求，output = 本轮最后一次模型回复的文本 |
| `PLANNER_RESPONSE` | `type=generation`，名为模型名 | 见 4.4 |
| 工具调用 | `type=tool`，名为 `tool:<name>`；读取 `…/skills/<name>/SKILL.md` 的 `read_file` / `view_file` 名为 `skill:<name>` 并给 trace 加 tag `skill:<name>` | 见 4.5 |
| 子 agent | `type=agent`，名为 `agent:<typeName>`，挂在父会话 `invoke_subagent` 的工具 span 下，同一个 trace | 见 4.6 |
| 仓库 | tag `repo:<name>`、metadata `repo` / `cwd` | 由工作目录解析，见 4.7 |

**观测 key**（参与确定性 span id 计算，一旦确定不再修改）：
- 轮次：trace key = `<cid>#<开轮步的 step_index>`，根 span key = `turn:<trace key>`。
- 模型调用：`gen:<cid>#<step_index>`。
- 工具调用：`tool:<cid>#<结果步的 step_index>`；没有结果的（会话中断）用 `tool:<cid>#<模型步>.<序号>`。
- 子 agent：`agent:<子cid>`。

其中 `<cid>` 是该行所在会话的 conversationId（子 agent 中就是子会话 id），避免与根会话的 step 冲突。

### 4.3 轮次切分（主会话）

一次用户输入 = 一个 trace，直到下一次用户输入为止。agy 在一轮循环结束后，可能因为后台任务完成、子 agent 回报（`SYSTEM_MESSAGE`）而再次进入循环；这些后续循环**并入同一个 trace**，否则一个任务会被切成多个 trace（真实会话 `2a2299c3` 里一个 `/goal` 任务会被切成 4 个）。

- `USER_INPUT`：结束当前轮（如有），开启新一轮，key 为该步。trace 名取 `<USER_REQUEST>` 中的文本（没有这个标签就取整段内容）。
- 其他步：属于当前轮。只有在还没有任何轮次时（例如会话第一步不是用户输入）才开启一个"续轮"，key 为该步，trace 名 `(continuation)`（与 Claude Code 一致）。
- `PLANNER_RESPONSE` 且没有 `tool_calls`：发出这次 generation 后立即发出本轮根 span（实时性：一轮结束就能在 Langfuse 看到完整 trace）。之后同一轮里再出现的观测继续挂在这个根 span 下面（span id 是确定的），根 span 本身不会再次发出，所以它的结束时间和 output 停在第一次循环结束时。
- 没有任何 generation 的轮次不发出（与 Claude Code 一致）。
- Flush（会话空闲超时 / 导入结束）：未完成的工具以 `level=WARNING`、`incomplete: no tool result` 发出，未发出的根 span 补发。

### 4.4 Generation

- `model` → `langfuse.observation.model.name`，并给 trace 加 tag `model:<model>`。
- `usage_details`：`input` = `input_tokens`，`output` = `output_tokens`，`cache_read_input_tokens` = `cache_read_tokens`，`cache_creation_input_tokens` = 0，`total` = 三者之和；metadata `context_tokens` = input + cache_read。
- input：只放相比上一次调用**新增**的内容（与 Claude Code 一致）：用户输入（prompt 类）、工具结果（`[<工具名>] <结果>`，tool_output 类）、系统消息（role `system`，prompt 类）。
- output：`thinking`（thinking 类）、`content`（assistant 类）、每个工具调用 `<name> <args JSON>`（tool_input 类）。
- 起止：start = 该步 `created_at`；end = 下一行的 `created_at`。没有工具调用的最后一次回复立即发出，end 取读取到这一行时的墙钟时间，但只在它落在 `[start, start+10min]` 内时采用，否则 end = start（离线导入时就是 0 时长）。
- metadata：`step_index`、`conversation_id`。

### 4.5 工具 Span

- 起止：优先取结果行 `content` 里的 `Created At` / `Completed At`；解析不到就用模型步的 `created_at` 到结果行的 `created_at`。
- input：args 的紧凑 JSON；output：结果 `content` 去掉开头的 `Created At` / `Completed At` 行。
- 结果行 `status=ERROR` → `level=ERROR`，`status_message` 为结果文本（由 pipeline 脱敏并截断）。`status=RUNNING` → metadata `status=RUNNING`（后台任务）。
- metadata：`tool_name`、`step_index`（结果步）、`conversation_id`；`invoke_subagent` 的结果里能解析出子会话 id 时加 `subagent_conversation_id`。

### 4.6 子 agent

子会话的 parser 在处理任何一行之前先确定"我是不是子 agent，挂在哪里"：
1. 第 0 步是 `SYSTEM_MESSAGE` 且内容含 `sender=<uuid>` → 候选父会话。
2. 读取 `brain/<父>/.system_generated/subagents/<自己>.json` 得到 `spawnStepIndex`、`typeName`、`role`。
3. 读取父会话的 transcript，用与 4.3 相同的切分规则找到包含 `spawnStepIndex` 的轮次 key，作为自己的 trace key。父会话本身又是子 agent 时递归向上（最多 8 层），根会话 id 作为 Session id。

确定以后：子会话的所有 generation / 工具 span 的 parent 是 `agent:<子cid>`；agent span 的 parent 是 `tool:<父cid>#<spawnStepIndex>`，input = 第 0 步的 prompt，output = 最后一次模型回复的文本，metadata `role`、`conversation_id`、`parent_conversation_id`。子会话不切分轮次。agent span 在子 agent 第一次结束循环（没有工具调用的回复）时发出；之后如果子 agent 再被唤醒继续干活，新的观测仍挂在这个 span 下（span id 是确定的），只是它的结束时间停在第一次结束。

由于子 agent 是异步的，它的 span 可能落在父轮次根 span 的时间范围之外，这是预期行为。

**等待关联**：链接文件或父 transcript 的对应行可能比子 transcript 晚一点落盘。在确定之前，parser 只缓存原始行，不产出记录；每次 Feed / Tick 重试，**不设超时**：如果超时后按主会话发出，之后重启补读或导入时又关联成功，同一批步骤会以不同的 span id 再发一次，造成重复。只有 Flush（空闲 24 小时或导入结束）时仍无法确定，才按普通主会话处理（自己的 Session、自己的轮次）。

### 4.7 工作目录（决定仓库名）

transcript 里没有 cwd。按顺序查找，找到即缓存：
1. 守护进程记录的 hook 信号：每个 agy hook 都带 `conversationId` 和 `cwd`，守护进程收到后写入 `<state_dir>/antigravity-workspaces.json`（`{cid: cwd}`，内存 + 文件，只增不删，写文件用临时文件 + rename）。
2. `history.jsonl` 中该 conversationId 的最后一条 `workspace`。
3. 子 agent：根会话的工作目录；仍没有就用链接文件 `workspaceUris[0]`（去掉 `file://`）。

主会话在找到工作目录之前也和 4.6 一样缓存原始行，最多等 15 秒；超时后 cwd 为空（仓库名会显示为 `.`），并在 metadata 中不额外标注。

### 4.8 hook

- 插件注册：`SessionStart`、`PostInvocation`、`PostToolUse`（matcher `*`）、`Stop`；**不注册** `PreToolUse` / `PreInvocation`。timeout 5 秒。
- 命令：`./bin/agent-monitor hook --agent antigravity --config <安装时的配置文件绝对路径>`（工作目录是插件目录，`bin/agent-monitor` 是安装时复制进插件的二进制）。
- `hook --agent antigravity` 无论成功失败都只向 stdout 写一行 `{}`，退出码 0；其余行为与 Claude Code 的 hook 相同：解析 stdin → 通过 socket 发给守护进程；`SessionStart` 时守护进程不在就拉起。
- 守护进程收到 agy 信号：记录 cid → cwd（4.7）；`TranscriptPath` 非空就立即读取该文件（准实时）。

### 4.9 `plugin` 子命令

```
agent-monitor plugin install antigravity   [--config P] [--agy PATH]
agent-monitor plugin uninstall antigravity [--agy PATH]
agent-monitor plugin status antigravity    [--config P] [--agy PATH]
```

**install** 依次执行，任一步失败都打印 `agent-monitor: <哪一步失败>: <原因>` 和修复建议，退出码 1：
1. 找到 agy：`--agy` → `PATH` 中的 `agy` → `~/.local/bin/agy`。找不到就提示安装 agy 或用 `--agy` 指定。
2. 读取配置；Langfuse 的 `public_key` / `secret_key` 为空时报错（守护进程起不来），提示先编辑配置文件；`agents.antigravity.enabled` 为 false 时报错。
3. 在临时目录组装插件：`plugin.json`（name `agent-monitor`、version = agent-monitor 版本）、`hooks.json`、`bin/agent-monitor`（复制当前可执行文件）。
4. `agy plugin validate <临时目录>`，失败时附上 agy 的输出。
5. 已安装过就先 `agy plugin uninstall agent-monitor`（升级 / 重装）。
6. `agy plugin install <临时目录>`，失败时附上 agy 的输出。
7. 用 `agy plugin list --json` 核对：必须存在且 `enabled`；存在但未启用就执行 `agy plugin enable agent-monitor`。
8. 确认守护进程：socket ping 不通就后台拉起（与 hook 相同的方式），最多等 3 秒；仍不通则报错（插件已装好，提示查看 `daemon.log` 或执行 `agent-monitor daemon install`）。
9. 打印成功信息：插件路径、守护进程状态、"用 agy 跑一个任务后，在 Langfuse 中按 tag `agent:antigravity` 查看"。

**uninstall**：找到 agy；`list --json` 中没有 `agent-monitor` 就打印"未安装"并返回 0；否则 `agy plugin uninstall agent-monitor`，再次核对已消失，否则报错。不停止守护进程（Claude Code 可能还在用）。

**status**：打印 agy 路径与版本、插件是否安装 / 启用 / 版本、守护进程是否运行。

调用 agy 的命令都设置 30 秒超时，捕获合并的 stdout/stderr 用于报错。

### 4.10 配置

```yaml
agents:
  antigravity:
    enabled: true                      # 默认 true
    data_dir: ~/.gemini/antigravity-cli  # 默认值
```

`Roots()` = `<data_dir>/brain`。`Match`：`<data_dir>/brain/<cid>/.system_generated/logs/transcript_full.jsonl`。`import` 自动包含 agy 会话（`--config-dir` 只影响 Claude Code）。

## 5. 验收

1. `agent-monitor plugin install antigravity` 成功后 `agy plugin list` 中有 `agent-monitor`；故意制造失败（agy 不存在、Langfuse key 为空）时直接看到原因，退出码非 0。`plugin uninstall antigravity` 后插件消失。
2. 安装后执行 `agy -p "<带一次工具调用的任务>"`，在 Langfuse 中能看到 tag `agent:antigravity` 的 trace：根 span `turn`、带模型名和 token 的 generation、工具 span。
3. 单元测试覆盖：轮次切分、工具配对与错误、generation usage、续轮、子 agent 关联与等待超时、工作目录解析、hook 输出 `{}`、install/uninstall 的各个失败分支（用假的 agy 脚本）。

## 6. 留给实现者的决定（已做）

- 子命令叫 `plugin install antigravity`（而不是 `agy install`），以后可以扩展到 `claude-code`。
- 插件名 `agent-monitor`（与 Claude Code 插件同名，便于识别）。
- 工作目录等待上限 15 秒（子 agent 关联不设上限，见 4.6）、generation 墙钟结束时间上限 10 分钟、递归上限 8 层。
- 在用户未提交的 `reply_side` 改动之上开发（这些改动已完成且测试通过）。
- 不提交 git commit，改动留在工作区由用户审阅（工作区中有用户未提交的 `reply_side` 改动）。
