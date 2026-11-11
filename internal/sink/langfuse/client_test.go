package langfuse

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	collectorpb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestExportSendsOTLP(t *testing.T) {
	var got collectorpb.ExportTraceServiceRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/public/otel/v1/traces" || r.Method != "POST" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("pk:sk")) ||
			r.Header.Get("Content-Type") != "application/x-protobuf" ||
			r.Header.Get("x-langfuse-ingestion-version") != "4" {
			t.Errorf("headers %v", r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		if err := proto.Unmarshal(b, &got); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/", "pk", "sk", time.Second)
	if err := c.Export(context.Background(), []*tracepb.Span{{Name: "a"}, {Name: "b"}}); err != nil {
		t.Fatal(err)
	}
	if len(got.ResourceSpans) != 1 || len(got.ResourceSpans[0].ScopeSpans[0].Spans) != 2 {
		t.Fatalf("body %v", &got)
	}
}

func TestExportErrors(t *testing.T) {
	for _, tc := range []struct {
		status    int
		permanent bool
	}{{500, false}, {429, false}, {400, true}, {401, false}, {403, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte("nope"))
		}))
		err := NewClient(srv.URL, "pk", "sk", time.Second).Export(context.Background(), []*tracepb.Span{{}})
		srv.Close()
		var pe *PermanentError
		if err == nil || errors.As(err, &pe) != tc.permanent {
			t.Errorf("status %d: err=%v", tc.status, err)
		}
		if tc.permanent && pe.Status != tc.status {
			t.Errorf("status = %d", pe.Status)
		}
		// Bad keys are fixable: keep the spool, but flag them for an error log.
		var ae *AuthError
		if isAuth := tc.status == 401 || tc.status == 403; errors.As(err, &ae) != isAuth {
			t.Errorf("status %d: AuthError = %v, want %v", tc.status, !isAuth, isAuth)
		}
	}
}

// TestExportRedirectNotFollowed: a redirect (e.g. http→https or a login
// page) would turn the POST into a GET answered 200, losing the batch.
func TestExportRedirectNotFollowed(t *testing.T) {
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			gets.Add(1)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	err := NewClient(srv.URL, "pk", "sk", time.Second).Export(context.Background(), []*tracepb.Span{{}})
	var pe *PermanentError
	if err == nil || errors.As(err, &pe) {
		t.Fatalf("302: err = %v, want retryable error", err)
	}
	if gets.Load() != 0 {
		t.Fatal("redirect was followed")
	}
}
