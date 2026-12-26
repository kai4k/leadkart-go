package query_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/impersonation"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// Each session carries its own target's name; a target whose tenant row is gone still lists, unnamed.
func TestListImpersonationSessions_NamesEachSessionsCompany(t *testing.T) {
	t.Parallel()
	const operator = "0190a000-0000-7000-8000-0000000000a1"
	named, gone := tenancy.ID("00000000-0000-7000-8000-000000000001"), tenancy.ID("00000000-0000-7000-8000-000000000002")
	tenants := tenanttest.NewFakeRepository()
	if err := tenants.Add(t.Context(), newTenant(t, named, "shree-lifecare")); err != nil {
		t.Fatal(err)
	}
	store := identitytest.NewImpersonationMemoryStore(func() time.Time { return testNow })
	for id, target := range map[string]tenancy.ID{"s1": named, "s2": named, "s3": gone} {
		sess, err := impersonation.NewSession(impersonation.ID(id), operator, target.String(), "support ticket 4711", 30*time.Minute, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Add(t.Context(), sess); err != nil {
			t.Fatal(err)
		}
	}
	got, err := query.NewListImpersonationSessionsHandler(store, tenants).Handle(t.Context(), query.ListImpersonationSessionsQuery{OperatorID: operator})
	if err != nil || len(got) != 3 {
		t.Fatalf("list: %d sessions, %v", len(got), err)
	}
	for _, s := range got {
		want := "Acme Pharma"
		if s.SessionID == "s3" {
			want = ""
		}
		if s.TenantDisplayName != want {
			t.Errorf("session %s: name %q, want %q", s.SessionID, s.TenantDisplayName, want)
		}
	}
}
