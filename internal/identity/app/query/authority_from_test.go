package query_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

const (
	tenantA = "0190a000-0000-7000-8000-00000000000a"
	selfMem = "0190a000-0000-7000-8000-0000000000aa"
	tenantB = "0190a000-0000-7000-8000-00000000000b"
)

func rankPtr(n int) *int { return &n }

func TestAuthorityFrom_NoClaims_ZeroActor(t *testing.T) {
	t.Parallel()
	a := query.AuthorityFrom(t.Context())
	if a.Valid() || a.Rank() != authority.RankNone {
		t.Fatalf("no claims -> zero Actor, got valid=%v rank=%d", a.Valid(), a.Rank())
	}
	if nilClaims := query.AuthorityFrom(authn.WithClaims(t.Context(), nil)); nilClaims.Valid() {
		t.Fatal("nil claims -> zero Actor")
	}
}

func TestAuthorityFrom_TenantMember_MapsClaims(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	c := &tokenclaims.Claims{TenantID: strings.ToUpper(tenantA), MembershipID: strings.ToUpper(selfMem), Rank: rankPtr(20), Permissions: []string{p.Roles.View}}
	// A header/path-scoped request re-binds the ctx tenant; the actor stays the caller's own.
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tenantB))
	a := query.AuthorityFrom(ctx)
	if !a.Valid() || a.Rank() != authority.RankManager {
		t.Fatalf("member actor valid=%v rank=%d", a.Valid(), a.Rank())
	}
	if string(a.TenantID()) != tenantA || string(a.MembershipID()) != selfMem {
		t.Fatalf("ids = %s / %s, want canonical claims ids", a.TenantID(), a.MembershipID())
	}
	if a.IsSuperUser() || a.IsPlatformOperator() || a.IsImpersonation() {
		t.Fatal("plain member must carry no elevated flag")
	}
	if got := authn.EffectivePermissions(c); len(got) != 1 || got[0] != p.Roles.View {
		t.Fatalf("effective permissions = %v, want exactly the claims (the gates' source)", got)
	}
	if a.MayManageRoles() {
		t.Fatal("a company member never carries platform authority over roles")
	}
}

func TestAuthorityFrom_AbsentRankClaim_IsNoneNeverOwner(t *testing.T) {
	t.Parallel()
	a := query.AuthorityFrom(authn.WithClaims(t.Context(), &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem}))
	if !a.Valid() || a.Rank() != authority.RankNone {
		t.Fatalf("absent rank -> valid actor with RankNone, got valid=%v rank=%d", a.Valid(), a.Rank())
	}
	owner := query.AuthorityFrom(authn.WithClaims(t.Context(), &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, Rank: rankPtr(0)}))
	if owner.Rank() != authority.RankOwner {
		t.Fatalf("explicit 0 is owner, got %d", owner.Rank())
	}
}

func TestAuthorityFrom_Operator_SuperUser_Impersonation(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	op := query.AuthorityFrom(authn.WithClaims(t.Context(), &tokenclaims.Claims{
		TenantID: tenantA, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, MembershipID: selfMem, Permissions: []string{p.Platform.UsersManage}}))
	if !op.IsPlatformOperator() || op.IsImpersonation() || op.IsSuperUser() {
		t.Fatal("slug-anchored operator flag only")
	}
	// is_platform without the platform slug is not an operator (slug anchor).
	notOp := query.AuthorityFrom(authn.WithClaims(t.Context(), &tokenclaims.Claims{TenantID: tenantA, TenantSlug: "acme", IsPlatform: true, MembershipID: selfMem}))
	if !notOp.Valid() || notOp.IsPlatformOperator() {
		t.Fatal("is_platform without the platform slug must not be an operator")
	}
	su := query.AuthorityFrom(authn.WithClaims(t.Context(), &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, IsSuperUser: true}))
	if !su.IsSuperUser() {
		t.Fatal("super user flag")
	}
	imp := query.AuthorityFrom(authn.WithClaims(t.Context(), &tokenclaims.Claims{
		TenantID: tenantA, MembershipID: selfMem, Rank: rankPtr(0), Permissions: []string{p.Meta.TenantAdmin},
		Act: &tokenclaims.ActClaim{Sub: "op"}}))
	if !imp.IsImpersonation() || imp.Rank() != authority.RankAdmin || imp.IsPlatformOperator() {
		t.Fatalf("impersonation actor: imp=%v rank=%d (want Admin-equivalent whatever the claim)", imp.IsImpersonation(), imp.Rank())
	}
	// An impersonation token carries no rank claim (as minted today): Admin too.
	imp2 := query.AuthorityFrom(authn.WithClaims(t.Context(), &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, Act: &tokenclaims.ActClaim{Sub: "op"}}))
	if imp2.Rank() != authority.RankAdmin {
		t.Fatalf("impersonation without rank claim = %d, want Admin", imp2.Rank())
	}
}

