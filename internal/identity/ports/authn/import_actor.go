package authn

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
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
	p, err := uuid.Parse(operatorPerson(c).String())
	if err != nil || p == uuid.Nil {
		return bulkimport.Actor{}, false
	}
	return bulkimport.Actor{OperatorPersonID: p}, true
}
