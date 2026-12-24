package query_test

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// A company that never saved security settings reads as the default policy, not zeros.
func TestGetTenant_ACompanyWithNoStoredPolicyReportsTheDefault(t *testing.T) {
	t.Parallel()
	tn := newTenant(t, testTenantID, "acme")
	repo := tenanttest.NewFakeRepository()
	if err := repo.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	h := query.NewGetTenantHandler(repo, companylicencetest.NewFakeRepository(), func() time.Time { return testNow })
	got, err := h.Handle(t.Context(), query.GetTenantQuery{TenantID: tenancy.ID(tn.ID())})
	if err != nil {
		t.Fatal(err)
	}
	d := tenant.DefaultPasswordPolicy()
	want := query.PasswordPolicyView{
		MinLength: d.MinLength(), RequireUppercase: d.RequireUppercase(), RequireLowercase: d.RequireLowercase(),
		RequireDigit: d.RequireDigit(), RequireSymbol: d.RequireSymbol(),
		MaxFailedAttempts: d.MaxFailedAttempts(), LockoutMinutes: d.LockoutMinutes(),
	}
	if got.PasswordPolicy != want {
		t.Fatalf("policy = %+v, want %+v", got.PasswordPolicy, want)
	}
}
