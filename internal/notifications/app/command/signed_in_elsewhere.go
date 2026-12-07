package command

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// SignedInElsewhere is who is told that a person signed in to another company (owner decision 4,
// 2026-12-08): the person's name and, for each other company where their membership is still
// current (Active or Inactive, never Left), that membership and the members to tell.
type SignedInElsewhere struct {
	Name      string
	Companies []ElsewhereCompany
}

// ElsewhereCompany is one company that still has the person: their membership there (the member
// the notice opens in Team) and the members told, never the person themself.
type ElsewhereCompany struct {
	TenantID     tenant.ID
	MembershipID membership.ID
	Tell         []membership.ID
}

// SignedInElsewhereResolver names who is told that personID signed in to company in.
// Notifications cannot read the identity schema, so the composition root binds this to Identity
// reads (the approver resolver precedent).
type SignedInElsewhereResolver interface {
	// SignedInElsewhere lists every company other than in where the person is still current, each
	// with its members who may switch off or mark a member as left (identity.users.deactivate) and
	// the person's Active reporting manager there.
	SignedInElsewhere(ctx context.Context, personID uuid.UUID, in tenant.ID) (SignedInElsewhere, error)
}
