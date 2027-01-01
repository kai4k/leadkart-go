package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// PurchaseOrderRepository is the pgx/sqlc-backed [purchaseorder.Repository].
type PurchaseOrderRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewPurchaseOrderRepository wires the repository.
func NewPurchaseOrderRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PurchaseOrderRepository {
	return &PurchaseOrderRepository{tx: tx, q: db.New(pool)}
}

var _ purchaseorder.Repository = (*PurchaseOrderRepository)(nil)

// Add persists a new order and drains its events; joins the surrounding transaction.
func (r *PurchaseOrderRepository) Add(ctx context.Context, po *purchaseorder.PurchaseOrder) error {
	return runInTx(ctx, r.tx, po.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		id, err := parseID("purchase order id", po.ID().String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", po.TenantID().String())
		if err != nil {
			return err
		}
		sup, err := parseID("supplier id", po.SupplierID())
		if err != nil {
			return err
		}
		by, err := parseID("created_by", po.CreatedBy().String())
		if err != nil {
			return err
		}
		lines, err := marshalJSON(po.Lines())
		if err != nil {
			return err
		}
		seller, supplierParty, err := orderParties(po)
		if err != nil {
			return err
		}
		if err := r.q.WithTx(tx).InsertPurchaseOrder(ctx, db.InsertPurchaseOrderParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), NumberSeq: po.NumberSeq(), SupplierID: pgconv.PgUUID(sup),
			State: string(po.State()), ExpectedOn: datePtr(po.ExpectedOn()), Notes: po.Notes(), Reason: po.Reason(), Lines: lines,
			TotalPaise: po.Total(), Version: po.Version(), CreatedAt: pgconv.PgRequiredTimestamp(po.CreatedAt()),
			UpdatedAt: pgconv.PgRequiredTimestamp(po.UpdatedAt()), CreatedByMembershipID: pgconv.PgUUID(by), Seller: seller, Supplier: supplierParty,
		}); err != nil {
			return fmt.Errorf("purchase order repo: insert: %w", err)
		}
		return drainEvents(ctx, tx, po.TenantID(), toAny(po.PullEvents()))
	})
}

// GetByID returns the order or [purchaseorder.ErrNotFound].
func (r *PurchaseOrderRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id purchaseorder.ID) (*purchaseorder.PurchaseOrder, error) {
	var out *purchaseorder.PurchaseOrder
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("purchase order id", id.String())
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetPurchaseOrderByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return purchaseOrderLookupErr(err)
		}
		out, err = rowToPurchaseOrder(row)
		return err
	})
	return out, err
}

// UpdateByID row-locks the order, runs mutator and persists the change with its events.
func (r *PurchaseOrderRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id purchaseorder.ID, mutator func(*purchaseorder.PurchaseOrder) (bool, error)) error {
	uid, err := parseID("purchase order id", id.String())
	if err != nil {
		return err
	}
	return runInTxUpdate(ctx, r.tx, tenantID,
		func(ctx context.Context, tx pgx.Tx) (*purchaseorder.PurchaseOrder, error) {
			row, lerr := r.q.WithTx(tx).GetPurchaseOrderByIDForUpdate(ctx, pgconv.PgUUID(uid))
			if lerr != nil {
				return nil, purchaseOrderLookupErr(lerr)
			}
			return rowToPurchaseOrder(row)
		},
		mutator,
		func(ctx context.Context, tx pgx.Tx, po *purchaseorder.PurchaseOrder) error {
			sup, perr := parseID("supplier id", po.SupplierID())
			if perr != nil {
				return perr
			}
			lines, perr := marshalJSON(po.Lines())
			if perr != nil {
				return perr
			}
			seller, supplierParty, perr := orderParties(po)
			if perr != nil {
				return perr
			}
			if perr := r.q.WithTx(tx).UpdatePurchaseOrder(ctx, db.UpdatePurchaseOrderParams{
				ID: pgconv.PgUUID(uid), SupplierID: pgconv.PgUUID(sup), State: string(po.State()), ExpectedOn: datePtr(po.ExpectedOn()),
				Notes: po.Notes(), Reason: po.Reason(), Lines: lines, TotalPaise: po.Total(), Version: po.Version(),
				UpdatedAt: pgconv.PgRequiredTimestamp(po.UpdatedAt()), Seller: seller, Supplier: supplierParty,
			}); perr != nil {
				return fmt.Errorf("purchase order repo: update: %w", perr)
			}
			return drainEvents(ctx, tx, tenantID, toAny(po.PullEvents()))
		})
}

func purchaseOrderLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return purchaseorder.ErrNotFound
	}
	return fmt.Errorf("purchase order repo: get: %w", err)
}

func rowToPurchaseOrder(row db.PurchasePurchaseOrder) (*purchaseorder.PurchaseOrder, error) {
	var lines []purchaseorder.Line
	if err := json.Unmarshal(row.Lines, &lines); err != nil {
		return nil, fmt.Errorf("purchase order repo: lines: %w", err)
	}
	var parties *company.Parties
	if row.Seller != nil {
		p, err := partiesFrom(row.Seller, row.Supplier)
		if err != nil {
			return nil, fmt.Errorf("purchase order repo: %w", err)
		}
		parties = &p
	}
	return purchaseorder.UnmarshalFromDB(purchaseorder.Snapshot{Parties: parties,
		ID: purchaseorder.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		NumberSeq: row.NumberSeq, SupplierID: pgconv.UUIDFromPg(row.SupplierID).String(), State: purchaseorder.State(row.State),
		ExpectedOn: dateOrNil(row.ExpectedOn), Notes: row.Notes, Reason: row.Reason, Lines: lines, Version: row.Version,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		CreatedBy: memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
	}), nil
}

// orderParties are the seller and supplier columns: NULL for a draft.
func orderParties(po *purchaseorder.PurchaseOrder) (seller, supplier []byte, err error) {
	if po.Parties() == nil {
		return nil, nil, nil
	}
	return marshalParties(*po.Parties())
}
