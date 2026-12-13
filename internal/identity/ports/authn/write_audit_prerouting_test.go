package authn_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

type anonymousRefusals struct {
	mu       sync.Mutex
	statuses []int
}

func (a *anonymousRefusals) count(_ context.Context, status int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.statuses = append(a.statuses, status)
}

// preRouteTree is the public chain in small: the pre-routing audit, a "limiter" that refuses before the
// mux when the test asks it to, and the edge write audit around the mux.
func preRouteTree(claims *jwt.Claims, rows *writeLog, anon *anonymousRefusals) http.Handler {
	v := &fakeVerifier{claims: claims}
	if claims == nil {
		v = &fakeVerifier{err: http.ErrNoCookie}
	}
	mux := http.NewServeMux()
	mux.Handle("PATCH /api/v1/things/{thingId}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Conflict") != "" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	limiter := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("X-Test-Refuse") {
			case "429":
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"rate_limited"}`))
			case "422":
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":"idempotency.key_reuse"}`))
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
	routeOf := func(r *http.Request) string {
		_, pattern := mux.Handler(r)
		return pattern
	}
	return authn.AuditRefusalsBeforeRouting(v, routeOf, rows.record, anon.count, time.Now)(limiter(authn.AuditWrites(rows.record, time.Now)(mux)))
}

// Review AUD I-2: a verified caller's write refused before routing (a per-member 429, a misused
// idempotency key) is one write row naming the route it was for, the caller, the status and the code.
func TestAuditRefusalsBeforeRouting_RecordsAVerifiedCallersRefusal(t *testing.T) {
	t.Parallel()
	for status, code := range map[string]string{"429": "rate_limited", "422": "idempotency.key_reuse"} {
		var rows writeLog
		var anon anonymousRefusals
		r := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
		r.Header.Set("X-Test-Refuse", status)
		r.Header.Set("X-Command-Id", auditCommand)
		serveAudit(t, preRouteTree(withFreshness(memberClaims()), &rows, &anon), r)
		got := onlyRow(t, &rows)
		if !got.BeforeRouting || got.Route != "PATCH /api/v1/things/{thingId}" || got.Code != code || got.PersonID != memberClaims().Subject ||
			got.TenantID != tenantA || got.MembershipID != auditMember || got.CommandID != auditCommand || len(got.PathIDs) != 0 {
			t.Errorf("%s refusal = %+v, want one before-routing row by the member", status, got)
		}
		if len(anon.statuses) != 0 {
			t.Errorf("%s: a verified refusal was counted as anonymous", status)
		}
	}
}

// The deliberate exception (ADR 0087 decision 5): an anonymous refusal before routing (the per-address
// 429 a flood draws) leaves no row and is counted instead; a write that reached the mux is the edge
// audit's one row; a request for no route of the API is nothing.
func TestAuditRefusalsBeforeRouting_CountsAnonymousRefusalsAndNeverDoubles(t *testing.T) {
	t.Parallel()
	var rows writeLog
	var anon anonymousRefusals
	anonymous := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
	anonymous.Header.Set("X-Test-Refuse", "429")
	serveAudit(t, preRouteTree(nil, &rows, &anon), anonymous)
	if len(rows.rows) != 0 || len(anon.statuses) != 1 || anon.statuses[0] != http.StatusTooManyRequests {
		t.Fatalf("anonymous 429: rows %+v counted %v, want no row and one count", rows.rows, anon.statuses)
	}

	h := preRouteTree(withFreshness(memberClaims()), &rows, &anon)
	serveAudit(t, h, auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing))
	if got := onlyRow(t, &rows); got.BeforeRouting || got.Status != http.StatusOK {
		t.Fatalf("a routed write = %+v, want the edge row only", got)
	}
	rows = writeLog{}
	refused := auditReq(t, http.MethodPatch, "/api/v1/things/"+auditThing)
	refused.Header.Set("X-Test-Conflict", "1")
	serveAudit(t, h, refused)
	if got := onlyRow(t, &rows); got.BeforeRouting || got.Status != http.StatusConflict {
		t.Fatalf("a write the route refused = %+v, want the edge row only", got)
	}
	rows = writeLog{}
	nowhere := auditReq(t, http.MethodPost, "/api/v1/nowhere")
	nowhere.Header.Set("X-Test-Refuse", "429")
	serveAudit(t, h, nowhere)
	if len(rows.rows) != 0 {
		t.Fatalf("a refusal for no route = %+v, want nothing", rows.rows)
	}
}
