package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ReceivableBalances reads the receivables projection: an order's outstanding balance for the
// write-off ([command.BalanceReader]; every writer of the customer's money keeps the projection under
// the customer's money lock, so a caller holding it reads a final figure) and an invoice's receivable for the order
// read ([query.OrderReceivableReader]).
type ReceivableBalances struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReceivableBalances wires the reader.
func NewReceivableBalances(pool *pgxpool.Pool, tx *pg.Transactor) *ReceivableBalances {
	return &ReceivableBalances{tx: tx, q: db.New(pool)}
}

var (
	_ command.BalanceReader       = (*ReceivableBalances)(nil)
	_ query.OrderReceivableReader = (*ReceivableBalances)(nil)
)

// ReceivableOf satisfies [query.OrderReceivableReader]: one primary-key probe of the projection;
// [query.ErrOrderReceivableNotFound] when it holds no row for the invoice.
func (r *ReceivableBalances) ReceivableOf(ctx context.Context, tid tenancy.ID, invoiceID string) (*query.OrderReceivableView, error) {
	tp, ip, err := tenantAndID(tid, invoiceID)
	if err != nil {
		return nil, err
	}
	var out *query.OrderReceivableView
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).ReceivableOfInvoice(ctx, db.ReceivableOfInvoiceParams{TenantID: tp, InvoiceID: ip})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return query.ErrOrderReceivableNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders repo: receivable of invoice: %w", qerr)
		}
		out = &query.OrderReceivableView{
			BilledPaise: row.BilledPaise, ReceivedPaise: row.ReceivedPaise, CreditedPaise: row.CreditedPaise,
			WrittenOffPaise: row.WrittenOffPaise, ChargesPaise: row.ChargesPaise, AppliedInPaise: row.AppliedInPaise,
			AppliedOutPaise: row.AppliedOutPaise, OutstandingPaise: row.OutstandingPaise,
		}
		return nil
	})
	return out, err
}

// Outstanding answers the order's invoice and what it still owes, through the transaction on ctx.
// An order with no invoice is [command.ErrInvoiceNotFound].
func (r *ReceivableBalances) Outstanding(ctx context.Context, tid tenancy.ID, orderID order.ID) (string, int64, error) {
	tp, op, err := tenantAndID(tid, orderID.String())
	if err != nil {
		return "", 0, err
	}
	var (
		invoiceID   string
		outstanding int64
	)
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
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
