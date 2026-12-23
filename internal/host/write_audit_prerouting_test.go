package host_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

// anonymousRefusalCounts reads leadkart.api.write_refused_before_routing_anonymous by status.
func anonymousRefusalCounts(t *testing.T, r *metric.ManualReader) map[int64]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	out := map[int64]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || m.Name != "leadkart.api.write_refused_before_routing_anonymous" {
				continue
			}
			for _, dp := range sum.DataPoints {
				status, _ := dp.Attributes.Value(attribute.Key("http.response.status_code"))
				out[status.AsInt64()] += dp.Value
			}
		}
	}
	return out
}

// Review AUD I-2 and ADR 0087 decision 5: a write the public chain refuses before the mux is one
// api.write row (stage before_routing, the route the live mux would have served) when its caller's
// token verifies; an anonymous one leaves no row and is counted by status instead.
func TestRefusalAudit_RowsAVerifiedRefusalAndCountsAnAnonymousOne(t *testing.T) {
	t.Parallel()
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) // arch-test:context-background — cleanup runs after the test context is canceled
	routes := &host.RouteIndex{}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/leads", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }))
	host.IndexRoutes(routes, mux)
	limited := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	refused := func() *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/leads", strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer tok")
		return r
	}

	rows := &hosttest.SyncWriterFake{}
	member := &jwt.Claims{TenantID: "0190a000-0000-7000-8000-00000000000a", MembershipID: "0190a000-0000-7000-8000-0000000000d1"}
	member.Subject = "0190a000-0000-7000-8000-0000000000f2"
	member.SecurityStamp, member.FamilyID = "0190a000-0000-7000-8000-0000000000f3", "0190a000-0000-7000-8000-0000000000f4"
	host.NewRefusalAudit(rows, hosttest.SilentLogger(), mp.Meter("test"), hosttest.ClaimsVerifier{C: member}, hosttest.FreshStamps{}, routes, time.Now)(limited).ServeHTTP(httptest.NewRecorder(), refused())
	got := rows.Take()
	if len(got) != 1 || got[0].Action != audit.ActionAPIWrite {
		t.Fatalf("a verified member's refused write left %+v, want one api.write row", got)
	}
	p := hosttest.WritePayloadOf(t, got[0])
	if p["stage"] != "before_routing" || p["route"] != "POST /api/v1/leads" || p["status"] != float64(http.StatusTooManyRequests) {
		t.Errorf("payload = %v, want the before-routing 429 of POST /api/v1/leads", p)
	}

	host.NewRefusalAudit(rows, hosttest.SilentLogger(), mp.Meter("test"), hosttest.NoVerifier{}, hosttest.FreshStamps{}, routes, time.Now)(limited).ServeHTTP(httptest.NewRecorder(), refused())
	// review AUD N-1: a verified token whose stamp is no longer current (revoked, suspended) is anonymous
	host.NewRefusalAudit(rows, hosttest.SilentLogger(), mp.Meter("test"), hosttest.ClaimsVerifier{C: member}, hosttest.NoStamp{}, routes, time.Now)(limited).ServeHTTP(httptest.NewRecorder(), refused())
	if got := rows.Take(); len(got) != 0 {
		t.Fatalf("an anonymous or stale refused write left %+v, want no row (ADR 0087 decision 5)", got)
	}
	if n := anonymousRefusalCounts(t, reader); n[http.StatusTooManyRequests] != 2 || len(n) != 1 {
		t.Fatalf("anonymous refusals counted %v, want two 429s (no token, a stale token)", n)
	}
}

// suppressedRefusalCounts reads leadkart.api.write_refused_before_routing_suppressed by reason.
func suppressedRefusalCounts(t *testing.T, r *metric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || m.Name != "leadkart.api.write_refused_before_routing_suppressed" {
				continue
			}
			for _, dp := range sum.DataPoints {
				reason, _ := dp.Attributes.Value(attribute.Key("reason"))
				out[reason.AsString()] += dp.Value
			}
		}
	}
	return out
}

// Review AUD N-1: past the per-person budget a verified caller's refusals are counted as suppressed
// (reason budget), and the window's summary row carries how many in its payload.
func TestRefusalAudit_CountsWhatTheBudgetSuppressesAndSummarisesIt(t *testing.T) {
	t.Parallel()
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) // arch-test:context-background — cleanup runs after the test context is canceled
	routes := &host.RouteIndex{}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/leads", http.NotFoundHandler())
	host.IndexRoutes(routes, mux)
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	member := &jwt.Claims{TenantID: "0190a000-0000-7000-8000-00000000000a", MembershipID: "0190a000-0000-7000-8000-0000000000d1"}
	member.Subject = "0190a000-0000-7000-8000-0000000000f2"
	member.SecurityStamp, member.FamilyID = "0190a000-0000-7000-8000-0000000000f3", "0190a000-0000-7000-8000-0000000000f4"
	rows := &hosttest.SyncWriterFake{}
	h := httpmw.Correlation()(host.NewRefusalAudit(rows, hosttest.SilentLogger(), mp.Meter("test"), hosttest.ClaimsVerifier{C: member}, hosttest.FreshStamps{}, routes, func() time.Time { return at })(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })))
	send := func() {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/leads", strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer tok")
		r.Header.Set("X-Correlation-ID", uuid.NewString()) // the client's, a different one each request
		r.Header.Set("X-Command-Id", uuid.NewString())
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	const extra = 7
	for range authn.RefusalRowsPerMinute + extra {
		send()
	}
	if got := len(rows.Take()); got != authn.RefusalRowsPerMinute {
		t.Fatalf("%d rows in the window, want the budget %d", got, authn.RefusalRowsPerMinute)
	}
	if n := suppressedRefusalCounts(t, reader); n[authn.RefusalSuppressedBudget] != extra {
		t.Fatalf("suppressed counted %v, want %d for the budget", n, extra)
	}
	at = at.Add(time.Minute)
	rows.Mu.Lock()
	rows.Batches = 0
	rows.Mu.Unlock()
	send()
	got := rows.Take()
	if len(got) != 2 {
		t.Fatalf("after the window: %d rows, want the new row and the summary", len(got))
	}
	row, summary := got[0], got[1]
	p := hosttest.WritePayloadOf(t, summary)
	if p["suppressed"] != float64(extra) || rows.Batches != 1 {
		t.Fatalf("summary payload %v in %d batches, want %d suppressed, written as one batch", p, rows.Batches, extra)
	}
	// review AUD N2-2: the summary is the stage's own row: no request's correlation, nothing the client chose
	if summary.CorrelationID != uuid.Nil || p["client_supplied"] != nil || p["command_id"] != nil {
		t.Errorf("summary correlation %s, payload %v; want no correlation id, no client_supplied, no command id", summary.CorrelationID, p)
	}
	if row.CorrelationID == uuid.Nil || hosttest.WritePayloadOf(t, row)["client_supplied"] == nil {
		t.Errorf("the request's own row lost its correlation: %s %s", row.CorrelationID, row.Payload)
	}
}

