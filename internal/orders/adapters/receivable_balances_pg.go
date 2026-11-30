package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ReceivableBalances reads an order's outstanding balance from the receivables projection
// ([command.BalanceReader]). Every writer of the order keeps that projection under the order lock,
// so a caller holding the lock reads a final figure.
type ReceivableBalances struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReceivableBalances wires the reader.
func NewReceivableBalances(pool *pgxpool.Pool, tx *pg.Transactor) *ReceivableBalances {
	return &ReceivableBalances{tx: tx, q: db.New(pool)}
}

var _ command.BalanceReader = (*ReceivableBalances)(nil)

// Outstanding answers the order's invoice and what it still owes, through the transaction on ctx.
// An order with no invoice is [command.ErrInvoiceNotFound].
func (r *ReceivableBalances) Outstanding(ctx context.Context, tid tenant.ID, orderID order.ID) (string, int64, error) {
	tp, op, err := tenantAndID(tid, orderID.String())
	if err != nil {
		return "", 0, err
	}
	var (
		invoiceID   string
		outstanding int64
	)
	err = r.tx.JoinTxPgxTenant(ctx, tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).OutstandingOfOrder(ctx, db.OutstandingOfOrderParams{TenantID: tp, OrderID: op})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return command.ErrInvoiceNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders repo: outstanding of order: %w", qerr)
		}
		invoiceID, outstanding = stringFromPgUUID(row.InvoiceID), row.OutstandingPaise
		return nil
	})
	return invoiceID, outstanding, err
}
