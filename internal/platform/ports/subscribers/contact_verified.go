package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// HandlerPublishLeadOnContactVerified is the stable cqrs name of [PublishLeadOnContactVerified]; the router keys dead letters by it.
const HandlerPublishLeadOnContactVerified = "platform.subscribers.PublishLeadOnContactVerified"

// arch-test:idempotency-via-natural-key-precheck — [command.PublishLeadHandler] stores the lead under the id the verify minted and
// the contact it is published from (uq_pl_source_contact): a lead that exists answers platformlead.ErrExists, which is a no-op.

// PublishLeadOnContactVerified writes the marketplace lead of a verified contact. Verify writes the contact only (design call 27); this
// is the lead's own transaction, driven by platform.contact_verified.v1.
type PublishLeadOnContactVerified struct {
	cmd command.PublishLeadHandler
}

// NewPublishLeadOnContactVerified wires the subscriber.
func NewPublishLeadOnContactVerified(cmd command.PublishLeadHandler) *PublishLeadOnContactVerified {
	return &PublishLeadOnContactVerified{cmd: cmd}
}

// Handle is the typed cqrs handler for `platform.contact_verified.v1`.
func (h *PublishLeadOnContactVerified) Handle(ctx context.Context, evt *platformevents.ContactVerifiedV1) error {
	if err := h.cmd.Handle(ctx, command.PublishLeadCommand{Event: *evt}); err != nil {
		return fmt.Errorf("platform subscribers: publish lead: %w", err)
	}
	return nil
}

// SupplyHandlers returns the supply console's cqrs handlers; a nil argument is skipped.
func SupplyHandlers(publish *PublishLeadOnContactVerified, uploads *VerifyUploadContacts, reverify *ReverifyLeadOnContactReverified) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	if publish != nil {
		// idempotent (a lead that exists is a no-op), so a dead letter may be replayed at any time
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPublishLeadOnContactVerified, publish.Handle)))
	}
	if uploads != nil {
		handlers = append(handlers, uploadHandler(uploads))
	}
	if reverify != nil {
		// idempotent (an older re-verify is a no-op), so a dead letter may be replayed at any time
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerReverifyLeadOnContactReverified, reverify.Handle)))
	}
	return handlers
}
