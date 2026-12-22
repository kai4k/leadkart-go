package orderstest

import (
	"context"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
)

// OutstandingOfOrder is what the order's invoice still owes, as the receivables projection keeps it
// (the shipped OutstandingOfOrder).
func OutstandingOfOrder(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, orderID string) (int64, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return 0, err
	}
	oid, err := pgconv.ParseUUID("order id", orderID)
	if err != nil {
		return 0, err
	}
	r, err := db.New(tx).OutstandingOfOrder(ctx, db.OutstandingOfOrderParams{TenantID: tid, OrderID: oid})
	if err != nil {
		return 0, fmt.Errorf("read the receivable of order %s: %w", orderID, err)
	}
	return r.OutstandingPaise, nil
}

// ReceiptEffectDismissed is whether the receipt's failed order step has its dismissal (the shipped
// GetReceiptOrderEffect joins it); the dismissal's primary key makes it at most one.
func ReceiptEffectDismissed(ctx context.Context, tx pgx.Tx, tenantID tenant.ID, receiptID string) (bool, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return false, err
	}
	rid, err := pgconv.ParseUUID("receipt id", receiptID)
	if err != nil {
		return false, err
	}
	e, err := db.New(tx).GetReceiptOrderEffect(ctx, db.GetReceiptOrderEffectParams{TenantID: tid, ReceiptID: rid})
	if err != nil {
		return false, fmt.Errorf("read the order effect of receipt %s: %w", receiptID, err)
	}
	return e.DismissedAt.Valid, nil
}
