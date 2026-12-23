package batch

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// ErrNotFound — no LIVE batch matched the supplied ID / lookup criteria
// in the caller's tenant scope.
var ErrNotFound = errs.New(errs.KindNotFound, "batch", "batch not found")

// ErrBatchNumberTaken — adapter surfaces this on the partial-unique-
// index violation for (product_id, batch_number).
var ErrBatchNumberTaken = errs.New(errs.KindAlreadyExists, "batch", "batch_number already exists for this product")

// ErrSourceKeyTaken - adapter surfaces this on the unique-index violation for (tenant_id,
// source_key): the tenant already holds a batch landed from that import source key. The import's
// commit maps it to bulkimport.ErrConflict.
var ErrSourceKeyTaken = errs.New(errs.KindAlreadyExists, "batch", "source key already taken in this tenant")

// Keyed is a batch named by its source key: its id and the import that landed it.
type Keyed struct {
	ID       ID
	ImportID uuid.UUID
}

// ListFilter is the filter set the GET /v1/inventory/products/{id}/batches
// endpoint surfaces. A batch is never deleted (ADR 0073).
type ListFilter struct {
	// MinSellable is the one expiry bound (common/expiry.MinSellableExpiry): a
	// batch is sellable exactly when its expiry_date >= MinSellable. Unless
	// IncludeExpired is set, only sellable batches are listed.
	MinSellable time.Time
	// IncludeExpired when true returns expired batches alongside live
	// ones; default (false) filters them out at SQL level.
	IncludeExpired bool
}

// Repository persists Batch aggregates.
//
// Tenant scoping (ADR 0062 — TDL canon): every method that takes an ID
// without an aggregate ALSO takes an EXPLICIT tenantID parameter. The
// adapter binds the GUC from the parameter at tx-begin (NOT from ctx-
// tenancy.WithID — that's a domain value in context, which Khorikov §11
// + Cheney mark as a hidden input). RLS remains the security backstop;
// the explicit param is the API surface contract.
type Repository interface {
	// Add persists a brand-new batch. The aggregate already carries its
	// TenantID — no separate param needed. Drains aggregate events into
	// the outbox same-tx. Returns ErrBatchNumberTaken on unique-index
	// violation; ErrNotFound if the parent product_id doesn't exist
	// in the tenant scope (FK violation surfaced friendly).
	Add(ctx context.Context, b *Batch) error

	// UpdateByID loads (scoped to tenantID) → updateFn → persist + emits
	// events under one tenant-scoped tx with optimistic-concurrency check
	// (WHERE version=$). Returns ErrConcurrencyConflict on
	// row-not-found-by-version; callers (the command handler) implement
	// a small retry loop.
	UpdateByID(ctx context.Context, tenantID tenancy.ID, id ID, updateFn func(*Batch) (bool, error)) error

	// GetByID returns a LIVE batch in the supplied tenant or ErrNotFound.
	GetByID(ctx context.Context, tenantID tenancy.ID, id ID) (*Batch, error)

	// GetByProductAndNumber returns the batch a manufacturer's batch number names for the product,
	// or ErrNotFound. A goods receipt uses it to add stock to a batch that exists, or to create it.
	GetByProductAndNumber(ctx context.Context, tenantID tenancy.ID, productID product.ID, batchNumber string) (*Batch, error)

	// ListByProductPage returns batches for the supplied product in the
	// supplied tenant, ordered (expiry_date DESC NULLS FIRST, id DESC): the
	// batches without an expiry (imported, waiting for it to be filled) first,
	// then the dated ones, latest expiry first. (FEFO is ListFefoForProduct.)
	ListByProductPage(ctx context.Context, tenantID tenancy.ID, productID product.ID, filter ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*Batch], error)

	// ListFefoForProduct returns live, in-stock, not-yet-expired batches
	// for productID in tenantID, ordered by (expiry_date ASC, id ASC)
	// — First-Expired-First-Out per BRD §6.5.
	//
	// `now` is the wall-clock instant used to determine expiry; passed
	// in explicitly per the clock-injection refactor so the handler +
	// adapter share one moment for the filter predicate.
	//
	// Returns ALL eligible batches (no cursor pagination) because the
	// dispatch picker needs the full set to compute multi-batch
	// allocations against a single order quantity.
	ListFefoForProduct(ctx context.Context, tenantID tenancy.ID, productID product.ID, minSellable time.Time) ([]*Batch, error)

	// ListIncompleteForProduct returns the product's batches FEFO leaves out only for a gap: they
	// hold free units and have no expiry, or a sellable expiry (>= minSellable) and no MRP
	// (imported batches). A missing expiry first, then oldest first: a short reservation names the
	// first as the gap to fill.
	ListIncompleteForProduct(ctx context.Context, tenantID tenancy.ID, productID product.ID, minSellable time.Time) ([]*Batch, error)

	// AddMany persists the batches of one import chunk (all of one tenant) in ONE multi-row
	// statement, joining the ambient unit of work or opening a tenant transaction of its own.
	// Each imported batch records [Registered]; the chunk's are one integration event. A batch with
	// any other event is refused (this path would lose it). ErrBatchNumberTaken when a batch number is taken; product.ErrNotFound when a product
	// is not the tenant's. All or nothing.
	AddMany(ctx context.Context, tenantID tenancy.ID, bs []*Batch) error

	// ListIDsBySourceKeys answers the batches of the tenant landed from one of keys (an import source
	// key, uq_batches_source_key), keyed by the source key. Joins the ambient unit of work.
	ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string]Keyed, error)

	// ListIDsByPendingMakerKeys answers the batches of the tenant still waiting on one of keys as the supplier
	// source key their import named as the maker ([Batch.PendingMakerKey]), grouped by key, oldest first.
	// Joins the ambient unit of work.
	ListIDsByPendingMakerKeys(ctx context.Context, tenantID tenancy.ID, keys []string) (map[string][]ID, error)

	// ListPendingMakerKeys answers the distinct keys the batches ids still wait on (none for a batch that
	// waits on nothing). Joins the ambient unit of work.
	ListPendingMakerKeys(ctx context.Context, tenantID tenancy.ID, ids []ID) ([]string, error)

	// UpdateByIDs is [Repository.UpdateByID] for many batches of the tenant in ONE transaction: it
	// locks them (in id order), calls updateFn on each, persists the ones that answer (true, nil) in one
	// round trip and drains their events together. (_, err) rolls back all. An id that is not the tenant's
	// is skipped.
	UpdateByIDs(ctx context.Context, tenantID tenancy.ID, ids []ID, updateFn func(*Batch) (bool, error)) error

	// ListIDsByNumber answers the batches of the tenant that hold one of keys (a batch number
	// under a product: uq_batches_product_number). An import reads it to name the record a row's
	// batch number clashes with. Joins the ambient unit of work.
	ListIDsByNumber(ctx context.Context, tenantID tenancy.ID, keys []NumberKey) (map[NumberKey]ID, error)
}

// NumberKey names a batch by its product and batch number, the pair no two batches share.
type NumberKey struct {
	ProductID   product.ID
	BatchNumber string
}
