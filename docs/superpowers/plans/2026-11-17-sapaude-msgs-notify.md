# sapaude-msgs 介入通知 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Claude Code 需要用户介入时（`idle_prompt` / `permission_prompt` / `elicitation_dialog`），由 daemon 把项目名、路径和内容推送到 sapaude-msgs 接口。

**Architecture:** 插件新增 `Notification` hook，沿用现有的 hook → IPC → daemon 通路。`adapter.Signal` 新增三个字段。新建 `internal/notify` 包，里面有两部分：HTTP 客户端 `Client`；状态机 `Notifier`，按会话记住 `Stop` 的最后回复，遇到三类 Notification 时组装消息。daemon 在主循环里调用 `Notifier.Handle`，用 goroutine 异步发送。

**Tech Stack:** Go（标准库 `net/http`、`encoding/json`），`gopkg.in/yaml.v3`，现有 `internal/pipeline` 脱敏与排除逻辑。

**Spec:** `docs/superpowers/specs/2026-11-17-sapaude-msgs-notify-design.md`

## Global Constraints

- 在功能分支 `feat/sapaude-msgs-notify` 上开发（从当前 `main` 切出）。
- 配置段名固定为 `sapaude-msgs`（带连字符）。字段：`enabled`(false)、`url`(`http://127.0.0.1:8089/api/v1/messages`)、`token`("")、`channel_id`("")、`muid`(0)、`tail_chars`(100)、`timeout`(5s)。
- 请求：`POST <url>`；header 为 `Authorization: Bearer <token>`、`Content-Type: application/json`；body 为 `{"content":…,"channel_id":…,"recipients":[{"muid":…}]}`。
- 只处理这三类 `notification_type`：`permission_prompt`、`idle_prompt`、`elicitation_dialog`，其余忽略。`Stop` 和 `SubagentStop` 不推送。
- hook 进程约束不变：不发网络请求、不输出、exit 0。
- hook 把 `last_assistant_message` 截为最后 2000 个 rune；daemon 先 redact，再截到 `tail_chars`。
- 消息格式（三行，`\n` 分隔）：
  - `idle_prompt`：第一行为 `✅ 等待你的输入 | <项目名>`
  - 其他两类：第一行为 `🔔 需要你处理 | <项目名>`
  - 第二行 `📁 <cwd>`，第三行为内容。内容被截断时前面加 `…`。
- 示例配置和仓库中不得出现真实 token。
- 测试命令：`go test ./...`

## Review Focus

1. 中文回复必须按 rune 截断，不能按 byte，否则会推出半个汉字的乱码（Task 3 `TestLastRunesMultibyte`）。
2. 消息服务没启动或卡住时，daemon 主循环不能被阻塞，Langfuse 上报照常（Task 3 `TestClientTimeout`；Task 4 的发送走 goroutine）。
3. 多个会话同时开着时，A 会话的 idle 通知不能带上 B 会话的回复（Task 3 `TestNotifierPerSession`）。
4. `enabled: true` 但 token、channel_id、muid 有一项没填：不发送，daemon 日志里有 warn（Task 1 `TestSapaudeMsgsReady`；Task 4 打 warn）。
5. daemon 在某一轮之后才启动，没有记住的回复：`idle_prompt` 改用 hook 的 `message`，不能发空内容（Task 3 `TestNotifierFallbackToMessage`）。

---

### Task 1: 配置段 `sapaude-msgs`

**Files:**
- Modify: `internal/config/config.go`
- Modify: `configs/agent-monitor.example.yaml`
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  ```go
  type SapaudeMsgs struct {
      Enabled   bool          `yaml:"enabled"`
      URL       string        `yaml:"url"`
      Token     string        `yaml:"token"`
      ChannelID string        `yaml:"channel_id"`
      MUID      int64         `yaml:"muid"`
      TailChars int           `yaml:"tail_chars"`
      Timeout   time.Duration `yaml:"timeout"`
  }
  // Config 新字段：SapaudeMsgs SapaudeMsgs `yaml:"sapaude-msgs"`
  func (s SapaudeMsgs) Missing() []string // 为空的必填项的 yaml 名，按 token, channel_id, muid 顺序
  func (s SapaudeMsgs) Ready() bool       // Enabled && len(Missing()) == 0
  ```

