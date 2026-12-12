package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ProductName is a product's name and whether it is active.
type ProductName struct {
	ProductID string
	Name      string
	Active    bool
}

// ProductNamesReader reads the names of products by id; an id that is not the company's is absent.
type ProductNamesReader interface {
	ProductNames(ctx context.Context, tenantID tenant.ID, ids []string) ([]ProductName, error)
}

// ProductNamesHandler answers the names other modules show beside their own lines.
type ProductNamesHandler struct {
	reader ProductNamesReader
}

// NewProductNamesHandler wires the handler.
func NewProductNamesHandler(reader ProductNamesReader) ProductNamesHandler {
	if reader == nil {
		panic("query: NewProductNamesHandler reader required")
	}
	return ProductNamesHandler{reader: reader}
}

// ProductNamesQuery names the products asked about; ActiveOnly leaves out the deactivated ones.
type ProductNamesQuery struct {
	TenantID   tenant.ID
	IDs        []string
	ActiveOnly bool
}

// Handle answers the names of the products found, by product id.
func (h ProductNamesHandler) Handle(ctx context.Context, q ProductNamesQuery) (map[string]ProductName, error) {
	if q.TenantID == "" {
		return nil, errors.New("product names: tenant id required")
	}
	if len(q.IDs) > MaxFactProducts {
		return nil, fmt.Errorf("product names: at most %d products", MaxFactProducts)
	}
	out := make(map[string]ProductName, len(q.IDs))
	if len(q.IDs) == 0 {
		return out, nil
	}
	got, err := h.reader.ProductNames(ctx, q.TenantID, q.IDs)
	if err != nil {
		return nil, fmt.Errorf("product names: %w", err)
	}
	for _, n := range got {
		if q.ActiveOnly && !n.Active {
			continue
		}
		out[n.ProductID] = n
	}
	return out, nil
}
