package httpmw

import (
	"bytes"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/email"
)

// A full pair map lets new pairs through (fail open), so the pair tier silently stops
// applying: every such request is counted on leadkart.http.account_limit_capped with its
// route, and a WARN names the route at most once a minute. Neither carries the email
// nor its stand-in (review LLR-M5).
func TestAccountRateLimit_AFullPairMapIsCountedAndLoggedWithoutTheEmail(t *testing.T) {
	t.Parallel()
	reader := metric.NewManualReader()
	provider := metric.NewMeterProvider(metric.WithReader(reader))
	var buf bytes.Buffer
	clk := newStepClock()
	pseudo := email.NewPseudonymizer([]byte("server-secret-server-secret-1234"), "leadkart/test/v1")
	mw := accountRateLimit(
		AccountRateLimits{"POST /login": {RatePerSecond: 0.0001, Burst: 1, MaxKeys: 1}},
		ClientIPKeyer(nil), JSONEmailAccount(pseudo),
		slog.New(slog.NewTextHandler(&buf, nil)), provider.Meter("test"), clk.now)
	h := mw(okHandler())
	send := func(addr string) int {
		body := `{"email":"` + addr + `","password":"x"}`
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/login", strings.NewReader(body))
		r.RemoteAddr = "198.51.100.1:1"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	warns := func() int { return strings.Count(buf.String(), "level=WARN") }

	send("alice@example.com") // fills the one-key map
	if warns() != 0 {
		t.Fatalf("warned before the map was full: %s", buf.String())
	}
	for _, who := range []string{"bob@example.com", "carol@example.com", "dave@example.com"} {
		if code := send(who); code != http.StatusNoContent {
			t.Fatalf("%s at the cap = %d, want passed on", who, code)
		}
	}
	if warns() != 1 {
		t.Fatalf("%d WARN lines for three capped requests inside a minute, want 1:\n%s", warns(), buf.String())
	}
	clk.advance(accountCapWarnEvery)
	send("erin@example.com")
	if warns() != 2 {
		t.Fatalf("%d WARN lines after the minute, want 2:\n%s", warns(), buf.String())
	}
	logged := buf.String()
	if !strings.Contains(logged, "/login") {
		t.Fatalf("the WARN must name the route:\n%s", logged)
	}
	for _, who := range []string{"bob@example.com", "erin@example.com"} {
		if strings.Contains(logged, who) || strings.Contains(logged, hex.EncodeToString(pseudo.OfInput(who))) {
			t.Fatalf("the WARN carries %s or its stand-in:\n%s", who, logged)
		}
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "leadkart.http.account_limit_capped" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				total += dp.Value
				if route, _ := dp.Attributes.Value(attribute.Key("http.route")); route.AsString() != "/login" {
					t.Errorf("data point route = %q, want /login", route.AsString())
				}
				if method, _ := dp.Attributes.Value(attribute.Key("http.request.method")); method.AsString() != http.MethodPost {
					t.Errorf("data point method = %q, want POST", method.AsString())
				}
				if dp.Attributes.Len() != 2 {
					t.Errorf("data point carries %d attributes, want only the route and method: %v", dp.Attributes.Len(), dp.Attributes.ToSlice())
				}
			}
		}
	}
	if total != 4 {
		t.Fatalf("leadkart.http.account_limit_capped = %d, want 4 (every capped request counts)", total)
	}
}
