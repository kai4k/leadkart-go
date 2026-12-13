package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

// claimsVerifier verifies any bearer token as c.
type claimsVerifier struct{ c *jwt.Claims }

func (v claimsVerifier) Verify(string) (*jwt.Claims, error) { return v.c, nil }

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
	routes := &routeIndex{}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/leads", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) }))
	routes.index(mux)
	limited := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	refused := func() *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/leads", strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer tok")
		return r
	}

	rows := &syncWriterFake{}
	member := &jwt.Claims{TenantID: "0190a000-0000-7000-8000-00000000000a", MembershipID: "0190a000-0000-7000-8000-0000000000d1"}
	member.Subject = "0190a000-0000-7000-8000-0000000000f2"
	newRefusalAudit(rows, silentLogger(), mp.Meter("test"), claimsVerifier{member}, routes, time.Now)(limited).ServeHTTP(httptest.NewRecorder(), refused())
	got := rows.take()
	if len(got) != 1 || got[0].Action != audit.ActionAPIWrite {
		t.Fatalf("a verified member's refused write left %+v, want one api.write row", got)
	}
	p := writePayloadOf(t, got[0])
	if p["stage"] != "before_routing" || p["route"] != "POST /api/v1/leads" || p["status"] != float64(http.StatusTooManyRequests) {
		t.Errorf("payload = %v, want the before-routing 429 of POST /api/v1/leads", p)
	}

	newRefusalAudit(rows, silentLogger(), mp.Meter("test"), noVerifier{}, routes, time.Now)(limited).ServeHTTP(httptest.NewRecorder(), refused())
	if got := rows.take(); len(got) != 0 {
		t.Fatalf("an anonymous refused write left %+v, want no row (ADR 0087 decision 5)", got)
	}
	if n := anonymousRefusalCounts(t, reader); n[http.StatusTooManyRequests] != 1 || len(n) != 1 {
		t.Fatalf("anonymous refusals counted %v, want one 429", n)
	}
}
