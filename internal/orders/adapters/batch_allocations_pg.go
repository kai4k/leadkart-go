package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	db "github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
)

// BatchAllocations is the pg-backed [command.BatchAllocationWriter]: the batches Inventory holds for each order.
type BatchAllocations struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ command.BatchAllocationWriter = (*BatchAllocations)(nil)

// NewBatchAllocations wires the writer.
func NewBatchAllocations(pool *pgxpool.Pool, tx *pg.Transactor) *BatchAllocations {
	return &BatchAllocations{tx: tx, q: db.New(pool)}
}

// ReplaceCurrent satisfies [command.BatchAllocationWriter], joining the transaction on ctx when there is one. The
// earlier requests' rows are kept, marked superseded; the same answer twice adds nothing.
func (b *BatchAllocations) ReplaceCurrent(
	ctx context.Context, tid tenant.ID, orderID, requestID string, rows []command.BatchAllocation,
	requestedBy membership.ID, at time.Time,
) error {
	tenantID, err := parseTenantUUID(tid)
	if err != nil {
		return err
	}
	oid, err := parseUUID("order_id", orderID)
	if err != nil {
		return err
	}
	rid, err := parseUUID("reservation_request_id", requestID)
	if err != nil {
		return err
	}
	by, err := parseUUID("requested_by_membership_id", requestedBy.String())
	if err != nil {
		return err
	}
	ins := db.InsertOrderBatchAllocationsParams{
		TenantID: tenantID, ReservationRequestID: rid, OrderID: oid,
		ReservedAt: pgconv.PgRequiredTimestamp(at), CreatedByMembershipID: by,
	}
	for _, r := range rows {
		pid, err := parseUUID("product_id", r.ProductID)
		if err != nil {
			return err
		}
		bid, err := parseUUID("batch_id", r.BatchID)
		if err != nil {
			return err
		}
		ins.ProductIds = append(ins.ProductIds, pid)
		ins.BatchIds = append(ins.BatchIds, bid)
		ins.Quantities = append(ins.Quantities, r.Quantity)
		ins.BatchNumbers = append(ins.BatchNumbers, r.BatchNumber)
		ins.ExpiryMonths = append(ins.ExpiryMonths, r.ExpiryMonth)
		made := pgtype.Date{}
		if r.ManufacturedOn != nil {
			made = pgconv.PgDate(*r.ManufacturedOn)
		}
		ins.ManufacturedOns = append(ins.ManufacturedOns, made)
		ins.Mrps = append(ins.Mrps, r.MRPPaise)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return b.addOnTx(ctx, tx, ins)
	}
	return b.tx.WithinTxPgxTenant(ctx, tid.String(), func(ctx context.Context, tx pgx.Tx) error {
		return b.addOnTx(ctx, tx, ins)
	})
}

func (b *BatchAllocations) addOnTx(ctx context.Context, tx pgx.Tx, ins db.InsertOrderBatchAllocationsParams) error {
	q := b.q.WithTx(tx)
	if err := q.SupersedeOrderBatchAllocations(ctx, db.SupersedeOrderBatchAllocationsParams{
		SupersededAt: ins.ReservedAt, TenantID: ins.TenantID, OrderID: ins.OrderID, ReservationRequestID: ins.ReservationRequestID,
	}); err != nil {
		return fmt.Errorf("orders batch allocations: supersede: %w", err)
	}
	if err := q.InsertOrderBatchAllocations(ctx, ins); err != nil {
		return fmt.Errorf("orders batch allocations: insert: %w", err)
	}
	return nil
}
