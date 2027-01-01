package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	db "github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// BatchAllocations is the pg-backed [command.BatchAllocationWriter]: the batches Inventory holds for each order.
type BatchAllocations struct {
	tx *pg.Transactor
	q  *db.Queries
}

var (
	_ command.BatchAllocationWriter = (*BatchAllocations)(nil)
	_ command.InvoiceBatchReader    = (*BatchAllocations)(nil)
)

// NewBatchAllocations wires the writer.
func NewBatchAllocations(pool *pgxpool.Pool, tx *pg.Transactor) *BatchAllocations {
	return &BatchAllocations{tx: tx, q: db.New(pool)}
}

// ReplaceCurrent satisfies [command.BatchAllocationWriter], joining the transaction on ctx when there is one. The
// earlier requests' rows are kept, marked superseded; the same answer twice adds nothing.
func (b *BatchAllocations) ReplaceCurrent(
	ctx context.Context, tid tenancy.ID, orderID, requestID string, rows []command.BatchAllocation,
	requestedBy memberid.ID, at time.Time,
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
		ins.ManufacturerNames = append(ins.ManufacturerNames, r.ManufacturerName)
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
	return b.tx.WithinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		return b.addOnTx(ctx, tx, ins)
	})
}

// CurrentBatches satisfies [command.InvoiceBatchReader], joining the transaction on ctx when there is one.
func (b *BatchAllocations) CurrentBatches(
	ctx context.Context, tid tenancy.ID, orderID order.ID, requestID string,
) (map[string][]quotation.LineBatch, error) {
	tenantID, err := parseTenantUUID(tid)
	if err != nil {
		return nil, err
	}
	oid, err := parseUUID("order_id", orderID.String())
	if err != nil {
		return nil, err
	}
	rid, err := parseUUID("reservation_request_id", requestID)
	if err != nil {
		return nil, err
	}
	out := map[string][]quotation.LineBatch{}
	read := func(ctx context.Context, tx pgx.Tx) error {
		rows, err := b.q.WithTx(tx).ListCurrentOrderBatchAllocations(ctx, db.ListCurrentOrderBatchAllocationsParams{
			TenantID: tenantID, ReservationRequestID: rid, OrderID: oid,
		})
		if err != nil {
			return fmt.Errorf("orders batch allocations: list: %w", err)
		}
		for _, r := range rows {
			made := ""
			if r.ManufacturedOn.Valid {
				made = r.ManufacturedOn.Time.Format(time.DateOnly)
			}
			pid := pgconv.UUIDFromPg(r.ProductID).String()
			out[pid] = append(out[pid], quotation.LineBatch{
				BatchID: pgconv.UUIDFromPg(r.BatchID).String(), BatchNumber: r.BatchNumber,
				ManufacturerName: r.ManufacturerName, ExpiryMonth: r.ExpiryMonth, ManufacturedOn: made, MRPPaise: r.MrpPaise, Quantity: r.Quantity,
			})
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return out, read(ctx, tx)
	}
	return out, b.tx.WithinTxPgxTenant(ctx, tid, read)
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
