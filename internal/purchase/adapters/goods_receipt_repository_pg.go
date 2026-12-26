package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// GoodsReceiptRepository is the pgx/sqlc-backed [goodsreceipt.Repository].
type GoodsReceiptRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewGoodsReceiptRepository wires the repository.
func NewGoodsReceiptRepository(pool *pgxpool.Pool, tx *pg.Transactor) *GoodsReceiptRepository {
	return &GoodsReceiptRepository{tx: tx, q: db.New(pool)}
}

var _ goodsreceipt.Repository = (*GoodsReceiptRepository)(nil)

// Add persists a new receipt and drains its events; joins the surrounding transaction.
func (r *GoodsReceiptRepository) Add(ctx context.Context, g *goodsreceipt.GoodsReceipt) error {
	return runInTx(ctx, r.tx, g.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		id, err := parseID("goods receipt id", g.ID().String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", g.TenantID().String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", g.SupplierID())
		if err != nil {
			return err
		}
		by, err := parseID("created_by", g.CreatedBy().String())
		if err != nil {
			return err
		}
		var po pgtype.UUID
		if g.PurchaseOrderID() != "" {
			pid, perr := parseID("purchase order id", g.PurchaseOrderID())
			if perr != nil {
				return perr
			}
			po = pgconv.PgUUID(pid)
		}
		lines, err := marshalJSON(g.Lines())
		if err != nil {
			return err
		}
		if err := r.q.WithTx(tx).InsertGoodsReceipt(ctx, db.InsertGoodsReceiptParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), NumberSeq: g.NumberSeq(), SupplierID: pgconv.PgUUID(sup),
			PurchaseOrderID: po, SupplierRef: g.SupplierRef(), ReceivedOn: pgconv.PgDate(g.ReceivedOn()), Billing: string(g.Billing()),
			Notes: g.Notes(), Lines: lines, Version: g.Version(), CreatedAt: pgconv.PgRequiredTimestamp(g.CreatedAt()), CreatedByMembershipID: pgconv.PgUUID(by),
			Status: string(g.Status()), FailureCode: string(g.Failure().Code), FailureLineNo: lineNo32(g.Failure().LineNo), FailureField: g.Failure().Field,
			FailureFieldCode: g.Failure().FieldCode, FailedAt: pgconv.PgTimestamp(g.FailedAt()), RequestedAt: pgconv.PgRequiredTimestamp(g.RequestedAt()),
		}); err != nil {
			return fmt.Errorf("goods receipt repo: insert: %w", err)
		}
		if err := r.addKeys(ctx, tx, g, pgconv.PgUUID(tid), pgconv.PgUUID(sup), pgconv.PgUUID(id), pgconv.PgUUID(by)); err != nil {
			return err
		}
		// a pending receipt is a last purchase only once Inventory took it in (UpdateByID)
		if g.Status() == goodsreceipt.StatusReceived {
			if err := r.recordLastPurchases(ctx, tx, g, pgconv.PgUUID(tid), pgconv.PgUUID(sup), pgconv.PgUUID(id), pgconv.PgUUID(by)); err != nil {
				return err
			}
		}
		return drainEvents(ctx, tx, g.TenantID(), toAny(g.PullEvents()))
	})
}

// recordLastPurchases keeps the last-purchase projection (the reorder suggestions' supplier and rate) in
// the receipt's transaction: every accepted line becomes its item's last purchase.
func (r *GoodsReceiptRepository) recordLastPurchases(ctx context.Context, tx pgx.Tx, g *goodsreceipt.GoodsReceipt, tid, sup, id, by pgtype.UUID) error {
	for _, l := range g.Lines() {
		if l.ReceivedQty <= 0 {
			continue
		}
		item, err := parseID("item id", l.ItemID)
		if err != nil {
			return err
		}
		if err := r.q.WithTx(tx).UpsertItemLastPurchase(ctx, db.UpsertItemLastPurchaseParams{TenantID: tid, Kind: string(l.Kind),
			ItemID: pgconv.PgUUID(item), SupplierID: sup, RatePaise: l.RatePaise, ReceivedOn: pgconv.PgDate(g.ReceivedOn()),
			GoodsReceiptID: id, UpdatedAt: pgconv.PgRequiredTimestamp(g.CreatedAt()), CreatedByMembershipID: by}); err != nil {
			return fmt.Errorf("goods receipt repo: last purchase: %w", err)
		}
	}
	return nil
}

