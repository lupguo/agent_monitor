# agent-monitor

agent-monitor 是一个本地常驻的 Go 小工具（side-car），把 Claude Code、Antigravity CLI（agy）和 Grok CLI 的执行过程实时上报到 [Langfuse](https://langfuse.com)：
每一轮对话、每次模型调用（Generation，含 token 用量）、每个工具 / Skill / MCP 调用、每个子 Agent 都会变成 Langfuse 里的一个观测，
方便按仓库、会话、模型、工具做回放和统计。

- **不改 Claude Code**：数据只来自 `~/.claude/projects/**.jsonl` 等 transcript 文件和 hook 的 stdin。
- **对 CLI 零影响**：hook 永远退出码 0、不输出任何内容、300 ms 内返回；守护进程挂了或 Langfuse 不可用都不影响 Claude Code。
- **不丢不重**：先写本地 SQLite 队列（`~/.agent-monitor/state.db`），用“已导出 span”台账去重，Langfuse 恢复后自动补发。
- **只走 OTLP**：`POST {host}/api/public/otel/v1/traces`，兼容 Langfuse v3 / v4。
- **默认脱敏 + 截断**：prompt、输出、工具输入输出先脱敏再按字符数截断（可在配置中调整）。

## 架构

![agent-monitor 架构](docs/images/architecture.png)

- **数据源**：transcript 是主数据源（JSONL 追加写），hook 只是“门铃”——通知守护进程立即去读，挂了也不影响 Agent。
- **守护进程**：`collector` 用 fsnotify 监听并增量读取（启动时重放最近 24h）→ `adapter` 把每种 Agent 的格式差异收敛成统一的
  `event` 模型 → `pipeline` 做仓库识别、先脱敏后截断、生成确定性 ID → `store` 写 SQLite 队列和已导出台账（去重）→
  `sink` 以 OTLP/HTTP 批量导出到 Langfuse，失败指数退避。
- **触达**：hook 经 `ipc`（unix socket）送来的介入类通知，由 `notify` 推到 sapaude-msgs。
- **CLI**：`import` 补导历史会话、`status` 查看队列与守护进程、`plugin` 一键安装 agy / grok 插件，复用同一条解析与上报链路。
- Codex 适配器为预留接口，尚未实现。

## 组成

| 路径 | 说明 |
| --- | --- |
| `cmd/agent-monitor` | 唯一的二进制：`daemon` / `hook` / `import` / `plugin` / `status` / `notify` / `version` |
| `plugins/claude-code` | Claude Code 插件：注册 hook，调用 `bin/agent-monitor hook --agent claude-code` |
| `internal/adapter/antigravity` | agy 适配器：解析 `~/.gemini/antigravity-cli/brain/<会话>/.system_generated/logs/transcript_full.jsonl` |
| `internal/adapter/grok` | grok 适配器：解析 `~/.grok/sessions/<会话>*/updates.jsonl` |
| `plugins/grok` | Grok CLI 插件：注册 hook，调用 `bin/agent-monitor hook --agent grok` |
| `.claude-plugin/marketplace.json` | 本仓库即一个插件市场，用于安装上面的插件 |
| `configs/agent-monitor.example.yaml` | 配置样例 |
| `deploy/langfuse-dev` | 本地 Langfuse v4（docker compose），见其 README |
| `deploy/launchd` | macOS launchd 守护进程模板 |

## 安装

以下命令都在仓库根目录执行。

### 1. 构建

```bash
make build plugin
```

`make build` 生成 `bin/agent-monitor`；`make plugin` 再把它复制到 `plugins/claude-code/bin/agent-monitor`（插件 hook 调用的就是这个文件）。
以后更新代码，重新执行 `make build plugin` 即可。

版本号只有一个来源：仓库根目录的 `VERSION` 文件。构建时通过 `-ldflags -X main.version=$(VERSION)` 注入，
`make plugin` 会同步写回 `plugins/claude-code/.claude-plugin/plugin.json`。

```bash
make version              # 查看当前版本
make bump                 # 补丁号 +1（0.1.0 → 0.1.1），并同步 plugin.json
make bump LEVEL=minor     # 次版本号 +1
make release              # = make bump + make plugin：改代码后一键发版
```

### 2. 配置

```bash
mkdir -p ~/.agent-monitor
cp configs/agent-monitor.example.yaml ~/.agent-monitor/config.yaml
```

至少填好 `langfuse.public_key` / `langfuse.secret_key`（也可以用环境变量 `LANGFUSE_HOST`、`LANGFUSE_PUBLIC_KEY`、`LANGFUSE_SECRET_KEY` 覆盖）。
使用本地 Langfuse（`deploy/langfuse-dev`）时：

```yaml
langfuse:
  host: http://localhost:3000
  public_key: pk-lf-agentmonitor-dev
  secret_key: sk-lf-agentmonitor-dev
  environment: dev
```

`agents.claude_code.config_dirs` 列出你在用的所有 Claude Code 配置目录，每项写明目录 `dir` 和客户端名 `client`：

```yaml
agents:
  claude_code:
    config_dirs:
      - {dir: ~/.claude,      client: claude}
      - {dir: ~/.claude-work, client: claude-work}
```

`client` 用来区分格式与 Claude Code 完全一致、只是名字不同的套壳客户端：该目录下的会话在 Langfuse 里会额外带 tag
`client:<client>` 和 trace metadata `client`，`agent:claude-code` 不变。代码默认值只有 `{dir: ~/.claude, client: claude}`。
如果你用 `CLAUDE_CONFIG_DIR` 指向了别的目录，必须把它加进这个列表，否则那些会话不会被采集。

旧写法 `config_dirs: [~/.claude, ~/.claude-work]` 仍可读取，但这些目录没有客户端名、不会带 `client:` tag，守护进程启动时会在日志里提示。

### 介入通知（sapaude-msgs）

Claude Code 需要你介入时，守护进程可以把一条消息推到本机的 sapaude-msgs 服务。只处理三类 `Notification`：

- `permission_prompt`：需要授权工具调用，约 6 秒无按键后触发；
- `elicitation_dialog`：MCP 弹出询问，约 6 秒无按键后触发；
- `idle_prompt`：会话空闲等待输入，约 60 秒后触发。

`Stop` / `SubagentStop` 不会推送。消息三行：标题（含项目名）、`📁 <cwd>`、`idle_prompt` 为最近一条助手回复的截取（若未记住回复则退回 Claude Code 的 message）；`permission_prompt` / `elicitation_dialog` 为 Claude Code 的 message（均先脱敏）。回复截取由两项配置决定：`reply_side` 取 `head`（最前）或 `tail`（最后，默认），`reply_chars` 为字符数（默认 100，实际最大有效值为 1900）。

```yaml
sapaude-msgs:
  enabled: true
  url: http://127.0.0.1:8089/api/v1/messages
  token: ""            # 填你自己的 token，不要提交到仓库
  channel_id: ""
  muid: 0
  reply_side: tail     # head = 最前 N 个字符，tail = 最后 N 个字符
  reply_chars: 100
  timeout: 5s
```

推送由守护进程发出（hook 本身不发网络请求），所以需要守护进程在运行，而守护进程需要配好 Langfuse key。
改完配置后执行 `./bin/agent-monitor daemon install` 重启守护进程。用下面的命令验证（发一条测试消息）：

```bash
./bin/agent-monitor notify test
```

未启用或缺少 `token` / `channel_id` / `muid` 时会提示 not ready 并以退出码 1 结束。

### 3. 安装守护进程（launchd）

```bash
./bin/agent-monitor daemon install
```

会写入 `~/Library/LaunchAgents/com.lupguo.agent-monitor.plist` 并加载，登录后自动启动。plist 记录的是执行 install 时这个二进制的绝对路径，
所以请用仓库里的 `./bin/agent-monitor`（或你放到固定位置的副本）来执行。其他子命令：

```bash
./bin/agent-monitor daemon stop        # 停止（卸载 launchd 任务，保留 plist）
./bin/agent-monitor daemon uninstall   # 停止并删除 plist
./bin/agent-monitor daemon             # 前台运行（调试用）
```

`stop`、`uninstall`、`install` 还会通过 socket 请求正在运行的守护进程（包括 hook 拉起、不归 launchd 管的那个）优雅退出；
launchd 以 `daemon --wait-lock` 启动，会等前一个进程释放 `daemon.lock` 后再接管，所以改完配置重新 `install` 即可生效。

即使没装 launchd，hook 在 `SessionStart` 时发现守护进程不在也会自动拉起一个（只在 `SessionStart` 时拉起：没装 launchd 时，
守护进程崩溃后要到下一个会话开始才会重启）；两者通过 `~/.agent-monitor/daemon.lock` 保证同一时间只有一个在跑。
日志在 `~/.agent-monitor/daemon.log`。

### 4. 安装 Claude Code 插件

插件要在**每个**用到的 Claude Code 配置目录里各装一次（例如 `~/.claude` 和 `~/.claude-work`）。在 Claude Code 会话中：

```text
/plugin marketplace add /path/to/agent_monitor
/plugin install agent-monitor@agent-monitor
```

或在 shell 中（`CLAUDE_CONFIG_DIR` 指定配置目录）：

```bash
claude plugin marketplace add "$PWD"
claude plugin install agent-monitor@agent-monitor
CLAUDE_CONFIG_DIR=~/.claude-work claude plugin marketplace add "$PWD"
CLAUDE_CONFIG_DIR=~/.claude-work claude plugin install agent-monitor@agent-monitor
```

插件在 `SessionStart`、`UserPromptSubmit`、`PostToolUse`、`Notification`、`Stop`、`SubagentStop`、`SessionEnd` 上调用
`agent-monitor hook`，只负责“通知守护进程立即读取 transcript”，真正的数据仍来自 transcript 文件。
从本地路径添加的市场，插件直接从仓库目录加载，`make plugin` 后新会话（或 `/reload-plugins`）即生效。
注意：插件的 `bin/` 会被加入 Bash 工具的 `PATH`，所以会话里也能直接执行 `agent-monitor status`。

### 5. 安装 agy（Antigravity CLI）插件

守护进程在运行、Langfuse key 已配置好之后，一条命令装上 agy 的 hook 插件：

```bash
./bin/agent-monitor plugin install antigravity     # 安装（重复执行即升级）
./bin/agent-monitor plugin status antigravity      # 查看 agy、插件、守护进程状态
./bin/agent-monitor plugin uninstall antigravity   # 卸载（不停止守护进程）
```

可选参数：`--config P`（配置文件，会写进插件的 hook 命令里）、`--agy PATH`（默认依次找 `PATH` 中的 `agy` 和 `~/.local/bin/agy`）。
install 会在临时目录生成插件（`plugin.json`、`hooks.json`、复制当前的 `agent-monitor` 二进制），校验后交给 `agy plugin install`，
再用 `agy plugin list` 核对已安装并启用，最后确认守护进程在运行。任何一步失败都会打印失败的步骤和原因，退出码为 1。
升级 agent-monitor 后先 `./bin/agent-monitor daemon install` 重启守护进程，再重新执行 `plugin install`（插件里的二进制是安装时复制的）。

插件只注册 `SessionStart`、`PostInvocation`、`PostToolUse`、`Stop`，hook 只通知守护进程去读 transcript，并向 agy 回复 `{}`。
**不注册 `PreToolUse`**：agy 会把这个 hook 的空回复当成拒绝执行工具。agy 的 transcript 里没有工作目录，守护进程从 hook 拿到
`conversationId → cwd` 后记录在 `~/.agent-monitor/antigravity-workspaces.json`（没装插件的历史会话退回 agy 的 `history.jsonl`，都没有时仓库名显示为 `.`）。

配置项（默认值即可）：

```yaml
agents:
  antigravity:
    enabled: true
    data_dir: ~/.gemini/antigravity-cli
```

### 6. 安装 Grok CLI 插件

同样一条命令：

```bash
./bin/agent-monitor plugin install grok     # 安装（重复执行即升级）
./bin/agent-monitor plugin status grok      # 查看 grok、插件、守护进程状态
./bin/agent-monitor plugin uninstall grok   # 卸载（不停止守护进程）
```

可选参数：`--config P`（配置文件，会写进插件的 hook 命令里）、`--grok PATH`（默认依次找 `PATH` 中的 `grok` 和 `~/.grok/bin/grok`）。
install 会在临时目录生成插件（`plugin.json`、`hooks/hooks.json`、复制当前的 `agent-monitor` 二进制），
交给 `grok plugin validate` 校验、`grok plugin install --trust` 安装，再用 `grok plugin list --json` 核对，最后确认守护进程在运行。
升级 agent-monitor 后先 `./bin/agent-monitor daemon install` 重启守护进程（新增适配器要重启才加载），再重新执行 `plugin install`。

插件注册 `SessionStart`、`UserPromptSubmit`、`PostToolUse`、`Stop`、`SubagentStop`、`SessionEnd`，hook 不向 stdout 写任何内容。
**不注册 `PreToolUse`**：那个事件的回复会决定工具是否执行，hook 没有必要参与。
grok 只有在目录被信任后才跑 hook（`~/.grok/trusted_folders.toml`），新目录首次运行时可能会被问一次，或用 `grok --trust` 启动。

配置项（默认值即可）：

```yaml
agents:
  grok:
    enabled: true
    data_dir: ~/.grok
```

## 使用

### 查看状态

```bash
./bin/agent-monitor status
```

输出 `daemon: running|stopped`、`queued`（待上传 span 数）、`exported`（已上传 span 数）以及配置和状态目录。
正常情况下一轮对话结束后几秒内 `queued` 回到 `0`。

### 导入历史会话

```bash
./bin/agent-monitor import --dry-run                    # 只统计，不上传
./bin/agent-monitor import --since 2026-11-01           # 只导入该日期之后修改过的文件
./bin/agent-monitor import --repo agent_monitor         # 只导入某个仓库
./bin/agent-monitor import --session <session-id>       # 只导入某个会话
./bin/agent-monitor import --config-dir ~/.claude-work  # 指定配置目录（可重复；client 取配置里同一目录的值）
```

import 同时包含 agy 会话（`--config-dir` 只影响 Claude Code）。已经上传过的 span 会被台账跳过，重复执行 import 是安全的；`--force` 会强制重传（Langfuse 中可能出现重复）。
守护进程在运行时 import 只负责入队，由守护进程上传；否则 import 自己上传并显示进度。

### 指向远程服务器上的 Langfuse

修改 `~/.agent-monitor/config.yaml`：

```yaml
langfuse:
  host: https://langfuse.example.com     # 远程服务器上 Langfuse 的地址
  public_key: pk-lf-...
  secret_key: sk-lf-...
  environment: prod
```

然后重启守护进程：`./bin/agent-monitor daemon install`（会先卸载再加载）。远程服务器升级到 v4 的注意事项见
[deploy/langfuse-dev/README.md](deploy/langfuse-dev/README.md)。

## 在 Langfuse 中查看

- **一轮对话 = 一个 trace**：根观测名为 `turn`，trace 名形如 `<repo>: <prompt 开头>`；下面挂着 Generation（以模型名命名，如
  `claude-opus-5-5`）、`tool:<工具名>`、`skill:<skill>`、`mcp:<server>/<tool>`、`agent:<子 Agent 类型>`。
- **请求内容（Claude Code）**：每个 trace 还有一个 `request:<模型>` 观测（span），输入是该请求的完整 **system prompt**，
  输出是完整的 **工具定义**（每个工具一条）；trace metadata 另外带 `system_chars`、`tools_count`、`tools_names`、
  `shape_hash`。数据来自 transcript 里的 `api-request-shape` / `api-request` 记录。skill 正文（注入的 `isMeta` 消息）、
  hook 注入的系统消息也会进入下一次 Generation 的输入；识别出的 skill 正文另发一个 `skill:<uuid>` 观测。
  `truncate.system` / `truncate.tools` 控制这两类内容的截断，默认 `0`（全量）。
- **按仓库过滤**：在 Traces / Observations 里按 tag `repo:<仓库名>` 过滤；所有观测都带 `agent:claude-code`，
  配置了 `client` 的目录还带 `client:<client>`（如 `client:claude` / `client:claude-work`，按客户端分开看用量时用它过滤），
  turn 根观测额外带本轮出现过的 `model:<m>`、`skill:<s>`、`mcp:<server>`。
- **Sessions 视图**：同一个 Claude Code 会话（session id）的所有轮次聚合在一起，适合按时间顺序回放。
- **agy（Antigravity CLI）**：tag `agent:antigravity`、`client:agy`，结构与 Claude Code 相同。区别：
  - 一次用户输入 = 一个 trace，直到下一次输入为止；后台任务完成、子 agent 回报后 agy 自动继续的循环也并入同一个 trace。
    根观测 `turn` 在第一次循环结束时发出，之后的观测继续挂在它下面。
  - 子 agent（`invoke_subagent`）是独立会话，在 Langfuse 里挂在父会话的 `tool:invoke_subagent` 下面，名为 `agent:<类型>`，
    使用根会话的 session id；它是异步执行的，时间可能落在父轮次之外。
  - Generation 的 token：`input` 不含缓存命中，缓存命中在 `cache_read_input_tokens`；agy 没有 cache_creation，记为 0。
  - 读取 `…/skills/<name>/SKILL.md` 的 `read_file` 记为 `skill:<name>`；MCP 工具暂不区分，统一为 `tool:<名字>`。
  - agy 的 transcript 只有 step 记录，**不包含 system prompt 和工具定义**（没有 `api-request-shape` 之类的记录，
    `SYSTEM_MESSAGE` 只是会话内系统提醒），因此 agy 侧没有 `request` 观测。
- **grok（Grok CLI）**：tag `agent:grok`、`client:grok`。区别：
  - trace key 是 grok 自带的 prompt id（一轮 = 一次 agent loop），根观测仍是 `turn`；工具和 Generation 都直接挂在这轮下面
    （grok 不记录哪个工具是哪次模型调用发起的，无法再嵌套一层）。
  - **每轮一个 Generation**：grok 只按轮落盘 token 总量（`modelCalls` 也只是一个计数），没有单次调用的用量，
    所以 metadata 里的 `model_calls` / `reasoning_tokens` 用来还原"这一轮调了几次模型"。一轮用过多个模型时，
    Generation 的 `model` 取 token 占比最大的那个，完整分模型明细在 metadata `models`。
  - 工具结果来自 `tool_call_update` 的 `output_for_prompt`（shell）或 `content`；没有结果的调用在轮结束时记为
    `incomplete: no tool result`。MCP 调用经 `use_tool` 元工具，记为 `mcp:<server>/<tool>`。
  - 子 agent（`spawn_subagent`）只记工具 span 和 metadata `subagent_session_id`，子会话按独立 Session 上报。
  - Orca 机器人后台调用 grok 的会话同样上报，repo 名是机器人工作目录名（如 `cto`、`bot`）。
- **Environment**：用配置里的 `environment`（如 `dev` / `prod`）区分来源。
- **用户**：`user_id` 为空时取 `git config --global user.email`，再退回 `$USER`。

## 开发

```bash
make test     # 单元测试
make e2e      # 端到端：需先启动 deploy/langfuse-dev，把测试夹具导入真实 Langfuse 再读回校验
```

`make e2e` 可用环境变量 `AM_E2E_HOST`（默认 `http://localhost:3000`）、`AM_E2E_PUBLIC_KEY`、`AM_E2E_SECRET_KEY` 指向其他实例。

## 验收步骤（手动）

1. 启动本地 Langfuse（见 `deploy/langfuse-dev/README.md`），按上文完成配置、`daemon install` 和插件安装。
2. 在本仓库里开一个新的 Claude Code 会话，做一个会用到 Bash 和某个 Skill 的简短任务。
3. 每个工具调用结束后约 2 秒内，对应的 `tool:Bash` / `skill:<name>` 观测出现在 Langfuse；本轮结束时出现 `turn` 根观测。
4. `./bin/agent-monitor status` 显示 `daemon: running`、`queued: 0`。
