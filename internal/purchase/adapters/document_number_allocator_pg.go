package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

// DocumentNumberAllocator is the pgx/sqlc-backed [docnumber.Allocator]. It MUST run inside the
// document's own transaction (carried on ctx via [pg.TxFromContext]): the increment is part of that
// transaction, so a rollback gives the number back and the company's sequence never has a hole.
type DocumentNumberAllocator struct {
	q *db.Queries
}

// NewDocumentNumberAllocator wires the allocator.
func NewDocumentNumberAllocator(pool *pgxpool.Pool) *DocumentNumberAllocator {
	return &DocumentNumberAllocator{q: db.New(pool)}
}

var _ docnumber.Allocator = (*DocumentNumberAllocator)(nil)

// Allocate returns the next number of (tenant, kind): one upsert that creates the counter at 1 or
// increments it, holding the row lock until the surrounding transaction ends.
func (a *DocumentNumberAllocator) Allocate(ctx context.Context, tenantID tenant.ID, actor membership.ID, kind docnumber.Kind) (int64, error) {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return 0, ErrNoTx
	}
	if !kind.IsValid() {
		return 0, fmt.Errorf("%w: kind %q unknown", docnumber.ErrInvalid, kind)
	}
	tid, err := parseID("tenant id", tenantID.String())
	if err != nil {
		return 0, err
	}
	by, err := parseID("actor", actor.String())
	if err != nil {
		return 0, err
	}
	seq, err := a.q.WithTx(tx).AllocatePurchaseNumber(ctx, db.AllocatePurchaseNumberParams{TenantID: pgconv.PgUUID(tid), Kind: kind.String(), CreatedByMembershipID: pgconv.PgUUID(by)})
	if err != nil {
		return 0, fmt.Errorf("purchase: allocate %s number: %w", kind, err)
	}
	return seq, nil
}
