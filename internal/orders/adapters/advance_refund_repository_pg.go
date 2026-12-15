// advance_refund_repository_pg.go — the pgx/sqlc-backed [advancerefund.Repository] (migration 20261215010001).
// Append-only: a refund or its reversal is one insert and its event to the outbox, in the caller's money transaction
// ([ErrNoTx] outside one), under the customer's money lock ([ErrMoneyLockNotHeld] otherwise); the receipt's own amounts
// move in the same transaction through its repository. A row is never updated or deleted. The domain's PaidOn is the
// column paid_on (the wire's refunded_on).

package adapters

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// uqAdvanceRefundReverses is the unique key that lets a refund have one reversal.
const uqAdvanceRefundReverses = "uq_orders_advance_refunds_reverses"

// AdvanceRefundRepository is the pgx/sqlc-backed [advancerefund.Repository].
type AdvanceRefundRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewAdvanceRefundRepository wires the repository.
func NewAdvanceRefundRepository(pool *pgxpool.Pool, tx *pg.Transactor) *AdvanceRefundRepository {
	return &AdvanceRefundRepository{tx: tx, q: db.New(pool)}
}

var _ advancerefund.Repository = (*AdvanceRefundRepository)(nil)

// Add satisfies [advancerefund.Repository]: the row inserted and its event drained, in the caller's transaction under
// the customer's money lock. A second reversal of one refund is [advancerefund.ErrAlreadyReversed] and writes nothing.
func (r *AdvanceRefundRepository) Add(ctx context.Context, f *advancerefund.Refund) error {
	params, err := insertAdvanceRefundParams(f)
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	if err := requireMoneyLocks(ctx, tx, params.TenantID, []pgtype.UUID{params.CustomerLeadID}); err != nil {
		return err
	}
	if err := r.q.WithTx(tx).InsertAdvanceRefund(ctx, params); err != nil {
		if isUniqueViolation(err, uqAdvanceRefundReverses) {
			return fmt.Errorf("advance refund repo: insert: %w: %w", advancerefund.ErrAlreadyReversed, err)
		}
		return fmt.Errorf("advance refund repo: insert: %w", err)
	}
	evs := f.PullEvents()
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, pgconv.UUIDFromPg(params.TenantID), asAny)
}

func insertAdvanceRefundParams(f *advancerefund.Refund) (db.InsertAdvanceRefundParams, error) {
	tid, id, err := tenantAndID(f.TenantID(), f.ID().String())
	if err != nil {
		return db.InsertAdvanceRefundParams{}, err
	}
	p := db.InsertAdvanceRefundParams{
		ID: id, TenantID: tid, NumberSeq: pgconv.ZeroToNil(f.NumberSeq()), AmountPaise: f.AmountPaise(), Method: string(f.Method()),
		Reference: f.Reference(), PaidOn: pgconv.PgDate(f.PaidOn()), Notes: f.Notes(), Reason: f.Reason(),
		CreatedAt: pgconv.PgRequiredTimestamp(f.CreatedAt()),
	}
	for _, x := range [...]struct {
		what, v  string
		dst      *pgtype.UUID
		optional bool
	}{
		{"customer lead id", f.CustomerLeadID(), &p.CustomerLeadID, false},
		{"receipt id", f.ReceiptID().String(), &p.ReceiptID, false},
		{"order id", f.OrderID(), &p.OrderID, true},
		{"reverses id", f.ReversesID().String(), &p.ReversesID, true},
		{"created by", f.Author().MembershipID.String(), &p.CreatedByMembershipID, true},
		{"operator person id", f.Author().OperatorPersonID, &p.OperatorPersonID, true},
	} {
		if *x.dst, err = parseIDField(x.what, x.v, x.optional); err != nil {
			return db.InsertAdvanceRefundParams{}, err
		}
	}
	return p, nil
}

