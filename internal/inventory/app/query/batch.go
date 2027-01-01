package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// BatchView is the flat read model for a single batch. Per STRICT CQRS
// (TDL canon) query handlers project the write aggregate into this read
// DTO; the [batch.Batch] aggregate NEVER leaks past the app layer into
// ports/. The port serializes this View into the wire BatchDto (1:1).
type BatchView struct {
	ID          string
	ProductID   string
	TenantID    string
	BatchNumber string
	// ManufactureDate and ExpiryDate are the zero time when the batch has none; the texts are
	// empty and the amounts nil when missing (an imported batch).
	ManufactureDate            time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	MRPPaise                   *int64
	PurchasePricePaise         *int64
	// SupplierID is the supplier the manufacturer resolved to on import ("" when none).
	SupplierID string
	// SourceKey is the row an import landed the batch from ("" for one made by hand): its name while it has no
	// number. OpeningStockPending is the opening stock the import could not take in (a fraction), as the file
	// had it, while it is the gap opening_stock; "" otherwise.
	SourceKey, OpeningStockPending string
	// MissingFields is the batch's gaps (completeness field codes), in order; never nil.
	MissingFields       []string
	QuantityOnHand      int64
	QuantityReserved    int64
	QuantityQuarantined int64
	// QuantityAvailable and QuantityUnsellable are the batch free units split by
	// whether the batch is still sellable under the company expiry rule.
	QuantityAvailable  int64
	QuantityUnsellable int64
	// Sellable is the one expiry rule applied to this batch today; LastSellableDay
	// is the last day it may be sold; PastPrintedExpiry is the legal limit. A batch
	// without an expiry is never sellable, has no last sellable day (zero) and is not
	// past its printed expiry; one without its number is never sellable either.
	Sellable          bool
	LastSellableDay   time.Time
	PastPrintedExpiry bool
	Version           int64
	CreatedAt         time.Time
	// Committed is true once the batch has been reserved, sold or returned to its maker: its printed
	// details are then not corrected.
	Committed bool
	// Blocked is a recall; BlockReason says why.
	Blocked     bool
	BlockReason string
	UpdatedAt   time.Time
}

// projectBatch maps the write aggregate to the flat read View — the
// single source of truth for batch read projection.
func projectBatch(b *batch.Batch, w batch.SaleWindow) BatchView {
	sellable := !b.IsBlocked() && b.HasBatchNumber() && b.HasExpiry() && w.IsSellable(b.ExpiryDate())
	bk := b.Buckets(sellable)
	var lastSellable time.Time
	if b.HasExpiry() {
		lastSellable = w.LastSellableDay(b.ExpiryDate())
	}
	return BatchView{
		ID:                         b.ID().String(),
		ProductID:                  b.ProductID().String(),
		TenantID:                   b.TenantID().String(),
		BatchNumber:                b.BatchNumber(),
		ManufactureDate:            b.ManufactureDate(),
		ExpiryDate:                 b.ExpiryDate(),
		ManufacturerName:           b.ManufacturerName(),
		ManufacturingLicenceNumber: b.ManufacturingLicenceNumber(),
		MRPPaise:                   optional(b.MRPPaise()),
		PurchasePricePaise:         optional(b.PurchasePricePaise()),
		SupplierID:                 b.SupplierID(),
		SourceKey:                  sourceKeyOf(b),
		OpeningStockPending:        b.OpeningStockPending(),
		MissingFields:              completeness.Fields(b.MissingFields()),
		QuantityOnHand:             b.QuantityOnHand(),
		QuantityReserved:           b.QuantityReserved(),
		QuantityQuarantined:        b.QuantityQuarantined(),
		QuantityAvailable:          bk.Available,
		QuantityUnsellable:         bk.Unsellable,
		Sellable:                   sellable,
		LastSellableDay:            lastSellable,
		PastPrintedExpiry:          b.HasExpiry() && w.IsPastPrintedExpiry(b.ExpiryDate()),
		Version:                    b.Version(),
		CreatedAt:                  b.CreatedAt(),
		Committed:                  !b.CommittedAt().IsZero(),
		Blocked:                    b.IsBlocked(),
		BlockReason:                b.BlockReason(),
		UpdatedAt:                  b.UpdatedAt(),
	}
}

