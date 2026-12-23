package authn

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
)

// ImportActor is who lands a bulk import's rows in the effective company (bulkimport.Actor, ADR 0080,
// preflight H1): the caller's membership there ([ActorMembershipID]), or, for LeadKart staff importing
// through an impersonation session (their membership is the platform's), the operator person. False
// without claims or when the ids do not parse: the caller answers 401.
func ImportActor(ctx context.Context) (bulkimport.Actor, bool) {
	c, ok := ClaimsFromContext(ctx)
	if !ok || c == nil {
		return bulkimport.Actor{}, false
	}
	if m := ActorMembershipID(ctx); m != "" {
		id, err := uuid.Parse(m)
		return bulkimport.Actor{MembershipID: id}, err == nil
	}
	p, err := uuid.Parse(operatorPerson(c))
	if err != nil || p == uuid.Nil {
		return bulkimport.Actor{}, false
	}
	return bulkimport.Actor{OperatorPersonID: p}, true
}

// ImportCaller is the company a bulk import chunk lands in and its author (bulkimporthttp.Caller): the
// effective company ([EffectiveTenantID]) and [ImportActor]. False when the request carries either
// not: the route answers 401.
func ImportCaller(ctx context.Context) (tenancy.ID, bulkimport.Actor, bool) {
	tid, ok := EffectiveTenantID(ctx)
	if !ok || tid == "" {
		return "", bulkimport.Actor{}, false
	}
	actor, ok := ImportActor(ctx)
	if !ok {
		return "", bulkimport.Actor{}, false
	}
	return tenancy.ID(tid), actor, true
}

// operatorPerson is the platform person behind the call: the operator of an impersonation session
// (the actor claim), else the token's own subject.
func operatorPerson(c *tokenclaims.Claims) string {
	if c.Act != nil && c.Act.Sub != "" {
		return c.Act.Sub
	}
	return c.Subject
}
