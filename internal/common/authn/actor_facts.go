package authn

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ActorFacts are the facts about the caller that the verified CLAIMS on ctx establish. Identity
// builds its authority.Actor from them (identity/app/query.AuthorityFrom); authn holds the rules that
// read the claims, so nothing here is identity's domain type.
type ActorFacts struct {
	// Valid is false when the claims cannot make an actor: an id that is no canonical uuid, or an
	// impersonation session that carries platform or super-user authority. Fail closed: no authority.
	Valid                bool
	MembershipID         string
	TenantID             string
	Rank                 *int // nil: the claim is absent, which is no authority, never owner
	EffectivePermissions []string
	IsSuperUser          bool
	IsPlatformOperator   bool
	IsImpersonation      bool
	// MayManageRoles: the caller satisfies a role-management name in its own tenant through platform
	// authority (ADR 0073 addendum); the three names share one rule, so any of them proves it.
	MayManageRoles bool
	// OperatorPersonID is the platform person behind the call: the operator of an impersonation
	// session (the actor claim), else the token's own subject.
	OperatorPersonID string
	// PlatformTenantID is the platform tenant's id as every caller knows it (from the database), so
	// "the target is the platform tenant" is decided the same way for an operator, a super user and
	// an impersonation session, whichever tenant its token names (G2o B1, G2p n1).
	PlatformTenantID tenancy.ID
}

// FactsFrom reads the caller's [ActorFacts] from the claims on ctx. It never reads the tenancy
// context: under X-Tenant-Id or path re-binding that tenant is the SCOPE tenant, while the actor's home
// tenant, rank and effective permissions are the caller's own. ok is false without claims.
func FactsFrom(ctx context.Context) (ActorFacts, bool) {
	c, ok := ClaimsFromContext(ctx)
	if !ok || c == nil {
		return ActorFacts{}, false
	}
	own := tenancy.ID(c.TenantID)
	p := permission.IdentityPermissions.Roles
	_, midErr := ids.Canonical(c.MembershipID)
	_, tidErr := ids.Canonical(c.TenantID)
	isOperator := IsPlatformOperator(c)
	return ActorFacts{
		Valid:                midErr == nil && tidErr == nil && (!c.IsImpersonation() || (!isOperator && !c.IsSuperUser)),
		MembershipID:         c.MembershipID,
		TenantID:             c.TenantID,
		Rank:                 c.Rank,
		EffectivePermissions: EffectivePermissions(c),
		IsSuperUser:          c.IsSuperUser,
		IsPlatformOperator:   isOperator,
		IsImpersonation:      c.IsImpersonation(),
		MayManageRoles:       satisfiesIn(c, own, p.Update) || satisfiesIn(c, own, p.Create) || satisfiesIn(c, own, p.Manage),
		OperatorPersonID:     operatorPerson(c),
		PlatformTenantID:     platformTenantFor(ctx, c.TenantID, c.TenantSlug),
	}, true
}

// EffectiveRank is the caller's seniority as the authority policy reads it (0 owner ... 99 none):
// an absent or out-of-range claim and an invalid actor are 99, an impersonation session is
// Admin-equivalent (the tier's rank) whatever it claims (ADR 0069 H2).
func (f ActorFacts) EffectiveRank() int {
	switch {
	case !f.Valid:
		return noRank
	case f.IsImpersonation:
		return permission.AdminTierRank
	case f.Rank == nil || *f.Rank < 0 || *f.Rank > noRank:
		return noRank
	}
	return *f.Rank
}

// noRank is authority.RankNone: no authority (a test in identity pins them together).
const noRank = 99
