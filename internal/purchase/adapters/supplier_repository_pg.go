package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// SupplierRepository is the pgx/sqlc-backed [supplier.Repository].
type SupplierRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewSupplierRepository wires the repository.
func NewSupplierRepository(pool *pgxpool.Pool, tx *pg.Transactor) *SupplierRepository {
	return &SupplierRepository{tx: tx, q: db.New(pool)}
}

var _ supplier.Repository = (*SupplierRepository)(nil)

// uqLiveGSTIN is the unique index that allows one live supplier per GSTIN.
const uqLiveGSTIN = "uq_purchase_suppliers_live_gstin"

// uqSourceKey is the unique index on the key an import landed a supplier under.
const uqSourceKey = "uq_purchase_suppliers_source_key"

// Add persists a new supplier and drains its events; joins the surrounding transaction.
func (r *SupplierRepository) Add(ctx context.Context, s *supplier.Supplier) error {
	return runInTx(ctx, r.tx, s.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		id, err := parseID("supplier id", s.ID().String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", s.TenantID().String())
		if err != nil {
			return err
		}
		by, err := optUUID(s.CreatedBy().String())
		if err != nil {
			return fmt.Errorf("supplier repo: created_by: %w", err)
		}
		d := s.Details()
		err = r.q.WithTx(tx).InsertSupplier(ctx, db.InsertSupplierParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), Name: d.Name, Kind: string(d.Kind),
			Gstin: textOrNil(d.GSTIN), Pan: textOrNil(d.PAN), StateCode: d.StateCode, Address: d.Address, Phone: d.Phone, Email: d.Email,
			PaymentTermsDays: int32(d.PaymentTermsDays), MsmeUdyam: d.MSMEUdyam, MsmeCategory: string(d.MSMECategory), //nolint:gosec // bounded 0..365 by the aggregate
			DrugLicence: d.DrugLicence, MfgLicence: d.MfgLicence, IsActive: s.IsActive(), Version: s.Version(),
			CreatedAt: pgconv.PgRequiredTimestamp(s.CreatedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt()), CreatedByMembershipID: by,
			OperatorPersonID: pgconv.PgUUIDOrNull(s.OperatorPersonID()),
			ImportID:         importIDOf(s.Origin()), SourceKey: sourceKeyOf(s.Origin()),
		})
		if err != nil {
			if isUnique(err, uqLiveGSTIN) {
				return supplier.ErrGSTINTaken
			}
			if isUnique(err, uqSourceKey) {
				return supplier.ErrSourceKeyTaken
			}
			return fmt.Errorf("supplier repo: insert: %w", err)
		}
		return drainEvents(ctx, tx, s.TenantID(), toAny(s.PullEvents()))
	})
}

// GetByID returns the supplier or [supplier.ErrNotFound].
func (r *SupplierRepository) GetByID(ctx context.Context, tenantID tenant.ID, id supplier.ID) (*supplier.Supplier, error) {
	var out *supplier.Supplier
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("supplier id", id.String())
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetSupplierByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return supplierLookupErr(err)
		}
		out = rowToSupplier(row)
		return nil
	})
	return out, err
}

// UpdateByID row-locks the supplier, runs mutator and persists the change with its events.
func (r *SupplierRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id supplier.ID, mutator func(*supplier.Supplier) (bool, error)) error {
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("supplier id", id.String())
		if err != nil {
			return err
		}
		q := r.q.WithTx(tx)
		row, err := q.GetSupplierByIDForUpdate(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return supplierLookupErr(err)
		}
		s := rowToSupplier(row)
		persist, err := mutator(s)
		if err != nil || !persist {
			return err
		}
		d := s.Details()
		err = q.UpdateSupplier(ctx, db.UpdateSupplierParams{
			ID: pgconv.PgUUID(uid), Name: d.Name, Kind: string(d.Kind), Gstin: textOrNil(d.GSTIN), Pan: textOrNil(d.PAN),
			StateCode: d.StateCode, Address: d.Address, Phone: d.Phone, Email: d.Email,
			PaymentTermsDays: int32(d.PaymentTermsDays), MsmeUdyam: d.MSMEUdyam, MsmeCategory: string(d.MSMECategory), //nolint:gosec // bounded 0..365 by the aggregate
			DrugLicence: d.DrugLicence, MfgLicence: d.MfgLicence, IsActive: s.IsActive(), Version: s.Version(),
			UpdatedAt: pgconv.PgRequiredTimestamp(s.UpdatedAt()),
		})
		if err != nil {
			if isUnique(err, uqLiveGSTIN) {
				return supplier.ErrGSTINTaken
			}
			return fmt.Errorf("supplier repo: update: %w", err)
		}
		return drainEvents(ctx, tx, tenantID, toAny(s.PullEvents()))
	})
}

func supplierLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return supplier.ErrNotFound
	}
	return fmt.Errorf("supplier repo: get: %w", err)
}

func rowToSupplier(row db.PurchaseSupplier) *supplier.Supplier {
	return supplier.UnmarshalFromDB(supplier.Snapshot{
		ID: supplier.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Details: supplier.Details{
			Name: row.Name, Kind: supplier.Kind(row.Kind), GSTIN: derefText(row.Gstin), PAN: derefText(row.Pan), StateCode: row.StateCode,
			Address: row.Address, Phone: row.Phone, Email: row.Email, PaymentTermsDays: int(row.PaymentTermsDays),
			MSMEUdyam: row.MsmeUdyam, MSMECategory: supplier.MSMECategory(row.MsmeCategory), DrugLicence: row.DrugLicence, MfgLicence: row.MfgLicence,
		},
		Active: row.IsActive, Version: row.Version, CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		CreatedBy:        optionalMembership(row.CreatedByMembershipID),
		OperatorPersonID: pgconv.UUIDFromPg(row.OperatorPersonID), Origin: originOf(row),
	})
}

// importIDOf is the import a supplier landed under, NULL for one made by hand.
func importIDOf(o *bulkimport.Origin) pgtype.UUID {
	if o == nil {
		return pgtype.UUID{}
	}
	return pgconv.PgUUID(o.ImportID)
}

// sourceKeyOf is the key a supplier landed under, NULL for one made by hand.
func sourceKeyOf(o *bulkimport.Origin) *string {
	if o == nil {
		return nil
	}
	return &o.SourceKey
}

// originOf is the origin a supplier row carries; nil for one made by hand.
func originOf(row db.PurchaseSupplier) *bulkimport.Origin {
	if row.SourceKey == nil || !row.ImportID.Valid {
		return nil
	}
	return &bulkimport.Origin{ImportID: pgconv.UUIDFromPg(row.ImportID), SourceKey: *row.SourceKey}
}
