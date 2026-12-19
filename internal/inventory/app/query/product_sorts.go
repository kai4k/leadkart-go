package query

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// ProductKey is a medicine's place in the list's name and stock orders: the fields of the sort asked are set.
type ProductKey struct {
	ID            string
	NameKey       string
	OnHand        int64
	NearestExpiry time.Time // zero without one
	StockValue    int64
}

// Cursor is the key as the sort's cursor.
func (k ProductKey) Cursor(sort listquery.Sort) pagination.Cursor {
	c := pagination.Cursor{Key: sort.String(), ID: k.ID}
	switch sort.Key {
	case "name":
		c.Text = &k.NameKey
	case "on_hand":
		c.Num = &k.OnHand
	case "stock_value":
		c.Num = &k.StockValue
	default:
		c.SortValue, c.Null = k.NearestExpiry, k.NearestExpiry.IsZero()
	}
	return c
}

// SortedProduct is a medicine with its place in the order asked.
type SortedProduct struct {
	View ProductView
	Key  ProductKey
}

// ProductScan is one read in a name or stock order: the medicines found, and where to resume when the read
// spent its scan budget before the page filled.
type ProductScan struct {
	Rows   []SortedProduct
	Resume *pagination.Cursor
}

// ProductSortReader reads the medicines in a name or stock order, at most limit.
type ProductSortReader interface {
	ListProductsSorted(ctx context.Context, tenantID tenant.ID, filter ProductListFilter, w batch.SaleWindow, sort listquery.Sort, cursor pagination.Cursor, limit int) (ProductScan, error)
}

// defaultProductSort is newest first, the one order read without a walk.
var defaultProductSort = listquery.Sort{Key: "created", Dir: listquery.Desc}

// sortedPage is a page in a name or stock order.
func (h ListProductsPageHandler) sortedPage(ctx context.Context, q ListProductsPageQuery, w batch.SaleWindow, size int) (pagination.Page[ProductView], error) {
	var none pagination.Page[ProductView]
	scan, err := h.products.ListProductsSorted(ctx, q.TenantID, q.Filter, w, q.Sort, q.Cursor, size+1)
	if err != nil {
		return none, err
	}
	bind := pagination.BindTenant(pagination.ListInventoryProducts, q.TenantID)
	found, err := pagination.BuildWalkPage(scan.Rows, size, scan.Resume, bind, func(p SortedProduct) pagination.Cursor { return p.Key.Cursor(q.Sort) })
	if err != nil {
		return none, err
	}
	page := pagination.Page[ProductView]{Items: make([]ProductView, len(found.Items)), HasMore: found.HasMore, NextCursor: found.NextCursor}
	for i, p := range found.Items {
		page.Items[i] = labelled(p.View, w)
	}
	return page, nil
}
