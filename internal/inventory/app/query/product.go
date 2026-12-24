// Package query holds Inventory CQRS query handlers — pure read-side,
// no state mutation. Mirror of the command package shape.
package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/lifecycle"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// ProductView is the flat read model for a single product: the catalogue row
// plus the stock figures a screen shows next to it. Per STRICT CQRS (TDL
// canon) the [product.Product] aggregate NEVER leaks past the app layer into
// ports/. The port serializes this View into the wire ProductDto (1:1).
//
// The stock figures cross two aggregates (Product and its Batches), so they
// are read by a [ProductReader] in one statement, not assembled from
// repositories.
type ProductView struct {
	ID       string
	TenantID string
	SKU      string
	Name     string
	// DosageForm, PackSize and HSNCode are "" and GSTRateBps nil when an import left them missing
	// (MissingFields names them).
	DosageForm   string
	PackSize     string
	HSNCode      string
	GSTRateBps   *int
	Manufacturer string
	IsActive     bool
	// OwnBrand is whether the company sells it under its own brand; nil when not known.
	OwnBrand  *bool
	CreatedAt time.Time
	UpdatedAt time.Time
	// MissingFields is the product's gaps (completeness), computed by the query handlers from the
	// row and the company policy (drug_schedule only when the company requires a schedule); never
	// nil.
	MissingFields []string

	ProductCategory          string
	ReorderLevel             int
	ExpiryAlertThresholdDays int

	// The G2 catalogue fields. GSTRateLabel and DrugScheduleLabel are resolved from
	// the company policy (the lists the ids point into) by the query handlers; they
	// are empty when the id is empty or no longer in the list.
	GSTRateID            string
	GSTRateLabel         string
	DefaultSaleRatePaise int64
	GenericName          string
	Composition          string
	StorageCondition     string
	DrugScheduleClassID  string
	DrugScheduleLabel    string

	// The five stock buckets of the live batches; they sum: StockOnHand =
	// StockReserved + StockAvailable + StockUnsellable + StockQuarantined.
	// Available is the free units of sellable batches (what can be sold);
	// Unsellable the free units past the company cut-off (not quarantined yet);
	// Quarantined the units set apart as "Not for sale".
	StockOnHand      int64
	StockReserved    int64
	StockAvailable   int64
	StockUnsellable  int64
	StockQuarantined int64
	// EarliestExpiry is the soonest expiry among SELLABLE batches that hold
	// stock; nil when the product has none.
	EarliestExpiry *time.Time
}

// ProductListFilter narrows the product list. The zero Status lists active products (the default).
type ProductListFilter struct {
	// Search is a case-insensitive substring of "sku name".
	Search string
	// Status picks the listing: active (the default), inactive or all. A product is never
	// deleted (ADR 0073), so "all" is every product the company has.
	Status lifecycle.StatusFilter
	// Categories, DosageForms and Manufacturers keep the products equal to one of the lower-cased values, matched
	// without case; ScheduleClassIDs and GSTRateIDs those on one of the company's list entries. Nil is off.
	Categories       []string
	DosageForms      []string
	Manufacturers    []string
	ScheduleClassIDs []string
	GSTRateIDs       []string
	// HSNPrefix keeps the products whose HSN code starts with it.
	HSNPrefix string
	// OutOfStock keeps the products with no sellable unit; OwnBrand the company's own brands.
	OutOfStock bool
	OwnBrand   bool
	// LowStock keeps products with a reorder level above 0 whose StockOnHand
	// is below it (the rule the daily reorder scan alerts on).
	LowStock bool
	// Quarantined keeps only the products that hold quarantined stock: a batch with units set apart
	// (C-7, the "Held back" view).
	Quarantined bool
	// ExpiringWithinDays, when set, keeps products whose EarliestExpiry is
	// on or before today plus that many days.
	ExpiringWithinDays *int
	// Missing, when set, keeps the products with that gap: a product field ([product.GapFields])
	// or "batch." and a batch field ([batch.GapFields]), a batch of the product missing it. The
	// port refuses any other value.
	Missing string
}

