package stockmovement

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// ErrNotFound — no movement matched the supplied ID in the caller's
// tenant scope. (Movements aren't soft-deleted; rows are append-only.)
var ErrNotFound = errs.New(errs.KindNotFound, "stock_movement", "stock movement not found")

var (
	// ErrNotReversible refuses reversing a movement that was not made by hand.
	ErrNotReversible = errs.New(errs.KindConflict, "stock_movement", "only a movement made by hand can be reversed")
	// ErrAlreadyReversed refuses a second reversal.
	ErrAlreadyReversed = errs.New(errs.KindConflict, "stock_movement", "the movement is already reversed or waiting to be")
)

// Repository persists Movement aggregates. Append-only — no Update path.
//
// The Movement INSERT runs on the SAME tx as the parent Batch UPDATE
// per ADR 0008 + the StockMovement command handler's UoW boundary.
//
// Tenant scoping (ADR 0062 — TDL canon): every method that takes an ID
// without an aggregate ALSO takes an EXPLICIT tenantID parameter. The
// adapter binds the GUC from the parameter at tx-begin (NOT from ctx-
// tenancy.WithID — that's a domain value in context, which Khorikov §11
// + Cheney mark as a hidden input). RLS remains the security backstop.
//
// arch-test:append-only table=inventory.stock_movements — the ledger is written once per movement (ADR 0073).
type Repository interface {
	// Add appends a new ledger row. The aggregate already carries its
	// TenantID — no separate param needed. Drains the aggregate's
	// events into the outbox same-tx. Joins the surrounding UoW tx via
	// pg.TxFromContext when present.
	Add(ctx context.Context, m *Movement) error

	// AddMany appends the opening stock of one import chunk (all of one tenant, [NewImported]) in
	// ONE multi-row statement, joining the ambient unit of work or opening a tenant transaction of
	// its own. Imported movements carry no events; one that has some is refused (this path would
	// lose them). All or nothing.
	AddMany(ctx context.Context, tenantID tenancy.ID, ms []*Movement) error

	// GetByID returns a movement by ID in the supplied tenant scope or
	// ErrNotFound.
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Movement, error)

	// ListByBatchPage returns the per-batch ledger in the supplied
	// tenant, keyset-paginated by (occurred_at DESC, id DESC) per ADR 0038.
	ListByBatchPage(ctx context.Context, tenantID tenancy.ID, batchID batch.ID, req PageRequest) (pagination.Page[*Movement], error)

	// ListByReference returns the tenant's movements carrying sourceReference, oldest first.
	ListByReference(ctx context.Context, tenantID tenancy.ID, sourceReference string) ([]*Movement, error)

	// ListReversed reports which of ids a reversal row points at.
	ListReversed(ctx context.Context, tenantID tenancy.ID, ids []ID) (map[ID]bool, error)
}

// OutstandingReservation is the net still-held reserved quantity for one
// (order, batch) pair, reconstructed from the ledger:
//
//	net = Σ reservation − Σ release   (for a given source_reference)
//
// Returned only for batches with net > 0. The true-hold release/consume
// handlers (ADR 0063 §4) iterate these to know exactly which batches to
// release/ship and by how much — the order events carry no line snapshot,
// so the ledger is the source of truth.
type OutstandingReservation struct {
	BatchID   batch.ID
	ProductID product.ID
	Quantity  int64
}