// GetByID satisfies [advancerefund.Repository]: the row with the id of its reversal; a malformed id names nothing
// ([advancerefund.ErrNotFound]). Joins the caller's transaction when there is one.
func (r *AdvanceRefundRepository) GetByID(ctx context.Context, tenantID tenant.ID, id advancerefund.ID) (*advancerefund.Refund, error) {
	tid, fid, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return nil, advancerefund.ErrNotFound
	}
	var out *advancerefund.Refund
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetAdvanceRefund(ctx, db.GetAdvanceRefundParams{TenantID: tid, ID: fid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return advancerefund.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("advance refund repo: get: %w", qerr)
		}
		out = advanceRefundFromRow(row.OrdersAdvanceRefund, row.ReversedByID)
		return nil
	})
	return out, err
}

// ListByReceipt satisfies [advancerefund.Repository]: the receipt's refunds and reversals, oldest first. Joins the
// caller's transaction when there is one.
func (r *AdvanceRefundRepository) ListByReceipt(ctx context.Context, tenantID tenant.ID, receiptID receipt.ID) ([]*advancerefund.Refund, error) {
	tid, rid, err := tenantAndID(tenantID, receiptID.String())
	if err != nil {
		return nil, err
	}
	out := []*advancerefund.Refund{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListAdvanceRefundsByReceipt(ctx, db.ListAdvanceRefundsByReceiptParams{TenantID: tid, ReceiptID: rid})
		if qerr != nil {
			return fmt.Errorf("advance refund repo: list by receipt: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, advanceRefundFromRow(row.OrdersAdvanceRefund, row.ReversedByID))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListByOrder satisfies [advancerefund.Repository]: the refunds and reversals of the cancelled order's choice, oldest
// first (an order makes a handful: they are put in order here, not by a sort in the read). Joins the caller's
// transaction when there is one.
func (r *AdvanceRefundRepository) ListByOrder(ctx context.Context, tenantID tenant.ID, orderID string) ([]*advancerefund.Refund, error) {
	tid, oid, err := tenantAndID(tenantID, orderID)
	if err != nil {
		return nil, err
	}
	out := []*advancerefund.Refund{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListAdvanceRefundsByOrder(ctx, db.ListAdvanceRefundsByOrderParams{TenantID: tid, OrderID: oid})
		if qerr != nil {
			return fmt.Errorf("advance refund repo: list by order: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, advanceRefundFromRow(row.OrdersAdvanceRefund, row.ReversedByID))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b *advancerefund.Refund) int {
		return cmp.Or(a.CreatedAt().Compare(b.CreatedAt()), strings.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

// advanceRefundFromRow rehydrates a row; reversedBy is its reversal's id, or NULL while it stands.
func advanceRefundFromRow(row db.OrdersAdvanceRefund, reversedBy pgtype.UUID) *advancerefund.Refund {
	var seq int64
	if row.NumberSeq != nil {
		seq = *row.NumberSeq
	}
	return advancerefund.UnmarshalFromDB(advancerefund.Snapshot{
		ID: advancerefund.ID(optionalID(row.ID)), TenantID: tenant.ID(optionalID(row.TenantID)), NumberSeq: seq,
		CustomerLeadID: optionalID(row.CustomerLeadID), ReceiptID: receipt.ID(optionalID(row.ReceiptID)), OrderID: optionalID(row.OrderID),
		AmountPaise: row.AmountPaise, Method: payment.Method(row.Method), Reference: row.Reference, Notes: row.Notes,
		PaidOn: pgconv.TimeFromPgDate(row.PaidOn), ReversesID: advancerefund.ID(optionalID(row.ReversesID)), Reason: row.Reason,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
		Author: creditapplication.Author{MembershipID: membership.ID(optionalID(row.CreatedByMembershipID)),
			OperatorPersonID: optionalID(row.OperatorPersonID)},
		ReversedByID: advancerefund.ID(optionalID(reversedBy)),
	})
}
