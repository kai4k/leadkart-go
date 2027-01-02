package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// ProductMovementView is a ledger row of a whole product (C-5): the movement plus the number of the
// batch it moved, read in one join so a line names its batch without a lookup per line.
type ProductMovementView struct {
	MovementView
	BatchNumber string
}

// ProductMovementReader is the read side of a product's ledger, declared with its consumer; the
// implementation lives in inventory/adapters.
type ProductMovementReader interface {
	// ProductExists is whether the company has the product (active or inactive).
	ProductExists(ctx context.Context, tenantID tenancy.ID, id product.ID) (bool, error)
	// ListProductMovements returns at most limit rows after cursor, newest first (occurred_at, id DESC).
	ListProductMovements(ctx context.Context, tenantID tenancy.ID, id product.ID, t batch.MovementType, cursor pagination.Cursor, limit int) ([]ProductMovementView, error)
}

// ListProductMovementsPageQuery — the keyset-paginated ledger of one product, optionally of one type.
type ListProductMovementsPageQuery struct {
	TenantID  tenancy.ID
	ProductID product.ID
	Cursor    pagination.Cursor
	PageSize  int
	Type      batch.MovementType
}

// ListProductMovementsPageHandler returns a page of a product's ledger, or [product.ErrNotFound].
type ListProductMovementsPageHandler struct {
	reader ProductMovementReader
	undone UndoneMovementReader
}

// NewListProductMovementsPageHandler wires the handler.
func NewListProductMovementsPageHandler(reader ProductMovementReader, undone UndoneMovementReader) ListProductMovementsPageHandler {
	if reader == nil || undone == nil {
		panic("query: NewListProductMovementsPageHandler readers required")
	}
	return ListProductMovementsPageHandler{reader: reader, undone: undone}
}

// Handle asks the reader for one row more than the page holds. An unknown type is
// [stockmovement.ErrInvalid]; a product the company does not have is [product.ErrNotFound], so an empty
// ledger and a missing product are told apart.
func (h ListProductMovementsPageHandler) Handle(ctx context.Context, q ListProductMovementsPageQuery) (pagination.Page[ProductMovementView], error) {
	if !(stockmovement.ListFilter{Type: q.Type}).IsValid() {
		return pagination.Page[ProductMovementView]{}, fmt.Errorf("%w: type=%q", stockmovement.ErrInvalid, q.Type)
	}
	exists, err := h.reader.ProductExists(ctx, q.TenantID, q.ProductID)
	if err != nil {
		return pagination.Page[ProductMovementView]{}, fmt.Errorf("list product movements: %w", err)
	}
	if !exists {
		return pagination.Page[ProductMovementView]{}, product.ErrNotFound
	}
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.reader.ListProductMovements(ctx, q.TenantID, q.ProductID, q.Type, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ProductMovementView]{}, fmt.Errorf("list product movements: %w", err)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListInventoryProductMoves, q.TenantID), func(v ProductMovementView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.OccurredAt, ID: v.ID}
	})
	if err != nil {
		return pagination.Page[ProductMovementView]{}, err
	}
	if page.Items == nil {
		page.Items = []ProductMovementView{}
	}
	if err := withdrawUndone(ctx, h.undone, q.TenantID, page.Items, func(v *ProductMovementView) *MovementView { return &v.MovementView }); err != nil {
		return pagination.Page[ProductMovementView]{}, err
	}
	return page, nil
}
