package subscribers

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
)

// HandlerMembersRegistered is the CI-stable handler name. DO NOT rename.
const HandlerMembersRegistered = "people.subscribers.MembersRegistered"

// arch-test:idempotency-via-natural-key — a leave type is granted once per member and year.

// MembersRegisteredSubscriber grants new members their leave from identity.members_registered.v1.
type MembersRegisteredSubscriber struct{ grant command.GrantLeaveHandler }

// NewMembersRegisteredSubscriber wires the subscriber.
func NewMembersRegisteredSubscriber(grant command.GrantLeaveHandler) *MembersRegisteredSubscriber {
	return &MembersRegisteredSubscriber{grant: grant}
}

// Handle grants the members of one registration.
func (h *MembersRegisteredSubscriber) Handle(ctx context.Context, evt *identityevents.MembersRegisteredV1) error {
	members := map[string]time.Time{}
	for _, m := range evt.Items {
		if m.MembershipID != uuid.Nil {
			members[m.MembershipID.String()] = evt.OccurredAtUTC
		}
	}
	return h.grant.Handle(ctx, command.GrantLeaveCommand{TenantID: tenancy.ID(evt.TenantIDClaim.String()), Members: members})
}
