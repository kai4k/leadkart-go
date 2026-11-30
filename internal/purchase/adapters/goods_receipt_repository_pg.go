package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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
		}); err != nil {
			return fmt.Errorf("goods receipt repo: insert: %w", err)
		}
		if err := r.addKeys(ctx, tx, g, pgconv.PgUUID(tid), pgconv.PgUUID(sup), pgconv.PgUUID(id), pgconv.PgUUID(by)); err != nil {
			return err
		}
		if err := r.recordLastPurchases(ctx, tx, g, pgconv.PgUUID(tid), pgconv.PgUUID(sup), pgconv.PgUUID(id), pgconv.PgUUID(by)); err != nil {
			return err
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

// FindBooking answers the receipt that already booked a delivered line of the supplier's challan.
func (r *GoodsReceiptRepository) FindBooking(ctx context.Context, tenantID tenant.ID, supplierID, refKey string, lineKeys []string) (int64, bool, error) {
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

// FindLatestWithBatch returns the supplier's latest receipt that took stock into the batch.
func (r *GoodsReceiptRepository) FindLatestWithBatch(ctx context.Context, tenantID tenant.ID, supplierID, batchID string) (*goodsreceipt.GoodsReceipt, error) {
	var out *goodsreceipt.GoodsReceipt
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
			return goodsreceipt.ErrNotFound
		}
		row, err := r.q.WithTx(tx).LatestGoodsReceiptWithBatch(ctx, db.LatestGoodsReceiptWithBatchParams{
			TenantID: pgconv.PgUUID(tid), SupplierID: pgconv.PgUUID(sup), BatchID: batchID})
		if err != nil {
			return goodsReceiptLookupErr(err)
		}
		out, err = rowToGoodsReceipt(row)
		return err
	})
	return out, err
}

// GetByID returns the receipt or [goodsreceipt.ErrNotFound].
func (r *GoodsReceiptRepository) GetByID(ctx context.Context, tenantID tenant.ID, id goodsreceipt.ID) (*goodsreceipt.GoodsReceipt, error) {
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

// UpdateByID row-locks the receipt, runs mutator and persists the billing progress with its events.
func (r *GoodsReceiptRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id goodsreceipt.ID, mutator func(*goodsreceipt.GoodsReceipt) (bool, error)) error {
	uid, err := parseID("goods receipt id", id.String())
	if err != nil {
		return err
	}
	return runInTxUpdate(ctx, r.tx, tenantID,
		func(ctx context.Context, tx pgx.Tx) (*goodsreceipt.GoodsReceipt, error) {
			row, lerr := r.q.WithTx(tx).GetGoodsReceiptByIDForUpdate(ctx, pgconv.PgUUID(uid))
			if lerr != nil {
				return nil, goodsReceiptLookupErr(lerr)
			}
			return rowToGoodsReceipt(row)
		},
		mutator,
		func(ctx context.Context, tx pgx.Tx, g *goodsreceipt.GoodsReceipt) error {
			lines, perr := marshalJSON(g.Lines())
			if perr != nil {
				return perr
			}
			if perr := r.q.WithTx(tx).UpdateGoodsReceiptBilling(ctx, db.UpdateGoodsReceiptBillingParams{
				ID: pgconv.PgUUID(uid), Billing: string(g.Billing()), Lines: lines, Version: g.Version(),
			}); perr != nil {
				return fmt.Errorf("goods receipt repo: update: %w", perr)
			}
			return drainEvents(ctx, tx, tenantID, toAny(g.PullEvents()))
		})
}

func goodsReceiptLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return goodsreceipt.ErrNotFound
	}
	return fmt.Errorf("goods receipt repo: get: %w", err)
}

func rowToGoodsReceipt(row db.PurchaseGoodsReceipt) (*goodsreceipt.GoodsReceipt, error) {
	var lines []goodsreceipt.Line
	if err := json.Unmarshal(row.Lines, &lines); err != nil {
		return nil, fmt.Errorf("goods receipt repo: lines: %w", err)
	}
	po := ""
	if row.PurchaseOrderID.Valid {
		po = pgconv.UUIDFromPg(row.PurchaseOrderID).String()
	}
	return goodsreceipt.UnmarshalFromDB(goodsreceipt.Snapshot{
		ID: goodsreceipt.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		NumberSeq: row.NumberSeq, SupplierID: pgconv.UUIDFromPg(row.SupplierID).String(), PurchaseOrderID: po,
		SupplierRef: row.SupplierRef, ReceivedOn: pgconv.TimeFromPgDate(row.ReceivedOn), Billing: goodsreceipt.Billing(row.Billing),
		Notes: row.Notes, Lines: lines, Version: row.Version, CreatedAt: pgconv.TimeFromPg(row.CreatedAt),
		CreatedBy: membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
	}), nil
}
