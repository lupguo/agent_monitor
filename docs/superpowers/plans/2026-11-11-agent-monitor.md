# agent-monitor Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Go side-car (`agent-monitor`) that streams Claude Code's execution (turns, model calls, tools, Skills, MCP, sub-agents, token usage) into Langfuse in near-real time, plus an offline importer for historical sessions.

**Architecture:** A launchd-managed daemon tails Claude Code transcript JSONL files (fsnotify), parses them through a per-agent adapter into a neutral event model, runs a redact/truncate/enrich pipeline, encodes completed observations as OTLP spans with deterministic IDs, and ships them from a SQLite spool to Langfuse's OTLP endpoint. A Claude Code plugin's hooks only start the daemon and poke it over a unix socket. `import` reuses the same collector/pipeline/spool.

**Tech Stack:** Go 1.26, `github.com/fsnotify/fsnotify`, `modernc.org/sqlite` (pure Go), `gopkg.in/yaml.v3`, `go.opentelemetry.io/proto/otlp` + `google.golang.org/protobuf`, stdlib `flag`/`log/slog`/`net/http`. Langfuse v4 (docker, via colima for dev).

**Spec:** `docs/superpowers/specs/2026-11-11-agent-monitor-design.md`

## Global Constraints

- Module path: `github.com/lupguo/agent_monitor`; single binary `agent-monitor` built from `cmd/agent-monitor`.
- Never modify Claude Code; data comes only from transcript files and hook stdin.
- Hook command: always exit 0, write nothing to stdout/stderr, finish in < 300 ms even when the daemon is down.
- Langfuse write path is **OTLP/HTTP protobuf only**: `POST {host}/api/public/otel/v1/traces`, `Authorization: Basic base64(pk:sk)`, `Content-Type: application/x-protobuf`, `x-langfuse-ingestion-version: 4`. Do not use `/api/public/ingestion`.
- A span is exported at most once; every span ID passes through the `exported` ledger before sending.
- Trace-level attributes (`langfuse.session.id`, `langfuse.user.id`, `langfuse.trace.tags`, `langfuse.environment`, `langfuse.trace.metadata.repo|cwd|git_branch`, and `langfuse.trace.name` when known) go on **every** span.
- Span names: `turn` (round root), `agent:<agentType>` (sub-agent root), `tool:<ToolName>`, `skill:<skill>`, `mcp:<server>/<tool>`; generations are named `<model>`. These names are fixed for v1.
- Tags: `agent:claude-code`, `repo:<name>` on every span; the turn root additionally carries `model:<m>`, `skill:<s>`, `mcp:<server>` seen in the turn.
- Default truncation (runes): prompt 4000, assistant 4000, thinking 2000, tool_input 2000, tool_output 2000; 0 = unlimited. Redaction on by default. Redaction runs before truncation.
- usage_details keys: `input`, `output`, `cache_read_input_tokens`, `cache_creation_input_tokens`, `total` (= sum of the four). Thinking tokens go to metadata `thinking_tokens`, not usage.
- Default state dir `~/.agent-monitor` (config `config.yaml`, DB `state.db`, socket `agent-monitor.sock`, log `daemon.log`).
- Real user transcripts must not be committed; test fixtures are synthetic.

## Review Focus

1. Claude Code mid-write leaves a trailing line without `\n` → that line must not be parsed until completed (pinned in Task 6 `TestTailPartialLine`).
2. Langfuse down for hours → CLI unaffected, spool keeps growing up to `max_spool` (oldest dropped), drains with no duplicates after recovery (pinned in Task 4 `TestSenderRetryThenAck`, `TestStoreTrim`).
3. Daemon restart mid-session replays files from offset 0 → zero new spans enqueued for already-exported observations, open turn still closes correctly (pinned in Task 6 `TestReplayNoDuplicates`).
4. Chinese/multibyte text at the truncation boundary must not split a rune, and a secret straddling the cut must be redacted, not half-kept (pinned in Task 3 `TestTruncateRunes`, `TestRedactBeforeTruncate`).
5. Unknown future transcript entry types / malformed lines → skipped and counted, never crash (pinned in Task 2 `TestMainTurn`, fixture lines 9–11).

---

## File Structure

```
go.mod / go.sum / Makefile / .gitignore / README.md
cmd/agent-monitor/
  main.go            # subcommand dispatch: daemon, hook, import, status, version
  daemon.go          # daemon run loop + `daemon install|uninstall|stop`
  launchd.go         # plist render + launchctl calls
  hook.go            # hook subcommand
  importcmd.go       # import subcommand
  status.go
  hook_test.go
internal/config/config.go, config_test.go
internal/event/event.go                      # neutral model
internal/adapter/adapter.go                  # Adapter/Parser/Signal
internal/adapter/claudecode/
  adapter.go         # paths, Match, SessionOf, NewParser, ParseHook
  entry.go           # raw JSON structs
  parser.go          # transcript state machine
  naming.go          # tool → span name / tags
  parser_test.go, naming_test.go, adapter_test.go
  testdata/projects/-tmp-repo/s1.jsonl                          # main transcript fixture
  testdata/projects/-tmp-repo/s1/subagents/agent-aa1.jsonl (+ agent-aa1.meta.json)
internal/adapter/codex/doc.go                # placeholder only
internal/repo/repo.go, repo_test.go          # cwd → repo name, user id
internal/pipeline/redact.go, truncate.go, pipeline.go, *_test.go
internal/sink/langfuse/ids.go, span.go, client.go, *_test.go   (Task 5)
internal/store/store.go, store_test.go       # SQLite spool + exported ledger (Task 4)
internal/sender/sender.go, sender_test.go
internal/collector/tail.go, collector.go, scan.go, watcher.go, *_test.go
internal/ipc/ipc.go, ipc_test.go
plugins/claude-code/.claude-plugin/plugin.json, plugins/claude-code/hooks/hooks.json
.claude-plugin/marketplace.json
configs/agent-monitor.example.yaml
deploy/langfuse-dev/docker-compose.yml, docker-compose.override.yml, README.md
deploy/launchd/com.lupguo.agent-monitor.plist.tmpl
test/e2e/e2e_test.go                         # build tag e2e
```

---

### Task 1: Scaffold + config

