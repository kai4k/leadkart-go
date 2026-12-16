// receipt_order_effect_repository_pg.go — the pgx/sqlc-backed [receipteffect.Repository] (migration 20261215010012):
// how a receipt cancel's order step ended, written once in the order's transaction ([ErrNoTx] outside one) and read back
// on a redelivery. Append-only: an outcome is never updated or deleted.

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
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipteffect"
)

// pkReceiptOrderEffects is the key that gives a receipt's cancel one recorded order step.
const pkReceiptOrderEffects = "receipt_order_effects_pkey"

// ReceiptOrderEffectRepository is the pgx/sqlc-backed [receipteffect.Repository].
type ReceiptOrderEffectRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReceiptOrderEffectRepository wires the repository.
func NewReceiptOrderEffectRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ReceiptOrderEffectRepository {
	return &ReceiptOrderEffectRepository{tx: tx, q: db.New(pool)}
}

var _ receipteffect.Repository = (*ReceiptOrderEffectRepository)(nil)

// Add satisfies [receipteffect.Repository]: one insert in the order's transaction on ctx. A second outcome for one
// receipt is [receipteffect.ErrAlreadyRecorded].
func (r *ReceiptOrderEffectRepository) Add(ctx context.Context, e *receipteffect.Effect) error {
	tid, rid, err := tenantAndID(e.TenantID(), e.ReceiptID().String())
	if err != nil {
		return err
	}
	oid, err := pgconv.ParseUUID("order id", e.OrderID())
	if err != nil {
		return err
	}
	by, err := pgconv.ParseUUID("created by membership id", e.By().String())
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	if err := r.q.WithTx(tx).InsertReceiptOrderEffect(ctx, db.InsertReceiptOrderEffectParams{TenantID: tid, ReceiptID: rid, OrderID: oid,
		Status: string(e.Status()), Reason: string(e.Reason()), OrderState: e.OrderState().String(),
		OccurredAt: pgconv.PgRequiredTimestamp(e.OccurredAt()), CreatedByMembershipID: by}); err != nil {
		if isUniqueViolation(err, pkReceiptOrderEffects) {
			return fmt.Errorf("receipt order effect repo: insert: %w: %w", receipteffect.ErrAlreadyRecorded, err)
		}
		return fmt.Errorf("receipt order effect repo: insert: %w", err)
	}
	return nil
}

// GetByID satisfies [receipteffect.Repository]: the outcome of the receipt's cancel, or [receipteffect.ErrNotFound].
// Joins a surrounding transaction.
func (r *ReceiptOrderEffectRepository) GetByID(ctx context.Context, tenantID tenant.ID, receiptID receipteffect.ID) (*receipteffect.Effect, error) {
	tid, rid, err := tenantAndID(tenantID, receiptID.String())
	if err != nil {
		return nil, receipteffect.ErrNotFound
	}
	var out *receipteffect.Effect
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetReceiptOrderEffect(ctx, db.GetReceiptOrderEffectParams{TenantID: tid, ReceiptID: rid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return receipteffect.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("receipt order effect repo: get: %w", qerr)
		}
		out = receipteffect.UnmarshalFromDB(receipteffect.Snapshot{ReceiptID: receiptID, TenantID: tenantID,
			OrderID: pgconv.UUIDFromPg(row.OrderID).String(), Status: receipteffect.Status(row.Status), Reason: receipteffect.Reason(row.Reason),
			OrderState: order.State(row.OrderState), OccurredAt: pgconv.TimeFromPg(row.OccurredAt),
			By: membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String())})
		return nil
	})
	return out, err
}
