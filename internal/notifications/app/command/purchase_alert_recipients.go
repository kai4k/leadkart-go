package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// PurchaseAlertRecipientResolver answers who hears a purchase alert: a late purchase order goes to the
// readers of purchase orders, a bill coming due to the readers of supplier payments (money only to who
// reads money), job work due back to the readers of job work. Bound at the composition root to the Identity read of permission holders.
type PurchaseAlertRecipientResolver interface {
	OrderAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error)
	PaymentAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error)
	JobWorkAlertRecipients(ctx context.Context, tenantID tenant.ID) ([]membership.ID, error)
}
