package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// errInvoiceNeedsTx: the record is written under the order's note lock ([OrderNotesLocker]) of the caller's transaction.
var errInvoiceNeedsTx = errors.New("order invoice repo: needs the caller's transaction (written under the order's note lock)")

// OrderInvoiceRepository is the pgx/sqlc-backed [consignmentnote.InvoiceRepository].
type OrderInvoiceRepository struct {
	q *db.Queries
}

// NewOrderInvoiceRepository wires the repository. Its queries run on the caller's transaction only.
func NewOrderInvoiceRepository(pool *pgxpool.Pool) *OrderInvoiceRepository {
	return &OrderInvoiceRepository{q: db.New(pool)}
}

var _ consignmentnote.InvoiceRepository = (*OrderInvoiceRepository)(nil)

// Add satisfies [consignmentnote.InvoiceRepository].
func (r *OrderInvoiceRepository) Add(ctx context.Context, tenantID tenancy.ID, orderID consignmentnote.OrderID, invoiceNumber string, ewayValuePaise int64) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errInvoiceNeedsTx
	}
	key, err := orderKeyOf(tenantID, orderID)
	if err != nil {
		return fmt.Errorf("order invoice repo: %w", err)
	}
	q := r.q.WithTx(tx)
	if err := q.InsertOrderInvoice(ctx, db.InsertOrderInvoiceParams{
		TenantID: key.tenantID, OrderID: key.orderID, InvoiceNumber: invoiceNumber, EwayValuePaise: ewayValuePaise,
	}); err != nil {
		return fmt.Errorf("order invoice repo: insert: %w", err)
	}
	if err := q.CopyOrderInvoiceToNote(ctx, db.CopyOrderInvoiceToNoteParams{TenantID: key.tenantID, OrderID: key.orderID}); err != nil {
		return fmt.Errorf("order invoice repo: copy to the note: %w", err)
	}
	return nil
}
