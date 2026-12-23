package authority

import (
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"slices"
	"testing"
	"time"
)

// The kernel's admin-tier rank is the role hierarchy's Admin level; authn reads the kernel copy.
func TestAdminTierRankMatchesRankAdmin(t *testing.T) {
	t.Parallel()
	if permission.AdminTierRank != int(RankAdmin) {
		t.Fatalf("permission.AdminTierRank = %d, RankAdmin = %d", permission.AdminTierRank, RankAdmin)
	}
	if got := permission.MayHoldAtClaim(nil, permission.IdentityPermissions.Users.Create); got {
		t.Fatal("an absent rank claim must not hold an admin-tier-only name")
	}
}

// Hierarchy round 4, I2: the actor the policy decides with is narrowed by the
// actor's freshly loaded membership. These tests pin the rule itself (more
// junior rank, intersection of permissions, deny on a missing / foreign /
// inactive membership) and which actors need it at all.

const freshMemberID = "0190a000-0000-7000-8000-0000000000a1"

var freshNow = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

func freshRole(n int, tid tenancy.ID, level int, sys bool) *role.Role {
	name := fmt.Sprintf("Fresh Role %d", n)
	if sys && level == 0 {
		name = role.SystemRoles.Tenant.CompanyOwner
	}
	return role.UnmarshalFromDB(role.Snapshot{ID: role.ID(fmt.Sprintf("0190a000-0000-7000-8000-%012d", 900+n)), TenantID: tid,
		Name: name, IsSystemDefault: sys, HierarchyLevel: level, IsActive: true})
}

func freshMemberOf(t *testing.T, id memberid.ID, tid tenancy.ID, status membership.Status, state PersonState, roles ...*role.Role) Member {
	t.Helper()
	ids := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		ids = append(ids, r.ID())
	}
	m := membership.UnmarshalFromDB(membership.Snapshot{ID: id, PersonID: person.ID("0190a000-0000-7000-8000-0000000000b1"),
		TenantID: tid, Status: status, JoinedAt: freshNow, RoleAssignments: ids})
	out, err := MemberOf(m, roles, freshNow, state)
	if err != nil {
		t.Fatalf("MemberOf: %v", err)
	}
	return out
}

func canAct() PersonState { return NewPersonState(true, false) }

func tokenActor(t *testing.T, rank Rank, perms ...string) Actor {
	t.Helper()
	r := rank.Int()
	return newActorT(t, ActorInput{MembershipID: freshMemberID, TenantID: tenantOne, Rank: &r, EffectivePermissions: perms})
}

func TestNarrowedBy_RankIsTheMoreJuniorOfTokenAndFresh(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		token Rank
		fresh int // role level held now; -1 = no role
		want  Rank
	}{
		"token owner, fresh admin: demoted to admin":         {RankOwner, 10, RankAdmin},
		"token owner, fresh owner: unchanged":                {RankOwner, 0, RankOwner},
		"token admin, fresh manager: demoted":                {RankAdmin, 20, RankManager},
		"token admin, fresh no role: demoted to none":        {RankAdmin, -1, RankNone},
		"token manager, fresh admin: promoted, NOT honoured": {RankManager, 10, RankManager},
		"token none, fresh owner: never gains":               {RankNone, 0, RankNone},
		"equal rank":                                         {RankTeamLead, 30, RankTeamLead},
	} {
		var roles []*role.Role
		if c.fresh >= 0 {
			roles = append(roles, freshRole(1, tenantOne, c.fresh, c.fresh == 0))
		}
		fresh := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, canAct(), roles...)
		got := tokenActor(t, c.token).NarrowedBy(fresh, nil, nil)
		if !got.Valid() || got.Rank() != c.want {
			t.Errorf("%s: rank = %d (valid %v), want %d", name, got.Rank(), got.Valid(), c.want)
		}
	}
}

