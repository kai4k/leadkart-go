package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// HandlerUnlistLeadOnDoNotContact is the stable cqrs name of [UnlistLeadOnDoNotContact]; the router keys dead letters by it.
const HandlerUnlistLeadOnDoNotContact = "platform.subscribers.UnlistLeadOnDoNotContact"

// unlistReasonDoNotContact is the reason the lead carries when the mark takes it off the marketplace.
const unlistReasonDoNotContact = "do_not_contact"

// arch-test:idempotency-via-natural-key-precheck — [command.UnlistLeadHandler] persists nothing for a lead that is already
// unlisted, so a replayed delivery is a no-op.

// UnlistLeadOnDoNotContact takes a contact's lead off the marketplace when staff mark the contact do-not-contact. It is a
// second aggregate in a second transaction, driven by the event. Lifting the mark does not list the lead again, a contact
// with no lead yet has nothing to unlist, and a purchase already made is untouched.
type UnlistLeadOnDoNotContact struct {
	cmd command.UnlistLeadHandler
}

// NewUnlistLeadOnDoNotContact wires the subscriber.
func NewUnlistLeadOnDoNotContact(cmd command.UnlistLeadHandler) *UnlistLeadOnDoNotContact {
	return &UnlistLeadOnDoNotContact{cmd: cmd}
}

// Handle is the typed cqrs handler for `platform.contact_do_not_contact_set.v1`.
func (h *UnlistLeadOnDoNotContact) Handle(ctx context.Context, evt *platformevents.ContactDoNotContactSetV1) error {
	if !evt.On || evt.PlatformLeadID == "" {
		return nil
	}
	if err := h.cmd.Handle(ctx, command.UnlistLeadCommand{LeadID: platformlead.ID(evt.PlatformLeadID), Reason: unlistReasonDoNotContact}); err != nil {
		return fmt.Errorf("platform subscribers: unlist lead on do-not-contact: %w", err)
	}
	return nil
}
