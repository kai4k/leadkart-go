package subscribers

import (
	"context"
	"fmt"

	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// HandlerName constants — CI-stable per messaging.md "stable handler
// names". Changing one of these makes every previously-processed
// message "fresh" against the inbox dedup table.
const (
	HandlerInitialiseLeadAccount = "platform.subscribers.InitialiseLeadAccount"
	HandlerRenameLeadAccount     = "platform.subscribers.RenameLeadAccount"
)

// arch-test:idempotency-via-natural-key-precheck — dedup happens one
// call-frame down: [command.InitialiseLeadAccountHandler.Handle] adds the
// account under its tenant key and treats "already there" as a replay
// (AlreadyExisted=true), leaving a staff-set entitlement untouched. The handler
// returns nil on that branch so Watermill ACKs the duplicate.

// TenantRegisteredIngestor is the Platform-side subscriber that turns
// [identity.TenantRegisteredV1] envelopes into a paid, empty LeadAccount
// row via [command.InitialiseLeadAccountHandler], carrying the company's
// display name and slug.
type TenantRegisteredIngestor struct {
	cmd command.InitialiseLeadAccountHandler
}

// NewTenantRegisteredIngestor wires the subscriber.
func NewTenantRegisteredIngestor(cmd command.InitialiseLeadAccountHandler) *TenantRegisteredIngestor {
	return &TenantRegisteredIngestor{cmd: cmd}
}

// Handle is the typed cqrs handler for `identity.tenant_registered.v1`.
// Topic routing + payload decode are owned by the EventProcessor (ADR
// 0067); this is the business reaction only. Returns nil on duplicate.
func (h *TenantRegisteredIngestor) Handle(ctx context.Context, evt *identityevents.TenantRegisteredV1) error {
	_, err := h.cmd.Handle(ctx, command.InitialiseLeadAccountCommand{
		TenantID:    leadaccount.TenantID(evt.TenantID.String()),
		CompanyName: evt.DisplayName,
		CompanySlug: evt.Slug,
	})
	if err != nil {
		// retry — command-side failure (DB hiccup / lock contention);
		// the natural-key (tenant_id) idempotency check makes the
		// retry safe.
		return fmt.Errorf("platform subscribers: initialise lead account: %w", err)
	}
	return nil
}