func TestAuthorityFrom_MalformedIDs_ZeroActor(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]*tokenclaims.Claims{
		"bad tenant":      {TenantID: "tenant-1", MembershipID: selfMem, Rank: rankPtr(0)},
		"bad membership":  {TenantID: tenantA, MembershipID: "nope", Rank: rankPtr(0)},
		"empty ids":       {Rank: rankPtr(0)},
		"nil uuid tenant": {TenantID: "00000000-0000-0000-0000-000000000000", MembershipID: selfMem, Rank: rankPtr(0)},
		"padded tenant":   {TenantID: " " + tenantA, MembershipID: selfMem, Rank: rankPtr(0)},
	} {
		a := query.AuthorityFrom(authn.WithClaims(t.Context(), c))
		if a.Valid() || a.Rank() != authority.RankNone {
			t.Errorf("%s: want the zero Actor, got valid=%v rank=%d", name, a.Valid(), a.Rank())
		}
	}
}

const platformTenantID = "0190a000-0000-7000-8000-0000000000bb"

// G2p n1+n3: every actor knows the platform tenant's id, not only platform-slug tokens. The id comes
// from the resolver the composition root installed (the database), never from the token or the request.
func TestAuthorityFrom_EveryActorKnowsThePlatformTenant(t *testing.T) {
	t.Parallel()
	resolver := func(context.Context) tenancy.ID { return platformTenantID }
	cases := map[string]*tokenclaims.Claims{
		"company member":        {TenantID: tenantA, TenantSlug: "acme", MembershipID: selfMem},
		"company super user":    {TenantID: tenantA, TenantSlug: "acme", MembershipID: selfMem, IsSuperUser: true},
		"company impersonation": {TenantID: tenantA, TenantSlug: "acme", MembershipID: selfMem, Act: &tokenclaims.ActClaim{Sub: "op"}},
		"platform operator":     {TenantID: platformTenantID, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, MembershipID: selfMem},
		"platform super user":   {TenantID: platformTenantID, TenantSlug: authn.PlatformTenantSlug, MembershipID: selfMem, IsSuperUser: true},
	}
	for name, c := range cases {
		a := query.AuthorityFrom(authn.WithPlatformTenant(authn.WithClaims(t.Context(), c), resolver))
		if got := a.PlatformTenantID(); got != platformTenantID {
			t.Errorf("%s: platform tenant id = %q, want %q", name, got, platformTenantID)
		}
	}
}

// Without a resolver (or when it knows nothing) the platform-slug token still names its own tenant and
// a company token names none: the safe default is "every tenant is a company".
func TestAuthorityFrom_PlatformTenantFallback(t *testing.T) {
	t.Parallel()
	unknown := func(context.Context) tenancy.ID { return "" }
	company := &tokenclaims.Claims{TenantID: tenantA, TenantSlug: "acme", MembershipID: selfMem}
	platform := &tokenclaims.Claims{TenantID: platformTenantID, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, MembershipID: selfMem}
	// G2q m3: a platform-slug token that is NOT an operator (a platform staff member, IsPlatform false):
	// NewActor's own default (operator tenant) does not apply, so only the authn fallback names the id.
	staff := &tokenclaims.Claims{TenantID: platformTenantID, TenantSlug: authn.PlatformTenantSlug, MembershipID: selfMem}
	for name, ctx := range map[string]context.Context{
		"no resolver":      t.Context(),
		"resolver unknown": authn.WithPlatformTenant(t.Context(), unknown),
	} {
		if got := query.AuthorityFrom(authn.WithClaims(ctx, staff)).PlatformTenantID(); got != platformTenantID {
			t.Errorf("%s: platform staff token platform id = %q, want its own tenant", name, got)
		}
		if got := query.AuthorityFrom(authn.WithClaims(ctx, company)).PlatformTenantID(); got != "" {
			t.Errorf("%s: company token platform id = %q, want empty", name, got)
		}
		if got := query.AuthorityFrom(authn.WithClaims(ctx, platform)).PlatformTenantID(); got != platformTenantID {
			t.Errorf("%s: platform token platform id = %q, want its own tenant", name, got)
		}
	}
}

