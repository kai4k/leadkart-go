package bridges

import (
	"context"

	"github.com/google/uuid"

	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
)

// SignedInElsewhere binds the Notifications port of a sign-in on another device (one device per login,
// ADR 0079 amendment fix round 1, I1) to Identity's SignedInElsewhereRecipientsHandler, which owns who
// is told.
type SignedInElsewhere struct {
	Query identityquery.SignedInElsewhereRecipientsHandler
}

var _ notificationscommand.SignedInElsewhereResolver = SignedInElsewhere{}

// SignedInElsewhere satisfies [notificationscommand.SignedInElsewhereResolver].
func (b SignedInElsewhere) SignedInElsewhere(ctx context.Context, personID uuid.UUID, in tenant.ID, member membership.ID) (notificationscommand.SignedInElsewhere, error) {
	got, err := b.Query.Handle(ctx, identityquery.SignedInElsewhereRecipientsQuery{PersonID: person.ID(personID.String()), In: in, Member: member})
	if err != nil {
		return notificationscommand.SignedInElsewhere{}, err
	}
	return notificationscommand.SignedInElsewhere{Name: got.Name, Tell: got.Tell}, nil
}
