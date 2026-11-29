package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// WriteOffRepository is the pgx/sqlc-backed [writeoff.Repository] and [command.BalanceReader]. Add keeps
// the receivables projection in the same transaction (lock the order, insert, recompute), as the
// invoice, payment and credit-note writers do.
type WriteOffRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewWriteOffRepository wires the repository.
func NewWriteOffRepository(pool *pgxpool.Pool, tx *pg.Transactor) *WriteOffRepository {
	return &WriteOffRepository{tx: tx, q: db.New(pool)}
}

var (
	_ writeoff.Repository   = (*WriteOffRepository)(nil)
	_ command.BalanceReader = (*WriteOffRepository)(nil)
)

// Add inserts the write-off, refreshes the order's receivable and drains the event, in one tx: the
// one on ctx when there is one.
func (r *WriteOffRepository) Add(ctx context.Context, w *writeoff.WriteOff) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, w)
	}
	return r.tx.WithinTxPgxTenant(ctx, w.TenantID().String(), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, w)
	})
}

func (r *WriteOffRepository) addOnTx(ctx context.Context, tx pgx.Tx, w *writeoff.WriteOff) error {
	tp, ip, err := tenantAndID(w.TenantID(), w.ID().String())
	if err != nil {
		return err
	}
	op, err := pgconv.ParseUUID("order id", w.OrderID())
	if err != nil {
		return err
	}
	inv, err := pgconv.ParseUUID("invoice id", w.InvoiceID())
	if err != nil {
		return err
	}
	by, err := pgconv.ParseUUID("issued by", w.IssuedBy().String())
	if err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	if err := lockOrderForReceivable(ctx, q, tp, op); err != nil {
		return err
	}
	if err := q.InsertWriteOff(ctx, db.InsertWriteOffParams{
		ID: ip, TenantID: tp, OrderID: op, InvoiceID: inv, NumberSeq: w.NumberSeq(),
		AmountPaise: w.AmountPaise(), Reason: w.Reason(),
		ApprovalRequestID: pgUUIDFromStringOrNull(w.ApprovalRequestID()), IssuedByMembershipID: by,
		IssuedAt: pgconv.PgRequiredTimestamp(w.IssuedAt()),
	}); err != nil {
		return fmt.Errorf("orders repo: insert write-off: %w", err)
	}
	if err := refreshReceivable(ctx, q, tp, op); err != nil {
		return err
	}
	evs := w.PullEvents()
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, uuid.UUID(tp.Bytes), asAny)
}

// ListByOrder returns the order's write-offs, oldest first.
func (r *WriteOffRepository) ListByOrder(ctx context.Context, tid tenant.ID, orderID string) ([]*writeoff.WriteOff, error) {
	tp, op, err := tenantAndID(tid, orderID)
	if err != nil {
		return nil, err
	}
	var out []*writeoff.WriteOff
	err = r.tx.JoinTxPgxTenant(ctx, tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListWriteOffsByOrder(ctx, db.ListWriteOffsByOrderParams{TenantID: tp, OrderID: op})
		if qerr != nil {
			return fmt.Errorf("orders repo: list write-offs: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, writeoff.UnmarshalFromDB(writeoff.Snapshot{
				ID: writeoff.ID(stringFromPgUUID(row.ID)), TenantID: tid, OrderID: stringFromPgUUID(row.OrderID),
				InvoiceID: stringFromPgUUID(row.InvoiceID), NumberSeq: row.NumberSeq, AmountPaise: row.AmountPaise,
				Reason: row.Reason, ApprovalRequestID: stringFromPgUUID(row.ApprovalRequestID),
				IssuedBy: membership.ID(stringFromPgUUID(row.IssuedByMembershipID)), IssuedAt: pgconv.TimeFromPg(row.IssuedAt),
			}))
		}
		return nil
	})
	return out, err
}

// Outstanding satisfies [command.BalanceReader] from the receivables projection, which every writer of
// the order keeps under the order lock the caller holds.
func (r *WriteOffRepository) Outstanding(ctx context.Context, tid tenant.ID, orderID order.ID) (string, int64, error) {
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