// G2p n1: a company super user acting in the platform tenant gets the platform rule in production:
// it may not lift a colleague's managed revoke there (that would confer the name). It still can in a
// company, and without the resolver (unknown platform tenant) the platform tenant is treated as a company.
func TestAuthorityFrom_CompanySuperUserInThePlatformTenantGetsThePlatformRule(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	staff := membershipOf(t, platformTenantID, p.Roles.Manage)
	companyStaff := membershipOf(t, tenantA, p.Roles.Manage)
	lift := authority.Overrides{Granted: []authority.Override{}, Revoked: []string{}}
	c := &tokenclaims.Claims{TenantID: tenantA, TenantSlug: "acme", MembershipID: selfMem, IsSuperUser: true}

	withDB := query.AuthorityFrom(authn.WithPlatformTenant(authn.WithClaims(t.Context(), c), func(context.Context) tenancy.ID { return platformTenantID }))
	if err := withDB.MayChangeOverrides(staff, lift); !errors.Is(err, authority.ErrGrantExceedsAuthority) {
		t.Errorf("company super user lifts a managed revoke in the platform tenant: %v, want ErrGrantExceedsAuthority", err)
	}
	if err := withDB.MayChangeOverrides(companyStaff, lift); err != nil {
		t.Errorf("company super user lifts a stale managed revoke in a company: %v, want nil", err)
	}
	unknown := query.AuthorityFrom(authn.WithClaims(t.Context(), c))
	if err := unknown.MayChangeOverrides(staff, lift); err != nil {
		t.Errorf("platform tenant unknown: %v, want the company rule (nil)", err)
	}
}

func membershipOf(t *testing.T, tid, revoked string) authority.Member {
	t.Helper()
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID("0190a000-0000-7000-8000-0000000000cc"), PersonID: person.ID("0190a000-0000-7000-8000-0000000000dd"),
		TenantID: tenancy.ID(tid), Status: membership.StatusActive, JoinedAt: time.Unix(1_700_000_000, 0).UTC(),
		RevokedPermissions: []*permission.Permission{permission.FromConstant(revoked)}})
	out, err := authority.MemberOf(m, nil, time.Unix(1_700_000_100, 0).UTC(), authority.NewPersonState(true, false))
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	return out
}

// The domain actor carries the same decision as a fact (S3): AuthorityFrom computes it with the one rule.
func TestAuthorityFrom_MayManageRolesFollowsPlatformAuthority(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	owner := 0
	for _, tc := range []struct {
		name   string
		claims *tokenclaims.Claims
		want   bool
	}{
		{"company owner", &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, Rank: &owner, Permissions: []string{p.Meta.TenantAdmin}}, false},
		{"company super-admin role", &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, TenantSlug: "acme", Rank: &owner, IsSuperUser: true}, false},
		{"impersonation session", &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, Permissions: []string{p.Meta.TenantAdmin}, Act: &tokenclaims.ActClaim{Sub: "op", SessionID: "s", Reason: "support"}}, true},
		{"platform-tenant owner", &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, Rank: &owner, Permissions: []string{p.Meta.TenantAdmin}}, true},
		{"operator with platform.roles.manage", &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, Permissions: []string{p.Platform.RolesManage}}, true},
		{"platform super user", &tokenclaims.Claims{TenantID: tenantA, MembershipID: selfMem, TenantSlug: authn.PlatformTenantSlug, Rank: &owner, IsSuperUser: true}, true},
	} {
		if got := query.AuthorityFrom(authn.WithClaims(t.Context(), tc.claims)).MayManageRoles(); got != tc.want {
			t.Errorf("%s: MayManageRoles = %v, want %v", tc.name, got, tc.want)
		}
	}
}
