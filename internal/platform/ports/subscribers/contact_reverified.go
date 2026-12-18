package subscribers

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	platformevents "github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// HandlerReverifyLeadOnContactReverified is the stable cqrs name of [ReverifyLeadOnContactReverified]; the router keys dead letters by it.
const HandlerReverifyLeadOnContactReverified = "platform.subscribers.ReverifyLeadOnContactReverified"

// arch-test:idempotency-via-state-machine — [command.ReverifyLeadHandler] moves the lead only when the re-verify is newer than the
// lead's last verification, so a repeated or late delivery finds nothing to do.

// ReverifyLeadOnContactReverified moves a lead's verification time and consent when its contact was verified again. It is the lead's own
// transaction (the second aggregate), driven by platform.contact_reverified.v1.
type ReverifyLeadOnContactReverified struct {
	cmd command.ReverifyLeadHandler
}

// NewReverifyLeadOnContactReverified wires the subscriber.
func NewReverifyLeadOnContactReverified(cmd command.ReverifyLeadHandler) *ReverifyLeadOnContactReverified {
	return &ReverifyLeadOnContactReverified{cmd: cmd}
}

// Handle is the typed cqrs handler for `platform.contact_reverified.v1`.
func (h *ReverifyLeadOnContactReverified) Handle(ctx context.Context, evt *platformevents.ContactReverifiedV1) error {
	if err := h.cmd.Handle(ctx, *evt); err != nil {
		return fmt.Errorf("platform subscribers: reverify lead: %w", err)
	}
	return nil
}