// ambiguousSummaries is an audit table whose batch insert keeps a row's id and skips one already there
// (ON CONFLICT DO NOTHING), and whose first batch commits and then answers an error, as a deadline that
// cancels the client after COMMIT.
type ambiguousSummaries struct {
	hosttest.SyncWriterFake
	byID      map[uuid.UUID]audit.Entry
	ambiguous bool
}

func (a *ambiguousSummaries) WriteStrictMany(_ context.Context, es []audit.Entry) error {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if a.byID == nil {
		a.byID = map[uuid.UUID]audit.Entry{}
	}
	for _, e := range es {
		if _, ok := a.byID[e.ID]; !ok && e.ID != uuid.Nil {
			a.byID[e.ID] = e
		}
	}
	if !a.ambiguous {
		a.ambiguous = true
		return context.DeadlineExceeded
	}
	return nil
}

// deferredSummaryCount reads leadkart.api.write_refused_before_routing_summary_deferred.
func deferredSummaryCount(t *testing.T, r *metric.ManualReader) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	var n int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "leadkart.api.write_refused_before_routing_summary_deferred" {
				for _, dp := range sum.DataPoints {
					n += dp.Value
				}
			}
		}
	}
	return n
}

// Review AUD N3-1, N3-3: a summary batch that commits but answers an error is sent again unchanged at
// the next sweep and writes nothing twice: one summary row, named by person and window, counted as
// deferred once; it occurred at its window's last refusal, not at the sweep.
func TestRefusalAudit_AnAmbiguousSummaryBatchLeavesOneRow(t *testing.T) {
	t.Parallel()
	reader := metric.NewManualReader()
	mp := metric.NewMeterProvider(metric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) }) // arch-test:context-background — cleanup runs after the test context is canceled
	routes := &host.RouteIndex{}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/leads", http.NotFoundHandler())
	host.IndexRoutes(routes, mux)
	opened := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	at := opened
	member := &jwt.Claims{TenantID: "0190a000-0000-7000-8000-00000000000a", MembershipID: "0190a000-0000-7000-8000-0000000000d1"}
	member.Subject = "0190a000-0000-7000-8000-0000000000f2"
	member.SecurityStamp, member.FamilyID = "0190a000-0000-7000-8000-0000000000f3", "0190a000-0000-7000-8000-0000000000f4"
	table := &ambiguousSummaries{}
	h := host.NewRefusalAudit(table, hosttest.SilentLogger(), mp.Meter("test"), hosttest.ClaimsVerifier{C: member}, hosttest.FreshStamps{}, routes, func() time.Time { return at })(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }))
	send := func() {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/leads", strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer tok")
		h.ServeHTTP(httptest.NewRecorder(), r)
		at = at.Add(time.Second)
	}
	for range authn.RefusalRowsPerMinute + 3 {
		send()
	}
	last := at.Add(-time.Second)
	at = opened.Add(time.Minute)
	send() // the sweep: committed, answered an error
	at = opened.Add(2 * time.Minute)
	send() // the next sweep sends it again
	if len(table.byID) != 1 || deferredSummaryCount(t, reader) != 1 {
		t.Fatalf("%d summary rows stored, %d deferred; want one row, deferred once", len(table.byID), deferredSummaryCount(t, reader))
	}
	for id, e := range table.byID {
		if id != host.SummaryRowID(member.Subject, opened) || !e.OccurredAtUTC.Equal(last) || hosttest.WritePayloadOf(t, e)["suppressed"] != float64(3) {
			t.Fatalf("summary row %s at %s (%s), want the person's window id, at the last refusal %s, 3 suppressed", id, e.OccurredAtUTC, e.Payload, last)
		}
	}
	if host.SummaryRowID(member.Subject, opened) == host.SummaryRowID(member.Subject, opened.Add(time.Minute)) ||
		host.SummaryRowID(member.Subject, opened) == host.SummaryRowID("0190a000-0000-7000-8000-0000000000f9", opened) {
		t.Fatal("two windows, or two people, share a summary row id")
	}
}