- [ ] **Step 0: 建分支**：`git switch -c feat/sapaude-msgs-notify`
- [ ] **Step 1: 写失败测试**
  - `TestLoadMissingFileGivesDefaults` 追加断言 `cfg.SapaudeMsgs == config.SapaudeMsgs{URL: "http://127.0.0.1:8089/api/v1/messages", TailChars: 100, Timeout: 5 * time.Second}`。
  - 新增 `TestLoadSapaudeMsgs`：YAML 为
    ```
    sapaude-msgs: {enabled: true, token: t, channel_id: c, muid: 12345, tail_chars: 50}
    ```
    断言 `Enabled`、`Token=="t"`、`ChannelID=="c"`、`MUID==12345`、`TailChars==50`，并且 `URL` 仍为默认值。
  - 新增 `TestSapaudeMsgsReady`，表驱动：
    - 全填且 enabled → `Ready()==true`
    - enabled 但 token 为空 → `Missing()=={"token"}`，`Ready()==false`
    - 全空 → `Missing()=={"token","channel_id","muid"}`
    - 全填但 `Enabled=false` → `Ready()==false`
- [ ] **Step 2: 运行确认失败**：`go test ./internal/config/` → 编译失败，提示 `SapaudeMsgs` 未定义。
- [ ] **Step 3: 实现**：按上面的 Interfaces 加类型、`Config` 字段、默认值（写在 `defaults()` 里）和两个方法。
- [ ] **Step 4: 运行确认通过**：`go test ./internal/config/` → PASS。
- [ ] **Step 5: 示例配置**：在 `configs/agent-monitor.example.yaml` 的 `state_dir` 之前加入 `sapaude-msgs:` 段，列出全部字段和默认值。token 留空，注释说明 `Authorization: Bearer <token>`，以及 `tail_chars` 的含义。
- [ ] **Step 6: Commit**：`feat(config): add sapaude-msgs section`

---

### Task 2: Hook 解析通知字段，插件注册 `Notification`

**Files:**
- Modify: `internal/adapter/adapter.go:12-14`
- Modify: `internal/adapter/claudecode/adapter.go:121-142`
- Modify: `plugins/claude-code/hooks/hooks.json`
- Test: `internal/adapter/claudecode/adapter_test.go`

**Interfaces:**
- Produces:
  - `adapter.Signal` 新增 string 字段 `NotificationType, Message, LastAssistantMessage`。结构体保持只含 string，仍可用 `==` 比较。
  - `adapter.MaxReplyRunes = 2000`（常量）。
  - `ParseHook` 解析 JSON 字段 `notification_type`、`message`、`last_assistant_message`。`LastAssistantMessage` 只保留最后 `MaxReplyRunes` 个 rune。

- [ ] **Step 1: 写失败测试**
  - `TestParseHookNotification`：输入
    ```
    {"session_id":"s1","cwd":"/r","hook_event_name":"Notification","notification_type":"idle_prompt","message":"Claude is waiting for your input"}
    ```
    断言整个 Signal 等于 `{Agent:"claude-code", Event:"Notification", SessionID:"s1", Cwd:"/r", NotificationType:"idle_prompt", Message:"Claude is waiting for your input"}`。
  - `TestParseHookStopReplyTail`：`last_assistant_message` 是 2500 个 `"好"` 后接 `"END"`。断言结果是 rune 数为 2000、以 `"END"` 结尾、且是合法 UTF-8 的字符串（`utf8.ValidString`）。
- [ ] **Step 2: 运行确认失败**：`go test ./internal/adapter/...` → FAIL。
- [ ] **Step 3: 实现** Signal 字段、常量和 ParseHook 解析。截取尾部用 `[]rune`。
- [ ] **Step 4: 运行确认通过**：`go test ./internal/adapter/... ./cmd/...` → PASS。现有 `TestParseHook` 不需要改。
- [ ] **Step 5: hooks.json**：新增 `"Notification"` 项，`"matcher": "permission_prompt|idle_prompt|elicitation_dialog"`，command 和 timeout 与其他项相同。用 `python3 -m json.tool plugins/claude-code/hooks/hooks.json >/dev/null` 校验 JSON 合法。
- [ ] **Step 6: Commit**：`feat(hook): parse Notification fields and register Notification hook`

