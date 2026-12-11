package langfuse

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/lupguo/agent_monitor/internal/event"
	"github.com/lupguo/agent_monitor/internal/store"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// requestTraceKeys are the request-span metadata keys Langfuse should show on
// the trace itself.
var requestTraceKeys = []string{"shape_hash", "request_model", "system_chars", "tools_count", "tools_names"}

func strAttr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func partsJSON(parts []event.Part) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0].Text
	}
	type msg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	msgs := make([]msg, len(parts))
	for i, p := range parts {
		msgs[i] = msg{p.Role, p.Text}
	}
	b, _ := json.Marshal(msgs)
	return string(b)
}

// BuildSpan converts a record into an OTLP span carrying Langfuse attributes.
func BuildSpan(r event.Record, environment string) *tracepb.Span {
	o := r.Obs
	obsType := "agent"
	switch o.Kind {
	case event.KindGeneration:
		obsType = "generation"
	case event.KindTool:
		obsType = "tool"
	case event.KindRequest, event.KindSkill:
		obsType = "span"
	}

	tags := []string{"agent:" + r.Session.Agent, "repo:" + r.Repo}
	if r.Session.Client != "" {
		tags = append(tags, "client:"+r.Session.Client)
	}
	tagVals := []*commonpb.AnyValue{}
	for _, t := range append(tags, o.Tags...) {
		tagVals = append(tagVals, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: t}})
	}

	a := []*commonpb.KeyValue{
		strAttr("langfuse.observation.type", obsType),
		strAttr("langfuse.session.id", r.Session.SessionID),
		strAttr("langfuse.user.id", r.UserID),
		strAttr("langfuse.environment", environment),
		{Key: "langfuse.trace.tags", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{
			ArrayValue: &commonpb.ArrayValue{Values: tagVals}}}},
		strAttr("langfuse.trace.metadata.repo", r.Repo),
		strAttr("langfuse.trace.metadata.cwd", r.Session.Cwd),
		strAttr("langfuse.trace.metadata.git_branch", r.Session.GitBranch),
	}
	if r.Session.Client != "" {
		a = append(a, strAttr("langfuse.trace.metadata.client", r.Session.Client))
	}
	if r.TraceName != "" {
		a = append(a, strAttr("langfuse.trace.name", r.Repo+": "+r.TraceName))
	}
	if s := partsJSON(o.Input); s != "" {
		a = append(a, strAttr("langfuse.observation.input", s))
	}
	if s := partsJSON(o.Output); s != "" {
		a = append(a, strAttr("langfuse.observation.output", s))
	}
	if o.Kind == event.KindGeneration {
		if o.Model != "" {
			a = append(a, strAttr("langfuse.observation.model.name", o.Model))
		}
		if o.Usage != nil {
			b, _ := json.Marshal(o.Usage)
			a = append(a, strAttr("langfuse.observation.usage_details", string(b)))
		}
	}
	if o.Level != "" {
		a = append(a, strAttr("langfuse.observation.level", o.Level))
	}
	if o.StatusMessage != "" {
		a = append(a, strAttr("langfuse.observation.status_message", o.StatusMessage))
	}
	keys := make([]string, 0, len(o.Metadata))
	for k := range o.Metadata {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a = append(a, strAttr("langfuse.observation.metadata."+k, o.Metadata[k]))
	}
	// The request span also publishes its summary as trace metadata, where
	// Langfuse shows it on the trace itself.
	if o.Kind == event.KindRequest {
		for _, k := range requestTraceKeys {
			if v := o.Metadata[k]; v != "" {
				a = append(a, strAttr("langfuse.trace.metadata."+k, v))
			}
		}
	}

	s := &tracepb.Span{
		TraceId:           TraceID(r.Session.Agent, r.Session.SessionID, r.TraceKey),
		SpanId:            SpanID(r.Session.Agent, r.Session.SessionID, o.Key),
		Name:              o.Name,
		Kind:              tracepb.Span_SPAN_KIND_INTERNAL,
		StartTimeUnixNano: uint64(o.Start.UnixNano()),
		EndTimeUnixNano:   uint64(o.End.UnixNano()),
		Attributes:        a,
	}
	if o.ParentKey != "" {
		s.ParentSpanId = SpanID(r.Session.Agent, r.Session.SessionID, o.ParentKey)
	}
	if o.Level == "ERROR" {
		s.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: o.StatusMessage}
	}
	return s
}

// Encode builds and marshals one span per record.
func Encode(recs []event.Record, environment string) ([]store.Item, error) {
	items := make([]store.Item, 0, len(recs))
	for _, r := range recs {
		s := BuildSpan(r, environment)
		b, err := proto.Marshal(s)
		if err != nil {
			return nil, fmt.Errorf("marshal span %s: %w", r.Obs.Key, err)
		}
		items = append(items, store.Item{SpanID: hex.EncodeToString(s.SpanId), Payload: b})
	}
	return items, nil
}