// recordLastPurchasesOf is recordLastPurchases for a receipt that Inventory took in after it was posted.
func (r *GoodsReceiptRepository) recordLastPurchasesOf(ctx context.Context, tx pgx.Tx, g *goodsreceipt.GoodsReceipt) error {
	tid, err := parseID("tenant id", g.TenantID().String())
	if err != nil {
		return err
	}
	sup, err := parseID("supplier id", g.SupplierID())
	if err != nil {
		return err
	}
	id, err := parseID("goods receipt id", g.ID().String())
	if err != nil {
		return err
	}
	by, err := parseID("created_by", g.CreatedBy().String())
	if err != nil {
		return err
	}
	return r.recordLastPurchases(ctx, tx, g, pgconv.PgUUID(tid), pgconv.PgUUID(sup), pgconv.PgUUID(id), pgconv.PgUUID(by))
}

// addKeys writes the duplicate-guard keys of the receipt (PUR-I7) under a savepoint: when another receipt
// booked the same delivery first, the savepoint rolls back and the receipt that did is named
// ([*goodsreceipt.DuplicateError]), so two teams booking one challan at once get a 409, never a 500.
func (r *GoodsReceiptRepository) addKeys(ctx context.Context, tx pgx.Tx, g *goodsreceipt.GoodsReceipt, tid, sup, id, by pgtype.UUID) error {
	ref := goodsreceipt.RefKey(g.SupplierRef())
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("goods receipt repo: savepoint: %w", err)
	}
	defer sp.Rollback(ctx) //nolint:errcheck // a no-op once the savepoint is released or rolled back
	for _, key := range g.LineKeys() {
		ierr := r.q.WithTx(sp).InsertGoodsReceiptKey(ctx, db.InsertGoodsReceiptKeyParams{TenantID: tid, SupplierID: sup, RefKey: ref,
			LineKey: key, GoodsReceiptID: id, NumberSeq: g.NumberSeq(), CreatedByMembershipID: by})
		if ierr == nil {
			continue
		}
		_ = sp.Rollback(ctx)
		if !isUnique(ierr, "") {
			return fmt.Errorf("goods receipt repo: insert key: %w", ierr)
		}
		seq, _ := r.q.WithTx(tx).GoodsReceiptKeyBookedBy(ctx, db.GoodsReceiptKeyBookedByParams{TenantID: tid, SupplierID: sup, RefKey: ref, LineKeys: g.LineKeys()})
		return &goodsreceipt.DuplicateError{NumberSeq: seq}
	}
	if err := sp.Commit(ctx); err != nil {
		return fmt.Errorf("goods receipt repo: release savepoint: %w", err)
	}
	return nil
}

// GetBooking answers the receipt that already booked a delivered line of the supplier's challan.
func (r *GoodsReceiptRepository) GetBooking(ctx context.Context, tenantID tenancy.ID, supplierID, refKey string, lineKeys []string) (int64, bool, error) {
	var seq int64
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tid, err := parseID("tenant id", tenantID.String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", supplierID)
		if err != nil {
			return err
		}
		seq, err = r.q.WithTx(tx).GoodsReceiptKeyBookedBy(ctx, db.GoodsReceiptKeyBookedByParams{
			TenantID: pgconv.PgUUID(tid), SupplierID: pgconv.PgUUID(sup), RefKey: refKey, LineKeys: lineKeys})
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("goods receipt repo: booked by: %w", err)
	}
	return seq, seq > 0, nil
}

// ListReceivedWithBatch returns the supplier's received receipts that took stock into the batch or a source.
func (r *GoodsReceiptRepository) ListReceivedWithBatch(ctx context.Context, tenantID tenancy.ID, supplierID, batchID string, sources ...string) ([]*goodsreceipt.GoodsReceipt, error) {
	var out []*goodsreceipt.GoodsReceipt
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tid, err := parseID("tenant id", tenantID.String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", supplierID)
		if err != nil {
			return err
		}
		if _, err := parseID("batch id", batchID); err != nil {
			return nil // no receipt took stock into it
		}
		rows, err := r.q.WithTx(tx).ListReceivedGoodsReceiptsWithBatch(ctx, db.ListReceivedGoodsReceiptsWithBatchParams{
			TenantID: pgconv.PgUUID(tid), SupplierID: pgconv.PgUUID(sup), BatchID: batchID,
			BatchIds: append([]string{batchID}, sources...)})
		if err != nil {
			return fmt.Errorf("goods receipt repo: list with batch: %w", err)
		}
		for _, row := range rows {
			g, err := rowToGoodsReceipt(row)
			if err != nil {
				return err
			}
			out = append(out, g)
		}
		return nil
	})
	return out, err
}

// GetByID returns the receipt or [goodsreceipt.ErrNotFound].
func (r *GoodsReceiptRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id goodsreceipt.ID) (*goodsreceipt.GoodsReceipt, error) {
	var out *goodsreceipt.GoodsReceipt
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("goods receipt id", id.String())
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetGoodsReceiptByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return goodsReceiptLookupErr(err)
		}
		out, err = rowToGoodsReceipt(row)
		return err
	})
	return out, err
}

