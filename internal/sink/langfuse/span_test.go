package langfuse

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/event"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func attrs(s *tracepb.Span) map[string]*commonpb.AnyValue {
	m := map[string]*commonpb.AnyValue{}
	for _, kv := range s.Attributes {
		m[kv.Key] = kv.Value
	}
	return m
}

func str(t *testing.T, s *tracepb.Span, k string) string {
	t.Helper()
	v, ok := attrs(s)[k]
	if !ok {
		t.Fatalf("missing attribute %s", k)
	}
	return v.GetStringValue()
}

func genRecord() event.Record {
	return event.Record{
		Session:   event.Session{Agent: "claude-code", SessionID: "s1", Cwd: "/w/agent_monitor", GitBranch: "main"},
		TraceKey:  "p1",
		TraceName: "列出文件",
		Repo:      "agent_monitor",
		UserID:    "me@x",
		Obs: event.Observation{
			Kind: event.KindGeneration, Key: "gen:msg_1", ParentKey: "turn:p1",
			Name: "claude-opus-5-5", Model: "claude-opus-5-5",
			Start: time.Unix(100, 5), End: time.Unix(101, 7),
			Input:  []event.Part{{Role: "user", Text: "hi"}},
			Output: []event.Part{{Role: "assistant", Text: "a"}, {Role: "assistant", Text: "b"}},
			Usage: map[string]int64{"input": 10, "output": 20, "cache_read_input_tokens": 100,
				"cache_creation_input_tokens": 50, "total": 180},
			Metadata: map[string]string{"thinking_tokens": "8"},
		},
	}
}

func TestIDsDeterministic(t *testing.T) {
	if !bytes.Equal(TraceID("a", "s", "k"), TraceID("a", "s", "k")) || len(TraceID("a", "s", "k")) != 16 {
		t.Fatal("trace id")
	}
	if len(SpanID("a", "s", "k")) != 8 || !bytes.Equal(SpanID("a", "s", "k"), SpanID("a", "s", "k")) {
		t.Fatal("span id")
	}
	if bytes.Equal(SpanID("a", "s", "k"), SpanID("a", "s", "k2")) {
		t.Fatal("different key must differ")
	}
}

