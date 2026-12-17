// Package adapters holds the Orders module's outbound adapters per ADR 0002:
// pgx/sqlc-backed aggregate repositories, the gapless invoice-number
// allocator, and the outbox writer. Concrete (non-interface) types — domain
// consumers in internal/orders/app depend on the interfaces declared beside
// them in internal/orders/domain/*.
//
// All pgtype⇄scalar conversion goes through internal/common/pgconv (ADR 0066).
package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// InvoiceNumberAllocator is the pgx/sqlc-backed [invoicenumber.Allocator].
// It MUST run inside the order's UoW tx (carried on ctx via
// [pg.TxFromContext]); the increment is part of that tx, so a rollback rolls
// the number back and the sequence stays gapless (ADR 0063 §3).
type InvoiceNumberAllocator struct {
	q *db.Queries
}

// NewInvoiceNumberAllocator wires the allocator.
func NewInvoiceNumberAllocator(pool *pgxpool.Pool) *InvoiceNumberAllocator {
	return &InvoiceNumberAllocator{q: db.New(pool)}
}

var _ invoicenumber.Allocator = (*InvoiceNumberAllocator)(nil)

// ErrNoTx is returned when Allocate runs without a surrounding UoW tx on ctx —
// allocating outside a tx would leak a number on any later rollback.
var ErrNoTx = errors.New("orders: invoice-number allocation must run inside a UoW tx")

// Allocate returns the next gapless number of the document issued at at. It
// places at in its financial year (the business-day offset of the company's
// commerce policy, read from the replica), lazily creates the sequence row,
// atomically increments + returns last_used, and only then reads the kind's
// prefix: the counter row is held by then, so a prefix change never
// interleaves (the serial order and the prefix order agree). All inside the
// ctx tx.
func (a *InvoiceNumberAllocator) Allocate(
	ctx context.Context, tenantID tenant.ID, at time.Time, kind invoicenumber.Kind,
) (invoicenumber.Number, error) {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return invoicenumber.Number{}, ErrNoTx
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return invoicenumber.Number{}, fmt.Errorf("orders: parse tenant id %q: %w", tenantID, err)
	}
	q := a.q.WithTx(tx)
	policy, err := readPolicyOrInitial(ctx, q, tid)
	if err != nil {
		return invoicenumber.Number{}, fmt.Errorf("orders: read numbering policy: %w", err)
	}
	fy := invoicenumber.FinancialYearAt(at, policy.Policy.Expiry.BusinessDayUTCOffsetMinutes)
	if err := q.EnsureInvoiceNumberSequence(ctx, db.EnsureInvoiceNumberSequenceParams{
		TenantID:      pgconv.PgUUID(tid),
		FinancialYear: fy.String(),
		Kind:          kind.String(),
	}); err != nil {
		return invoicenumber.Number{}, fmt.Errorf("orders: ensure invoice-number sequence: %w", err)
	}
	seq, err := q.AllocateInvoiceNumber(ctx, db.AllocateInvoiceNumberParams{
		TenantID:      pgconv.PgUUID(tid),
		FinancialYear: fy.String(),
		Kind:          kind.String(),
	})
	if err != nil {
		return invoicenumber.Number{}, fmt.Errorf("orders: allocate invoice number: %w", err)
	}
	// A fresh statement after the row lock sees every policy committed before this serial was ours.
	policy, err = readPolicyOrInitial(ctx, q, tid)
	if err != nil {
		return invoicenumber.Number{}, fmt.Errorf("orders: read numbering prefix: %w", err)
	}
	return invoicenumber.NewInSeries(invoicenumber.Series{Kind: kind, Prefix: invoicenumber.PrefixFor(policy.Policy, kind), FinancialYear: fy}, seq)
}