// GetByIDs returns those of the receipts that exist, in one query.
func (r *GoodsReceiptRepository) GetByIDs(ctx context.Context, tenantID tenancy.ID, ids []goodsreceipt.ID) ([]*goodsreceipt.GoodsReceipt, error) {
	var out []*goodsreceipt.GoodsReceipt
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uids := make([]pgtype.UUID, 0, len(ids))
		for _, id := range ids {
			uid, err := parseID("goods receipt id", id.String())
			if err != nil {
				return err
			}
			uids = append(uids, pgconv.PgUUID(uid))
		}
		rows, err := r.q.WithTx(tx).ListGoodsReceiptsByIDs(ctx, uids)
		if err != nil {
			return fmt.Errorf("goods receipt repo: by ids: %w", err)
		}
		for _, row := range rows {
			g, err := rowToGoodsReceipt(db.PurchaseGoodsReceipt(row))
			if err != nil {
				return err
			}
			out = append(out, g)
		}
		return nil
	})
	return out, err
}

// UpdateByID row-locks the receipt, runs mutator and persists the billing progress and the saga state with its events.
func (r *GoodsReceiptRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id goodsreceipt.ID, mutator func(*goodsreceipt.GoodsReceipt) (bool, error)) error {
	uid, err := parseID("goods receipt id", id.String())
	if err != nil {
		return err
	}
	tid, err := tenantUUID(tenantID)
	if err != nil {
		return err
	}
	was := goodsreceipt.Status("")
	return runInTxUpdate(ctx, r.tx, tenantID,
		func(ctx context.Context, tx pgx.Tx) (*goodsreceipt.GoodsReceipt, error) {
			row, lerr := r.q.WithTx(tx).GetGoodsReceiptByIDForUpdate(ctx, pgconv.PgUUID(uid))
			if lerr != nil {
				return nil, goodsReceiptLookupErr(lerr)
			}
			was = goodsreceipt.Status(row.Status)
			return rowToGoodsReceipt(row)
		},
		mutator,
		func(ctx context.Context, tx pgx.Tx, g *goodsreceipt.GoodsReceipt) error {
			lines, perr := marshalJSON(g.Lines())
			if perr != nil {
				return perr
			}
			params, perr := cancelParams(g.Cancellation())
			if perr != nil {
				return perr
			}
			params.ID, params.Billing, params.Lines = pgconv.PgUUID(uid), string(g.Billing()), lines
			params.Version, params.Status = g.Version(), string(g.Status())
			params.FailureCode, params.FailureLineNo = string(g.Failure().Code), lineNo32(g.Failure().LineNo)
			params.FailureField, params.FailureFieldCode = g.Failure().Field, g.Failure().FieldCode
			params.FailedAt, params.RequestedAt = pgconv.PgTimestamp(g.FailedAt()), pgconv.PgRequiredTimestamp(g.RequestedAt())
			if params.ReleasedBillIds, perr = releasedBillIDs(g.ReleasedBills()); perr != nil {
				return perr
			}
			if perr := r.q.WithTx(tx).UpdateGoodsReceipt(ctx, params); perr != nil {
				return fmt.Errorf("goods receipt repo: update: %w", perr)
			}
			if releasedAt, release := keysReleasedAt(was, g); release {
				if perr := r.q.WithTx(tx).ReleaseGoodsReceiptKeys(ctx, db.ReleaseGoodsReceiptKeysParams{TenantID: tid, GoodsReceiptID: pgconv.PgUUID(uid),
					ReleasedAt: pgconv.PgRequiredTimestamp(releasedAt)}); perr != nil {
					return fmt.Errorf("goods receipt repo: release keys: %w", perr)
				}
			}
			if was == goodsreceipt.StatusPending && g.Status() == goodsreceipt.StatusReceived {
				if perr := r.recordLastPurchasesOf(ctx, tx, g); perr != nil {
					return perr
				}
			}
			return drainEvents(ctx, tx, tenantID, toAny(g.PullEvents()))
		})
}

// keysReleasedAt says when a change frees the delivery the receipt booked: the move into failed, or into cancelled.
func keysReleasedAt(was goodsreceipt.Status, g *goodsreceipt.GoodsReceipt) (time.Time, bool) {
	switch {
	case was == g.Status():
		return time.Time{}, false
	case g.Status() == goodsreceipt.StatusFailed:
		return g.FailedAt(), true
	case g.Status() == goodsreceipt.StatusCancelled:
		return g.Cancellation().CancelledAt, true
	}
	return time.Time{}, false
}

