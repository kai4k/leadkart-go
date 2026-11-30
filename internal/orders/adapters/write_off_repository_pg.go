package adapters

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/writeoff"
)

// WriteOffRepository is the pgx/sqlc-backed [writeoff.Repository]. Add keeps the receivables
// projection in the same transaction (lock the order, insert, recompute), as the invoice, payment
// and credit-note writers do.
type WriteOffRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewWriteOffRepository wires the repository.
func NewWriteOffRepository(pool *pgxpool.Pool, tx *pg.Transactor) *WriteOffRepository {
	return &WriteOffRepository{tx: tx, q: db.New(pool)}
}

var _ writeoff.Repository = (*WriteOffRepository)(nil)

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
		ApprovalRequestID: pgUUIDFromStringOrNull(w.ApprovalRequestID()), CreatedByMembershipID: by,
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

// ListByOrder satisfies [writeoff.Repository]: one keyset page of the order's write-offs, oldest
// first, after the cursor (the first page when it is zero).
func (r *WriteOffRepository) ListByOrder(ctx context.Context, tid tenant.ID, orderID string, after pagination.Cursor, limit int) ([]*writeoff.WriteOff, error) {
	tp, op, err := tenantAndID(tid, orderID)
	if err != nil {
		return nil, err
	}
	cursorAt, cursorID := time.Time{}, uuid.Nil
	if after.ID != "" {
		if cursorID, err = uuid.Parse(after.ID); err != nil {
			return nil, fmt.Errorf("orders repo: parse cursor id: %w", err)
		}
		cursorAt = after.SortValue
	}
	n := int32(min(max(limit, 1), math.MaxInt32)) //nolint:gosec // bounded above
	var out []*writeoff.WriteOff
	err = r.tx.JoinTxPgxTenant(ctx, tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListWriteOffsByOrder(ctx, db.ListWriteOffsByOrderParams{
			TenantID: tp, OrderID: op,
			CursorIssuedAt: pgconv.PgRequiredTimestamp(cursorAt), CursorID: pgconv.PgUUID(cursorID), Limit: n,
		})
		if qerr != nil {
			return fmt.Errorf("orders repo: list write-offs: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, writeoff.UnmarshalFromDB(writeoff.Snapshot{
				ID: writeoff.ID(stringFromPgUUID(row.ID)), TenantID: tid, OrderID: stringFromPgUUID(row.OrderID),
				InvoiceID: stringFromPgUUID(row.InvoiceID), NumberSeq: row.NumberSeq, AmountPaise: row.AmountPaise,
				Reason: row.Reason, ApprovalRequestID: stringFromPgUUID(row.ApprovalRequestID),
				IssuedBy: membership.ID(stringFromPgUUID(row.CreatedByMembershipID)), IssuedAt: pgconv.TimeFromPg(row.IssuedAt),
			}))
		}
		return nil
	})
	return out, err
}

// CountByOrder satisfies [writeoff.Repository]: how many write-offs the order has, through the
// transaction on ctx (the caller holds the order lock).
func (r *WriteOffRepository) CountByOrder(ctx context.Context, tid tenant.ID, orderID string) (int, error) {
	tp, op, err := tenantAndID(tid, orderID)
	if err != nil {
		return 0, err
	}
	var n int32
	err = r.tx.JoinTxPgxTenant(ctx, tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		got, qerr := r.q.WithTx(tx).CountWriteOffsByOrder(ctx, db.CountWriteOffsByOrderParams{TenantID: tp, OrderID: op})
		if qerr != nil {
			return fmt.Errorf("orders repo: count write-offs: %w", qerr)
		}
		n = got
		return nil
	})
	return int(n), err
}