// optional is the pointer form of a (value, present) pair: nil when absent.
func optional[T any](v T, ok bool) *T { // arch-test:bare-any-generic — a plain value holder.
	if !ok {
		return nil
	}
	return &v
}

// GetBatchQuery — single-batch read.
//
// TenantID is the caller's tenant scope (injected from JWT context by
// the HTTP layer). Per ADR 0062 (TDL canon): tenantID flows through
// explicit query fields, not via context smuggling.
type GetBatchQuery struct {
	TenantID tenancy.ID
	BatchID  batch.ID
}

// BatchReadModel is what the batch queries read: one batch by id, a product's batches by page, and
// its FEFO order. The write model's repository satisfies it; it is declared here so a query never
// depends on the repository's write side.
type BatchReadModel interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id batch.ID) (*batch.Batch, error)
	ListByProductPage(ctx context.Context, tenantID tenancy.ID, productID product.ID, filter batch.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*batch.Batch], error)
	ListFefoForProduct(ctx context.Context, tenantID tenancy.ID, productID product.ID, minSellable time.Time) ([]*batch.Batch, error)
}

// GetBatchHandler returns a Batch or batch.ErrNotFound.
type GetBatchHandler struct {
	batches BatchReadModel
	policy  PolicyReader
	now     func() time.Time
}

// NewGetBatchHandler wires the handler.
func NewGetBatchHandler(batches BatchReadModel, policy PolicyReader, now func() time.Time) GetBatchHandler {
	requireWindow("NewGetBatchHandler", policy, now)
	return GetBatchHandler{batches: batches, policy: policy, now: now}
}

// Handle returns the batch View or batch.ErrNotFound.
func (h GetBatchHandler) Handle(ctx context.Context, q GetBatchQuery) (BatchView, error) {
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return BatchView{}, fmt.Errorf("get batch: %w", err)
	}
	b, err := h.batches.GetByID(ctx, q.TenantID, q.BatchID)
	if err != nil {
		return BatchView{}, err
	}
	return projectBatch(b, w), nil
}

// ListBatchesByProductQuery — cursor-paginated batches list for a Product.
//
// TenantID is the caller's tenant scope (injected from JWT context by
// the HTTP layer).
type ListBatchesByProductQuery struct {
	TenantID       tenancy.ID
	ProductID      product.ID
	Cursor         pagination.Cursor
	PageSize       int
	IncludeExpired bool
}

// ListBatchesByProductHandler returns a keyset-paginated page.
type ListBatchesByProductHandler struct {
	batches BatchReadModel
	policy  PolicyReader
	now     func() time.Time
}

// NewListBatchesByProductHandler wires the handler.
func NewListBatchesByProductHandler(batches BatchReadModel, policy PolicyReader, now func() time.Time) ListBatchesByProductHandler {
	requireWindow("NewListBatchesByProductHandler", policy, now)
	return ListBatchesByProductHandler{batches: batches, policy: policy, now: now}
}

// Handle returns the page of BatchView.
func (h ListBatchesByProductHandler) Handle(ctx context.Context, q ListBatchesByProductQuery) (pagination.Page[BatchView], error) {
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return pagination.Page[BatchView]{}, fmt.Errorf("list batches: %w", err)
	}
	page, err := h.batches.ListByProductPage(ctx, q.TenantID, q.ProductID, batch.ListFilter{
		IncludeExpired: q.IncludeExpired,
		MinSellable:    w.MinSellable,
	}, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[BatchView]{}, fmt.Errorf("list batches: %w", err)
	}
	views := make([]BatchView, 0, len(page.Items))
	for _, b := range page.Items {
		views = append(views, projectBatch(b, w))
	}
	return pagination.Page[BatchView]{
		Items:      views,
		HasMore:    page.HasMore,
		NextCursor: page.NextCursor,
	}, nil
}

// sourceKeyOf is the source key of the row an import landed b from; "" for a batch made by hand.
func sourceKeyOf(b *batch.Batch) string {
	o, _ := b.Origin()
	return o.SourceKey
}
