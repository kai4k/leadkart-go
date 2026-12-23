// Package authority is the identity module's single authorization policy for
// authority-changing writes (ADR 0069): rank (who may act on whom), the grant
// ceiling (what may be conferred or removed), approval eligibility, and the
// owner invariants. Pure: no ctx, no I/O, no HTTP. Commands load the facts
// inside their locked transaction and ask; the HTTP port builds the Actor once.
//
// Fail-closed doctrine: the zero value and every unchecked input give the most
// restrictive answer. The zero Actor and the zero Member deny every decision,
// an omitted rank is RankNone, and ids are compared only in canonical form.
package authority

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ActorInput carries the verified facts NewActor validates. TenantID is the
// caller's OWN (claims) tenant, never the request's re-bound scope tenant.
type ActorInput struct {
	MembershipID         memberid.ID
	TenantID             tenancy.ID
	Rank                 *int     // the rank claim; nil (claim absent) is RankNone, never owner
	EffectivePermissions []string // satisfied in the caller's own tenant; a tenant.admin entry is expanded by NewActor
	IsSuperUser          bool
	IsPlatformOperator   bool // slug-anchored, non-impersonation
	IsImpersonation      bool
	// MayManageRoles is the fact that the caller holds LeadKart platform authority over roles
	// (identity.roles.create/update/manage are platform-managed, ADR 0073 addendum): an exempt
	// platform operator, an impersonation session, a super user of the platform tenant. authn
	// computes it with the one decision rule (satisfiesIn); false is the safe default.
	MayManageRoles bool
	// OperatorPersonID is the platform person behind the call when platform staff act: the
	// operator of an impersonation session, or the caller's own person otherwise. authn
	// supplies it for every caller. It is stored for the platform's own trail (the
	// reporting-line history, the author of a credential change) and decided on by the
	// staff credential rule ([Actor.MayManageCredentialsAsStaff]: never one's own person),
	// so NewActor keeps it canonical (lower-case UUID); a value that is not one is dropped,
	// and a rule that needs the person then refuses.
	OperatorPersonID person.ID
	// PlatformTenantID is the id of LeadKart's own tenant, read from the database and supplied by
	// query.AuthorityFrom for every caller (G2p). "Is this the platform tenant?" is decided on the
	// TARGET tenant against this id, never on the actor's kind (G2o B1). Empty is the safe default:
	// every tenant is then treated as a company. A slug-anchored platform operator with no value
	// here is taken to be in its own tenant (a convenience for tests; authn always supplies it).
	PlatformTenantID tenancy.ID
}

// Actor is the authority of the caller performing a write. Carried
// explicitly in every authority-changing command (tdl_canon §4). The zero
// Actor holds no authority: every decision denies.
type Actor struct {
	valid            bool
	membershipID     memberid.ID
	tenantID         tenancy.ID
	rank             Rank
	effective        map[string]struct{}
	superUser        bool
	platformOperator bool
	impersonation    bool
	mayManageRoles   bool
	personID         person.ID  // see ActorInput.OperatorPersonID
	platformTenantID tenancy.ID // canonical, or empty when unknown (see ActorInput.PlatformTenantID)
	// holdUntil is, for a permission the actor holds ONLY through a time-bound
	// override, when that override ends. Set by NarrowedBy from the fresh read;
	// never present on a token-only actor.
	holdUntil map[string]time.Time
}

// NewActor validates in. Both ids are canonicalised (a spelling that does not
// parse is ErrNoAuthority). An impersonation session is Admin-equivalent
// whatever rank it claims (ADR 0069 H2) and never platform or super.
func NewActor(in ActorInput) (Actor, error) {
	mid, err := membership.ParseID(string(in.MembershipID))
	if err != nil {
		return Actor{}, fmt.Errorf("%w: membership id is not a canonical uuid", ErrNoAuthority)
	}
	tid, err := tenant.ParseID(string(in.TenantID))
	if err != nil {
		return Actor{}, fmt.Errorf("%w: tenant id is not a canonical uuid", ErrNoAuthority)
	}
	var pid person.ID
	if c, err := ids.Canonical(string(in.OperatorPersonID)); err == nil {
		pid = person.ID(c) // a value that is no uuid names no person: left empty (fail closed)
	}
	if in.IsImpersonation && (in.IsPlatformOperator || in.IsSuperUser) {
		return Actor{}, fmt.Errorf("%w: an impersonation session carries no platform or super-user authority", ErrNoAuthority)
	}
	rank := RankNone
	if in.Rank != nil {
		rank = ClampRank(*in.Rank)
	}
	if in.IsImpersonation {
		rank = RankAdmin
	}
	ptid := tenancy.ID("")
	switch {
	case in.PlatformTenantID != "":
		if ptid, err = tenant.ParseID(string(in.PlatformTenantID)); err != nil {
			return Actor{}, fmt.Errorf("%w: platform tenant id is not a canonical uuid", ErrNoAuthority)
		}
	case in.IsPlatformOperator:
		// Test convenience only: query.AuthorityFrom always supplies PlatformTenantID for a platform
		// operator (from the database, or the token's own tenant when the lookup is unavailable).
		ptid = tid
	}
	return Actor{valid: true, membershipID: mid, tenantID: tid, rank: rank, effective: effectiveSet(in.EffectivePermissions, in.MayManageRoles),
		mayManageRoles: in.MayManageRoles, platformTenantID: ptid, personID: pid,
		superUser: in.IsSuperUser, platformOperator: in.IsPlatformOperator, impersonation: in.IsImpersonation}, nil
}

