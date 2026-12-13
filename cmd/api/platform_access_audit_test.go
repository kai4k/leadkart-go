package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

type strictWriterFake struct {
	rows []audit.Entry
	err  error
}

func (f *strictWriterFake) WriteStrict(_ context.Context, e audit.Entry) error {
	if f.err != nil {
		return f.err
	}
	f.rows = append(f.rows, e)
	return nil
}

func failureCount(t *testing.T, r *metric.ManualReader) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	var n int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "leadkart.platform.access_audit_write_failed" {
				for _, dp := range sum.DataPoints {
					n += dp.Value
				}
			}
		}
	}
	return n
}

// ADR 0076 P4: one durable audit row per request an operator runs in a foreign company: a read is
// platform.scope.read, any other method platform.scope.write; the row names the operator, the
// company, the route pattern, the path ids, the answer and the reason. A failed write is logged at
// ERROR and counted, and never reaches the request.
func TestScopeAccessRecorder_WritesOneRowPerRequestAndCountsFailures(t *testing.T) {
	t.Parallel()
	op, tn := uuid.NewString(), uuid.NewString()
	access := func(method string, status int) authn.ScopeAccess {
		return authn.ScopeAccess{
			OperatorPersonID: op, TenantID: tn, Method: method, Route: method + " /api/v1/users/{userId}",
			PathIDs: map[string]string{"userId": "u-1"}, Status: status, Reason: "support ticket 4412", Duration: 7 * time.Millisecond,
		}
	}
	w := &strictWriterFake{}
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) // arch-test:context-background — cleanup runs after the test context is canceled
	logs := &bytes.Buffer{}
	rec := newScopeAccessRecorder(w, slog.New(slog.NewTextHandler(logs, nil)), mp.Meter("test"))

	rec(t.Context(), access(http.MethodGet, 200))
	rec(t.Context(), access(http.MethodPut, 404))
	if len(w.rows) != 2 {
		t.Fatalf("wrote %d rows, want 2", len(w.rows))
	}
	read, write := w.rows[0], w.rows[1]
	if read.Action != audit.ActionPlatformScopeRead || write.Action != audit.ActionPlatformScopeWrite {
		t.Errorf("actions = %q, %q", read.Action, write.Action)
	}
	if read.UserID.String() != op || read.TenantID.String() != tn || read.ActOperatorID.String() != op || !read.Succeeded || write.Succeeded {
		t.Errorf("read row = %+v, write row succeeded = %v (a 404 did not succeed)", read, write.Succeeded)
	}
	var p map[string]any // arch-test:bare-any-generic — decoding a free-form payload in a test
	if err := json.Unmarshal(read.Payload, &p); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if p["route"] != "GET /api/v1/users/{userId}" || p["reason"] != "support ticket 4412" || p["method"] != "GET" || p["status"] != float64(200) {
		t.Errorf("payload = %s", read.Payload)
	}
	if failureCount(t, reader) != 0 {
		t.Error("counter raised without a failure")
	}

	boom := errors.New("audit table unavailable")
	failing := newScopeAccessRecorder(&strictWriterFake{err: boom}, slog.New(slog.NewTextHandler(logs, nil)), mp.Meter("test"))
	failing(t.Context(), access(http.MethodGet, 200)) // must not panic or return anything the request could see
	if got := failureCount(t, reader); got != 1 {
		t.Errorf("failure counter = %d, want 1", got)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "audit table unavailable") {
		t.Errorf("no ERROR log for the failed write: %q", logs.String())
	}
}

// Review AUD N-4: a read row carries the door the operator came through, like a write row: the path
// door's reads say tenant-via-path, the header door's tenant-via-header.
func TestScopeAccessRecorder_ARowCarriesItsDoor(t *testing.T) {
	t.Parallel()
	op, tn := uuid.NewString(), uuid.NewString()
	w := &strictWriterFake{}
	mp := metric.NewMeterProvider()
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) // arch-test:context-background — cleanup runs after the test context is canceled
	rec := newScopeAccessRecorder(w, slog.New(slog.DiscardHandler), mp.Meter("test"))
	for _, door := range []string{authn.ScopeActReasonPath, authn.ScopeActReason} {
		rec(t.Context(), authn.ScopeAccess{OperatorPersonID: op, TenantID: tn, Method: http.MethodGet,
			Route: "GET /api/v1/tenants/{tenantId}", Status: http.StatusOK, Reason: "support ticket 4413", Door: door})
	}
	if len(w.rows) != 2 || w.rows[0].ActReason != authn.ScopeActReasonPath || w.rows[1].ActReason != authn.ScopeActReason {
		t.Fatalf("rows = %+v, want the path door's read as %s and the header door's as %s", w.rows, authn.ScopeActReasonPath, authn.ScopeActReason)
	}
}
