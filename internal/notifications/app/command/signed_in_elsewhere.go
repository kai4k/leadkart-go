package command

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// SignedInElsewhere is who is told that a member's login signed in on another device and ended
// the session it had (one device per login, ADR 0079 amendment fix round 1, I1): the person's
// name and the members of that same company to tell. Empty Tell tells nobody.
type SignedInElsewhere struct {
	Name string
	Tell []membership.ID
}

// SignedInElsewhereResolver names who in company in is told that member (personID's membership
// there) signed in on another device. Notifications cannot read the identity schema, so the
// composition root binds this to Identity reads (the approver resolver precedent).
type SignedInElsewhereResolver interface {
	// SignedInElsewhere answers, while member is still current in company in (Active or Inactive,
	// never Left), its members who may switch off or mark a member as left
	// (identity.users.deactivate) and the member's Active reporting manager, never the member.
	SignedInElsewhere(ctx context.Context, personID uuid.UUID, in tenant.ID, member membership.ID) (SignedInElsewhere, error)
}
