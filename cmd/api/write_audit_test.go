package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

func writeFailureCount(t *testing.T, r *metric.ManualReader) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	var n int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "leadkart.api.write_audit_write_failed" {
				for _, dp := range sum.DataPoints {
					n += dp.Value
				}
			}
		}
	}
	return n
}

// writePayloadOf decodes a write row's payload.
func writePayloadOf(t *testing.T, e audit.Entry) map[string]any { // arch-test:bare-any-generic — a free-form payload in a test
	t.Helper()
	var p map[string]any // arch-test:bare-any-generic — a free-form payload in a test
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatalf("payload %s: %v", e.Payload, err)
	}
	return p
}

func newTestWriteRecorder(t *testing.T, w strictAuditWriter) (authn.WriteRecorder, *metric.ManualReader, *bytes.Buffer) {
	t.Helper()
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) // arch-test:context-background — cleanup runs after the test context is canceled
	logs := &bytes.Buffer{}
	return newWriteRecorder(w, slog.New(slog.NewTextHandler(logs, nil)), mp.Meter("test")), reader, logs
}

// ADR 0087: every write is one api.write row: the actor (person, membership), the company, the act
// chain, and a payload of the method, route pattern, path ids, status, code, X-Command-Id and the
// super-user and platform flags; succeeded is 2xx, the failure reason the problem's code.
func TestWriteRecorder_WritesOneRowPerWrite(t *testing.T) {
	t.Parallel()
	person, tn, member, corr, cmdID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	ctx := httpmw.WithCorrelationID(t.Context(), corr)
	w := &strictWriterFake{}
	rec, reader, _ := newTestWriteRecorder(t, w)

	rec(ctx, authn.WriteRecord{
		Method: http.MethodPatch, Route: "PATCH /api/v1/leads/{leadId}", PathIDs: map[string]string{"leadId": "l-1"}, Status: 200,
		CommandID: cmdID, Duration: 9 * time.Millisecond, PersonID: person, MembershipID: member, TenantID: tn,
	})
	rec(ctx, authn.WriteRecord{Method: http.MethodPost, Route: "POST /api/v1/leads", Status: 409, Code: "lead_duplicate", PersonID: person, TenantID: tn})
	rec(ctx, authn.WriteRecord{Method: http.MethodPost, Route: "POST /api/v1/leads", Status: 502})
	if len(w.rows) != 3 {
		t.Fatalf("wrote %d rows, want 3", len(w.rows))
	}
	ok, refused, bare := w.rows[0], w.rows[1], w.rows[2]
	if ok.Action != audit.ActionAPIWrite || ok.UserID.String() != person || ok.TenantID.String() != tn || ok.CorrelationID.String() != corr ||
		!ok.Succeeded || ok.FailureReason != "" || ok.Duration != 9*time.Millisecond || ok.ActOperatorID != uuid.Nil {
		t.Errorf("success row = %+v", ok)
	}
	p := writePayloadOf(t, ok)
	if p["method"] != "PATCH" || p["route"] != "PATCH /api/v1/leads/{leadId}" || p["status"] != float64(200) || p["command_id"] != cmdID ||
		p["membership_id"] != member || p["is_super_user"] != false || p["is_platform"] != false || p["path_ids"].(map[string]any)["leadId"] != "l-1" { // arch-test:bare-any-generic — a free-form payload in a test
		t.Errorf("success payload = %s", ok.Payload)
	}
	if _, has := p["reason"]; has {
		t.Errorf("an unscoped write carries a scope reason: %s", ok.Payload)
	}
	if refused.Succeeded || refused.FailureReason != "lead_duplicate" || writePayloadOf(t, refused)["code"] != "lead_duplicate" {
		t.Errorf("refusal row = %+v %s", refused, refused.Payload)
	}
	if bare.Succeeded || bare.FailureReason != "http_502" || bare.UserID != uuid.Nil || bare.TenantID != uuid.Nil {
		t.Errorf("an anonymous refusal without a code = %+v", bare)
	}
	if writeFailureCount(t, reader) != 0 {
		t.Error("counter raised without a failure")
	}
}

// The Super Admin is flagged; an impersonation session's write carries the act chain; an operator's
// write into a foreign company is the platform-access row (platform.scope.write) with the reason, the
// one row of that write.
func TestWriteRecorder_FlagsTheSuperUserTheChainAndTheScope(t *testing.T) {
	t.Parallel()
	op, tn, session := uuid.NewString(), uuid.NewString(), uuid.NewString()
	w := &strictWriterFake{}
	rec, _, _ := newTestWriteRecorder(t, w)

	rec(t.Context(), authn.WriteRecord{Method: http.MethodPost, Route: "POST /api/v1/platform/persons/{personId}/suspend", Status: 200,
		PersonID: op, TenantID: tn, IsSuperUser: true, IsPlatform: true, ActOperatorID: op, ActReason: authn.ScopeActReasonPlatform})
	rec(t.Context(), authn.WriteRecord{Method: http.MethodPatch, Route: "PATCH /api/v1/leads/{leadId}", Status: 200,
		PersonID: op, TenantID: tn, ActOperatorID: op, ActSessionID: session, ActReason: "ticket 77"})
	rec(t.Context(), authn.WriteRecord{Method: http.MethodPut, Route: "PUT /api/v1/users/{userId}", Status: 200,
		PersonID: op, TenantID: tn, IsPlatform: true, ActOperatorID: op, ActReason: authn.ScopeActReason, Scoped: true, ScopeReason: "support ticket 4412"})
	if len(w.rows) != 3 {
		t.Fatalf("wrote %d rows, want 3", len(w.rows))
	}
	super, imp, scoped := w.rows[0], w.rows[1], w.rows[2]
	if p := writePayloadOf(t, super); p["is_super_user"] != true || p["is_platform"] != true || super.ActReason != authn.ScopeActReasonPlatform {
		t.Errorf("super user row = %+v %s", super, super.Payload)
	}
	if imp.Action != audit.ActionAPIWrite || imp.ActOperatorID.String() != op || imp.ActSessionID.String() != session || imp.ActReason != "ticket 77" {
		t.Errorf("impersonated row = %+v", imp)
	}
	if scoped.Action != audit.ActionPlatformScopeWrite || scoped.UserID.String() != op || scoped.TenantID.String() != tn ||
		scoped.ActOperatorID.String() != op || writePayloadOf(t, scoped)["reason"] != "support ticket 4412" {
		t.Errorf("scoped row = %+v %s", scoped, scoped.Payload)
	}
}