func TestBuildGenerationSpan(t *testing.T) {
	s := BuildSpan(genRecord(), "dev")
	want := map[string]string{
		"langfuse.observation.type":                     "generation",
		"langfuse.observation.model.name":               "claude-opus-5-5",
		"langfuse.observation.usage_details":            `{"cache_creation_input_tokens":50,"cache_read_input_tokens":100,"input":10,"output":20,"total":180}`,
		"langfuse.session.id":                           "s1",
		"langfuse.user.id":                              "me@x",
		"langfuse.environment":                          "dev",
		"langfuse.trace.name":                           "agent_monitor: 列出文件",
		"langfuse.trace.metadata.repo":                  "agent_monitor",
		"langfuse.trace.metadata.cwd":                   "/w/agent_monitor",
		"langfuse.trace.metadata.git_branch":            "main",
		"langfuse.observation.metadata.thinking_tokens": "8",
		"langfuse.observation.input":                    "hi",
		"langfuse.observation.output":                   `[{"role":"assistant","content":"a"},{"role":"assistant","content":"b"}]`,
	}
	for k, v := range want {
		if got := str(t, s, k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	tags := attrs(s)["langfuse.trace.tags"].GetArrayValue().GetValues()
	if len(tags) != 2 || tags[0].GetStringValue() != "agent:claude-code" || tags[1].GetStringValue() != "repo:agent_monitor" {
		t.Errorf("tags = %v", tags)
	}
	if !bytes.Equal(s.ParentSpanId, SpanID("claude-code", "s1", "turn:p1")) {
		t.Error("parent")
	}
	if !bytes.Equal(s.TraceId, TraceID("claude-code", "s1", "p1")) {
		t.Error("trace id")
	}
	if !bytes.Equal(s.SpanId, SpanID("claude-code", "s1", "gen:msg_1")) || s.Name != "claude-opus-5-5" ||
		s.Kind != tracepb.Span_SPAN_KIND_INTERNAL || s.StartTimeUnixNano != uint64(time.Unix(100, 5).UnixNano()) {
		t.Error("span fields")
	}
}

func TestBuildTurnRootSpan(t *testing.T) {
	r := genRecord()
	r.Obs = event.Observation{Kind: event.KindTurn, Key: "turn:p1", Name: "turn",
		Tags: []string{"model:claude-opus-5-5"}, Level: "ERROR", StatusMessage: "boom"}
	s := BuildSpan(r, "dev")
	if str(t, s, "langfuse.observation.type") != "agent" || s.Name != "turn" || len(s.ParentSpanId) != 0 {
		t.Error("turn root")
	}
	tags := attrs(s)["langfuse.trace.tags"].GetArrayValue().GetValues()
	if len(tags) != 3 || tags[2].GetStringValue() != "model:claude-opus-5-5" {
		t.Errorf("tags = %v", tags)
	}
	if s.Status.GetCode() != tracepb.Status_STATUS_CODE_ERROR || str(t, s, "langfuse.observation.level") != "ERROR" ||
		str(t, s, "langfuse.observation.status_message") != "boom" {
		t.Error("error status")
	}
	if _, ok := attrs(s)["langfuse.observation.input"]; ok {
		t.Error("empty input should be omitted")
	}
}

func TestBuildSpanClientTagAndMetadata(t *testing.T) {
	r := genRecord()
	r.Session.Client = "claude-work"
	s := BuildSpan(r, "dev")
	var got []string
	for _, v := range attrs(s)["langfuse.trace.tags"].GetArrayValue().GetValues() {
		got = append(got, v.GetStringValue())
	}
	want := []string{"agent:claude-code", "repo:agent_monitor", "client:claude-work"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
	if str(t, s, "langfuse.trace.metadata.client") != "claude-work" {
		t.Error("client metadata")
	}
	// the client must not change ids: traces stay where they were
	if !bytes.Equal(s.TraceId, TraceID("claude-code", "s1", "p1")) {
		t.Error("trace id changed")
	}
}

func TestBuildSpanNoClientNoClientMetadata(t *testing.T) {
	if _, ok := attrs(BuildSpan(genRecord(), "dev"))["langfuse.trace.metadata.client"]; ok {
		t.Error("client metadata must be absent when client is empty")
	}
}

func TestBuildSubagentSpanNoTraceName(t *testing.T) {
	r := genRecord()
	r.TraceName = ""
	if _, ok := attrs(BuildSpan(r, "dev"))["langfuse.trace.name"]; ok {
		t.Error("trace name must be absent")
	}
}

func TestEncode(t *testing.T) {
	items, err := Encode([]event.Record{genRecord()}, "dev")
	if err != nil || len(items) != 1 {
		t.Fatal(err)
	}
	var s tracepb.Span
	if err := proto.Unmarshal(items[0].Payload, &s); err != nil {
		t.Fatal(err)
	}
	if items[0].SpanID != "" && len(items[0].SpanID) != 16 {
		t.Error("hex span id")
	}
}

func TestBuildRequestSpan(t *testing.T) {
	r := genRecord()
	r.Obs = event.Observation{
		Kind: event.KindRequest, Key: "req:sh1", ParentKey: "turn:p1", Name: "request: m1",
		Input:  []event.Part{{Role: "system", Category: event.CategorySystem, Text: "SYS"}},
		Output: []event.Part{{Role: "tool", Category: event.CategoryTools, Text: `{"name":"Bash"}`}},
		Metadata: map[string]string{
			"tools_count": "1", "tools_names": "Bash", "system_chars": "3",
			"shape_hash": "sh1", "request_model": "m1",
		},
	}
	s := BuildSpan(r, "dev")
	if str(t, s, "langfuse.observation.type") != "span" {
		t.Errorf("type = %q", str(t, s, "langfuse.observation.type"))
	}
	if str(t, s, "langfuse.observation.input") != "SYS" {
		t.Errorf("input = %q", str(t, s, "langfuse.observation.input"))
	}
	for k, want := range map[string]string{
		"langfuse.trace.metadata.tools_count":       "1",
		"langfuse.trace.metadata.tools_names":       "Bash",
		"langfuse.trace.metadata.system_chars":      "3",
		"langfuse.trace.metadata.shape_hash":        "sh1",
		"langfuse.trace.metadata.request_model":     "m1",
		"langfuse.observation.metadata.tools_count": "1",
	} {
		if got := str(t, s, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !bytes.Equal(s.ParentSpanId, SpanID("claude-code", "s1", "turn:p1")) {
		t.Error("parent")
	}
}

func TestBuildSkillSpan(t *testing.T) {
	r := genRecord()
	r.Obs = event.Observation{
		Kind: event.KindSkill, Key: "skill:u9", ParentKey: "turn:p1", Name: "skill: brainstorming",
		Input:    []event.Part{{Role: "system", Category: event.CategorySystem, Text: "body"}},
		Metadata: map[string]string{"skill": "brainstorming"},
	}
	s := BuildSpan(r, "dev")
	if str(t, s, "langfuse.observation.type") != "span" || s.Name != "skill: brainstorming" {
		t.Errorf("skill span = %q/%q", str(t, s, "langfuse.observation.type"), s.Name)
	}
	if str(t, s, "langfuse.observation.metadata.skill") != "brainstorming" {
		t.Error("skill metadata")
	}
}