// PlatformTenantID is the canonical id of LeadKart's own tenant the actor was built with, or empty when unknown.
func (a Actor) PlatformTenantID() tenancy.ID { return a.platformTenantID }

// OperatorPersonID is the person behind the call (see [ActorInput.OperatorPersonID]), or empty.
func (a Actor) OperatorPersonID() person.ID { return a.personID }

// ActsAsMemberOf reports whether the actor's own membership is a member of tenantID and acts as
// itself there: not platform staff in a foreign company and not an impersonation session. Only
// then is [Actor.MembershipID] a member of that company; otherwise attribution is the operator.
func (a Actor) ActsAsMemberOf(tenantID tenancy.ID) bool {
	return a.valid && !a.impersonation && sameTenant(a.tenantID, tenantID)
}

// Valid reports whether a was built by NewActor (the zero Actor is invalid and denies everything).
func (a Actor) Valid() bool { return a.valid }

// MembershipID is the caller's own membership id (canonical, from claims).
func (a Actor) MembershipID() memberid.ID { return a.membershipID }

// TenantID is the caller's own tenant (canonical, from claims), never the re-bound scope tenant.
func (a Actor) TenantID() tenancy.ID { return a.tenantID }

// IsSuperUser reports whether the caller is a platform super user.
func (a Actor) IsSuperUser() bool { return a.valid && a.superUser }

// IsPlatformOperator reports whether the caller is a slug-anchored, non-impersonation platform operator.
func (a Actor) IsPlatformOperator() bool { return a.valid && a.platformOperator }

// MayManageRoles reports whether the caller holds platform authority over roles
// (create, edit, delete). Every role-writing decision refuses without it.
func (a Actor) MayManageRoles() bool { return a.valid && a.mayManageRoles }

// IsImpersonation reports whether the caller is an impersonation session.
func (a Actor) IsImpersonation() bool { return a.valid && a.impersonation }

// Rank is RankNone for the zero Actor (never "owner"). Every rank comparison
// in this package reads it through here, never the raw field.
func (a Actor) Rank() Rank {
	if !a.valid {
		return RankNone
	}
	return a.rank
}

// holds reports whether the actor has the permission in a tenant it acts on:
// super users hold everything known; an operator exempt for that tenant holds
// everything tenant.admin implies (never platform-reserved names, and never
// tenant.admin itself, which only the ceiling in mayChangePermissions grants);
// everyone else holds their own effective set. It is NOT the grant ceiling
// (see MayChangePermissions): holding tenant.admin does not allow conferring it.
func (a Actor) holds(name string, tenantID tenancy.ID) bool {
	switch {
	case !a.valid || !permission.IsKnown(name):
		return false
	case a.superUser:
		return true
	case a.exemptOperatorIn(tenantID):
		return permission.ImpliedByTenantAdmin(name)
	}
	return a.hasOwn(name)
}

func (a Actor) hasOwn(name string) bool { _, ok := a.effective[name]; return ok }

// effectiveSet is the set of known permission names in names, with every name
// tenant.admin implies added when tenant.admin itself is listed. It is the one
// place the expansion happens (NewActor and NarrowedBy both use it).
//
// The three role-management names are platform authority: unless mayManageRoles, they are
// neither listed nor implied (a company member never holds them, whatever the claim says).
func effectiveSet(names []string, mayManageRoles bool) map[string]struct{} {
	eff := make(map[string]struct{}, len(names))
	for _, n := range names {
		if permission.IsKnown(n) && (mayManageRoles || !permission.IsPlatformManagedRole(n)) {
			eff[n] = struct{}{}
		}
	}
	if _, ok := eff[tenantAdminName()]; ok {
		for _, p := range permission.All() {
			if permission.ImpliedByTenantAdmin(p.Name()) && (mayManageRoles || !permission.IsPlatformManagedRole(p.Name())) {
				eff[p.Name()] = struct{}{}
			}
		}
	}
	return eff
}