func TestNarrowedBy_PermissionsAreTheIntersection(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	fresh := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, canAct())
	tok := tokenActor(t, RankManager, p.Crm.Leads.Read, p.Crm.Leads.Manage, p.Users.View)
	got := tok.NarrowedBy(fresh, []string{p.Crm.Leads.Read, p.Users.View, p.Crm.Leads.Assign}, nil)
	for name, c := range map[string]struct {
		perm string
		want bool
	}{
		"in both":                   {p.Crm.Leads.Read, true},
		"in both (second)":          {p.Users.View, true},
		"token only: revoked since": {p.Crm.Leads.Manage, false},
		"fresh only: granted since": {p.Crm.Leads.Assign, false},
		"in neither":                {p.Roles.Manage, false},
		"unknown name never held":   {"not.a.permission", false},
		"empty name never held":     {"", false},
	} {
		if got.hasOwn(c.perm) != c.want {
			t.Errorf("%s: hasOwn(%q) = %v, want %v", name, c.perm, !c.want, c.want)
		}
	}
	// An empty fresh set removes everything.
	if none := tok.NarrowedBy(fresh, nil, nil); none.hasOwn(p.Crm.Leads.Read) {
		t.Error("empty fresh set kept a token permission")
	}
}

func TestNarrowedBy_TenantAdminIsExpandedOnBothSides(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	fresh := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, canAct())
	admin := tokenActor(t, RankAdmin, p.Meta.TenantAdmin)
	// Fresh still has tenant.admin: every implied name survives.
	if got := admin.NarrowedBy(fresh, []string{p.Meta.TenantAdmin}, nil); !got.hasOwn(p.Crm.Leads.ReadAll) || !got.hasOwn(p.Meta.TenantAdmin) {
		t.Error("tenant.admin on both sides lost an implied permission")
	}
	// Fresh lost tenant.admin but still holds one implied name individually: only that one survives.
	got := admin.NarrowedBy(fresh, []string{p.Crm.Leads.ReadAll}, nil)
	if got.hasOwn(p.Meta.TenantAdmin) || got.hasOwn(p.Users.Create) || !got.hasOwn(p.Crm.Leads.ReadAll) {
		t.Error("a revoked tenant.admin kept its implied permissions")
	}
	// The token had no tenant.admin; fresh gained it: nothing is gained.
	plain := tokenActor(t, RankAdmin, p.Crm.Leads.Read)
	if got := plain.NarrowedBy(fresh, []string{p.Meta.TenantAdmin}, nil); got.hasOwn(p.Users.Create) || got.hasOwn(p.Meta.TenantAdmin) {
		t.Error("a token gained permissions the fresh facts hold")
	}
}

func TestNarrowedBy_DeniesWhenTheFreshMembershipCannotActForThisToken(t *testing.T) {
	t.Parallel()
	owner := freshRole(1, tenantOne, 0, true)
	ok := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, canAct(), owner)
	other := freshMemberOf(t, "0190a000-0000-7000-8000-0000000000a2", tenantOne, membership.StatusActive, canAct(), owner)
	foreign := freshMemberOf(t, freshMemberID, tenantTwo, membership.StatusActive, canAct(), freshRole(2, tenantTwo, 0, true))
	inactive := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusInactive, canAct(), owner)
	suspended := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, NewPersonState(true, true), owner)
	deactivatedPerson := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, NewPersonState(false, false), owner)
	unknownPerson := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, PersonState{}, owner)

	admin := permission.IdentityPermissions.Meta.TenantAdmin
	tok := tokenActor(t, RankOwner, admin)
	if !tok.NarrowedBy(ok, []string{admin}, nil).Valid() {
		t.Fatal("sanity: the matching active membership must keep the actor valid")
	}
	for name, fresh := range map[string]Member{
		"zero member":               {},
		"another membership":        other,
		"same id in another tenant": foreign,
		"inactive membership":       inactive,
		"globally suspended person": suspended,
		"deactivated person":        deactivatedPerson,
		"person state not loaded":   unknownPerson,
	} {
		if got := tok.NarrowedBy(fresh, []string{admin}, nil); got.Valid() {
			t.Errorf("%s: actor stays valid, want the zero actor", name)
		}
	}
	if (Actor{}).NarrowedBy(ok, nil, nil).Valid() {
		t.Error("the zero actor became valid")
	}
}

