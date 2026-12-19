package subscribers

import (
	"context"
	"errors"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// The stable cqrs names of the purchase-link subscribers; the router keys dead letters by them.
const (
	HandlerLinkPurchaseOnCrmLeadRegistered   = "platform.subscribers.LinkPurchaseOnCrmLeadRegistered"
	HandlerLinkPurchaseOnCrmPurchaseAttached = "platform.subscribers.LinkPurchaseOnCrmPurchaseAttached"
)

// arch-test:idempotency-via-state-machine — [platformlead.PlatformLead.LinkCrmLead] keeps the first CRM lead reported for a
// purchase: a redelivered event, or a later one, leaves the purchase as it is and writes nothing.

// LinkPurchaseOnCrmLeadRegistered links each bought lead the CRM registered to its purchase: the purchase now names the CRM lead the
// purchase created (crm_lead_id, not an existing one).
type LinkPurchaseOnCrmLeadRegistered struct {
	cmd command.LinkPurchaseToCrmHandler
}

// NewLinkPurchaseOnCrmLeadRegistered wires the subscriber.
func NewLinkPurchaseOnCrmLeadRegistered(cmd command.LinkPurchaseToCrmHandler) *LinkPurchaseOnCrmLeadRegistered {
	return &LinkPurchaseOnCrmLeadRegistered{cmd: cmd}
}

// Handle is the typed cqrs handler for `crm.leads_registered.v1`; only the items that carry a purchase are its business.
func (h *LinkPurchaseOnCrmLeadRegistered) Handle(ctx context.Context, evt *crmevents.LeadsRegisteredV1) error {
	for _, it := range evt.Items {
		if it.PurchaseID == uuid.Nil {
			continue
		}
		err := h.cmd.Handle(ctx, command.LinkPurchaseToCrmCommand{TenantID: platformlead.TenantID(evt.TenantIDClaim.String()), PurchaseID: platformlead.PurchaseID(it.PurchaseID.String()), CrmLeadID: it.LeadID.String()})
		if err != nil && !errors.Is(err, command.ErrPurchaseUnknown) {
			return fmt.Errorf("platform subscribers: link purchase to the registered crm lead: %w", err)
		}
	}
	return nil
}

// LinkPurchaseOnCrmPurchaseAttached links a bought lead the CRM attached to the company's existing lead: the purchase names that
// lead, and says it was the company's already (crm_linked_existing).
type LinkPurchaseOnCrmPurchaseAttached struct {
	cmd command.LinkPurchaseToCrmHandler
}

// NewLinkPurchaseOnCrmPurchaseAttached wires the subscriber.
func NewLinkPurchaseOnCrmPurchaseAttached(cmd command.LinkPurchaseToCrmHandler) *LinkPurchaseOnCrmPurchaseAttached {
	return &LinkPurchaseOnCrmPurchaseAttached{cmd: cmd}
}

// Handle is the typed cqrs handler for `crm.purchase_attached.v1`.
func (h *LinkPurchaseOnCrmPurchaseAttached) Handle(ctx context.Context, evt *crmevents.CrmPurchaseAttachedV1) error {
	err := h.cmd.Handle(ctx, command.LinkPurchaseToCrmCommand{
		TenantID: platformlead.TenantID(evt.TenantIDClaim.String()), PurchaseID: platformlead.PurchaseID(evt.PurchaseID.String()), PlatformLeadID: platformlead.ID(evt.PlatformLeadID.String()),
		CrmLeadID: evt.LeadID.String(), Existing: true,
	})
	if err != nil && !errors.Is(err, command.ErrPurchaseUnknown) {
		return fmt.Errorf("platform subscribers: link purchase to the attached crm lead: %w", err)
	}
	return nil
}

// CrmPurchaseLinkHandlers returns the purchase-link cqrs handlers; a nil argument is skipped.
func CrmPurchaseLinkHandlers(registered *LinkPurchaseOnCrmLeadRegistered, attached *LinkPurchaseOnCrmPurchaseAttached) []cqrs.EventHandler {
	var handlers []cqrs.EventHandler
	if registered != nil {
		// idempotent (the first link stands), so a dead letter may be replayed at any time
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLinkPurchaseOnCrmLeadRegistered, registered.Handle)))
	}
	if attached != nil {
		handlers = append(handlers, messaging.ReplaySafe(cqrs.NewEventHandler(HandlerLinkPurchaseOnCrmPurchaseAttached, attached.Handle)))
	}
	return handlers
}
