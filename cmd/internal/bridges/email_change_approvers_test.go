package bridges

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type fixedHolders struct {
	byTenant map[tenant.ID][]identityadapters.RankedHolder
	asked    [][]string
}

func (f *fixedHolders) ActiveHoldersWithRank(_ context.Context, tenantID tenant.ID, perms []string) ([]identityadapters.RankedHolder, error) {
	f.asked = append(f.asked, perms)
	return f.byTenant[tenantID], nil
}

type platformTenant struct{ t *tenant.Tenant }

func (p platformTenant) GetBySlug(context.Context, slug.Slug) (*tenant.Tenant, error) {
	if p.t == nil {
		return nil, tenant.ErrNotFound
	}
	return p.t, nil
}

type fixedSuperUsers map[tenant.ID][]membership.ID

func (f fixedSuperUsers) ActiveSuperUsers(_ context.Context, tenantID tenant.ID) ([]membership.ID, error) {
	return f[tenantID], nil
}

func newPlatformTenant(t *testing.T) *tenant.Tenant {
	t.Helper()
	s, err := slug.New(platformSlug)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := email.New("platform-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	plat, err := tenant.New(tenant.ID("0190a000-0000-7000-8000-0000000000aa"), s, "LeadKart Pvt Ltd", "LeadKart", addr, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return plat
}

// Re-review RR-M3: in the platform tenant only a super user decides (a company request of a
// staff member, by the credential rule; a staff request of a staff member, by the staff rule),
// so only the super users among the holders are told, never the requester.
func TestEmailChangeApprovers_InThePlatformTenantOnlySuperUsers(t *testing.T) {
	t.Parallel()
	plat := newPlatformTenant(t)
	owner, super, manager, requester := membership.ID("m-owner"), membership.ID("m-super"), membership.ID("m-manager"), membership.ID("m-req")
	holders := &fixedHolders{byTenant: map[tenant.ID][]identityadapters.RankedHolder{plat.ID(): {
		{ID: owner, Rank: 0}, {ID: super, Rank: 1}, {ID: manager, Rank: 10}, {ID: requester, Rank: 1},
	}}}
	b := EmailChangeApprovers{Holders: holders, Tenants: platformTenant{t: plat},
		SuperUsers: fixedSuperUsers{plat.ID(): {super, requester}}}

	got, err := b.CompanyEmailChangeApprovers(t.Context(), plat.ID(), membership.ID("m-staffer"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []membership.ID{super, requester}) {
		t.Fatalf("company approvers of a staff member: %v, want the super users only", got)
	}
	_, got, err = b.StaffEmailChangeApprovers(t.Context(), plat.ID(), requester)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []membership.ID{super}) {
		t.Fatalf("staff approvers of a staff member's request: %v, want the other super users only", got)
	}
	// A company's request (not the platform tenant) is any staff holder's.
	_, got, err = b.StaffEmailChangeApprovers(t.Context(), tenant.ID("0190a000-0000-7000-8000-000000000001"), membership.ID("m-company-owner"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []membership.ID{owner, super, manager, requester}) {
		t.Fatalf("staff approvers of a company owner's request: %v", got)
	}
}

// Only the Administrator tier, strictly above the requester and never the requester, decides
// a company's email-change request (ADR 0078, review ACR-C1): they are the ones told.
func TestEmailChangeApprovers_CompanyAdministratorsAboveTheRequester(t *testing.T) {
	t.Parallel()
	const tid = tenant.ID("0190a000-0000-7000-8000-000000000001")
	owner, admin, hr, requester := membership.ID("m-owner"), membership.ID("m-admin"), membership.ID("m-hr"), membership.ID("m-req")
	holders := &fixedHolders{byTenant: map[tenant.ID][]identityadapters.RankedHolder{tid: {
		{ID: owner, Rank: 0}, {ID: admin, Rank: 10}, {ID: hr, Rank: 20}, {ID: requester, Rank: 10},
	}}}
	b := EmailChangeApprovers{Holders: holders, Tenants: platformTenant{}} // no platform tenant yet
	got, err := b.CompanyEmailChangeApprovers(t.Context(), tid, membership.ID("m-exec"), 50)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []membership.ID{owner, admin, requester}) {
		t.Fatalf("approvers of a member at rank 50: %v", got)
	}
	got, err = b.CompanyEmailChangeApprovers(t.Context(), tid, requester, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []membership.ID{owner}) {
		t.Fatalf("approvers of an administrator: %v (never a peer, never themself)", got)
	}
	p := permission.IdentityPermissions
	if !slices.Contains(holders.asked[0], p.Users.Update) || !slices.Contains(holders.asked[0], p.Meta.TenantAdmin) {
		t.Fatalf("asked for %v", holders.asked[0])
	}
}

// A request only staff decide tells the platform tenant's holders of platform.users.manage.
func TestEmailChangeApprovers_StaffAreThePlatformUsersManagers(t *testing.T) {
	t.Parallel()
	plat := newPlatformTenant(t)
	staff := membership.ID("m-staff")
	holders := &fixedHolders{byTenant: map[tenant.ID][]identityadapters.RankedHolder{plat.ID(): {{ID: staff, Rank: 50}}}}
	tid, got, err := EmailChangeApprovers{Holders: holders, Tenants: platformTenant{t: plat}}.
		StaffEmailChangeApprovers(t.Context(), tenant.ID("0190a000-0000-7000-8000-000000000001"), membership.ID("m-owner"))
	if err != nil {
		t.Fatal(err)
	}
	if tid != plat.ID() || !slices.Equal(got, []membership.ID{staff}) {
		t.Fatalf("staff approvers: %s %v", tid, got)
	}
	if !slices.Equal(holders.asked[0], []string{permission.IdentityPermissions.Platform.UsersManage}) {
		t.Fatalf("asked for %v", holders.asked[0])
	}
}