func TestNarrowedBy_KeepsTheFlagsThatAreNotMembershipFacts(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	fresh := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, canAct())
	op := newActorT(t, ActorInput{MembershipID: freshMemberID, TenantID: tenantOne, IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.UsersManage}})
	got := op.NarrowedBy(fresh, []string{p.Platform.UsersManage}, nil)
	if !got.IsPlatformOperator() || got.IsSuperUser() || got.IsImpersonation() || got.MembershipID() != op.MembershipID() || got.TenantID() != op.TenantID() {
		t.Errorf("flags or identity changed: %+v", got)
	}
	// A narrowed operator that lost its platform permission is no longer exempt anywhere.
	if lost := op.NarrowedBy(fresh, nil, nil); lost.exemptOperatorIn(tenantTwo) {
		t.Error("an operator whose platform permission is gone is still exempt")
	}
}

func TestNeedsFreshFacts(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	r := RankAdmin.Int()
	mk := func(in ActorInput) Actor {
		in.MembershipID, in.TenantID, in.Rank = freshMemberID, tenantOne, &r
		return newActorT(t, in)
	}
	opManage := []string{p.Platform.UsersManage}
	for name, c := range map[string]struct {
		actor  Actor
		tenant tenancy.ID
		want   bool
	}{
		"ordinary member, own tenant":                      {mk(ActorInput{}), tenantOne, true},
		"ordinary member, another tenant":                  {mk(ActorInput{}), tenantTwo, true},
		"super user, own tenant (re-read)":                 {mk(ActorInput{IsSuperUser: true}), tenantOne, true},
		"super user, another tenant (bounded by stamp)":    {mk(ActorInput{IsSuperUser: true}), tenantTwo, false},
		"super user, tenant id that does not canonicalise": {mk(ActorInput{IsSuperUser: true}), "garbage", false},
		"impersonation session":                            {mk(ActorInput{IsImpersonation: true}), tenantOne, false},
		"exempt operator in another tenant":                {mk(ActorInput{IsPlatformOperator: true, EffectivePermissions: opManage}), tenantTwo, false},
		"operator in its OWN tenant follows rank":          {mk(ActorInput{IsPlatformOperator: true, EffectivePermissions: opManage}), tenantOne, true},
		"operator without the exemption permission":        {mk(ActorInput{IsPlatformOperator: true, EffectivePermissions: []string{p.Platform.TenantsView}}), tenantTwo, true},
		"operator, tenant id that does not canonicalise":   {mk(ActorInput{IsPlatformOperator: true, EffectivePermissions: opManage}), "garbage", true},
		"zero actor": {Actor{}, tenantOne, false},
	} {
		if got := c.actor.NeedsFreshFacts(c.tenant); got != c.want {
			t.Errorf("%s: NeedsFreshFacts = %v, want %v", name, got, c.want)
		}
	}
}

// A super user acting in their own tenant is decided on the stored membership: the
// super-admin role must still be held (the token's flag is a fact of the membership).
func TestNarrowedBy_ASuperUserMustStillHoldTheSuperAdminRole(t *testing.T) {
	t.Parallel()
	superRole := role.UnmarshalFromDB(role.Snapshot{ID: role.ID("0190a000-0000-7000-8000-000000000990"), TenantID: tenantOne,
		Name: "Super Admin", IsSystemDefault: true, IsSuperAdmin: true, HierarchyLevel: 0, IsActive: true})
	plain := freshRole(1, tenantOne, 10, false)
	r := RankOwner.Int()
	super := newActorT(t, ActorInput{MembershipID: freshMemberID, TenantID: tenantOne, Rank: &r, IsSuperUser: true})

	holds := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, canAct(), superRole)
	if got := super.NarrowedBy(holds, nil, nil); !got.Valid() || !got.IsSuperUser() {
		t.Errorf("a super admin who still holds the role: valid=%v super=%v, want a valid super user", got.Valid(), got.IsSuperUser())
	}
	lost := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, canAct(), plain)
	if got := super.NarrowedBy(lost, nil, nil); got.Valid() {
		t.Error("a super user whose super-admin role was removed still acts")
	}
	deleted := role.UnmarshalFromDB(role.Snapshot{ID: superRole.ID(), TenantID: tenantOne, Name: "Super Admin", IsSuperAdmin: true})
	gone := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusActive, canAct(), deleted)
	if got := super.NarrowedBy(gone, nil, nil); got.Valid() {
		t.Error("a super user whose super-admin role was deleted still acts")
	}
	inactive := freshMemberOf(t, freshMemberID, tenantOne, membership.StatusInactive, canAct(), superRole)
	if got := super.NarrowedBy(inactive, nil, nil); got.Valid() {
		t.Error("a deactivated super user still acts")
	}
	// An ordinary actor never needs the role.
	ordinary := tokenActor(t, RankAdmin)
	if got := ordinary.NarrowedBy(lost, nil, nil); !got.Valid() {
		t.Error("the super-admin requirement leaked onto an ordinary actor")
	}
}