// NeedsFreshFacts reports whether a decision inside tenantID must be taken on
// the actor's freshly loaded membership ([Actor.NarrowedBy]) instead of on the
// token alone: every actor except impersonation sessions (a synthetic
// membership; the request gate keeps them alive only while their session is in
// the store, ADR 0069 D2) and the two cross-tenant uses, which are not an act of
// a membership of the target tenant: an operator under the cross-tenant
// exemption (their authority is the platform permission) and a super user acting
// in a tenant other than their own (bounded by the security stamp). A super user
// acting in their OWN tenant (the platform tenant, where they hold the super
// admin role through a real membership) is re-read like anyone else. The zero
// Actor needs nothing: it already denies.
func (a Actor) NeedsFreshFacts(tenantID tenancy.ID) bool {
	if !a.valid || a.impersonation || a.exemptOperatorIn(tenantID) {
		return false
	}
	return !a.superUser || sameTenant(tenantID, a.tenantID)
}

// NarrowedBy returns the actor the policy should decide with once the actor's
// own membership has been read again inside the locked transaction: the MORE
// JUNIOR of the token's rank and fresh.Rank(), and the INTERSECTION of the
// token's effective permissions and freshEffective (the permissions freshly
// resolved from the stored roles and overrides, tenant.admin expanded as in
// NewActor). A token can therefore only ever lose authority relative to the
// stored facts, never gain it.
//
// It returns the zero Actor (which denies everything) when fresh is not valid,
// is not the membership the token names (canonical id and tenant comparison),
// or cannot act (inactive membership, or a person who is suspended, locked
// or deactivated). A super user must still hold a super-admin role:
// the flag in the token is a fact of the membership, so a super user whose role
// was removed is the zero actor. Platform-operator and impersonation flags are
// carried over unchanged; they are not facts of the membership.
//
// freshViaRoles is the union of the permissions of the member's live roles; with
// the member's live overrides it tells which permissions the member holds only
// through a time-bound grant (recorded for [Actor.CapApprovalExpiry]).
func (a Actor) NarrowedBy(fresh Member, freshEffective, freshViaRoles []string) Actor {
	if !a.valid || !fresh.valid || !fresh.active || fresh.id != a.membershipID || !sameTenant(fresh.tenantID, a.tenantID) {
		return Actor{}
	}
	if a.superUser && !fresh.superAdmin {
		return Actor{}
	}
	out := a
	out.rank = max(a.rank, fresh.rank)
	out.effective = make(map[string]struct{}, len(a.effective))
	have := effectiveSet(freshEffective, a.mayManageRoles)
	for n := range a.effective {
		if _, ok := have[n]; ok {
			out.effective[n] = struct{}{}
		}
	}
	out.holdUntil = timeBoundHoldings(fresh, out.effective, effectiveSet(freshViaRoles, a.mayManageRoles), a.mayManageRoles)
	return out
}

// timeBoundHoldings: for every permission in held that the member does not get
// from a role or a permanent grant, the latest time-bound grant that confers it
// (a timed tenant.admin grant confers every name it implies until it ends).
func timeBoundHoldings(fresh Member, held, viaRoles map[string]struct{}, mayManageRoles bool) map[string]time.Time {
	permanent := make(map[string]struct{})
	timed := make(map[string]time.Time)
	for _, g := range fresh.overrides.Granted {
		if g.ExpiresAt.IsZero() {
			permanent[g.Name] = struct{}{}
		} else if g.ExpiresAt.After(timed[g.Name]) {
			timed[g.Name] = g.ExpiresAt
		}
	}
	if _, ok := permanent[tenantAdminName()]; ok {
		for n := range effectiveSet([]string{tenantAdminName()}, mayManageRoles) {
			permanent[n] = struct{}{}
		}
	}
	out := make(map[string]time.Time)
	set := func(n string, until time.Time) {
		_, byRole := viaRoles[n]
		_, always := permanent[n]
		if _, ok := held[n]; !ok || byRole || always {
			return
		}
		if cur, ok := out[n]; !ok || until.After(cur) {
			out[n] = until
		}
	}
	for n, until := range timed {
		set(n, until)
	}
	if until, ok := timed[tenantAdminName()]; ok {
		for n := range effectiveSet([]string{tenantAdminName()}, mayManageRoles) {
			set(n, until)
		}
	}
	return out
}
