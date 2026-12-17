package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// HandlerUnlistLeadOnDoNotContact is the stable cqrs name of [UnlistLeadOnDoNotContact]; the router keys dead letters by it.
const HandlerUnlistLeadOnDoNotContact = "platform.subscribers.UnlistLeadOnDoNotContact"

// arch-test:idempotency-via-natural-key-precheck — [command.UnlistLeadWhileMarkedHandler] acts on the contact's mark as it
// stands and persists nothing for a lead that is already unlisted, so a replayed delivery is a no-op.

// UnlistLeadOnDoNotContact takes a contact's lead off the marketplace when staff mark the contact do-not-contact. It is a
// second aggregate in a second transaction, driven by the event. The event only says which contact's mark changed: the handler
// reads the mark as it is now, so a late or replayed "on" cannot unlist a lead whose mark was lifted. Lifting the mark does not
// list the lead again, a contact with no lead yet has nothing to unlist, and a purchase already made is untouched.
type UnlistLeadOnDoNotContact struct {
	cmd command.UnlistLeadWhileMarkedHandler
}

// NewUnlistLeadOnDoNotContact wires the subscriber.
func NewUnlistLeadOnDoNotContact(cmd command.UnlistLeadWhileMarkedHandler) *UnlistLeadOnDoNotContact {
	return &UnlistLeadOnDoNotContact{cmd: cmd}
}

// Handle is the typed cqrs handler for `platform.contact_do_not_contact_set.v1`. A lift (On false) never unlists.
func (h *UnlistLeadOnDoNotContact) Handle(ctx context.Context, evt *platformevents.ContactDoNotContactSetV1) error {
	if !evt.On {
		return nil
	}
	if err := h.cmd.Handle(ctx, command.UnlistLeadWhileMarkedCommand{ContactID: unverifiedcontact.ID(evt.ContactID)}); err != nil {
		return fmt.Errorf("platform subscribers: unlist lead on do-not-contact: %w", err)
	}
	return nil
}