**Files:**
- Create: `go.mod`, `Makefile`, `internal/config/config.go`, `internal/config/config_test.go`, `configs/agent-monitor.example.yaml`
- Modify: `.gitignore` (add `/plugins/claude-code/bin/`)

**Interfaces:**
- Produces:
```go
package config
type Langfuse struct{ Host, PublicKey, SecretKey, Environment string }
type ClaudeCode struct{ Enabled bool; ConfigDirs []string }
type Truncate struct{ Prompt, Assistant, Thinking, ToolInput, ToolOutput int }
type RedactRule struct{ Name, Pattern, Replace string }
type Redact struct{ Enabled bool; DisableBuiltin []string; Extra []RedactRule }
type Exclude struct{ Repos, Paths []string }
type Export struct{ BatchSize int; FlushInterval, Timeout time.Duration; MaxSpool int }
type Daemon struct{ IdleFlush, StartupLookback, RescanInterval time.Duration }
type Config struct {
  Langfuse Langfuse; UserID string
  Agents struct{ ClaudeCode ClaudeCode `yaml:"claude_code"` }
  Truncate Truncate; Redact Redact; Exclude Exclude; Export Export; Daemon Daemon
  StateDir string `yaml:"state_dir"`; LogLevel string `yaml:"log_level"`
}
func DefaultPath() string                  // ~/.agent-monitor/config.yaml
func Load(path string) (*Config, error)    // missing file → defaults, no error
func (c *Config) SocketPath() string       // <StateDir>/agent-monitor.sock
func (c *Config) DBPath() string           // <StateDir>/state.db
func (c *Config) LogPath() string          // <StateDir>/daemon.log
```
YAML keys are snake_case (`public_key`, `config_dirs`, `tool_input`, `disable_builtin`, `batch_size`, `flush_interval`, `max_spool`, `idle_flush`, `startup_lookback`, `rescan_interval`). Durations parse from strings like `"1s"` (implement `UnmarshalYAML` or a string-typed intermediate).

Defaults: Host `http://localhost:3000`, Environment `dev`, ClaudeCode `{true, ["~/.claude"]}`, Truncate `{4000,4000,2000,2000,2000}`, Redact.Enabled `true`, Export `{100, 1s, 10s, 100000}`, Daemon `{IdleFlush: 60m, StartupLookback: 24h, RescanInterval: 10s}`, StateDir `~/.agent-monitor`, LogLevel `info`. `~` expands in StateDir and ConfigDirs. Env `LANGFUSE_HOST`, `LANGFUSE_PUBLIC_KEY`, `LANGFUSE_SECRET_KEY` override file values when non-empty.

- [ ] **Step 1:** `go mod init github.com/lupguo/agent_monitor`; Makefile targets `build` (`go build -o bin/agent-monitor ./cmd/agent-monitor`), `test` (`go test ./...`), `plugin` (build then copy to `plugins/claude-code/bin/agent-monitor`), `e2e` (`go test -tags e2e ./test/e2e/...`).
- [ ] **Step 2: Write failing tests** in `config_test.go`:
  - `TestLoadMissingFileGivesDefaults`: `Load("/nonexistent")` → no error, `Truncate.Prompt==4000`, `Export.FlushInterval==time.Second`, `Daemon.IdleFlush==time.Hour`, `StateDir==filepath.Join(home,".agent-monitor")`.
  - `TestLoadOverridesAndExpands`: YAML with `state_dir: ~/x`, `agents: {claude_code: {config_dirs: [~/.claude, ~/.claude-work]}}`, `truncate: {prompt: 10}`, `export: {flush_interval: 250ms}` → StateDir `home/x`, ConfigDirs `[home/.claude, home/.claude-work]`, Prompt 10, Assistant still 4000, FlushInterval 250ms.
  - `TestEnvOverridesKeys`: `t.Setenv("LANGFUSE_SECRET_KEY","sk-env")` → `Langfuse.SecretKey=="sk-env"`.
- [ ] **Step 3:** Run `go test ./internal/config/` → FAIL (undefined).
- [ ] **Step 4:** Implement `config.go`; write `configs/agent-monitor.example.yaml` listing every key with defaults, `config_dirs: [~/.claude, ~/.claude-work]`, and a commented `exclude` example.
- [ ] **Step 5:** `go test ./internal/config/` → PASS.
- [ ] **Step 6:** Commit `feat(config): scaffold module and config loading`.

---

### Task 2: Event model + Claude Code transcript parser

**Files:**
- Create: `internal/event/event.go`, `internal/adapter/adapter.go`, `internal/adapter/codex/doc.go`, `internal/adapter/claudecode/{adapter.go,entry.go,parser.go,naming.go}`, tests and `testdata/` as listed in File Structure.

**Interfaces:**
- Produces:
```go
package event
type Category string // "prompt","assistant","thinking","tool_input","tool_output"
type Part struct{ Role string; Category Category; Text string }
type Kind string     // "turn","generation","tool","agent"
type Observation struct {
  Kind Kind
  Key, ParentKey, Name string     // keys: "turn:<traceKey>", "gen:<message.id>", "tool:<tool_use_id>", "agent:<agentId>"
  Start, End time.Time
  Input, Output []Part
  Model string
  Usage map[string]int64          // usage_details keys from Global Constraints
  Level, StatusMessage string     // Level "" == DEFAULT; "WARNING"/"ERROR"
  Metadata map[string]string
  Tags []string                   // extra trace tags (turn root only)
}
type Session struct{ Agent, SessionID, Cwd, GitBranch string }
type Record struct {
  Session Session
  TraceKey, TraceName string      // TraceName "" when unknown (sub-agent files)
  Obs Observation
  Repo, UserID string             // filled by pipeline (Task 3)
}

package adapter
type Signal struct{ Agent, Event, SessionID, TranscriptPath, AgentTranscriptPath, Cwd, Reason string }
type Parser interface {
  Feed(line []byte, now time.Time) []event.Record
  Tick(now time.Time) []event.Record   // reserved for time-based emission; does not finalize generations (Ruling R5)
  Flush() []event.Record               // final: pending gen, incomplete tools, open root
}
type Adapter interface {
  Name() string                        // "claude-code"
  Roots() []string                     // "<config_dir>/projects" per config dir
  Match(path string) bool              // main or sub-agent transcript .jsonl
  SessionOf(path string) string
  NewParser(path string) (Parser, error)
  ParseHook(stdin []byte) (Signal, error)
}

package claudecode
func New(configDirs []string) adapter.Adapter
func SpanName(toolName string, input json.RawMessage) string   // naming.go
```

