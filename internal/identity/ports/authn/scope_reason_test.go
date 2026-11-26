package authn_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

func reasonOperator() *jwt.Claims {
	c := &jwt.Claims{TenantID: tenantA, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, Permissions: []string{"platform.tenants.view"}}
	c.Subject = "0190a000-0000-7000-8000-0000000000f1"
	return c
}

// scopeReqNoReason is a foreign-scope request that carries the header and no reason.
func scopeReqNoReason(t *testing.T, tenant string) *http.Request {
	t.Helper()
	r := newRequest(t, "Bearer tok")
	r.Pattern = "GET /api/v1/users"
	r.Header.Set(authn.TenantScopeHeader, tenant)
	return r
}

// ADR 0076 P3: entering a foreign company through the operator scope needs a reason, given
// once per entry. Without it the request is 400 tenant_scope_reason_required, answered before
// the tenant is looked up, so an unknown company and a real one answer alike.
func TestTenantScope_ForeignEntryNeedsAReason(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		tenant     string
		reason     *string // nil: no header
		wantStatus int
		wantCode   string
	}{
		{"no reason", tenantB, nil, 400, "tenant_scope_reason_required"},
		{"a blank reason", tenantB, ptr("   "), 400, "tenant_scope_reason_required"},
		{"a reason over 500 characters", tenantB, ptr(strings.Repeat("x", 501)), 400, "tenant_scope_reason_required"},
		{"no reason for an unknown company answers the same", "0190a000-0000-7000-8000-0000000000ee", nil, 400, "tenant_scope_reason_required"},
		{"a reason", tenantB, ptr("support ticket 4412"), 200, ""},
		{"the operator's own company needs none", tenantA, nil, 200, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := scopeReqNoReason(t, tc.tenant)
			if tc.reason != nil {
				r.Header.Set(authn.TenantScopeReasonHeader, *tc.reason)
			}
			rec := httptest.NewRecorder()
			scopeChain(reasonOperator(), &sentinel{}).ServeHTTP(rec, r)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status %d want %d body %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("body %s want code %s", rec.Body.String(), tc.wantCode)
			}
		})
	}
	t.Run("a header ignored for a non-operator needs no reason", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		member := &jwt.Claims{TenantID: tenantA, TenantSlug: "acme"}
		scopeChain(member, &sentinel{}).ServeHTTP(rec, scopeReqNoReason(t, tenantB))
		if rec.Code != 200 {
			t.Fatalf("status %d, want 200 (the header is ignored for a member)", rec.Code)
		}
	})
}

func ptr(s string) *string { return &s }

type accessLog struct {
	mu   sync.Mutex
	rows []authn.ScopeAccess
}

func (l *accessLog) record(_ context.Context, a authn.ScopeAccess) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = append(l.rows, a)
}

// ADR 0076 P4: every request an operator runs in a foreign company leaves one durable record:
// who, which company, the method and route pattern, the ids in the path, the answer and the reason.
func TestTenantScope_RecordsEveryForeignRequestOnce(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	run := func(claims *jwt.Claims, tenant, reason string, status int) *accessLog {
		var got accessLog
		v := &fakeVerifier{claims: withFreshness(claims)}
		h := authn.TenantScope(fakeTenants{tenantB: true}.Lookup, log, authn.WithScopeAccessRecorder(got.record))(
			authn.RequireFreshStamp(v, alwaysFresh{})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			})))
		r := newRequest(t, "Bearer tok")
		r.Pattern = "GET /api/v1/users/{userId}"
		r.SetPathValue("userId", "0190a000-0000-7000-8000-0000000000a1")
		r.Header.Set(authn.TenantScopeHeader, tenant)
		if reason != "" {
			r.Header.Set(authn.TenantScopeReasonHeader, reason)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		return &got
	}

	got := run(reasonOperator(), tenantB, "support ticket 4412", http.StatusNotFound)
	if len(got.rows) != 1 {
		t.Fatalf("recorded %d rows, want exactly 1", len(got.rows))
	}
	row := got.rows[0]
	if row.OperatorPersonID != reasonOperator().Subject || row.TenantID != tenantB || row.Method != http.MethodGet ||
		row.Route != "GET /api/v1/users/{userId}" || row.Status != http.StatusNotFound || row.Reason != "support ticket 4412" {
		t.Errorf("row = %+v", row)
	}
	if row.PathIDs["userId"] != "0190a000-0000-7000-8000-0000000000a1" {
		t.Errorf("path ids = %v, want userId", row.PathIDs)
	}

	for name, rows := range map[string]*accessLog{
		"a refused entry (no reason)": run(reasonOperator(), tenantB, "", 200),
		"a member's ignored header":   run(&jwt.Claims{TenantID: tenantA, TenantSlug: "acme"}, tenantB, "x", 200),
		"the operator's own company":  run(reasonOperator(), tenantA, "x", 200),
		"an unknown company":          run(reasonOperator(), "0190a000-0000-7000-8000-0000000000ee", "x", 200),
	} {
		if len(rows.rows) != 0 {
			t.Errorf("%s recorded %d rows, want none", name, len(rows.rows))
		}
	}
}
