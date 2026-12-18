package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// MarketplaceAlertRecipientResolver answers who hears the lead allowance alerts: the company's buyers, the holders of
// marketplace.leads.purchase, and the administrators (who hold it by implication). Bound at the composition root to the Identity read
// of permission holders.
type MarketplaceAlertRecipientResolver interface {
	MarketplaceAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error)
}
