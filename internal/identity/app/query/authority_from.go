package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// AuthorityFrom builds the caller's authority.Actor from the verified CLAIMS on
// ctx (ADR 0069), through authn's [authn.FactsFrom]. It never reads the tenancy
// context: under X-Tenant-Id or path re-binding that tenant is the SCOPE tenant,
// while the actor's home tenant, rank and effective permissions are the caller's
// own (the policy compares the actor's home tenant with the target's to decide
// the operator exemption).
//
// An absent rank claim reaches the policy as nil, i.e. RankNone (no authority),
// never as 0 (owner). Fail closed: without claims, or when the actor cannot be
// built (malformed ids, impersonation with platform authority), it returns the
// zero Actor, which denies every decision.
func AuthorityFrom(ctx context.Context) authority.Actor {
	f, ok := authn.FactsFrom(ctx)
	if !ok {
		return authority.Actor{}
	}
	a, err := authority.NewActor(authority.ActorInput{
		MembershipID:         memberid.ID(f.MembershipID),
		TenantID:             tenancy.ID(f.TenantID),
		Rank:                 f.Rank,
		EffectivePermissions: f.EffectivePermissions,
		IsSuperUser:          f.IsSuperUser,
		IsPlatformOperator:   f.IsPlatformOperator,
		IsImpersonation:      f.IsImpersonation,
		MayManageRoles:       f.MayManageRoles,
		OperatorPersonID:     person.ID(f.OperatorPersonID),
		PlatformTenantID:     f.PlatformTenantID,
	})
	if err != nil {
		return authority.Actor{}
	}
	return a
}