---

### Task 3: `internal/notify` 包（Client + Notifier）

**Files:**
- Create: `internal/notify/client.go`、`internal/notify/notifier.go`
- Modify: `internal/pipeline/pipeline.go`（导出两个方法）
- Test: `internal/notify/client_test.go`、`internal/notify/notifier_test.go`、`internal/pipeline/pipeline_test.go`

**Interfaces:**
- Consumes：Task 1 的 `config.SapaudeMsgs`；Task 2 的 `adapter.Signal` 新字段。
- Produces:
  ```go
  // internal/pipeline
  func (p *Pipeline) Excluded(repo, cwd string) bool // 把现有的 excluded 改名导出，调用处同步改
  func (p *Pipeline) Redact(s string) string         // p.red.Apply(s)

  // internal/notify
  type Client struct { URL, Token, ChannelID string; MUID int64; HTTP *http.Client }
  func NewClient(c config.SapaudeMsgs) *Client // HTTP 的 Timeout = c.Timeout
  // Send 发出一条消息；返回 HTTP 状态码和响应体（最多读 4 KiB）。
  // 传输失败或非 2xx 时 err != nil，错误信息里带上状态码和响应体。
  func (c *Client) Send(ctx context.Context, content string) (status int, body []byte, err error)

  func LastRunes(s string, n int) string // n<=0 或 s 不超过 n 个 rune 时原样返回；否则返回 "…" + 最后 n 个 rune
  func Format(title, project, cwd, body string) string // title+" | "+project+"\n📁 "+cwd+"\n"+body

  const TitleIdle = "✅ 等待你的输入"
  const TitleAction = "🔔 需要你处理"

  type Notifier struct {
      TailChars int
      Names     func(cwd string) string
      Excluded  func(repo, cwd string) bool
      Redact    func(string) string
      Send      func(content string) // 由调用方负责异步
      replies   map[string]string    // sessionID -> 最后回复（未截断到 TailChars）
  }
  // Handle 只能在单个 goroutine 中调用，不加锁。
  func (n *Notifier) Handle(s adapter.Signal)
  ```
- Handle 规则：
  - `Stop`：若 `LastAssistantMessage != ""`，记住它。
  - `UserPromptSubmit`、`SessionEnd`：删除该会话的记录。
  - `Notification`：只处理三类类型。项目名取 `Names(cwd)`；若 `Excluded(项目名, cwd)` 则直接返回。
    - `idle_prompt`：有记住的回复时，body 为 `LastRunes(Redact(reply), TailChars)`，否则为 `Redact(Message)`。
    - 另外两类：body 为 `Redact(Message)`。
    - body 为空则不发。否则调用 `Send(Format(title, 项目名, cwd, body))`。
  - 其他事件（含 `SubagentStop`）忽略。

- [ ] **Step 1: 写失败测试（pipeline）**：`TestPipelineExportedHelpers`：`Excluded("secret", "/x")` 在 `Exclude.Repos=["secret"]` 时为 true；`Redact("x sk-ant-api03-aaaaaaaaaaaaaaaaaaaaaaaa") == "x [REDACTED:anthropic_key]"`。
- [ ] **Step 2: 写失败测试（client）**，用 httptest：
  - `TestClientSend`：断言 method 为 `POST`，header `Authorization` 为 `Bearer tok`、`Content-Type` 为 `application/json`。body 解码后为 `{"content":"hi","channel_id":"tg_x","recipients":[{"muid":12345}]}`。服务端返回 200 和 `{"ok":true}`，断言 `status==200`，`body` 内容一致，`err==nil`。
  - `TestClientNon2xx`：服务端返回 401 和 `bad token`。断言 `err != nil`，`err.Error()` 包含 `401` 和 `bad token`。
  - `TestClientTimeout`：服务端 sleep 2s，Timeout 为 100ms。断言 `Send` 在 1s 内返回且 `err != nil`。
