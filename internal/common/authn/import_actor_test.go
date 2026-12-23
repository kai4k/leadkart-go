package authn_test

import (
	"testing"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// A member imports as their membership; LeadKart staff in an impersonation session as the operator
// person (their membership is not the company's).
func TestImportActor(t *testing.T) {
	t.Parallel()
	member, operator := uuid.New(), uuid.New()
	own := &tokenclaims.Claims{TenantID: tenantA, MembershipID: member.String()}
	impersonation := &tokenclaims.Claims{TenantID: tenantA, MembershipID: uuid.NewString(), Act: &tokenclaims.ActClaim{Sub: operator.String()},
		RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()}}
	for _, tc := range []struct {
		name   string
		claims *tokenclaims.Claims
		want   bulkimport.Actor
		ok     bool
	}{
		{"a member of the company", own, bulkimport.Actor{MembershipID: member}, true},
		{"an impersonating operator", impersonation, bulkimport.Actor{OperatorPersonID: operator}, true},
	} {
		ctx := tenancy.WithID(authn.WithClaims(t.Context(), tc.claims), tenancy.ID(tenantA))
		got, ok := authn.ImportActor(ctx)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: ImportActor = %+v, %v; want %+v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	if _, ok := authn.ImportActor(t.Context()); ok {
		t.Error("no claims: want not ok")
	}
}

// A chunk lands in the effective company, authored by [authn.ImportActor]; without either it lands
// nowhere (the route answers 401).
func TestImportCaller(t *testing.T) {
	t.Parallel()
	member := uuid.New()
	claims := &tokenclaims.Claims{TenantID: tenantA, MembershipID: member.String()}
	tid, actor, ok := authn.ImportCaller(tenancy.WithID(authn.WithClaims(t.Context(), claims), tenancy.ID(tenantA)))
	if !ok || tid != tenancy.ID(tenantA) || actor != (bulkimport.Actor{MembershipID: member}) {
		t.Errorf("ImportCaller = %q, %+v, %v; want the company and the member", tid, actor, ok)
	}
	if _, _, ok := authn.ImportCaller(authn.WithClaims(t.Context(), claims)); ok {
		t.Error("no effective company: want not ok")
	}
	if _, _, ok := authn.ImportCaller(tenancy.WithID(t.Context(), tenancy.ID(tenantA))); ok {
		t.Error("no claims: want not ok")
	}
}
