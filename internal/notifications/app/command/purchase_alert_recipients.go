package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// PurchaseAlertRecipientResolver answers who hears a purchase alert: a late purchase order goes to the
// readers of purchase orders, a bill coming due to the readers of supplier payments (money only to who
// reads money), job work due back to the readers of job work. Bound at the composition root to the Identity read of permission holders.
type PurchaseAlertRecipientResolver interface {
	OrderAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error)
	PaymentAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error)
	JobWorkAlertRecipients(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error)
}
