// receivables_pg.go — the writers of the receivables projection (what customers owe, one
// row per invoice or opening receivable; migrations 20261126100016, 20261210040001). An invoice, a payment and a credit note each
// change what an order owes, so each of their adapters keeps the projection in the SAME
// transaction: take the order's lock first (before the insert, so two writers of one order
// queue instead of deadlocking on a lock upgrade), insert the document, then recompute the
// order's row from the source rows. The Home reads the projection; it never sums invoices.

package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
)

// lockOrderForReceivable serialises the projection writers of one order.
func lockOrderForReceivable(ctx context.Context, q *db.Queries, tenantID, orderID pgtype.UUID) error {
	if err := q.LockOrderForReceivable(ctx, db.LockOrderForReceivableParams{TenantID: tenantID, OrderID: orderID}); err != nil {
		return fmt.Errorf("orders repo: lock order for receivable: %w", err)
	}
	return nil
}

// refreshReceivable recomputes the order's receivable after one of its documents changed.
func refreshReceivable(ctx context.Context, q *db.Queries, tenantID, orderID pgtype.UUID) error {
	if err := q.RefreshReceivable(ctx, db.RefreshReceivableParams{TenantID: tenantID, OrderID: orderID}); err != nil {
		return fmt.Errorf("orders repo: refresh receivable: %w", err)
	}
	return nil
}

// orderOfInvoice is the order a credit note's invoice belongs to.
func orderOfInvoice(ctx context.Context, q *db.Queries, tenantID, invoiceID pgtype.UUID) (pgtype.UUID, error) {
	id, err := q.OrderOfInvoice(ctx, db.OrderOfInvoiceParams{TenantID: tenantID, InvoiceID: invoiceID})
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("orders repo: order of invoice: %w", err)
	}
	return id, nil
}

// refreshOpeningReceivables recomputes the receivable of each named opening receivable after it was
// posted or a bill's number was filled.
func refreshOpeningReceivables(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, ids []pgtype.UUID) error {
	if err := q.RefreshOpeningReceivable(ctx, db.RefreshOpeningReceivableParams{TenantID: tenantID, Ids: ids}); err != nil {
		return fmt.Errorf("orders repo: refresh opening receivable: %w", err)
	}
	return nil
}
