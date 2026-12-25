package query_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/redis/go-redis/v9"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// newHybridCacheForTest returns a miniredis-backed HybridCache for handler tests.
func newHybridCacheForTest(t *testing.T) *cache.HybridCache {
	t.Helper()
	store := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{
		L1MaxItems: 1000,
		L2:         cli,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(hc.Close)
	return hc
}

// ----- CachedGetCapabilitiesHandler ----------------------------------------

func TestCachedGetCapabilities_FactoryHydratesAndCachesView(t *testing.T) {
	t.Parallel()
	p := newPerson(t)
	m := newMembership(t, testMembershipID, p.ID(), testTenantID)
	persons := persontest.NewFakeRepository()
	if err := persons.Add(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	roles := roletest.NewFakeRepository()
	admin := role.UnmarshalFromDB(role.Snapshot{ID: testRoleID, TenantID: testTenantID, Name: "Super Admin", IsSuperAdmin: true, IsActive: true})
	if err := roles.Add(t.Context(), admin); err != nil {
		t.Fatal(err)
	}
	if err := mems.UpdateByID(t.Context(), testTenantID, m.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.AssignRole(admin.ID(), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	inner := query.NewGetCapabilitiesHandler(persons, mems, roles)

	hc := newHybridCacheForTest(t)
	h := query.NewCachedGetCapabilitiesHandler(inner, hc, mems)

	q := query.GetCapabilitiesQuery{
		PersonID:      p.ID(),
		MembershipID:  m.ID(),
		TenantID:      testTenantID,
		SecurityStamp: "stamp-A",
	}
	got, err := h.Handle(t.Context(), q)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if diff := cmp.Diff(query.CapabilitiesView{
		Email:     testEmail,
		FirstName: "Alice",
		LastName:  "Liddell",
		Roles:     []query.CapabilityRoleView{{ID: admin.ID().String(), Name: admin.Name(), IsSuperAdmin: true}},
	}, got, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("view (-want +got)\n%s", diff)
	}

	// The data changes under the same stamp: the cached view is served; a rotated
	// stamp is the invalidation (ADR 0042).
	if err := mems.UpdateByID(t.Context(), testTenantID, m.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.RevokeRole(admin.ID(), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	hc.L1.Wait()
	got2, err := h.Handle(t.Context(), q)
	if err != nil {
		t.Fatalf("Handle 2: %v", err)
	}
	if diff := cmp.Diff(got, got2); diff != "" {
		t.Errorf("cached view drift (-first +second)\n%s", diff)
	}
	q.SecurityStamp = "stamp-B"
	fresh, err := h.Handle(t.Context(), q)
	if err != nil {
		t.Fatalf("Handle 3: %v", err)
	}
	if len(fresh.Roles) != 0 {
		t.Errorf("new stamp served the old roles: %+v", fresh.Roles)
	}
}

func TestCachedGetCapabilities_FactoryMembershipNotFound_Surfaces(t *testing.T) {
	t.Parallel()
	persons := persontest.NewFakeRepository()
	mems := membershiptest.NewFakeRepository()
	roles := roletest.NewFakeRepository()
	inner := query.NewGetCapabilitiesHandler(persons, mems, roles)

	hc := newHybridCacheForTest(t)
	h := query.NewCachedGetCapabilitiesHandler(inner, hc, mems)
	_, err := h.Handle(t.Context(), query.GetCapabilitiesQuery{
		PersonID:      testPersonID,
		MembershipID:  testMembershipID,
		TenantID:      testTenantID,
		SecurityStamp: "stamp-A",
	})
	if !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("err = %v, want membership.ErrNotFound", err)
	}
}

// companyLister answers fixed companies for one person, every login with the stamp "stamp".
type companyLister struct {
	who       person.ID
	companies []signin.Company
}

func (l companyLister) ListSignInCompanies(_ context.Context, id person.ID) ([]query.StampedCompany, error) {
	if id != l.who {
		return nil, nil
	}
	out := make([]query.StampedCompany, len(l.companies))
	for i, c := range l.companies {
		out[i] = query.StampedCompany{Company: c, Stamp: "stamp"}
	}
	return out, nil
}

// sessionReader answers fixed refresh families by id.
type sessionReader map[refreshtoken.FamilyID]*refreshtoken.Family

func (r sessionReader) GetByID(_ context.Context, id refreshtoken.FamilyID) (*refreshtoken.Family, error) {
	if f, ok := r[id]; ok {
		return f, nil
	}
	return nil, refreshtoken.ErrNotFound
}

func provenFamily(t *testing.T, who person.ID, proven ...refreshtoken.Proof) *refreshtoken.Family {
	t.Helper()
	first, err := refreshtoken.NewTokenHash(strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	f, err := refreshtoken.NewFamilyWithProof(refreshtoken.FamilyID("0190a000-0000-7000-8000-0000000000f1"), refreshtoken.TokenID(ids.NewV7().String()), who,
		tenancy.ID("t-alpha"), "web", first, time.Hour, proven, time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// ADR 0079 and its amendment: the companies a signed-in person may switch to are the ones they
// are Active in whose members may sign in now and whose login the session's sign-in proved, its
// stamp unchanged since, in the lister's order (by name); a suspended company is not offered.
func TestCapabilities_Companies(t *testing.T) {
	t.Parallel()
	who := person.ID("0190a000-0000-7000-8000-0000000000c1")
	lister := companyLister{who: who, companies: []signin.Company{
		{MembershipID: "m-alpha", TenantID: "t-alpha", DisplayName: "alpha labs", TenantStatus: tenant.StatusActive},
		{MembershipID: "m-beta", TenantID: "t-beta", DisplayName: "Beta", TenantStatus: tenant.StatusSuspended},
		{MembershipID: "m-gamma", TenantID: "t-gamma", DisplayName: "Gamma", TenantStatus: tenant.StatusActive},
		{MembershipID: "m-reset", TenantID: "t-reset", DisplayName: "Reset since", TenantStatus: tenant.StatusActive},
		{MembershipID: "m-zeta", TenantID: "t-zeta", DisplayName: "Zeta Pharma", TenantStatus: tenant.StatusActive},
	}}
	session := provenFamily(t, who,
		// The session is in alpha: a role change there since rotated its stamp (review T15 M3),
		// and the session's own company is still listed.
		refreshtoken.Proof{MembershipID: "m-alpha", Stamp: "stamp-before-a-role-change"},
		refreshtoken.Proof{MembershipID: "m-beta", Stamp: "stamp"},
		refreshtoken.Proof{MembershipID: "m-reset", Stamp: "stamp-before-reset"},
		refreshtoken.Proof{MembershipID: "m-zeta", Stamp: "stamp"},
	)
	sessions := sessionReader{session.ID(): session}
	got, err := query.NewGetMyCompaniesHandler(lister, sessions).Handle(t.Context(), query.GetMyCompaniesQuery{PersonID: who, Session: session.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].MembershipID != "m-alpha" || got[1].MembershipID != "m-zeta" {
		t.Fatalf("companies %+v, want alpha labs then Zeta Pharma (gamma never proven, reset stale, beta suspended)", got)
	}
	for name, c := range map[string]struct {
		who     person.ID
		session refreshtoken.FamilyID
	}{
		"a person in no company": {person.ID("0190a000-0000-7000-8000-0000000000c2"), session.ID()},
		"a session gone":         {who, refreshtoken.FamilyID("0190a000-0000-7000-8000-0000000000f2")},
	} {
		none, err := query.NewGetMyCompaniesHandler(lister, sessions).Handle(t.Context(), query.GetMyCompaniesQuery{PersonID: c.who, Session: c.session})
		if err != nil || none == nil || len(none) != 0 {
			t.Fatalf("%s: %#v %v, want an empty, non-nil list", name, none, err)
		}
	}
}
