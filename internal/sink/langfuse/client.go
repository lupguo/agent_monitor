package langfuse

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// PermanentError is a non-retryable rejection (4xx other than 401, 403, 429).
type PermanentError struct {
	Status int
	Body   string
}

func (e *PermanentError) Error() string {
	return fmt.Sprintf("langfuse rejected request: status %d: %s", e.Status, e.Body)
}

// Permanent marks the error as non-retryable for the sender.
func (*PermanentError) Permanent() bool { return true }

// AuthError is a 401/403: the keys are wrong or revoked. It is retryable,
// so the spool survives until the keys are fixed, but it is worth an error
// log rather than a warning.
type AuthError struct {
	Status int
	Body   string
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("langfuse rejected credentials: status %d: %s", e.Status, e.Body)
}

// AuthFailure marks the error for an error-level log in the sender.
func (*AuthError) AuthFailure() bool { return true }

// Client exports spans to Langfuse over OTLP/HTTP protobuf.
type Client struct {
	url, auth string
	http      *http.Client
}

// NewClient creates a client for the given Langfuse host.
func NewClient(host, publicKey, secretKey string, timeout time.Duration) *Client {
	return &Client{
		url:  strings.TrimRight(host, "/") + "/api/public/otel/v1/traces",
		auth: "Basic " + base64.StdEncoding.EncodeToString([]byte(publicKey+":"+secretKey)),
		http: &http.Client{
			Timeout: timeout,
			// Following a redirect turns the POST into a GET that may well
			// answer 200 and silently lose the batch.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Export sends spans in a single ExportTraceServiceRequest.
func (c *Client) Export(ctx context.Context, spans []*tracepb.Span) error {
	req := &collectorpb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strAttr("service.name", "agent-monitor")}},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Scope: &commonpb.InstrumentationScope{Name: "agent-monitor"},
			Spans: spans,
		}},
	}}}
	body, err := proto.Marshal(req)
	if err != nil {
		return err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	hr.Header.Set("Authorization", c.auth)
	hr.Header.Set("Content-Type", "application/x-protobuf")
	hr.Header.Set("x-langfuse-ingestion-version", "4")
	resp, err := c.http.Do(hr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode/100 == 2:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fmt.Errorf("langfuse status %d: %s", resp.StatusCode, b)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &AuthError{Status: resp.StatusCode, Body: string(b)}
	case resp.StatusCode/100 == 3:
		return fmt.Errorf("langfuse redirected (status %d to %q); check langfuse.host", resp.StatusCode, resp.Header.Get("Location"))
	case resp.StatusCode/100 == 4:
		return &PermanentError{Status: resp.StatusCode, Body: string(b)}
	}
	return fmt.Errorf("langfuse unexpected status %d: %s", resp.StatusCode, b)
}
