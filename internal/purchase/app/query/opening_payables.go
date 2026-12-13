package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// OpeningPayableGetter reads one opening payable.
type OpeningPayableGetter interface {
	GetByID(ctx context.Context, tenantID tenant.ID, id openingpayable.ID) (*openingpayable.OpeningPayable, error)
}

// OpeningPayableView is one opening payable (what the company owed a supplier at the cut-over) with its
// supplier's name.
type OpeningPayableView struct {
	OpeningPayable *openingpayable.OpeningPayable
	SupplierName   string
}

// GetOpeningPayableQuery is the input of GET /purchase/opening-payables/{id}.
type GetOpeningPayableQuery struct {
	TenantID         tenant.ID
	OpeningPayableID openingpayable.ID
}

// GetOpeningPayableHandler reads one opening payable (lane OA round 1: the GET the fill of its number
// answers with).
type GetOpeningPayableHandler struct {
	repo  OpeningPayableGetter
	names SupplierNamer
}

// NewGetOpeningPayableHandler wires the handler.
func NewGetOpeningPayableHandler(repo OpeningPayableGetter, names SupplierNamer) GetOpeningPayableHandler {
	return GetOpeningPayableHandler{repo: repo, names: names}
}

// Handle returns the view or openingpayable.ErrNotFound.
func (h GetOpeningPayableHandler) Handle(ctx context.Context, q GetOpeningPayableQuery) (OpeningPayableView, error) {
	o, err := h.repo.GetByID(ctx, q.TenantID, q.OpeningPayableID)
	if err != nil {
		return OpeningPayableView{}, err
	}
	name, err := supplierName(ctx, h.names, q.TenantID, o.SupplierID())
	if err != nil {
		return OpeningPayableView{}, err
	}
	return OpeningPayableView{OpeningPayable: o, SupplierName: name}, nil
}
