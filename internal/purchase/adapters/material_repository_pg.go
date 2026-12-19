package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// MaterialRepository is the pgx/sqlc-backed [material.Repository]: the material row, its append-only
// ledger rows and its events are written in one transaction.
type MaterialRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewMaterialRepository wires the repository.
func NewMaterialRepository(pool *pgxpool.Pool, tx *pg.Transactor) *MaterialRepository {
	return &MaterialRepository{tx: tx, q: db.New(pool)}
}

var _ material.Repository = (*MaterialRepository)(nil)

// uqMaterialName is the unique (tenant, name_key) constraint.
const uqMaterialName = "materials_tenant_id_name_key_key"

// Add persists a new material and drains its events; joins the surrounding transaction.
func (r *MaterialRepository) Add(ctx context.Context, m *material.Material) error {
	return runInTx(ctx, r.tx, m.TenantID(), func(ctx context.Context, tx pgx.Tx) error {
		id, err := parseID("material id", m.ID().String())
		if err != nil {
			return err
		}
		tid, err := parseID("tenant id", m.TenantID().String())
		if err != nil {
			return err
		}
		by, err := parseID("created_by", m.CreatedBy().String())
		if err != nil {
			return err
		}
		d := m.Details()
		err = r.q.WithTx(tx).InsertMaterial(ctx, db.InsertMaterialParams{
			ID: pgconv.PgUUID(id), TenantID: pgconv.PgUUID(tid), Name: d.Name, NameKey: m.NameKey(), Unit: d.Unit, Hsn: d.HSN,
			GstRateBps: int32(d.GSTRateBps), ReorderLevel: d.ReorderLevel, QuantityOnHand: m.OnHand(), IsActive: m.IsActive(), //nolint:gosec // bounded 0..4000 by the aggregate
			Version: m.Version(), CreatedAt: pgconv.PgRequiredTimestamp(m.CreatedAt()), UpdatedAt: pgconv.PgRequiredTimestamp(m.UpdatedAt()),
			CreatedByMembershipID: pgconv.PgUUID(by),
		})
		if err != nil {
			if isUnique(err, uqMaterialName) {
				return material.ErrNameTaken
			}
			return fmt.Errorf("material repo: insert: %w", err)
		}
		return drainEvents(ctx, tx, m.TenantID(), toAny(m.PullEvents()))
	})
}

// GetByID returns the material or [material.ErrNotFound].
func (r *MaterialRepository) GetByID(ctx context.Context, tenantID tenant.ID, id material.ID) (*material.Material, error) {
	var out *material.Material
	err := runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("material id", id.String())
		if err != nil {
			return err
		}
		row, err := r.q.WithTx(tx).GetMaterialByID(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return materialLookupErr(err)
		}
		out = rowToMaterial(row)
		return nil
	})
	return out, err
}

// UpdateByID row-locks the material, runs mutator and persists the row, the queued ledger rows and
// the events. A mutator that queued a stock movement needs the company's packing-material lock on the
// transaction ([material.ErrMaterialLockNotHeld]); a change of the master alone does not.
func (r *MaterialRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id material.ID, mutator func(*material.Material) (bool, error)) error {
	return runInTx(ctx, r.tx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		uid, err := parseID("material id", id.String())
		if err != nil {
			return err
		}
		q := r.q.WithTx(tx)
		row, err := q.GetMaterialByIDForUpdate(ctx, pgconv.PgUUID(uid))
		if err != nil {
			return materialLookupErr(err)
		}
		m := rowToMaterial(row)
		persist, err := mutator(m)
		if err != nil || !persist {
			return err
		}
		movements := m.PullMovements()
		if len(movements) > 0 {
			lockTenant, err := pgconv.ParseUUID("tenant id", tenantID.String())
			if err != nil {
				return err
			}
			if err := requireMaterialLock(ctx, tx, lockTenant); err != nil {
				return err
			}
		}
		d := m.Details()
		err = q.UpdateMaterial(ctx, db.UpdateMaterialParams{
			ID: pgconv.PgUUID(uid), Name: d.Name, NameKey: m.NameKey(), Unit: d.Unit, Hsn: d.HSN,
			GstRateBps: int32(d.GSTRateBps), ReorderLevel: d.ReorderLevel, QuantityOnHand: m.OnHand(), IsActive: m.IsActive(), //nolint:gosec // bounded 0..4000 by the aggregate
			Version: m.Version(), UpdatedAt: pgconv.PgRequiredTimestamp(m.UpdatedAt()),
		})
		if err != nil {
			if isUnique(err, uqMaterialName) {
				return material.ErrNameTaken
			}
			return fmt.Errorf("material repo: update: %w", err)
		}
		tid, err := parseID("tenant id", tenantID.String())
		if err != nil {
			return err
		}
		for _, mv := range movements {
			mid, perr := parseID("movement id", mv.MovementID)
			if perr != nil {
				return perr
			}
			actor, perr := parseID("actor", mv.Actor.String())
			if perr != nil {
				return perr
			}
			if err := q.InsertMaterialMovement(ctx, db.InsertMaterialMovementParams{
				ID: pgconv.PgUUID(mid), TenantID: pgconv.PgUUID(tid), MaterialID: pgconv.PgUUID(uid), Kind: string(mv.Kind),
				Quantity: mv.Quantity, OnHandAfter: mv.OnHandAfter, Reference: mv.Reference,
				OccurredAt: pgconv.PgRequiredTimestamp(mv.OccurredAt), CreatedByMembershipID: pgconv.PgUUID(actor),
			}); err != nil {
				return fmt.Errorf("material repo: insert movement: %w", err)
			}
		}
		return drainEvents(ctx, tx, tenantID, toAny(m.PullEvents()))
	})
}

func materialLookupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return material.ErrNotFound
	}
	return fmt.Errorf("material repo: get: %w", err)
}

func rowToMaterial(row db.PurchaseMaterial) *material.Material {
	return material.UnmarshalFromDB(material.Snapshot{
		ID: material.ID(pgconv.UUIDFromPg(row.ID).String()), TenantID: tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Details: material.Details{Name: row.Name, Unit: row.Unit, HSN: row.Hsn, GSTRateBps: int(row.GstRateBps), ReorderLevel: row.ReorderLevel},
		OnHand:  row.QuantityOnHand, Active: row.IsActive, Version: row.Version,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), UpdatedAt: pgconv.TimeFromPg(row.UpdatedAt),
		CreatedBy: membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
	})
}
