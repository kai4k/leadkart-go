package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CompanyIdentityQuery asks for one company's name and slug.
type CompanyIdentityQuery struct{ TenantID tenant.ID }

// CompanyIdentityHandler serves other modules the company's display name and slug (Platform names a lead account with
// them when staff set an entitlement for a company that has none); Identity owns both. An unknown company is
// [tenant.ErrNotFound].
type CompanyIdentityHandler struct{ companies CompanyReader }

// NewCompanyIdentityHandler wires the handler.
func NewCompanyIdentityHandler(c CompanyReader) CompanyIdentityHandler {
	if c == nil {
		panic("query: NewCompanyIdentityHandler companies required")
	}
	return CompanyIdentityHandler{companies: c}
}

// Handle answers the company's reference.
func (h CompanyIdentityHandler) Handle(ctx context.Context, q CompanyIdentityQuery) (CompanyRef, error) {
	if q.TenantID.IsZero() {
		return CompanyRef{}, errors.New("company_identity: tenant id required")
	}
	t, err := h.companies.GetByID(ctx, q.TenantID)
	if err != nil {
		return CompanyRef{}, fmt.Errorf("company_identity: %w", err)
	}
	return CompanyRef{ID: t.ID(), Slug: t.Slug().String(), DisplayName: t.DisplayName()}, nil
}
