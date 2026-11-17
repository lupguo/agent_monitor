# 需要介入时推送通知（sapaude-msgs）设计

## 背景与目的

用户同时开着多个 Claude Code 会话（iTerm 多个 tab）。某个会话跑完、或卡在等用户操作时，用户往往不在那个窗口前，
不知道该回去了。目标：**只在真正需要用户处理时**，通过本地消息服务（`sapaude-msgs`，最终投递到 Telegram）推送一条消息，
让用户知道是哪个项目、在哪个路径、发生了什么，然后回到 iTerm 继续。

以后可能希望直接在 TG 里回复来操控会话；本次不做，但设计不应堵死这条路。

## 目标

- 会话需要用户介入时推送一条消息，包含：**项目名**、**路径**、**通知内容**。
- 用户正在窗口前一问一答时**不推送**。
- 配置放在 `~/.agent-monitor/config.yaml` 的新段 `sapaude-msgs`。
- 沿用现有安装方式（`make build plugin` + 插件安装 + `./bin/agent-monitor daemon install`），另加一个测试命令确认配置可用。

## 非目标

- 不在每轮结束（`Stop`）时推送。
- 不发送 recap（`away_summary`）：它在一轮结束约 3 分钟后、且仅在用户离开时才写入 transcript（本地 175 条实测最快 183s、中位 187s），无法做到及时。用户选择"秒到"。
- 不做从 TG 回复 / 操控会话。
- 不做失败重试队列、不做消息落盘。
- 子 agent（`SubagentStop`）不推送。

## 反目标（即使能用也算失败）

- hook 拖慢 Claude Code、或在终端输出任何内容（违反现有 hook 约束：~150ms 内返回、永不输出、永远 exit 0）。
- 用户在窗口前操作时频繁收到 TG 消息（刷屏）。
- 未配置 / 关闭 `sapaude-msgs` 时影响现有 Langfuse 上报。

## 触发时机（用户已决定）

完全依赖 Claude Code 的 `Notification` hook 及其内置的空闲判断，不自行计时：

| notification_type | 何时触发（官方文档） | 通知内容 |
|---|---|---|
| `idle_prompt` | Claude 回答完约 60 秒、用户期间没打字（有后台 agent 运行时不触发） | 该会话最后一段 assistant 回复的**最后 N 个字符** |
| `permission_prompt` | 等待批准工具调用，约 6 秒无按键 | hook 输入里的 `message` |
| `elicitation_dialog` | MCP 弹出表单，约 6 秒无按键 | hook 输入里的 `message` |

其他 `notification_type`（`auth_success`、`agent_completed` 等）忽略。

## 实现方式

### 数据流

1. 插件 `hooks.json` 新增 `Notification` 事件，matcher 为 `permission_prompt|idle_prompt|elicitation_dialog`，
   命令与现有 hook 相同（`agent-monitor hook --agent claude-code`）。
2. `claudecode.ParseHook` 额外解析 `notification_type`、`message`、`last_assistant_message`（`Stop` 输入自带，官方建议用它而非读 transcript），
   放进 `adapter.Signal` 的新字段。
3. hook 进程照旧经 IPC 转给 daemon，不在 hook 里发 HTTP。为控制 IPC 消息大小，hook 在发送前把 `last_assistant_message`
   截成最后 2000 个 rune（固定常量，远大于 `tail_chars`）。顺序是**先 redact、后截到 `tail_chars`**，都在 daemon 里做：
   如果先截到 100 个字符，密钥前缀（如 `sk-ant-`）可能被截掉，剩下的部分匹配不上规则，就会原样推到 TG。
4. daemon：
   - 收到 `Stop` 时，按 `session_id` 记住 `last_assistant_message`（内存 map）。
     收到 `UserPromptSubmit` 时清掉该会话的记录，避免用户按 Esc 打断（不触发 `Stop`）后推送上一轮的旧内容；`SessionEnd` 时删除。
   - 收到上述三类 `Notification` 时，组装消息，在独立 goroutine 中 POST 到 `sapaude-msgs`，不阻塞主循环；失败只记 warn 日志。
   - 原有的 poke / Langfuse 逻辑不变。

现有插件已经在 `Stop` 上调用 hook，所以只需要新增 `Notification`。

### 消息格式

```
✅ 等待你的输入 | <项目名>
📁 <cwd>
<内容>
```

`permission_prompt` 和 `elicitation_dialog` 的标题用 `🔔 需要你处理`。

- 项目名：复用 `internal/repo.Resolver`（git origin 仓库名，与 Langfuse 上的命名一致）。
- 路径：hook 输入里的 `cwd`。
- `idle_prompt` 时如果没有记住的回复（例如 daemon 在该轮之后才启动），内容用 hook 的 `message`。
- 截断后前面加 `…`。
- 内容经过现有的 redact 规则（`redact.enabled` 为 true 时），避免把密钥推到 TG。

### 配置

```yaml
sapaude-msgs:
  enabled: false
  url: http://127.0.0.1:8089/api/v1/messages
  token: ""            # Authorization: Bearer <token>
  channel_id: ""
  muid: 0              # recipients: [{muid: <muid>}]
  tail_chars: 100      # idle_prompt 时取最后回复的最后 N 个字符（rune）
  timeout: 5s
```

段名按用户要求为 `sapaude-msgs`（带连字符，与其他段的下划线风格不同）。`enabled: false`，或 `token` / `channel_id` / `muid` 任一为空时，不推送。

请求体：

```json
{"content": "<消息>", "channel_id": "<channel_id>", "recipients": [{"muid": <muid>}]}
```

### 命令

`agent-monitor notify test [--config P]`：用当前配置同步发送一条测试消息（项目名、路径取当前目录），
打印 HTTP 状态和响应体，失败时 exit 1。`usage` 和 README 同步更新。

### 排除规则

`exclude.repos` / `exclude.paths` 命中的会话不推送，与 Langfuse 上报保持一致。

## 约束

- 通知依赖现有 daemon。daemon 目前在缺少 Langfuse key 时会拒绝启动，这一点不改：用户本来就在用 Langfuse，
  "不配 Langfuse 只用通知"不在本次范围内。README 里写明这一点。
- 已验证的客户端：Claude Code 2.1.303，以及 tclaude 0.1.10（内核就是 Claude Code 2.1.303）。
  tclaude 的 `Stop` 输入已实测带 `last_assistant_message`。

- hook 进程的约束不变：不新增网络调用，不输出，exit 0。
- 改配置后需要重启 daemon（`daemon install`）才生效，与现有配置一致。
- token 只放在 config.yaml 里，不写进仓库或示例文件（示例中留空）。

## 设计阶段代为决定的事项（待用户核对）

- 由 daemon 发送，不在 hook 里发送。
- 新增 `notify test` 命令。
- 遵守 `exclude` 排除规则。
- 推送内容经过 redact，且先 redact 后截断。
- 收到 `UserPromptSubmit` 时清掉记住的回复。
- 不支持"不配 Langfuse、只用通知"。
- 消息格式和 emoji 标题。

## 留给实现者决定

- 新代码放在哪个包（建议 `internal/notify`）、Signal 新字段的命名。
- HTTP 返回非 2xx 时的日志细节。
- 测试：
  - ParseHook 新字段
  - 消息组装（截断、回退到 `message`、redact）
  - 用 httptest 测请求体和 header
  - daemon 只对三类 Notification 发送、`Stop` 不发送
