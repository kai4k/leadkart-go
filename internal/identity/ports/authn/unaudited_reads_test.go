package authn_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// ADR 0087 amendment: a listed read-only POST leaves no row, answered or refused before routing; a route
// that only looks like one (another method, path or ending) is still a write.
func TestAuditWrites_SkipsOnlyTheListedReadOnlyRoutes(t *testing.T) {
	t.Parallel()
	for pattern, want := range map[string]int{
		"POST /api/v1/purchase/bill-previews":   0,
		"PUT /api/v1/purchase/bill-previews":    1,
		"POST /api/v1/purchase/bills":           1,
		"POST /api/v1/other/bill-previews":      1,
		"POST /api/v1/purchase/bill-previews/x": 1,
	} {
		method, path := splitPattern(t, pattern)
		mux := http.NewServeMux()
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		var rows writeLog
		serveAudit(t, authn.AuditWrites(rows.record, fixedNow)(mux), auditReq(t, method, path))
		if len(rows.rows) != want {
			t.Errorf("%s left %d rows, want %d", pattern, len(rows.rows), want)
		}
	}
}

// A listed route refused before routing (a 429, a misused idempotency key) leaves no row and no count,
// as a refused read leaves none.
func TestAuditRefusalsBeforeRouting_SkipsAListedReadOnlyRoute(t *testing.T) {
	t.Parallel()
	for name, claims := range map[string]bool{"verified": true, "anonymous": false} {
		var rows writeLog
		counts := &refusalCounts{}
		w := preRouteWorld{record: rows.record, counts: counts}
		if claims {
			w.claims = withFreshness(memberClaims())
		}
		r := auditReq(t, http.MethodPost, "/api/v1/purchase/bill-previews")
		r.Header.Set("X-Test-Refuse", "429")
		serveAudit(t, w.handler(), r)
		if len(rows.rows) != 0 || len(counts.statuses) != 0 {
			t.Errorf("%s: %d rows, %d counted, want none", name, len(rows.rows), len(counts.statuses))
		}
	}
}

func fixedNow() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) }

func splitPattern(t *testing.T, pattern string) (method, path string) {
	t.Helper()
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		t.Fatalf("pattern %q has no method", pattern)
	}
	return method, path
}
