package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// PurchaseReader is the pgx/sqlc read model of one purchase ([query.PurchaseReader]). It reads under the company's own
// scope (TxScopeTenant via WithinTxPgxTenant): row level security shows a company its own purchase rows and no other's.
type PurchaseReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewPurchaseReader wires the reader.
func NewPurchaseReader(pool *pgxpool.Pool, tx *pg.Transactor) *PurchaseReader {
	return &PurchaseReader{tx: tx, q: db.New(pool)}
}

var _ query.PurchaseReader = (*PurchaseReader)(nil)

// GetPurchase returns the purchase the company holds, or [platformlead.ErrPurchaseNotFound].
func (r *PurchaseReader) GetPurchase(ctx context.Context, tenant platformlead.TenantID, id platformlead.PurchaseID) (platformlead.PurchaseSnapshot, error) {
	pid, err := uuid.Parse(id.String())
	if err != nil {
		return platformlead.PurchaseSnapshot{}, platformlead.ErrPurchaseNotFound
	}
	var out platformlead.PurchaseSnapshot
	err = r.tx.WithinTxPgxTenant(ctx, tenant.String(), func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetLeadPurchase(ctx, pgconv.PgUUID(pid))
		if errors.Is(err, pgx.ErrNoRows) {
			return platformlead.ErrPurchaseNotFound
		}
		if err != nil {
			return fmt.Errorf("purchase reader: get: %w", err)
		}
		out = purchaseFromRow(db.ListLeadPurchasesRow(row)).Snapshot()
		return nil
	})
	return out, err
}
