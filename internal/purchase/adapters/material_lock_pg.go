// material_lock_pg.go — the company's packing-material lock: [command.MaterialLocker] over a transaction-scoped
// advisory lock, and the check a material's stock movement makes that its transaction holds it.

package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// MaterialLock is the pgx/sqlc-backed [command.MaterialLocker].
type MaterialLock struct {
	q *db.Queries
}

// NewMaterialLock wires the lock.
func NewMaterialLock(pool *pgxpool.Pool) *MaterialLock {
	return &MaterialLock{q: db.New(pool)}
}

var _ command.MaterialLocker = (*MaterialLock)(nil)

// LockMaterials satisfies [command.MaterialLocker]: the company's packing-material lock for the rest of the
// transaction on ctx ([ErrNoTx] outside one).
func (l *MaterialLock) LockMaterials(ctx context.Context, tenantID tenant.ID) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return err
	}
	if err := l.q.WithTx(tx).LockMaterials(ctx, tid); err != nil {
		return fmt.Errorf("purchase adapters: lock the company's packing materials: %w", err)
	}
	return nil
}

// requireMaterialLock answers [material.ErrMaterialLockNotHeld] unless tx holds the company's packing-material lock.
// The answer is remembered for the rest of the transaction ([heldMemoOf]).
func requireMaterialLock(ctx context.Context, tx pgx.Tx, tid pgtype.UUID) error {
	memo := heldMemoOf(tx)
	if memo.materials[tid] {
		return nil
	}
	held, err := db.New(tx).MaterialLockHeld(ctx, tid)
	if err != nil {
		return fmt.Errorf("purchase adapters: check the packing-material lock: %w", err)
	}
	if !held {
		return material.ErrMaterialLockNotHeld
	}
	memo.materials[tid] = true
	return nil
}