// ProductReader is the read side of the product screens, declared with its
// consumer. The implementation lives in inventory/adapters.
//
// today is the date "expired" is judged against (UTC, date only), passed in
// so the handler and the SQL share one moment. tenantID is explicit per
// ADR 0062; RLS remains the backstop.
type ProductReader interface {
	ProductSortReader
	// GetProduct returns the product (active or inactive) or [product.ErrNotFound].
	GetProduct(ctx context.Context, tenantID tenancy.ID, id product.ID, w batch.SaleWindow) (ProductView, error)
	// ListProducts returns at most limit products after cursor, ordered
	// (created_at DESC, id DESC) per ADR 0038.
	ListProducts(ctx context.Context, tenantID tenancy.ID, filter ProductListFilter, w batch.SaleWindow, cursor pagination.Cursor, limit int) ([]ProductView, error)
	// CountProducts is how many products match the filter, counted up to limit.
	CountProducts(ctx context.Context, tenantID tenancy.ID, filter ProductListFilter, w batch.SaleWindow, limit int) (int, error)
	// CountByStatus is how many products the company has per status, whatever the filter is.
	CountByStatus(ctx context.Context, tenantID tenancy.ID) (lifecycle.Counts, error)
}

// GetProductQuery — single-product read.
//
// TenantID is the caller's tenant scope (injected from JWT context by
// the HTTP layer). Per ADR 0062 (TDL canon): tenantID flows through
// explicit query fields, not via context smuggling.
type GetProductQuery struct {
	TenantID  tenancy.ID
	ProductID product.ID
}

// GetProductHandler returns a Product view or product.ErrNotFound.
type GetProductHandler struct {
	products ProductReader
	policy   PolicyReader
	now      func() time.Time
}

// NewGetProductHandler wires the handler. now is the explicit time source
// (required); it decides which batches are expired.
func NewGetProductHandler(products ProductReader, policy PolicyReader, now func() time.Time) GetProductHandler {
	requireWindow("NewGetProductHandler", policy, now)
	return GetProductHandler{products: products, policy: policy, now: now}
}

// Handle returns the product View or product.ErrNotFound.
func (h GetProductHandler) Handle(ctx context.Context, q GetProductQuery) (ProductView, error) {
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return ProductView{}, fmt.Errorf("get product: %w", err)
	}
	v, err := h.products.GetProduct(ctx, q.TenantID, q.ProductID, w)
	if err != nil {
		return ProductView{}, err
	}
	return labelled(v, w), nil
}

// ListProductsPageQuery — cursor-paginated product list under tenant scope.
type ListProductsPageQuery struct {
	TenantID tenancy.ID
	Sort     listquery.Sort // zero is newest first
	Cursor   pagination.Cursor
	PageSize int
	Filter   ProductListFilter
}

// CountProductsByStatusQuery asks for the status chips of the product list.
type CountProductsByStatusQuery struct{ TenantID tenancy.ID }

// CountProductsByStatusHandler returns the per-status counts.
type CountProductsByStatusHandler struct{ products ProductReader }

// NewCountProductsByStatusHandler wires the handler.
func NewCountProductsByStatusHandler(products ProductReader) CountProductsByStatusHandler {
	return CountProductsByStatusHandler{products: products}
}

// Handle returns how many products the company has per status.
func (h CountProductsByStatusHandler) Handle(ctx context.Context, q CountProductsByStatusQuery) (lifecycle.Counts, error) {
	if q.TenantID.IsZero() {
		return lifecycle.Counts{}, errors.New("count_products_by_status: tenant id required")
	}
	c, err := h.products.CountByStatus(ctx, q.TenantID)
	if err != nil {
		return lifecycle.Counts{}, fmt.Errorf("count products by status: %w", err)
	}
	return c, nil
}

// ListProductsPageHandler returns a keyset-paginated page.
type ListProductsPageHandler struct {
	products ProductReader
	policy   PolicyReader
	now      func() time.Time
}