// cancelParams is the cancellation attempt as the cancel_* columns hold it.
func cancelParams(c goodsreceipt.Cancellation) (db.UpdateGoodsReceiptParams, error) {
	p := db.UpdateGoodsReceiptParams{
		CancelReason: c.Reason, CancelRequestedAt: pgconv.PgTimestamp(c.RequestedAt), CancelMaterialsOut: c.MaterialsOut,
		CancelFailureCode: c.FailureCode, CancelFailureBatchNumber: c.FailureBatchNumber, CancelFailureShortQty: c.FailureShortQty,
		CancelledAt: pgconv.PgTimestamp(c.CancelledAt),
	}
	if c.Step != "" {
		step := string(c.Step)
		p.CancelStep = &step
	}
	for _, f := range []struct {
		what, value string
		out         *pgtype.UUID
	}{
		{"cancel requested_by", c.RequestedBy.String(), &p.CancelRequestedByMembershipID},
		{"cancel attempt id", c.AttemptID, &p.CancelAttemptID},
		{"cancel batch id", c.FailureBatchID, &p.CancelFailureBatchID},
	} {
		if f.value == "" {
			continue
		}
		id, err := parseID(f.what, f.value)
		if err != nil {
			return db.UpdateGoodsReceiptParams{}, err
		}
		*f.out = pgconv.PgUUID(id)
	}
	return p, nil
}

func rowToCancellation(row db.PurchaseGoodsReceipt) goodsreceipt.Cancellation {
	c := goodsreceipt.Cancellation{
		Reason: row.CancelReason, RequestedAt: pgconv.TimeFromPg(row.CancelRequestedAt), MaterialsOut: row.CancelMaterialsOut,
		FailureCode: row.CancelFailureCode, FailureBatchNumber: row.CancelFailureBatchNumber, FailureShortQty: row.CancelFailureShortQty,
		CancelledAt: pgconv.TimeFromPg(row.CancelledAt),
	}
	if row.CancelStep != nil {
		c.Step = goodsreceipt.CancelStep(*row.CancelStep)
	}
	if row.CancelRequestedByMembershipID.Valid {
		c.RequestedBy = memberid.ID(pgconv.UUIDFromPg(row.CancelRequestedByMembershipID).String())
	}
	if row.CancelAttemptID.Valid {
		c.AttemptID = pgconv.UUIDFromPg(row.CancelAttemptID).String()
	}
	if row.CancelFailureBatchID.Valid {
		c.FailureBatchID = pgconv.UUIDFromPg(row.CancelFailureBatchID).String()
	}
	return c
}

func goodsReceiptLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return goodsreceipt.ErrNotFound
	}
	return fmt.Errorf("goods receipt repo: get: %w", err)
}

func rowToGoodsReceipt(row db.PurchaseGoodsReceipt) (*goodsreceipt.GoodsReceipt, error) {
	var released []string
	for _, b := range row.ReleasedBillIds {
		released = append(released, pgconv.UUIDFromPg(b).String())
	}
	var lines []goodsreceipt.Line
	if err := json.Unmarshal(row.Lines, &lines); err != nil {
		return nil, fmt.Errorf("goods receipt repo: lines: %w", err)
	}
	po := ""
	if row.PurchaseOrderID.Valid {
		po = pgconv.UUIDFromPg(row.PurchaseOrderID).String()
	}
	return goodsreceipt.UnmarshalFromDB(goodsreceipt.Snapshot{
		ID: goodsreceipt.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		NumberSeq: row.NumberSeq, SupplierID: pgconv.UUIDFromPg(row.SupplierID).String(), PurchaseOrderID: po,
		SupplierRef: row.SupplierRef, ReceivedOn: pgconv.TimeFromPgDate(row.ReceivedOn), Billing: goodsreceipt.Billing(row.Billing),
		Notes: row.Notes, Lines: lines, Version: row.Version, CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
		Status: goodsreceipt.Status(row.Status), FailedAt: pgconv.TimeFromPg(row.FailedAt), RequestedAt: pgconv.TimeFromPg(row.RequestedAt),
		Failure:       goodsreceipt.Failure{Code: goodsreceipt.FailureCode(row.FailureCode), LineNo: int(row.FailureLineNo), Field: row.FailureField, FieldCode: row.FailureFieldCode},
		CreatedBy:     memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		Cancel:        rowToCancellation(row),
		ReleasedBills: released,
	}), nil
}

// releasedBillIDs is the released_bill_ids column: never NULL.
func releasedBillIDs(bills []string) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(bills))
	for _, b := range bills {
		id, err := parseID("released bill id", b)
		if err != nil {
			return nil, err
		}
		out = append(out, pgconv.PgUUID(id))
	}
	return out, nil
}

// lineNo32 is a line number as the column holds it; a receipt has at most a few hundred lines, so the range check never fails.
func lineNo32(n int) int32 {
	if n < 0 || n > math.MaxInt32 {
		return 0
	}
	return int32(n)
}