var eqT = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func ov(g []Override, r ...string) Overrides { return Overrides{Granted: g, Revoked: r} }

// Equal compares SETS in both directions: equal only when every granted name
// (with its expiry) and every revoked name appears on both sides, however often
// a name is listed. The regression: {"granted":["a","a"]} against a member
// holding {a, b} looked equal (same length, every entry of one side present in
// the other), so nothing was written and the member kept b.
func TestOverridesEqual_IsSetEqualityBothWays(t *testing.T) {
	t.Parallel()
	a, b := Override{Name: "a"}, Override{Name: "b"}
	for _, tc := range []struct {
		name  string
		x, y  Overrides
		equal bool
	}{
		{"identical", ov([]Override{a, b}, "r"), ov([]Override{b, a}, "r"), true},
		{"both empty", ov(nil), ov([]Override{}), true},
		{"duplicate entry against a different second name", ov([]Override{a, a}), ov([]Override{a, b}), false},
		{"duplicate entry, reversed", ov([]Override{a, b}), ov([]Override{a, a}), false},
		{"duplicates collapse to the same set", ov([]Override{a, a}), ov([]Override{a}), true},
		{"granted subset", ov([]Override{a}), ov([]Override{a, b}), false},
		{"granted superset", ov([]Override{a, b}), ov([]Override{a}), false},
		{"same length, different names", ov([]Override{a, b}), ov([]Override{a, {Name: "c"}}), false},
		{"revoked subset", ov(nil, "r"), ov(nil, "r", "s"), false},
		{"revoked superset", ov(nil, "r", "s"), ov(nil, "r"), false},
		{"revoked duplicate against a different second name", ov(nil, "r", "r"), ov(nil, "r", "s"), false},
		{"revoked duplicates collapse", ov(nil, "r", "r"), ov(nil, "r"), true},
		{"expiry differs", ov([]Override{{Name: "a", ExpiresAt: eqT}}), ov([]Override{{Name: "a", ExpiresAt: eqT.Add(time.Hour)}}), false},
		{"timed against permanent", ov([]Override{{Name: "a", ExpiresAt: eqT}}), ov([]Override{a}), false},
		{"same expiry, different location", ov([]Override{{Name: "a", ExpiresAt: eqT}}), ov([]Override{{Name: "a", ExpiresAt: eqT.In(time.FixedZone("x", 3600))}}), true},
		{"granted vs revoked are different lists", ov([]Override{a}), ov(nil, "a"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.x.Equal(tc.y); got != tc.equal {
				t.Errorf("x.Equal(y) = %v, want %v", got, tc.equal)
			}
			if got := tc.y.Equal(tc.x); got != tc.equal {
				t.Errorf("y.Equal(x) = %v, want %v (Equal must be symmetric)", got, tc.equal)
			}
		})
	}
}