- [ ] **Step 3: 写失败测试（notifier）**：用记录型 `Send`（追加到切片），`Names` 返回 `"proj"`，`Redact` 为 `strings.ReplaceAll(s, "SECRET", "[R]")`，`Excluded` 默认返回 false。
  - `TestLastRunesMultibyte`：`LastRunes("你好世界", 2) == "…世界"`；`LastRunes("ab", 5) == "ab"`；`LastRunes("ab", 0) == "ab"`。
  - `TestNotifierIdleUsesReply`：先 Stop（回复为 `"做完了，改了 3 个文件"`），再发 idle Notification（cwd `/r`），`TailChars` 为 100。断言只发了一条，内容为 `"✅ 等待你的输入 | proj\n📁 /r\n做完了，改了 3 个文件"`。
  - `TestNotifierTail`：回复是 150 个 `"a"`，`TailChars` 为 100。断言第三行等于 `"…"+strings.Repeat("a",100)`。
  - `TestNotifierRedactBeforeTail`：回复为 `strings.Repeat("x",200)+"SECRET"+"yy"`，`TailChars` 为 5。断言第三行为 `"…[R]yy"`，且不含 `"CRET"`。
  - `TestNotifierFallbackToMessage`：没有 Stop，直接发 idle（`Message` 为 `"Claude is waiting for your input"`）。断言第三行就是这句 Message。
  - `TestNotifierPermission`：permission_prompt（Message 为 `"Claude needs your permission to use Bash"`），之前有过 Stop 回复。断言标题为 `"🔔 需要你处理 | proj"`，第三行是这句 Message，没有用上回复。
  - `TestNotifierClearsOnPrompt`：Stop → UserPromptSubmit → idle。断言用的是 Message 而不是旧回复。
  - `TestNotifierPerSession`：s1 的 Stop 回复为 `"A"`，s2 的为 `"B"`；对 s2 发 idle。断言第三行为 `"B"`。
  - `TestNotifierIgnores`：Stop、SubagentStop，以及 `auth_success` 类型的 Notification 都不触发 Send；`Excluded` 返回 true 时 idle 也不触发；Message 和回复都为空时不触发。
- [ ] **Step 4: 运行确认失败**：`go test ./internal/notify/ ./internal/pipeline/` → 编译失败。
- [ ] **Step 5: 实现** pipeline 的两个导出方法（同步修改 `Process` 里对 `excluded` 的调用），以及 `client.go`、`notifier.go`。`replies` 在第一次写入时 lazy 初始化。
- [ ] **Step 6: 运行确认通过**：`go test ./internal/...` → PASS。
- [ ] **Step 7: Commit**：`feat(notify): sapaude-msgs client and prompt notifier`

---

### Task 4: daemon 接入

**Files:**
- Modify: `cmd/agent-monitor/daemon.go`（daemon 结构体、`runDaemon` 的初始化、`handleSignal`）
- Test: `cmd/agent-monitor/daemon_test.go`

**Interfaces:**
- Consumes：Task 3 的 `notify.NewClient`、`notify.Notifier`、`Pipeline.Excluded/Redact`；Task 1 的 `Ready/Missing`。
- Produces：`daemon` 结构体新增字段 `notif *notify.Notifier`（未启用时为 nil）。

- [ ] **Step 1: 写失败测试** `TestDaemonNotifiesOnIdle`：
  - httptest 服务器把每个请求的 body 写入 channel。
  - `cfg := daemonConfig(t)`，`cfg.SapaudeMsgs` 设为 `{Enabled:true, URL:srv.URL, Token:"t", ChannelID:"c", MUID:1, TailChars:100, Timeout:time.Second}`。
  - 启动 `runDaemon`，等待 `waitUp`。
  - 用 `ipc.Send` 依次发：
    1. `Stop`（SessionID s1，Cwd 为 `t.TempDir()`，LastAssistantMessage 为 `"done X"`）。在 300ms 内断言**没有**请求到达。
    2. `Notification`（idle_prompt）。断言 2s 内收到一条请求，content 以 `"✅ 等待你的输入 | "` 开头，并以 `"\ndone X"` 结尾。
  - 最后 cancel 并 `waitDone`。
