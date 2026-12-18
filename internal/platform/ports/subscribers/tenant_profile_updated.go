package subscribers

import (
	"context"
	"fmt"

	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// arch-test:idempotency-via-natural-key-precheck — [command.RenameLeadAccountHandler] sets the account's company
// name to the event's new display name; applying the same rename again writes the same row, and a rename that
// changes nothing persists nothing.

// TenantProfileUpdatedIngestor keeps a lead account's company name current when the company's profile changes.
type TenantProfileUpdatedIngestor struct {
	cmd command.RenameLeadAccountHandler
}

// NewTenantProfileUpdatedIngestor wires the subscriber.
func NewTenantProfileUpdatedIngestor(cmd command.RenameLeadAccountHandler) *TenantProfileUpdatedIngestor {
	return &TenantProfileUpdatedIngestor{cmd: cmd}
}

// Handle is the typed cqrs handler for `identity.tenant_profile_updated.v1`. A missing account (the registration
// delivery not yet handled) is an error, so the router retries until it exists.
func (h *TenantProfileUpdatedIngestor) Handle(ctx context.Context, evt *identityevents.TenantProfileUpdatedV1) error {
	if err := h.cmd.Handle(ctx, command.RenameLeadAccountCommand{
		TenantID: leadaccount.TenantID(evt.TenantID.String()),
		NewName:  evt.NewDisplayName,
	}); err != nil {
		return fmt.Errorf("platform subscribers: rename lead account: %w", err)
	}
	return nil
}