**Parsing rules (the parser's contract):**
- Path kinds: main `<root>/<slug>/<sessionId>.jsonl`; sub-agent `<root>/<slug>/<sessionId>/subagents/agent-<agentId>.jsonl` with sibling `agent-<agentId>.meta.json` (`agentType`, `toolUseId`). `Match` rejects anything else (e.g. `*.meta.json`, `memory/`).
- Lines that are not JSON, lack `type`, or have unknown types are skipped and counted (`Parser` exposes `Skipped() int` on the concrete type).
- Session fields come from each entry's own `sessionId`/`cwd`/`gitBranch` (not the filename); keep the last non-empty.
- **Turn start (main files only):** `type=="user"`, not `isMeta`, not `isSidechain`, not `isCompactSummary`, `toolUseResult` absent, and `message.content` is a string or a list without `tool_result` blocks. Trace key = `promptId`, fallback `uuid`. Starting a turn closes the previous one. A turn that produced zero generations is never emitted. TraceName = first 60 runes of prompt text with newlines → spaces.
- **Turn end:** `system` entry with `subtype=="turn_duration"` (End = its timestamp, metadata `duration_ms`), or next turn start (End = last entry timestamp of the turn), or `Flush`.
- **Generations:** consecutive `assistant` lines with the same `message.id` form one generation. Finalized only when: an assistant line with a different `message.id`, turn end (turn_duration / next turn start), or `Flush` — user/tool_result entries may be interleaved between lines of one message (parallel tools) and do not finalize it; tool results arriving after a generation's first line feed the next generation's input. Start = timestamp of the last non-assistant entry before its first line; End = timestamp of its last line. Usage/model/stop_reason from the last line. Input = parts accumulated since previous generation (user prompt as `{user, prompt}`, tool results as `{tool, tool_output, "[<ToolName>] <text>"}`). Output = blocks in order: text → `{assistant, assistant}`, non-empty thinking → `{assistant, thinking}`, tool_use → `{assistant, tool_input, "<name> <compact JSON input>"}`. Model `<synthetic>` → Model "", Level WARNING. Metadata: `message_id`, `stop_reason`, `requested_model`, `skill` (`attributionSkill`), `mcp_server` (`attributionMcpServer`), `thinking_tokens` (if >0), `context_tokens` (= input+cache_read+cache_creation), `claude_version` (`version`).
- **Tools:** each `tool_use` opens a tool (Start = that line's timestamp). A `tool_result` block in a later user entry closes it: End = entry timestamp, Output = result text (string content, or text blocks joined with `\n`), `is_error:true` → Level ERROR, StatusMessage = first 200 runes. Name via `SpanName`. Metadata `tool_use_id`, `tool_name`. On `Flush`, unclosed tools are emitted with End = last seen timestamp, Level WARNING, StatusMessage `incomplete: no tool_result`.
- Parents in main files: every generation and tool → `turn:<traceKey>`; turn root has no parent. Turn root: Input `[{user,prompt,<prompt>}]`, Output = last assistant text part, Tags `model:<m>` / `skill:<s>` / `mcp:<server>` (deduped, sorted), metadata `prompt_id`, `prompt_source`, `entrypoint`, `permission_mode`.
- **Sub-agent files:** no turn logic. TraceKey = `promptId` of the first entry (fallback `agent:<agentId>`). Agent root Key `agent:<agentId>`, ParentKey `tool:<meta.toolUseId>` (no meta → `turn:<traceKey>`), Name `agent:<meta.agentType>` (fallback `agent:subagent`), Input = first user text, Output = last assistant text, emitted on `Flush`. Its generations/tools have ParentKey `agent:<agentId>`.
- `SpanName`: `Skill` → `skill:<input.skill>`; `mcp__<server>__<tool>` → `mcp:<server>/<tool>` (split at the **last** `__`); everything else → `tool:<Name>`.
- `ParseHook`: JSON fields `session_id`, `transcript_path`, `agent_transcript_path`, `cwd`, `hook_event_name`, `reason` → Signal (Agent `claude-code`).

- [ ] **Step 1: Write fixtures** — main transcript `testdata/projects/-tmp-repo/s1.jsonl` (one JSON object per line, exactly these semantics):
  1. user `uuid:u1 sessionId:s1 promptId:p1 cwd:/tmp/repo gitBranch:main version:2.1.0 ts 10:00:00.000Z content:"列出文件"`
  2. assistant `ts 10:00:02 requestedModel:opus message{id:msg_1 model:claude-opus-5-5 content:[thinking "think"] usage{input 10, cache_read 100, cache_creation 50, output 5}}`
  3. assistant `ts 10:00:03 message{id:msg_1 … content:[tool_use id toolu_1 name Bash input {"command":"ls"}] stop_reason tool_use usage{input 10, cache_read 100, cache_creation 50, output 20, output_tokens_details{thinking_tokens 8}}}`
  4. user `ts 10:00:04 toolUseResult:{} content:[tool_result tool_use_id toolu_1 content "a.txt\nb.txt"]`
  5. assistant `ts 10:00:06 attributionSkill:superpowers:brainstorming message{id:msg_2 content:[tool_use toolu_2 name mcp__plugin_context7_context7__query-docs input {"q":"x"}] usage{input 3, cache_read 200, cache_creation 0, output 7}}`
  6. user `ts 10:00:07 toolUseResult:{} content:[tool_result toolu_2 content [{type:text,text:"boom"}] is_error true]`
  7. assistant `ts 10:00:09 message{id:msg_3 content:[text "有 a.txt 和 b.txt"] stop_reason end_turn usage{input 2, cache_read 300, cache_creation 0, output 9}}`
  8. system `subtype turn_duration ts 10:00:09.500Z durationMs 9500`
  9. `{"type":"ai-title","sessionId":"s1","aiTitle":"x"}`
  10. `{"type":"some-future-type","foo":1}`
  11. `not json`

  All dates `2026-11-11`. Sub-agent fixture `testdata/projects/-tmp-repo/s1/subagents/agent-aa1.jsonl`: user `sessionId s1 promptId p1 isSidechain true agentId aa1 ts 10:01:00 content "review it"`; assistant `ts 10:01:05 message{id msg_s1 model claude-sonnet-5-5 content [text "done"] usage{input 1, cache_read 0, cache_creation 0, output 2}}`; meta `{"agentType":"general-purpose","toolUseId":"toolu_9"}`.
- [ ] **Step 2: Write failing tests** (`parser_test.go`, helper `feedAll(t, path) []event.Record` feeding every line with `now` advancing 10ms per line, then `Flush`):
  - `TestMainTurn`: records keyed by `Obs.Key` contain exactly `gen:msg_1, gen:msg_2, gen:msg_3, tool:toolu_1, tool:toolu_2, turn:p1`; the last emitted record is `turn:p1`. `gen:msg_1`: Model `claude-opus-5-5`, Usage `{input:10, output:20, cache_read_input_tokens:100, cache_creation_input_tokens:50, total:180}`, Metadata `thinking_tokens:"8"`, `context_tokens:"160"`, Start 10:00:00, End 10:00:03, Input `[{user,prompt,"列出文件"}]`, ParentKey `turn:p1`. `tool:toolu_1`: Name `tool:Bash`, Start 10:00:03, End 10:00:04, Output text `a.txt\nb.txt`. `gen:msg_2`: Metadata `skill:"superpowers:brainstorming"`, Input `[{tool,tool_output,"[Bash] a.txt\nb.txt"}]`. `tool:toolu_2`: Name `mcp:plugin_context7_context7/query-docs`, Level `ERROR`, StatusMessage `boom`. `turn:p1`: Start 10:00:00, End 10:00:09.5, Output `有 a.txt 和 b.txt`, Tags `[mcp:plugin_context7_context7 model:claude-opus-5-5 skill:superpowers:brainstorming]`, Metadata `duration_ms:"9500"`; all records TraceKey `p1`, TraceName `列出文件`, Session `{claude-code, s1, /tmp/repo, main}`. Parser `Skipped()==2` (lines 10, 11).
  - `TestGenerationFinalizesOnNextMessage`: feed lines 1–3; `Tick(T0+10s)` → empty; line 4 → exactly `tool:toolu_1`; line 5 → exactly `gen:msg_1` (Output has thinking + tool_input parts, usage from line 3).
  - `TestInterleavedToolResult`: one message `msg_p` with two tool_use lines (`toolu_a`, `toolu_b`) and the tool_result for `toolu_a` written between them, then a `msg_q` text line → one `gen:msg_p` with both tool_input parts and the last line's usage; `gen:msg_q` Input contains the `toolu_a` and `toolu_b` results.
  - `TestFlushIncompleteTool`: feed lines 1–3, `Flush()` → `gen:msg_1`, `tool:toolu_1` (Level `WARNING`, StatusMessage `incomplete: no tool_result`, End 10:00:03), `turn:p1`.
  - `TestTurnWithoutGenerationNotEmitted`: a user line then a second user line (new promptId) then Flush → no `turn:` records.
  - `TestSubagent`: parse the sub-agent fixture → `gen:msg_s1` (ParentKey `agent:aa1`, TraceKey `p1`, TraceName ``) and `agent:aa1` (ParentKey `tool:toolu_9`, Name `agent:general-purpose`, Input text `review it`, Output text `done`, Start 10:01:00, End 10:01:05).
  - `naming_test.go` `TestSpanName`: `("Skill", {"skill":"a:b"})→"skill:a:b"`, `("mcp__srv_x__do_it",{})→"mcp:srv_x/do_it"`, `("Bash",{})→"tool:Bash"`.
  - `adapter_test.go` `TestMatchAndSession`: `Match` true for `…/projects/-tmp-repo/s1.jsonl` and `…/s1/subagents/agent-aa1.jsonl`, false for `agent-aa1.meta.json` and `…/memory/x.md`; `SessionOf` both → `s1`. `TestParseHook`: `{"session_id":"s1","transcript_path":"/p","hook_event_name":"SessionEnd","reason":"exit"}` → Signal{Agent:"claude-code",Event:"SessionEnd",SessionID:"s1",TranscriptPath:"/p",Reason:"exit"}.
- [ ] **Step 3:** `go test ./internal/adapter/...` → FAIL.
- [ ] **Step 4:** Implement `event.go`, `adapter.go`, `codex/doc.go` (package comment: future Codex adapter for `~/.codex/sessions/**`, implements `adapter.Adapter`), and the claudecode package per the rules above.
- [ ] **Step 5:** `go test ./internal/adapter/...` → PASS.
- [ ] **Step 6:** Commit `feat(claudecode): transcript parser and event model`.

---

### Task 3: Repo resolution + redact/truncate/enrich pipeline

**Files:**
- Create: `internal/repo/repo.go`, `repo_test.go`, `internal/pipeline/{redact.go,truncate.go,pipeline.go}` + tests.

**Interfaces:**
- Consumes: `event.Record`, `config.Config` (Truncate, Redact, Exclude, UserID).
- Produces:
```go
package repo
type Resolver struct{ /* cache */ }
func NewResolver() *Resolver
func (r *Resolver) Name(cwd string) string   // cached per cwd
func UserID(configured string) string        // configured || `git config --global user.email` || $USER

package pipeline
func Truncate(s string, max int) (out string, origRunes int, truncated bool)
type Redactor struct{...}
func NewRedactor(cfg config.Redact) (*Redactor, error)
func (r *Redactor) Apply(s string) string
type Pipeline struct{...}
func New(cfg *config.Config, names func(cwd string) string, userID string) (*Pipeline, error)
func (p *Pipeline) Process(recs []event.Record) []event.Record
```
- `repo.Name` order: origin remote URL basename without `.git`; else basename of the dir containing `git rev-parse --git-common-dir` (so worktrees map to the main repo); else `filepath.Base(cwd)` (also when cwd no longer exists).
- `Truncate`: rune-based; `max<=0` or `len≤max` → unchanged. head = `max*2/3`, tail = `max-head`, result `head + "…[truncated N chars]…" + tail`, N = total − head − tail.
- Built-in redaction rules (name → regex → replacement), applied in this order: `private_key` `-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`; `anthropic_key` `sk-ant-[A-Za-z0-9_\-]{20,}`; `langfuse_key` `sk-lf-[A-Za-z0-9\-]{8,}`; `openai_key` `sk-[A-Za-z0-9_\-]{20,}`; `github_token` `gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,}`; `aws_access_key` `AKIA[0-9A-Z]{16}`; `jwt` `eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`; default replacement `[REDACTED:<name>]`. Then `kv_secret` `(?i)((?:password|passwd|secret|token|api[_-]?key|access[_-]?key)["']?\s*[:=]\s*["']?)([^\s"',;]{6,})` → `${1}[REDACTED]`. `DisableBuiltin` removes by name; `Extra` appended (empty Replace → `[REDACTED:<name>]`).
- `Process` per record: set `Repo` = names(Session.Cwd), `UserID`; drop if repo matches any `Exclude.Repos` glob (`path.Match`) or cwd matches any `Exclude.Paths` glob (pattern ending in `/**` = prefix match; `~` expanded); redact every `Part.Text` and `StatusMessage`; then truncate each Part by its Category's limit, recording `Metadata["truncated_<category>"] = <max original runes>` when truncated. Don't mutate the input slice's maps in place (copy Metadata).

- [ ] **Step 1: Write failing tests:**
  - `TestTruncateRunes`: `Truncate(strings.Repeat("中",10), 6)` → `"中中中中…[truncated 4 chars]…中中"`, 10, true; `Truncate("abc",0)` → `"abc",3,false`.
  - `TestRedactBuiltin`: `"key AKIAABCDEFGHIJKLMNOP"`→`"key [REDACTED:aws_access_key]"`; `"x sk-ant-api03-aaaaaaaaaaaaaaaaaaaaaaaa"`→`"x [REDACTED:anthropic_key]"`; `"password=hunter22"`→`"password=[REDACTED]"`; a 3-line PEM block → `[REDACTED:private_key]`; with `DisableBuiltin:["aws_access_key"]` the AKIA string is unchanged.
  - `TestRedactBeforeTruncate`: Pipeline with tool_output limit 30, Part text = 20×`a` + `AKIAABCDEFGHIJKLMNOP` + 20×`b` → output contains no `AKIA` and no partial key; contains `…[truncated`.
  - `TestProcessEnrichAndExclude`: names func returns `"secret-repo"` for `/w/s` and `"agent_monitor"` otherwise; config `Exclude.Repos:["secret-*"]`; records with cwd `/w/s` dropped, other kept with `Repo=="agent_monitor"`, `UserID=="me@x"`.
  - `repo_test.go` `TestRepoName` (skip if `git` missing): temp repo with `git remote add origin git@github.com:lupguo/agent_monitor.git` → `agent_monitor`; temp repo `myrepo` without remote → `myrepo`; worktree of `myrepo` at `<tmp>/wt1` → `myrepo`; non-git temp dir `plain` → `plain`; `/does/not/exist/zzz` → `zzz`.
- [ ] **Step 2:** `go test ./internal/repo/ ./internal/pipeline/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run → PASS.
- [ ] **Step 5:** Commit `feat(pipeline): repo enrichment, redaction, truncation`.

---

### Task 4: SQLite spool/ledger + sender

**Files:**
- Create: `internal/store/store.go`, `store_test.go`, `internal/sender/sender.go`, `sender_test.go`.

**Interfaces:**
- Produces:
```go
package store
type Item struct{ SpanID string; Payload []byte }
type Stats struct{ Queued, Exported int }
func Open(path string) (*Store, error)     // creates dir; WAL; busy_timeout 5000
func (s *Store) Enqueue(items []Item) (added int, err error)  // skip if span_id in exported or spool
func (s *Store) Next(n int) ([]Item, error)                   // oldest first
func (s *Store) Ack(spanIDs []string) error                   // delete from spool + insert exported, one tx
func (s *Store) Drop(spanIDs []string) error                  // delete from spool only
func (s *Store) Trim(max int) (dropped int, err error)        // drop oldest beyond max
func (s *Store) Stats() (Stats, error)
func (s *Store) Close() error

package sender
type Exporter interface{ Export(ctx context.Context, spans []*tracepb.Span) error }
type Sender struct {
  Store *store.Store; Exporter Exporter
  BatchSize, MaxSpool int; Interval time.Duration; Log *slog.Logger
}
func (s *Sender) DrainOnce(ctx context.Context) (sent int, err error) // one batch; permanent error → Drop+log
func (s *Sender) DrainAll(ctx context.Context) error                 // until empty or ctx done (import)
func (s *Sender) Run(ctx context.Context)                             // ticker(Interval)+Kick; backoff 1s→60s ×2 on retryable error; Trim(MaxSpool) each loop
func (s *Sender) Kick()
```
Schema: `spool(seq INTEGER PRIMARY KEY AUTOINCREMENT, span_id TEXT UNIQUE NOT NULL, payload BLOB NOT NULL, enqueued_at INTEGER NOT NULL)`, `exported(span_id TEXT PRIMARY KEY, exported_at INTEGER NOT NULL)`. Driver `modernc.org/sqlite` (`sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")`).

- [ ] **Step 1: Write failing tests:**
  - `TestStoreDedup`: Enqueue `[{a},{a},{b}]` → added 2; `Ack(["a"])`; Enqueue `[{a}]` → 0; Stats `{Queued:1, Exported:1}`.
  - `TestStoreTrim`: enqueue a,b,c; `Trim(2)` → 1 dropped; `Next(10)` → `[b c]`.
  - `TestStoreTwoHandles`: two `Open` on the same file; enqueue via one, `Next` via the other sees it.
  - `TestSenderRetryThenAck`: fake exporter failing twice with a plain error then succeeding; three `DrainOnce` calls → first two return error and Stats.Queued stays 3, third sends 3, Stats `{0,3}`.
  - `TestSenderPermanentDrops`: exporter returns a test error type implementing `Permanent() bool` (true) → items dropped, Exported 0. The sender detects permanence via `errors.As` to `interface{ Permanent() bool }`, so it never imports the langfuse package.
- [ ] **Step 2:** `go test ./internal/store/ ./internal/sender/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run → PASS.
- [ ] **Step 5:** Commit `feat(store): sqlite spool, exported ledger, sender`.

---

### Task 5: Langfuse OTLP span encoding + HTTP client

**Files:**
- Create: `internal/sink/langfuse/{ids.go,span.go,client.go}` + `span_test.go`, `client_test.go`.

**Interfaces:**
- Consumes: processed `event.Record`.
- Produces:
```go
package langfuse
func TraceID(agent, sessionID, traceKey string) []byte   // sha256("trace|"+agent+"|"+sessionID+"|"+traceKey)[:16]
func SpanID(agent, sessionID, key string) []byte         // sha256("span|"+agent+"|"+sessionID+"|"+key)[:8]
func BuildSpan(r event.Record, environment string) *tracepb.Span
func Encode(recs []event.Record, environment string) ([]store.Item, error)  // Item{SpanID: hex, Payload: proto.Marshal(span)}
type PermanentError struct{ Status int; Body string }
type Client struct{...}
func NewClient(host, publicKey, secretKey string, timeout time.Duration) *Client
func (c *Client) Export(ctx context.Context, spans []*tracepb.Span) error
```
(`store.Item` comes from Task 4.) Also add `func (*PermanentError) Permanent() bool { return true }` so the sender (Task 4) treats it as permanent.

Span attributes (string unless noted): `langfuse.observation.type` = `agent` for turn/agent kinds, `generation`, `tool`; `langfuse.observation.input`/`output` = single part → its Text, multiple → JSON array of `{"role","content"}`, omitted when empty; `langfuse.observation.model.name` (generation, when non-empty); `langfuse.observation.usage_details` = JSON object (generation); `langfuse.observation.level` (when non-empty); `langfuse.observation.status_message`; `langfuse.observation.metadata.<k>` per metadata entry; trace-level set from Global Constraints with `langfuse.trace.tags` as an **array** attribute = `["agent:"+agent, "repo:"+repo] + Obs.Tags`; `langfuse.trace.name` = `repo + ": " + TraceName` only when TraceName != "". Span `Name` = Obs.Name (turn root `turn`; generation = Model or `generation`), `Kind` INTERNAL, `ParentSpanId` = SpanID(ParentKey) or empty, Start/End unix nanos, Status ERROR when Level ERROR. `Export` wraps spans in one `ResourceSpans` (resource `service.name=agent-monitor`, scope `agent-monitor`) in an `ExportTraceServiceRequest`, POSTs with headers from Global Constraints; 2xx → nil; 429/5xx/network → plain error (retryable); other 4xx → `*PermanentError`. Host trailing `/` trimmed.

- [ ] **Step 1: Write failing tests:**
  - `TestIDsDeterministic`: same inputs → equal; lengths 16 / 8; different key → different SpanID.
  - `TestBuildGenerationSpan`: record from Task 2's `gen:msg_1` shape with Repo `agent_monitor`, UserID `me@x`, env `dev` → attributes: type `generation`, model `claude-opus-5-5`, usage_details JSON equal to `{"input":10,"output":20,"cache_read_input_tokens":100,"cache_creation_input_tokens":50,"total":180}`, `langfuse.session.id`=`s1`, `langfuse.user.id`=`me@x`, `langfuse.environment`=`dev`, tags array `[agent:claude-code repo:agent_monitor]`, `langfuse.trace.name`=`agent_monitor: 列出文件`, `langfuse.trace.metadata.repo`=`agent_monitor`, `langfuse.observation.metadata.thinking_tokens`=`8`; ParentSpanId == SpanID("claude-code","s1","turn:p1"); TraceId == TraceID("claude-code","s1","p1").
  - `TestBuildTurnRootSpan`: turn record → type `agent`, Name `turn`, empty ParentSpanId, tags include `model:claude-opus-5-5`.
  - `TestBuildSubagentSpanNoTraceName`: TraceName "" → no `langfuse.trace.name` attribute.
  - `client_test.go` with `httptest.Server`: `TestExportSendsOTLP` asserts path `/api/public/otel/v1/traces`, `Authorization` = `Basic `+base64(`pk:sk`), `Content-Type` `application/x-protobuf`, `x-langfuse-ingestion-version` `4`, body unmarshals to request with 2 spans; `TestExportErrors`: 500 → error not `*PermanentError`; 429 → not permanent; 400 → `*PermanentError{Status:400}`.
- [ ] **Step 2:** `go test ./internal/sink/...` → FAIL.
- [ ] **Step 3:** Implement (`go get go.opentelemetry.io/proto/otlp google.golang.org/protobuf`).
- [ ] **Step 4:** Run → PASS.
- [ ] **Step 5:** Commit `feat(sink): Langfuse OTLP span encoding and exporter`.

---

### Task 6: Collector (tailing, parser lifecycle) + scan/watch

**Files:**
- Create: `internal/collector/{tail.go,collector.go,scan.go,watcher.go}` + `tail_test.go`, `collector_test.go`, `watcher_test.go`.

**Interfaces:**
- Consumes: `adapter.Adapter`, `adapter.Parser`.
- Produces:
```go
package collector
type Tailer struct{...}
func NewTailer() *Tailer
func (t *Tailer) Read(path string) ([][]byte, error) // complete lines only; size < offset → restart at 0; missing file → nil,nil
func (t *Tailer) Forget(path string)

type Sink func([]event.Record)
type Options struct{ IdleFlush time.Duration; Now func() time.Time }
type Collector struct{...}   // NOT goroutine-safe; owned by one loop
func New(adapters []adapter.Adapter, sink Sink, opt Options) *Collector
func (c *Collector) Poke(path string) error            // ignored if no adapter Matches
func (c *Collector) FlushFile(path string)              // parser.Flush, drop parser, keep tail offset
func (c *Collector) FlushSession(agent, sessionID string)
func (c *Collector) Tick()                              // parser.Tick for all; FlushFile when idle ≥ IdleFlush
func (c *Collector) ImportFile(path string) error       // fresh tailer state for path, Poke, FlushFile

func Scan(roots []string, since time.Time, match func(string) bool) []string // matching files with mtime ≥ since, main transcripts before their sub-agents
type Watcher struct{...}
func NewWatcher(roots []string, rescan time.Duration, match func(string) bool) (*Watcher, error) // recursive fsnotify; adds new dirs on Create
func (w *Watcher) Add(root string) error
func (w *Watcher) Events() <-chan string      // matching paths on Write/Create and on rescan (mtime newer than last scan)
func (w *Watcher) Close() error
```

- [ ] **Step 1: Write failing tests:**
  - `TestTailPartialLine`: file `"{a}\n{b"` → Read returns `["{a}"]`; append `"}\n"` → `["{b}"]`; truncate file to `"{c}\n"` → `["{c}"]`.
  - `TestCollectorStreams` (copy Task 2 fixture tree to temp dir; real claudecode adapter): write lines 1–4 → `Poke` → sink got exactly `tool:toolu_1`; append rest → `Poke` → all three gens + `tool:toolu_2` + `turn:p1`.
  - `TestIdleFlush`: fake Now; write lines 1–3, Poke; advance Now past IdleFlush, `Tick` → sink receives incomplete `tool:toolu_1` and `turn:p1`.
  - `TestReplayNoDuplicates`: collector A over the fixture with sink `langfuse.Encode`→`store.Enqueue`→`Ack` all; new collector B (fresh tailer) replays same file into same store → total `added == 0`.
  - `TestFlushSession`: main + sub-agent files poked; `FlushSession("claude-code","s1")` → sink includes `agent:aa1`.
  - `TestScanOrderAndSince`: Scan returns `s1.jsonl` before `s1/subagents/agent-aa1.jsonl`; a file with mtime set 48h ago is excluded when since = now−24h.
  - `TestWatcherNewNestedFile`: create a new subdir + `x.jsonl` under a watched root after start; `Events()` yields its path within 2s.
- [ ] **Step 2:** `go test ./internal/collector/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run → PASS (also `go test -race ./internal/collector/`).
- [ ] **Step 5:** Commit `feat(collector): tailing, parser lifecycle, scan and watch`.

---

### Task 7: IPC, daemon, hook, status, launchd

**Files:**
- Create: `internal/ipc/ipc.go`, `ipc_test.go`, `cmd/agent-monitor/{main.go,daemon.go,launchd.go,hook.go,status.go,hook_test.go}`, `deploy/launchd/com.lupguo.agent-monitor.plist.tmpl`

**Interfaces:**
- Consumes: everything above.
- Produces:
```go
package ipc
func Send(socket string, sig adapter.Signal, timeout time.Duration) error   // one JSON line, waits for "ok\n"
func Ping(socket string, timeout time.Duration) bool                       // Send Event "ping"
func Serve(ctx context.Context, socket string, handle func(adapter.Signal)) error // removes stale socket (Ping fails) else returns ErrRunning
var ErrRunning error

// cmd/agent-monitor
func runHook(stdin io.Reader, cfg *config.Config, agent string, spawn func() error) // never returns error
```
- CLI: `agent-monitor daemon [--config P]` (foreground), `daemon install|uninstall|stop`, `hook --agent claude-code [--config P]`, `import …` (Task 8), `status`, `version`. `--config` defaults to `config.DefaultPath()`.
- Daemon loop (single goroutine owns the Collector): startup `Scan(roots, now−StartupLookback)` → `Poke` each; then `select` on watcher events → `Poke`; IPC signals (via channel) → `Poke(TranscriptPath)`, if `AgentTranscriptPath` → `Poke`+`FlushFile`, `SessionEnd` → `FlushSession`, `SessionStart` → `watcher.Add(<dir of transcript's projects root>)` if not covered, `drain` → `sender.Kick`; 500 ms ticker → `Tick`. Sink = `pipeline.Process` → `langfuse.Encode` → `store.Enqueue` → `sender.Kick`. Sender runs in its own goroutine. Logs via slog to `cfg.LogPath()`. Missing Langfuse keys → log error and exit 1. SIGTERM/SIGINT → `FlushFile` nothing (open state is rebuilt on next start), drain with 5 s timeout, exit.
- Hook: read stdin (≤1 MiB, 100 ms deadline), `ParseHook`, `ipc.Send(..., 150ms)`; on failure and Event `SessionStart` → `spawn()` (default: `os.Executable()` + `daemon --config P`, `Setsid`, stdio `/dev/null`, `Start` without `Wait`). Ignore all errors; print nothing.
- `daemon install`: render plist (Label `com.lupguo.agent-monitor`, ProgramArguments `[<abs binary>, daemon, --config, <abs config>]`, RunAtLoad true, KeepAlive true, StandardOutPath/StandardErrorPath `<StateDir>/launchd.log`) to `~/Library/LaunchAgents/com.lupguo.agent-monitor.plist`, then `launchctl bootstrap gui/<uid> <plist>`; `uninstall`: `launchctl bootout gui/<uid>/com.lupguo.agent-monitor` + remove file; `stop`: bootout only.
- `status`: prints `daemon: running|stopped`, `queued: N`, `exported: N`, `config: <path>`, `state: <dir>`.

- [ ] **Step 1: Write failing tests:**
  - `TestServeSendRoundTrip`: Serve on temp socket (use `os.MkdirTemp("", "am")` — unix socket paths must stay < 104 bytes on macOS); `Send` a Signal → handler receives equal Signal; `Ping` true; second `Serve` on same socket → `ErrRunning`; after cancel, a stale socket file is replaced by a new `Serve`.
  - `TestHookNoDaemon`: `runHook` with SessionStart JSON, socket path pointing to nothing, spawn stub counting calls → returns in < 300 ms, spawn called once; with Event `PostToolUse` spawn not called.
  - `TestHookDelivers`: with a Serve running, `runHook` delivers Signal with SessionID `s1`, TranscriptPath from stdin.
- [ ] **Step 2:** `go test ./internal/ipc/ ./cmd/...` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run → PASS; `make build` succeeds; `bin/agent-monitor version` prints a version string; `echo '{}' | bin/agent-monitor hook --agent claude-code; echo $?` prints `0` and nothing else.
- [ ] **Step 5:** Commit `feat(daemon): ipc, daemon loop, hook and launchd commands`.

---

### Task 8: Offline import

**Files:**
- Create: `cmd/agent-monitor/importcmd.go`, `cmd/agent-monitor/importcmd_test.go`

**Interfaces:**
- Consumes: `collector.Scan`, `Collector.ImportFile`, pipeline, `langfuse.Encode`, `store`, `sender.DrainAll`, `ipc.Ping`/`Send`.
- Produces: `agent-monitor import [--config P] [--config-dir D]... [--since YYYY-MM-DD] [--repo NAME] [--session ID] [--dry-run] [--force]`.
  - `--config-dir` repeatable; default = config's ClaudeCode.ConfigDirs. `--since` filters by file mtime (default: all). `--repo`/`--session` filter records after pipeline (repo name equality / SessionID equality).
  - `--dry-run`: print per-session `session repo turns generations tools` counts and totals; enqueue nothing.
  - `--force`: before enqueue, delete the batch's span IDs from `exported` (add `store.Forget(spanIDs []string) error` with a test `TestStoreForget`); print a warning that Langfuse may show duplicates.
  - After enqueue: if `ipc.Ping` succeeds → `ipc.Send(Event "drain")` and print "queued N spans; daemon will upload"; else run `sender.DrainAll` with a progress line every 500 spans, then print totals.
- [ ] **Step 1: Write failing tests** (`importcmd_test.go`, fixture tree from Task 2 copied to a temp config dir, temp state dir, httptest Langfuse that counts spans):
  - `TestImportUploadsOnce`: run import → server received 8 spans (3 gen + 2 tools + turn + sub-agent gen + agent root); run again → 0 more spans.
  - `TestImportDryRun`: output contains `s1` and `generations 4`; server got 0 spans; store Queued 0.
  - `TestImportSessionFilter`: `--session nope` → 0 spans.
- [ ] **Step 2:** `go test ./cmd/... -run Import` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run → PASS.
- [ ] **Step 5:** Commit `feat(import): offline import of historical sessions`.

---

### Task 9: Claude Code plugin + local Langfuse + e2e + README

**Files:**
- Create: `plugins/claude-code/.claude-plugin/plugin.json`, `plugins/claude-code/hooks/hooks.json`, `.claude-plugin/marketplace.json`, `deploy/langfuse-dev/{docker-compose.yml,docker-compose.override.yml,README.md}`, `test/e2e/e2e_test.go`, `README.md`

**Interfaces:**
- `plugin.json`: `{"name":"agent-monitor","version":"0.1.0","description":"Stream Claude Code execution to Langfuse"}`.
- `hooks.json`: for each of `SessionStart`, `UserPromptSubmit`, `PostToolUse`, `Stop`, `SubagentStop`, `SessionEnd`: `[{"hooks":[{"type":"command","command":"\"${CLAUDE_PLUGIN_ROOT}/bin/agent-monitor\" hook --agent claude-code","timeout":5}]}]` (`PostToolUse` with `"matcher":"*"`).
- `marketplace.json`: `{"name":"agent-monitor","owner":{"name":"lupguo"},"plugins":[{"name":"agent-monitor","source":"./plugins/claude-code","description":"…"}]}`.
- Verify both JSON formats against current Claude Code plugin docs before committing (ask the `claude-code-guide` agent); adjust field names if they changed.
- `deploy/langfuse-dev/docker-compose.yml`: copy the official file from `https://raw.githubusercontent.com/langfuse/langfuse/main/docker-compose.yml` unchanged except pinning `langfuse/langfuse` and `langfuse/langfuse-worker` to the current v4 major tag. `docker-compose.override.yml` adds to the web service: `LANGFUSE_INIT_ORG_ID=agent-monitor`, `LANGFUSE_INIT_ORG_NAME=agent-monitor`, `LANGFUSE_INIT_PROJECT_ID=coding-agents`, `LANGFUSE_INIT_PROJECT_NAME=coding-agents`, `LANGFUSE_INIT_PROJECT_PUBLIC_KEY=pk-lf-agentmonitor-dev`, `LANGFUSE_INIT_PROJECT_SECRET_KEY=sk-lf-agentmonitor-dev`, `LANGFUSE_INIT_USER_EMAIL=dev@agent-monitor.local`, `LANGFUSE_INIT_USER_NAME=dev`, `LANGFUSE_INIT_USER_PASSWORD=agentmonitor`.
- e2e (`//go:build e2e`): env `AM_E2E_HOST` default `http://localhost:3000`, keys default to the dev keys above. Copies the Task 2 fixture tree, rewrites `sessionId` `s1` → `e2e-<unixnano>` (file names too), runs the import code path in-process against a temp state dir, then polls the Langfuse public read API for traces with that `sessionId` (use the endpoint documented in the running instance's API reference) for up to 120 s; asserts exactly 1 trace whose observations include names `turn`, `tool:Bash`, `mcp:plugin_context7_context7/query-docs`, `agent:general-purpose`, and a generation with model `claude-opus-5-5`.

- [ ] **Step 1:** Write plugin/marketplace JSON; validate with `claude plugin validate plugins/claude-code` if available (else `jq . <file>`).
- [ ] **Step 2:** Write compose + override + `deploy/langfuse-dev/README.md` (steps: `colima start --cpu 4 --memory 8 --disk 60`, `docker compose up -d`, open `http://localhost:3000`, login `dev@agent-monitor.local`/`agentmonitor`; remote server upgrade notes: v4 needs ClickHouse ≥ 25.12, back up Postgres/ClickHouse first).
- [ ] **Step 3:** Bring up local Langfuse; wait until `curl -s localhost:3000/api/public/health` returns OK.
- [ ] **Step 4:** Write `test/e2e/e2e_test.go`; run `make e2e` → PASS.
- [ ] **Step 5:** Write `README.md`: what it is, `make build plugin`, copy `configs/agent-monitor.example.yaml` to `~/.agent-monitor/config.yaml`, `agent-monitor daemon install`, install plugin (`/plugin marketplace add <repo path>`, `/plugin install agent-monitor@agent-monitor`, in each config dir in use, e.g. both `~/.claude` and `~/.claude-work`), `agent-monitor import --dry-run`, `agent-monitor status`, how to point at the remote server (`host`, `environment: prod`), Langfuse view tips (filter by tag `repo:<name>`, Sessions view).
- [ ] **Step 6: Manual acceptance:** with daemon installed and plugin enabled, run a short real Claude Code session in this repo that uses Bash and a Skill; within ~2 s of each tool finishing the observation appears in Langfuse; the turn root appears at turn end; `agent-monitor status` shows `queued: 0`. Record the result in the commit message.
- [ ] **Step 7:** Commit `feat: Claude Code plugin, local Langfuse, e2e and docs`.