- [ ] **Step 2: 运行确认失败**：`go test ./cmd/agent-monitor/ -run TestDaemonNotifiesOnIdle` → FAIL（没收到请求）。
- [ ] **Step 3: 实现**
  - 在 `runDaemon` 创建 `pipe` 之后：
    - `cfg.SapaudeMsgs.Enabled && !Ready()` 时，`log.Warn("sapaude-msgs enabled but incomplete; notifications off", "missing", Missing())`。
    - `Ready()` 时，构造 `Client` 和 `Notifier`：`Names` 用 `pipe` 所用的同一个 `repo.Resolver` 的 `Name`（把 resolver 提成局部变量，两处共用），`Excluded`、`Redact` 用 `pipe` 的方法，`TailChars` 取配置。
    - `Send` 启动一个 goroutine：`context.WithTimeout(context.Background(), cfg.SapaudeMsgs.Timeout)` 下调用 `client.Send`，失败时 `log.Warn("notify failed", "err", err)`，成功时 `log.Debug`。
  - 在 `handleSignal` 开头（`drain` 判断之后）加上 `if d.notif != nil { d.notif.Handle(s) }`。
- [ ] **Step 4: 运行确认通过**：`go test ./cmd/agent-monitor/` → 全部 PASS，现有测试未受影响。
- [ ] **Step 5: Commit**：`feat(daemon): push sapaude-msgs notifications on prompts`

---

### Task 5: `notify test` 命令和 README

**Files:**
- Create: `cmd/agent-monitor/notifycmd.go`
- Modify: `cmd/agent-monitor/main.go`（usage 和 switch）
- Modify: `README.md`
- Test: `cmd/agent-monitor/notifycmd_test.go`

**Interfaces:**
- Consumes：Task 3 的 `notify.NewClient`、`notify.Format`；Task 1 的 `Ready/Missing`。
- Produces：`func notifyMain(args []string, stdout, stderr io.Writer) int`，main 里调用 `os.Exit(notifyMain(args, os.Stdout, os.Stderr))`。
  - 子命令只接受 `test`，否则打印用法并返回 2。
  - flag 支持 `--config`。
  - 未启用或缺字段时，向 stderr 输出 `agent-monitor: sapaude-msgs not ready (enabled=<bool>, missing=<list>)`，返回 1。
  - 内容为 `notify.Format("🧪 测试通知", repo.NewResolver().Name(cwd), cwd, "agent-monitor notify test")`，其中 cwd 取 `os.Getwd()`。
  - 成功时向 stdout 输出 `status: <code>` 和响应体，返回 0。失败时向 stderr 输出 `agent-monitor: <err>`，返回 1。
  - usage 追加一行：`notify test [--config P]  send a test message via sapaude-msgs`。

- [ ] **Step 1: 写失败测试**
  - `TestNotifyTestSends`：用 httptest 返回 200 和 `ok`；把配置写进临时 yaml，`url` 指向 srv.URL；调用 `notifyMain([]string{"test","--config",p}, &out, &errb)`。断言返回 0，`out` 包含 `status: 200`，服务端收到的 content 包含 `"🧪 测试通知 | "`。
  - `TestNotifyTestNotReady`：配置中 `enabled: true` 但没填 token。断言返回 1，`errb` 包含 `missing=[token]`。
  - `TestNotifyBadSubcommand`：参数为 `[]string{"bogus"}`，断言返回 2。
- [ ] **Step 2: 运行确认失败**：`go test ./cmd/agent-monitor/ -run TestNotify` → 编译失败。
- [ ] **Step 3: 实现** `notifycmd.go` 和 main.go 的改动。
- [ ] **Step 4: 运行确认通过**：`go test ./...` → PASS；`go vet ./...` 无输出。
- [ ] **Step 5: README**：在"配置"之后加一节"介入通知（sapaude-msgs）"，内容包括：
  - 何时推送：三类 Notification，以及各自的大致时机（idle 约 60s、其余约 6s 无按键）。`Stop` 不推送。
  - 配置示例（token 留空）。
  - 依赖 daemon 运行，而 daemon 需要 Langfuse key。
  - 改完配置后执行 `./bin/agent-monitor daemon install` 重启 daemon。
  - 用 `./bin/agent-monitor notify test` 验证。
  - 插件 hook 列表补上 `Notification`。
- [ ] **Step 6: 手工验证**：`make build plugin`，再执行 `./bin/agent-monitor notify test`。用户本机的 8089 服务和配置就绪时，应输出 `status: 200`；未配置时应输出 not ready 并返回 1。如实记录实际结果。
- [ ] **Step 7: Commit**：`feat(cli): add notify test command; document sapaude-msgs`