// laterThan / conferredByOverrides: only a LONGER grant, a new grant or an
// un-revoke confers anything. An unchanged timed grant confers nothing, so an
// actor who holds the name only until a date may leave it as it is; extending
// it, or making it permanent, is conferring.
func TestConferredByOverrides_OnlyLongerGrantsConfer(t *testing.T) {
	t.Parallel()
	later := eqT.Add(time.Hour)
	for _, tc := range []struct {
		name          string
		before, after Overrides
		want          []string
	}{
		{"unchanged timed grant", ov([]Override{{Name: "x", ExpiresAt: eqT}}), ov([]Override{{Name: "x", ExpiresAt: eqT}}), nil},
		{"unchanged permanent grant", ov([]Override{{Name: "x"}}), ov([]Override{{Name: "x"}}), nil},
		{"extended expiry", ov([]Override{{Name: "x", ExpiresAt: eqT}}), ov([]Override{{Name: "x", ExpiresAt: later}}), []string{"x"}},
		{"shortened expiry", ov([]Override{{Name: "x", ExpiresAt: later}}), ov([]Override{{Name: "x", ExpiresAt: eqT}}), nil},
		{"timed made permanent", ov([]Override{{Name: "x", ExpiresAt: eqT}}), ov([]Override{{Name: "x"}}), []string{"x"}},
		{"permanent made timed", ov([]Override{{Name: "x"}}), ov([]Override{{Name: "x", ExpiresAt: eqT}}), nil},
		{"new grant", ov(nil), ov([]Override{{Name: "x"}}), []string{"x"}},
		{"un-revoke", ov(nil, "x"), ov(nil), []string{"x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := conferredByOverrides(tc.before, tc.after)
			if !slices.Equal(got, tc.want) {
				t.Errorf("conferred = %v, want %v", got, tc.want)
			}
		})
	}
}

// Through the policy: an actor who holds X only until a date can keep a member's
// UNCHANGED X grant (a re-save of the same overrides) but cannot extend it.
func TestMayChangeOverrides_AnUnchangedGrantNeedsNoDurableHolding(t *testing.T) {
	t.Parallel()
	actor := tokenActor(t, RankManager, "crm.leads.read")
	actor.holdUntil = map[string]time.Time{"crm.leads.read": eqT.Add(24 * time.Hour)}
	before := ov([]Override{{Name: "crm.leads.read", ExpiresAt: eqT}})

	same := ov([]Override{{Name: "crm.leads.read", ExpiresAt: eqT}})
	if err := actor.mayConfer(conferredByOverrides(before, same)); err != nil {
		t.Fatalf("keeping an unchanged grant was refused: %v", err)
	}
	longer := ov([]Override{{Name: "crm.leads.read", ExpiresAt: eqT.Add(time.Hour)}})
	if err := actor.mayConfer(conferredByOverrides(before, longer)); err == nil {
		t.Fatal("extending a grant the actor holds only time-bound was allowed")
	}
}

// ADR 0069 D4/D8: an approval is BOUNDED (capped at the approver's own date) for a
// name the requester does not have revoked, but a name on the requester's REVOKED
// list is an un-revoke, which is conferral through the overrides path and is
// REFUSED when the approver holds the name only until a date: the receiver would
// keep it after the approver's grant ended.
func TestApproval_RevokedNameHeldOnlyTimeBoundIsRefusedNotCapped(t *testing.T) {
	t.Parallel()
	const name = "crm.leads.read"
	until := eqT.Add(24 * time.Hour)
	actor := tokenActor(t, RankManager, name) // a manager must hold what it approves
	actor.holdUntil = map[string]time.Time{name: until}

	// not revoked: the approval's expiry is capped at the approver's grant
	wanted := eqT.Add(30 * 24 * time.Hour)
	if got := actor.CapApprovalExpiry(Member{valid: true, tenantID: tenantOne}, name, wanted); !got.Equal(until) {
		t.Errorf("cap = %v, want the approver's own end %v", got, until)
	}

	// revoked: the same grant is an un-revoke, and conferring it needs a durable hold
	before := ov(nil, name)
	after := ov([]Override{{Name: name, ExpiresAt: until}})
	if err := actor.mayConfer(conferredByOverrides(before, after)); err == nil {
		t.Fatal("un-revoking a name the approver holds only time-bound was allowed")
	}
	// a durable holder may
	durable := tokenActor(t, RankAdmin, name)
	if err := durable.mayConfer(conferredByOverrides(before, after)); err != nil {
		t.Fatalf("a durable holder was refused: %v", err)
	}
}
