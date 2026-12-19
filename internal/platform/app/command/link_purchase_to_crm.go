package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// ErrPurchaseUnknown signals a CRM report of a purchase the platform holds no record of: a retry cannot make it appear, so the
// subscriber acknowledges it.
var ErrPurchaseUnknown = errors.New("link purchase to crm: no such purchase")

// LinkPurchaseToCrmCommand is the CRM's report of the lead a purchase landed on. PlatformLeadID is optional: the registration of a
// bought lead names only the purchase, the attach names both.
type LinkPurchaseToCrmCommand struct {
	// TenantID is the company the CRM event belongs to; a purchase of another company is not this report's (ErrPurchaseUnknown).
	TenantID       platformlead.TenantID
	PurchaseID     platformlead.PurchaseID
	PlatformLeadID platformlead.ID
	CrmLeadID      string
	// Existing: the CRM lead was the company's already (the bought number attached to it), not created by the purchase.
	Existing bool
}

// LinkPurchaseToCrmHandler records on the lead's purchase the CRM lead it landed on: ONE aggregate, the marketplace lead. The first
// report stands, so a redelivered event writes nothing.
type LinkPurchaseToCrmHandler struct {
	leads  platformlead.Repository
	finder platformlead.PurchaseLeadFinder
}

// NewLinkPurchaseToCrmHandler wires the handler.
func NewLinkPurchaseToCrmHandler(leads platformlead.Repository, finder platformlead.PurchaseLeadFinder) LinkPurchaseToCrmHandler {
	return LinkPurchaseToCrmHandler{leads: leads, finder: finder}
}

// Handle links the purchase; a purchase the platform does not know is [ErrPurchaseUnknown].
func (h LinkPurchaseToCrmHandler) Handle(ctx context.Context, cmd LinkPurchaseToCrmCommand) error {
	leadID := cmd.PlatformLeadID
	if leadID == "" {
		found, err := h.finder.LeadIDByPurchase(ctx, cmd.PurchaseID)
		switch {
		case errors.Is(err, platformlead.ErrNotFound):
			return fmt.Errorf("%w: %s", ErrPurchaseUnknown, cmd.PurchaseID)
		case err != nil:
			return fmt.Errorf("link purchase to crm: find the lead: %w", err)
		}
		leadID = found
	}
	err := h.leads.UpdateByID(ctx, leadID, func(l *platformlead.PlatformLead) (bool, error) {
		if p, ok := l.Purchase(cmd.PurchaseID); ok && p.TenantID() != cmd.TenantID {
			return false, platformlead.ErrPurchaseNotFound // another company's purchase is not found by this report
		}
		return l.LinkCrmLead(cmd.PurchaseID, cmd.CrmLeadID, cmd.Existing)
	})
	switch {
	case errors.Is(err, platformlead.ErrNotFound), errors.Is(err, platformlead.ErrPurchaseNotFound):
		return fmt.Errorf("%w: %s", ErrPurchaseUnknown, cmd.PurchaseID)
	case err != nil:
		return fmt.Errorf("link purchase to crm: %w", err)
	}
	return nil
}