// NewListProductsPageHandler wires the handler. now is the explicit time
// source (required); it decides which batches are expired.
func NewListProductsPageHandler(products ProductReader, policy PolicyReader, now func() time.Time) ListProductsPageHandler {
	requireWindow("NewListProductsPageHandler", policy, now)
	return ListProductsPageHandler{products: products, policy: policy, now: now}
}

// Handle returns the page of ProductView. It asks the reader for one row more
// than the page holds; pagination.BuildPage turns the extra row into HasMore.
func (h ListProductsPageHandler) Handle(ctx context.Context, q ListProductsPageQuery) (pagination.Page[ProductView], error) {
	size := pagination.ClampPageSize(q.PageSize)
	if q.Sort == (listquery.Sort{}) {
		q.Sort = defaultProductSort
	}
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return pagination.Page[ProductView]{}, fmt.Errorf("list products: %w", err)
	}
	if q.Filter.Missing == product.FieldDrugSchedule && !scheduleRequired(w) {
		// No schedule required: no product misses one (the gap does not exist).
		return pagination.Page[ProductView]{Items: []ProductView{}}, nil
	}
	if q.Sort != defaultProductSort {
		page, err := h.sortedPage(ctx, q, w, size)
		if err != nil {
			return pagination.Page[ProductView]{}, fmt.Errorf("list products: %w", err)
		}
		return page, nil
	}
	rows, err := h.products.ListProducts(ctx, q.TenantID, q.Filter, w, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[ProductView]{}, fmt.Errorf("list products: %w", err)
	}
	for i := range rows {
		rows[i] = labelled(rows[i], w)
	}
	page, err := pagination.BuildPage(rows, size, pagination.BindTenant(pagination.ListInventoryProducts, q.TenantID), func(v ProductView) pagination.Cursor {
		return pagination.Cursor{Key: q.Sort.String(), SortValue: v.CreatedAt, ID: v.ID}
	})
	if err != nil {
		return pagination.Page[ProductView]{}, err
	}
	if page.Items == nil {
		page.Items = []ProductView{}
	}
	return page, nil
}

// Count is how many products the list would return, counted up to limit.
func (h ListProductsPageHandler) Count(ctx context.Context, q ListProductsPageQuery, limit int) (int, error) {
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return 0, fmt.Errorf("count products: %w", err)
	}
	if q.Filter.Missing == product.FieldDrugSchedule && !scheduleRequired(w) {
		return 0, nil // as Handle
	}
	n, err := h.products.CountProducts(ctx, q.TenantID, q.Filter, w, limit)
	if err != nil {
		return 0, fmt.Errorf("count products: %w", err)
	}
	return n, nil
}

// CompanyOffsetMinutes is the company's clock, for the list's file.
func (h ListProductsPageHandler) CompanyOffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error) {
	w, err := saleWindow(ctx, h.policy, tenantID, h.now())
	if err != nil {
		return 0, fmt.Errorf("list products: %w", err)
	}
	return w.OffsetMinutes, nil
}

// labelled fills the labels of the company lists the product ids point into, and the product's
// gaps (drug_schedule is a gap only when the company requires a schedule).
func labelled(v ProductView, w batch.SaleWindow) ProductView {
	v.MissingFields = completeness.Fields(product.Presence{
		DosageForm: v.DosageForm, PackSize: v.PackSize, HSNCode: v.HSNCode,
		HasGSTRate: v.GSTRateBps != nil, DrugScheduleClassID: v.DrugScheduleClassID,
	}.MissingFields(scheduleRequired(w)))
	for _, r := range w.Policy.Tax.GSTRates {
		if r.ID == v.GSTRateID {
			v.GSTRateLabel = r.Label
		}
	}
	if c, ok := w.Policy.DrugSchedule.ScheduleClassByID(v.DrugScheduleClassID); ok {
		v.DrugScheduleLabel = c.Label
	}
	return v
}

// scheduleRequired reports whether the company requires a drug schedule on every product: only
// then is a missing schedule a gap.
func scheduleRequired(w batch.SaleWindow) bool {
	// policy-reads: drug_schedule.mode
	return w.Policy.DrugSchedule.Mode == commercepolicy.DrugScheduleRequired
}