// A failed write is logged at ERROR and counted; the request it describes has already been answered.
func TestWriteRecorder_CountsAndLogsAFailedWrite(t *testing.T) {
	t.Parallel()
	rec, reader, logs := newTestWriteRecorder(t, &strictWriterFake{err: errors.New("audit table unavailable")})
	rec(t.Context(), authn.WriteRecord{Method: http.MethodPost, Route: "POST /api/v1/leads", Status: 201})
	if got := writeFailureCount(t, reader); got != 1 {
		t.Errorf("failure counter = %d, want 1", got)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "audit table unavailable") ||
		!strings.Contains(logs.String(), "POST /api/v1/leads") {
		t.Errorf("no ERROR log naming the route for the failed write: %q", logs.String())
	}
}

// stalledAnswerSlack bounds how long past authn.AuditWriteTimeout the answer may take. Generous on purpose:
// without the cut the stalled writer holds the answer until the test times out, so any finite bound proves the
// cut, while a tight one fails under CPU load or Windows timer delay (seen as "answer 201 after 3.xs").
const stalledAnswerSlack = 10 * time.Second

// stalledAuditWriter never answers: it waits for its context, as a hung Postgres would.
type stalledAuditWriter struct{}

func (stalledAuditWriter) WriteStrict(ctx context.Context, _ audit.Entry) error {
	<-ctx.Done()
	return ctx.Err()
}

// Review AUD I-1: the audit row is written before the response is flushed, so a stalled audit table
// must not hold the answer: the write is cut at authn.AuditWriteTimeout, the answer arrives, and the
// lost row is counted and logged at ERROR.
func TestWriteRecorder_AStalledAuditTableDoesNotHoldTheAnswer(t *testing.T) {
	t.Parallel()
	rec, reader, logs := newTestWriteRecorder(t, stalledAuditWriter{})
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/leads", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }))
	srv := httptest.NewServer(authn.AuditWrites(rec, time.Now)(mux))
	t.Cleanup(srv.Close)

	started := time.Now() // arch-test:wall-clock — the answer is timed against the real audit deadline
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/v1/leads", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("the answer did not arrive: %v", err)
	}
	_ = resp.Body.Close()
	took := time.Since(started)
	if resp.StatusCode != http.StatusCreated || took > authn.AuditWriteTimeout+stalledAnswerSlack {
		t.Fatalf("answer %d after %v, want 201 within %v", resp.StatusCode, took, authn.AuditWriteTimeout+stalledAnswerSlack)
	}
	if got := writeFailureCount(t, reader); got != 1 {
		t.Errorf("failure counter = %d, want 1 for the timed-out row", got)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "deadline exceeded") {
		t.Errorf("no ERROR log for the timed-out row: %q", logs.String())
	}
}

// Review AUD M-9, M-1 and C-1: client-chosen ids are marked as such; a foreign-scope write names the
// operator's own membership as theirs; the ids a handler vetted ride in targets.
func TestWriteRecorder_MarksClientIDsAndCarriesTargets(t *testing.T) {
	t.Parallel()
	op, tn, opMember, session, cmdID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	w := &strictWriterFake{}
	rec, _, _ := newTestWriteRecorder(t, w)
	client := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	client.Header.Set(httpmw.CorrelationIDHeader, uuid.NewString())
	var ctx context.Context
	httpmw.Correlation()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).ServeHTTP(httptest.NewRecorder(), client)

	rec(ctx, authn.WriteRecord{Method: http.MethodPost, Route: "POST /api/v1/tenants/{tenantId}/suspend", Status: 200, CommandID: cmdID,
		PersonID: op, TenantID: tn, OperatorMembershipID: opMember, Scoped: true, ScopeReason: "fraud 12",
		Targets: map[string]string{"session_id": session}})
	rec(t.Context(), authn.WriteRecord{Method: http.MethodPost, Route: "POST /api/v1/leads", Status: 201})
	p := writePayloadOf(t, w.rows[0])
	ids, _ := p["client_supplied"].([]any) // arch-test:bare-any-generic — a free-form payload in a test
	if len(ids) != 2 || ids[0] != "command_id" || ids[1] != "correlation_id" || p["operator_membership_id"] != opMember ||
		p["targets"].(map[string]any)["session_id"] != session { // arch-test:bare-any-generic — a free-form payload in a test
		t.Errorf("payload = %s, want both ids marked client-supplied, the operator's membership and the session", w.rows[0].Payload)
	}
	if p := writePayloadOf(t, w.rows[1]); p["client_supplied"] != nil || p["targets"] != nil {
		t.Errorf("a write with no client ids and no targets = %s", w.rows[1].Payload)
	}
}
